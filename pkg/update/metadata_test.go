package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const assetHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// overrideURLValidation replaces both package test seams for one test. Only
// test code may replace validateDownloadURL and validateMetadataURL;
// production always validates through ValidateDownloadURL and
// checkMetadataURL.
func overrideURLValidation(t *testing.T, validate func(string) error) {
	t.Helper()
	previousDownload, previousMetadata := validateDownloadURL, validateMetadataURL
	validateDownloadURL, validateMetadataURL = validate, validate
	t.Cleanup(func() { validateDownloadURL, validateMetadataURL = previousDownload, previousMetadata })
}

// allowFixtureURL lets tests fetch downloads and metadata from a local
// httptest server.
func allowFixtureURL(t *testing.T, serverURL string) {
	t.Helper()
	overrideURLValidation(t, func(rawURL string) error {
		if !strings.HasPrefix(rawURL, serverURL+"/") {
			t.Errorf("unexpected URL %q", rawURL)
			return checkMetadataURL(rawURL)
		}
		return nil
	})
}

// allowOnlyURL permits exactly one fixture URL, so any other URL a request
// tries to reach (such as a redirect target) goes through the real validation.
func allowOnlyURL(t *testing.T, rawURL string) {
	t.Helper()
	overrideURLValidation(t, func(candidate string) error {
		if candidate == rawURL {
			return nil
		}
		return checkMetadataURL(candidate)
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
	allowFixtureURL(t, server.URL)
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
		allowFixtureURL(t, server.URL)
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
		allowFixtureURL(t, server.URL)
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

const (
	latestPath  = "/repos/wencaiwulue/sship/releases/latest"
	releasePath = "/releases/download/v1.3.1/release-metadata.json"
)

// redirectingFixture answers the metadata request at start with a 302 to
// target and records every path it is asked for. Any other path serves valid
// metadata, so a followed redirect makes the caller succeed.
func redirectingFixture(t *testing.T, start, target string) (*httptest.Server, func() []string) {
	t.Helper()
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		if r.URL.Path == start {
			http.Redirect(w, r, strings.ReplaceAll(target, "{host}", r.Host), http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.3.1","draft":false,"prerelease":false,"tag":"v1.3.1","version":"v1.3.1+202612081200","assets":{}}`))
	}))
	t.Cleanup(server.Close)
	return server, func() []string { return requested }
}

func TestReleaseRejectsUnsafeRedirect(t *testing.T) {
	for _, c := range []struct{ name, target string }{
		// Plain HTTP, even back to the host that served the redirect.
		{"plain http", "http://{host}/stolen.json"},
		// HTTPS, but a host outside the official allowlist.
		{"non-GitHub host", "https://evil.example.com/stolen.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, requested := redirectingFixture(t, releasePath, c.target)
			start := server.URL + releasePath
			allowOnlyURL(t, start)
			client := NewClient(server.URL, server.Client())
			client.DownloadBaseURL = server.URL + "/releases/download"

			_, err := client.Release(context.Background(), "v1.3.1")
			if err == nil || !strings.Contains(err.Error(), "redirect rejected") {
				t.Fatalf("unsafe redirect must be rejected, got %v", err)
			}
			if got := requested(); len(got) != 1 || got[0] != releasePath {
				t.Fatalf("redirect target must not be requested, got requests %v", got)
			}
		})
	}
}

func TestLatestRejectsUnsafeRedirect(t *testing.T) {
	for _, c := range []struct{ name, target string }{
		{"plain http", "http://{host}/stolen.json"},
		{"non-GitHub host", "https://evil.example.com/stolen.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, requested := redirectingFixture(t, latestPath, c.target)
			allowOnlyURL(t, server.URL+latestPath)
			client := NewClient(server.URL, server.Client())
			client.DownloadBaseURL = server.URL + "/releases/download"

			_, err := client.Latest(context.Background())
			if err == nil || !strings.Contains(err.Error(), "redirect rejected") {
				t.Fatalf("unsafe redirect must be rejected, got %v", err)
			}
			if got := requested(); len(got) != 1 || got[0] != latestPath {
				t.Fatalf("redirect target must not be requested, got requests %v", got)
			}
		})
	}
}

// TestLatestStopsRedirectLoops pins the redirect limit that the validated
// redirect policy must keep for metadata requests.
func TestLatestStopsRedirectLoops(t *testing.T) {
	// The target is the request's own URL, which the override allows, so only
	// the redirect limit can end the loop.
	server, _ := redirectingFixture(t, latestPath, "http://{host}"+latestPath)
	allowOnlyURL(t, server.URL+latestPath)
	client := NewClient(server.URL, server.Client())

	_, err := client.Latest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Fatalf("redirect loop must stop, got %v", err)
	}
}

func TestMetadataRejectsUnsafeBaseURL(t *testing.T) {
	var requested int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested++
		_, _ = w.Write([]byte(`{"tag_name":"v1.3.1","tag":"v1.3.1","version":"v1.3.1+202612081200","assets":{}}`))
	}))
	defer server.Close()
	// No override: a plain HTTP base URL must fail before any request.
	client := NewClient(server.URL, server.Client())
	client.DownloadBaseURL = server.URL + "/releases/download"

	if _, err := client.Release(context.Background(), "v1.3.1"); err == nil {
		t.Fatal("plain HTTP metadata URL must be rejected")
	}
	if _, err := client.Latest(context.Background()); err == nil {
		t.Fatal("plain HTTP API URL must be rejected")
	}
	if requested != 0 {
		t.Fatalf("rejected metadata URL must not be requested, got %d requests", requested)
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
		// GitHub redirects a release asset download to one of these hosts.
		"https://release-assets.githubusercontent.com/github-production-release-asset/489345838/example?sp=r&sv=2018-11-09&sig=abc",
		"https://objects-origin.githubusercontent.com/example?sig=abc",
	} {
		if err := ValidateDownloadURL(rawURL); err != nil {
			t.Errorf("%s must be allowed: %v", rawURL, err)
		}
	}
	for _, rawURL := range []string{
		"http://github.com/wencaiwulue/sship/releases/download/v1.3.0/a.zip",
		"https://evil.example.com/a.zip",
		"https://github.com.evil.example.com/a.zip",
		"https://release-assets.githubusercontent.com.evil.example.com/a.zip",
		"https://user:pass@github.com/a.zip",
		"https://api.github.com/repos/wencaiwulue/sship/releases/latest",
		"https://127.0.0.1/a.zip",
		"a.zip",
	} {
		if err := ValidateDownloadURL(rawURL); err == nil {
			t.Errorf("%s must be rejected", rawURL)
		}
	}
}

func TestCheckMetadataURL(t *testing.T) {
	for _, rawURL := range []string{
		"https://api.github.com/repos/wencaiwulue/sship/releases/latest",
		"https://github.com/wencaiwulue/sship/releases/download/v1.3.0/release-metadata.json",
		"https://objects.githubusercontent.com/example",
		"https://release-assets.githubusercontent.com/github-production-release-asset/489345838/example?sp=r&sv=2018-11-09&sig=abc",
	} {
		if err := checkMetadataURL(rawURL); err != nil {
			t.Errorf("%s must be allowed: %v", rawURL, err)
		}
	}
	for _, rawURL := range []string{
		"http://api.github.com/repos/wencaiwulue/sship/releases/latest",
		"https://api.github.com.evil.example.com/releases/latest",
		"https://user:pass@github.com/release-metadata.json",
	} {
		if err := checkMetadataURL(rawURL); err == nil {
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

// deadlineRecorder records the deadline of the request context a download is
// actually issued with, which is what cancels a stalled transfer.
type deadlineRecorder struct {
	base        http.RoundTripper
	deadline    time.Time
	hasDeadline bool
}

func (d *deadlineRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	d.deadline, d.hasDeadline = req.Context().Deadline()
	return d.base.RoundTrip(req)
}

// A multi-megabyte archive cannot complete within the 30s timeout sized for
// metadata requests: the download must run under its own 10-minute deadline
// and the caller's client timeout must neither apply to it nor be modified.
func TestDownloadFileUsesTenMinuteDeadlineNotClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("sship archive"))
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)
	recorder := &deadlineRecorder{base: server.Client().Transport}
	client := &http.Client{Transport: recorder, Timeout: 30 * time.Second}

	started := time.Now()
	if _, err := DownloadFile(context.Background(), client, server.URL+"/a.zip", filepath.Join(t.TempDir(), "a.zip")); err != nil {
		t.Fatal(err)
	}
	if client.Timeout != 30*time.Second {
		t.Fatalf("download changed the caller's client timeout to %s", client.Timeout)
	}
	if !recorder.hasDeadline {
		t.Fatal("download request has no context deadline")
	}
	// The deadline is taken after the test clock, so allow a little slack.
	remaining := recorder.deadline.Sub(started)
	if remaining > downloadTimeout+time.Second || remaining < downloadTimeout-time.Minute {
		t.Fatalf("download deadline is %s after the request, want about %s", remaining, downloadTimeout)
	}
}

// Cancelling mid-transfer must still fail the download and remove the
// partially written temporary file.
func TestDownloadFileCancellationMidTransferRemovesPartFile(t *testing.T) {
	firstChunk := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		close(firstChunk)
		// Hold the response open until the cancelled client goes away.
		<-r.Context().Done()
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)
	dir := t.TempDir()
	destination := filepath.Join(dir, "a.zip")
	if err := os.WriteFile(destination, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-firstChunk
		cancel()
	}()

	if _, err := DownloadFile(ctx, server.Client(), server.URL+"/a.zip", destination); err == nil {
		t.Fatal("cancelled download must fail")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "a.zip" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("cancelled download must remove its temporary file, got %v", names)
	}
	if previous, _ := os.ReadFile(destination); string(previous) != "previous" {
		t.Fatal("cancelled download must keep the previous file")
	}
}

func TestDownloadFileWithProgressReportsSizeAndEnd(t *testing.T) {
	content := bytes.Repeat([]byte("a"), 300_000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	var reports []DownloadProgress
	digest, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(p DownloadProgress) { reports = append(reports, p) })
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(content); digest != hex.EncodeToString(want[:]) {
		t.Fatal("the digest changed with progress reporting on")
	}
	if len(reports) < 2 {
		t.Fatalf("got %d reports, want at least one during the download and one at its end", len(reports))
	}
	if last := reports[len(reports)-1]; last.Downloaded != int64(len(content)) || last.Total != int64(len(content)) {
		t.Fatalf("last report = %+v, want %d of %d bytes", last, len(content), len(content))
	}
	for _, p := range reports {
		if p.Total != int64(len(content)) {
			t.Fatalf("report %+v has the wrong total", p)
		}
	}
}

func TestDownloadFileWithProgressUnknownSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flushing before the body starts makes the server send it in chunks,
		// so the client is not told its size.
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("sizeless"))
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	var reports []DownloadProgress
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(p DownloadProgress) { reports = append(reports, p) }); err != nil {
		t.Fatal(err)
	}
	last := reports[len(reports)-1]
	if last.Total != 0 || last.Downloaded != int64(len("sizeless")) {
		t.Fatalf("last report = %+v, want 8 bytes of an unknown size", last)
	}
}

func TestDownloadFileWithProgressReportsAtMostTenTimesASecond(t *testing.T) {
	chunk := bytes.Repeat([]byte("b"), 4096)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 30; i++ {
			_, _ = w.Write(chunk)
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	reported := 0
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(DownloadProgress) { reported++ }); err != nil {
		t.Fatal(err)
	}
	// The download takes about 300 ms, so at most four reports are expected:
	// three during the download and one at its end. Allow some slack for a
	// slow machine.
	if reported > 8 {
		t.Fatalf("%d reports for a 300 ms download; the reports are not limited to one per 100 ms", reported)
	}
}

func TestDownloadFileWithoutReportStillWorks(t *testing.T) {
	content := []byte("no report")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	destination := filepath.Join(t.TempDir(), "asset.zip")
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", destination, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != string(content) {
		t.Fatalf("downloaded %q, %v", got, err)
	}
}
