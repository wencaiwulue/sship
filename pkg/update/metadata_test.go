package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const assetHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// overrideDownloadValidation replaces the package test seam for one test.
// Only test code may replace validateDownloadURL; production always
// validates through ValidateDownloadURL.
func overrideDownloadValidation(t *testing.T, validate func(string) error) {
	t.Helper()
	previous := validateDownloadURL
	validateDownloadURL = validate
	t.Cleanup(func() { validateDownloadURL = previous })
}

// allowFixtureURL lets tests download from a local httptest server.
func allowFixtureURL(t *testing.T, serverURL string) {
	t.Helper()
	overrideDownloadValidation(t, func(rawURL string) error {
		if !strings.HasPrefix(rawURL, serverURL+"/") {
			t.Errorf("unexpected download URL %q", rawURL)
			return ValidateDownloadURL(rawURL)
		}
		return nil
	})
}

// allowOnlyURL permits exactly one fixture URL, so any other URL a request
// tries to reach (such as a redirect target) goes through ValidateDownloadURL.
func allowOnlyURL(t *testing.T, rawURL string) {
	t.Helper()
	overrideDownloadValidation(t, func(candidate string) error {
		if candidate == rawURL {
			return nil
		}
		return ValidateDownloadURL(candidate)
	})
}

// zeroReader yields endless zero bytes without holding the data in memory.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func TestLatestRequiresHashWhenAssetSelected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/wencaiwulue/sship/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"v1.3.1","draft":false,"prerelease":false}`))
		case "/releases/download/v1.3.1/release-metadata.json":
			_, _ = w.Write([]byte(`{"tag":"v1.3.1","version":"v1.3.1+202612081200","assets":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewClient(server.URL, server.Client())
	client.DownloadBaseURL = server.URL + "/releases/download"
	metadata, err := client.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := metadata.Hash(AssetName(metadata.Tag, "linux", "amd64")); err == nil {
		t.Fatal("missing required asset hash must fail")
	}
}

func TestLatestRejectsNonStableRelease(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v1.4.0","draft":true,"prerelease":false}`,
		`{"tag_name":"v1.4.0","draft":false,"prerelease":true}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		client := NewClient(server.URL, server.Client())
		_, err := client.Latest(context.Background())
		server.Close()
		if err == nil {
			t.Errorf("%s must not be selected as latest", body)
		}
	}
}

func TestReleaseRejectsInvalidMetadata(t *testing.T) {
	cases := []struct {
		name, tag, body string
		status          int
	}{
		{"mismatched tag", "v1.3.1", `{"tag":"v1.3.2","version":"v1.3.2+202612081200","assets":{}}`, 0},
		{"unknown version", "v1.3.1", `{"tag":"v1.3.1","version":"latest","assets":{}}`, 0},
		{"not json", "v1.3.1", `<html>Not found</html>`, 0},
		{"not found", "v1.3.1", "", http.StatusNotFound},
		{"rate limited", "v1.3.1", "", http.StatusForbidden},
	}
	for _, c := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/releases/download/"+c.tag+"/release-metadata.json" {
				http.NotFound(w, r)
				return
			}
			if c.status != 0 {
				http.Error(w, http.StatusText(c.status), c.status)
				return
			}
			_, _ = w.Write([]byte(c.body))
		}))
		client := NewClient(server.URL, server.Client())
		client.DownloadBaseURL = server.URL + "/releases/download"
		_, err := client.Release(context.Background(), c.tag)
		server.Close()
		if err == nil {
			t.Errorf("%s must fail", c.name)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()
	if _, err := NewClient(server.URL, nil).Release(context.Background(), "1.3.1"); err == nil {
		t.Fatal("tag without v prefix must fail")
	}
}

func TestAssetNameAndHash(t *testing.T) {
	if got := AssetName("v1.3.0", "linux", "amd64"); got != "sship_v1.3.0_linux_amd64.zip" {
		t.Fatalf("unexpected asset name %q", got)
	}
	metadata := Metadata{Assets: map[string]string{
		"ok.zip":      assetHash,
		"short.zip":   "sha256:abc",
		"bare.zip":    strings.Repeat("a", 64),
		"nonhex.zip":  "sha256:" + strings.Repeat("g", 64),
		"tricky.zip":  "sha256:" + strings.Repeat("0", 63) + "z",
		" spaced.zip": "sha256:" + strings.Repeat(" ", 64),
	}}
	hash, err := metadata.Hash("ok.zip")
	if err != nil || hash != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("unexpected hash %q, err %v", hash, err)
	}
	for _, asset := range []string{"missing.zip", "short.zip", "bare.zip", "nonhex.zip", "tricky.zip", " spaced.zip"} {
		if _, err := metadata.Hash(asset); err == nil {
			t.Errorf("%s must fail", asset)
		}
	}
}

func TestValidateDownloadURL(t *testing.T) {
	for _, rawURL := range []string{
		"https://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship_v1.3.0_linux_amd64.zip",
		"https://objects.githubusercontent.com/example?sig=abc",
	} {
		if err := ValidateDownloadURL(rawURL); err != nil {
			t.Errorf("%s must be allowed: %v", rawURL, err)
		}
	}
	for _, rawURL := range []string{
		"http://github.com/wencaiwulue/sship/releases/download/v1.3.0/a.zip",
		"https://evil.example.com/a.zip",
		"https://github.com.evil.example.com/a.zip",
		"https://user:pass@github.com/a.zip",
		"https://127.0.0.1/a.zip",
		"a.zip",
	} {
		if err := ValidateDownloadURL(rawURL); err == nil {
			t.Errorf("%s must be rejected", rawURL)
		}
	}
}

func TestDownloadFileRejectsUnsafeURL(t *testing.T) {
	dir := t.TempDir()
	if _, err := DownloadFile(context.Background(), http.DefaultClient, "http://127.0.0.1/a.zip", filepath.Join(dir, "a.zip")); err == nil {
		t.Fatal("plain HTTP download must be rejected without a request")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("rejected download must not write files, got %d", len(entries))
	}
}

func TestDownloadFileRejectsUnsafeRedirect(t *testing.T) {
	var served bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect.zip" {
			// Plain HTTP to a host outside the official allowlist.
			http.Redirect(w, r, "http://"+r.Host+"/evil.zip", http.StatusFound)
			return
		}
		served = true
		_, _ = w.Write([]byte("sship archive"))
	}))
	defer server.Close()
	start := server.URL + "/redirect.zip"
	allowOnlyURL(t, start)
	dir := t.TempDir()

	if _, err := DownloadFile(context.Background(), server.Client(), start, filepath.Join(dir, "a.zip")); err == nil {
		t.Fatal("redirect to a non-official URL must be rejected")
	}
	if served {
		t.Fatal("rejected redirect target must not be requested")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("rejected download must not write files, got %d", len(entries))
	}
}

func TestDownloadFileStopsRedirectLoops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop.zip", http.StatusFound)
	}))
	defer server.Close()
	allowOnlyURL(t, server.URL+"/loop.zip")

	_, err := DownloadFile(context.Background(), server.Client(), server.URL+"/loop.zip", filepath.Join(t.TempDir(), "a.zip"))
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Fatalf("redirect loop must stop, got %v", err)
	}
}

func TestDownloadFileRejectsOversizedArchive(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(w, zeroReader{}, maxArchiveBytes+1)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)
	dir := t.TempDir()
	destination := filepath.Join(dir, "big.zip")
	if err := os.WriteFile(destination, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := DownloadFile(context.Background(), server.Client(), server.URL+"/big.zip", destination); err == nil {
		t.Fatal("archive larger than the size limit must fail")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "big.zip" {
		t.Fatalf("oversized download must remove its temporary file, got %d entries", len(entries))
	}
	if stale, _ := os.ReadFile(destination); string(stale) != "stale" {
		t.Fatal("oversized download must keep the existing destination file")
	}
}

func TestVerifySHA256RejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(file, zeroReader{}, maxArchiveBytes+1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	// Digest of exactly the first maxArchiveBytes bytes: a verifier that
	// silently truncates would accept the file.
	hash := sha256.New()
	_, _ = io.Copy(hash, io.LimitReader(zeroReader{}, maxArchiveBytes))
	expected := hex.EncodeToString(hash.Sum(nil))

	if err := VerifySHA256(path, expected); err == nil {
		t.Fatal("file larger than the size limit must fail verification")
	}
}

func TestDownloadFileVerifiesAndCleansUp(t *testing.T) {
	content := []byte("sship archive")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.zip" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(content)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)
	dir := t.TempDir()

	destination := filepath.Join(dir, "good.zip")
	got, err := DownloadFile(context.Background(), server.Client(), server.URL+"/good.zip", destination)
	if err != nil {
		t.Fatal(err)
	}
	if got != digest {
		t.Fatalf("download hash %s, want %s", got, digest)
	}
	if err := VerifySHA256(destination, digest); err != nil {
		t.Fatal(err)
	}
	if err := VerifySHA256(destination, strings.Repeat("0", 64)); err == nil {
		t.Fatal("checksum mismatch must fail")
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.zip"), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := DownloadFile(context.Background(), server.Client(), server.URL+"/missing.zip", filepath.Join(dir, "stale.zip")); err == nil {
		t.Fatal("404 download must fail")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("failed download must clean up its temporary file, got %v", names)
	}
	if stale, _ := os.ReadFile(filepath.Join(dir, "stale.zip")); string(stale) != "stale" {
		t.Fatal("failed download must keep the existing destination file")
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DownloadFile(cancelled, server.Client(), server.URL+"/good.zip", filepath.Join(dir, "good.zip")); err == nil {
		t.Fatal("cancelled download must fail")
	}
	if err := VerifySHA256(destination, digest); err != nil {
		t.Fatal("cancelled download must keep the previous file")
	}
}
