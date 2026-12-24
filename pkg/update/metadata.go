package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.github.com"
const DefaultDownloadBaseURL = "https://github.com/wencaiwulue/sship/releases/download"

// maxMetadataBytes and maxArchiveBytes bound how much an updater reads from
// the network. Reads exceeding a limit fail instead of being truncated.
const maxMetadataBytes = 1 << 20
const maxArchiveBytes = 128 << 20

// maxRedirects bounds how many hops a download or metadata request may
// follow, matching the default client policy that doValidated replaces.
const maxRedirects = 10

// downloadTimeout bounds a whole archive download: long enough for a
// multi-megabyte CLI or APK download on a slow link, finite so a stalled
// transfer still ends.
const downloadTimeout = 10 * time.Minute

var tagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// Metadata is the release-metadata.json published with each official release.
// Assets maps an asset name to its "sha256:<hex>" digest. Updaters must treat
// a missing version or a missing required hash as incomplete metadata.
type Metadata struct {
	Tag     string            `json:"tag"`
	Version string            `json:"version"`
	Assets  map[string]string `json:"assets"`
}

type Client struct {
	BaseURL         string
	DownloadBaseURL string
	HTTP            *http.Client
}

// NewClient returns a client for the GitHub API at baseURL. A nil HTTP
// client selects a default with a bounded timeout.
func NewClient(baseURL string, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{BaseURL: baseURL, DownloadBaseURL: DefaultDownloadBaseURL, HTTP: client}
}

// Release fetches and validates the metadata of one official release tag.
func (c *Client) Release(ctx context.Context, tag string) (Metadata, error) {
	if !tagPattern.MatchString(tag) {
		return Metadata{}, fmt.Errorf("invalid release tag %q", tag)
	}
	endpoint := fmt.Sprintf("%s/%s/release-metadata.json", c.DownloadBaseURL, tag)
	var metadata Metadata
	if err := c.getJSON(ctx, endpoint, "release metadata", &metadata); err != nil {
		return Metadata{}, err
	}
	if metadata.Tag != tag {
		return Metadata{}, fmt.Errorf("metadata tag %q does not match %q", metadata.Tag, tag)
	}
	if _, err := ParseVersion(metadata.Version); err != nil {
		return Metadata{}, err
	}
	return metadata, nil
}

// Latest resolves the newest official non-draft, non-prerelease release and
// returns its metadata.
func (c *Client) Latest(ctx context.Context) (Metadata, error) {
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	endpoint := c.BaseURL + "/repos/wencaiwulue/sship/releases/latest"
	if err := c.getJSON(ctx, endpoint, "latest release", &release); err != nil {
		return Metadata{}, err
	}
	if release.Draft || release.Prerelease {
		return Metadata{}, fmt.Errorf("latest release is not stable")
	}
	return c.Release(ctx, release.Tag)
}

// getJSON decodes the JSON document at rawURL into into. Metadata requests
// use the same validated request and redirect policy as downloads; only the
// host allowlist differs, admitting the API host as well.
func (c *Client) getJSON(ctx context.Context, rawURL, what string, into any) error {
	resp, err := doValidated(ctx, c.HTTP, rawURL, validateMetadataURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", what, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBytes)).Decode(into)
}

// AssetName returns the official CLI archive name for a release tag.
func AssetName(tag, goos, goarch string) string {
	return fmt.Sprintf("sship_%s_%s_%s.zip", tag, goos, goarch)
}

// Hash returns the hex SHA-256 recorded for an asset.
func (m Metadata) Hash(asset string) (string, error) {
	value, ok := m.Assets[asset]
	if !ok || !strings.HasPrefix(value, "sha256:") {
		return "", fmt.Errorf("missing sha256 for %s", asset)
	}
	digest, err := hex.DecodeString(value[len("sha256:"):])
	if err != nil || len(digest) != sha256.Size {
		return "", fmt.Errorf("invalid sha256 for %s", asset)
	}
	return hex.EncodeToString(digest), nil
}

// validateDownloadURL and validateMetadataURL are test seams: only _test.go
// files may replace them so local HTTP fixtures work. Production code always
// goes through ValidateDownloadURL and checkMetadataURL.
var (
	validateDownloadURL = ValidateDownloadURL
	validateMetadataURL = checkMetadataURL
)

// releaseStorageHosts are the GitHub hosts that serve release assets. A
// download from github.com redirects to one of the storage hosts, so every
// one of them must pass the same validation as the initial URL.
var releaseStorageHosts = []string{
	"github.com",
	"objects.githubusercontent.com",
	"objects-origin.githubusercontent.com",
	"release-assets.githubusercontent.com",
}

// ValidateDownloadURL permits only HTTPS URLs on official GitHub Release
// storage, without embedded credentials.
func ValidateDownloadURL(rawURL string) error {
	return validateOfficialURL(rawURL, releaseStorageHosts...)
}

// checkMetadataURL permits only HTTPS URLs on official GitHub hosts, without
// embedded credentials: the API that resolves the latest release, and the
// release storage that serves release metadata.
func checkMetadataURL(rawURL string) error {
	return validateOfficialURL(rawURL, append([]string{"api.github.com"}, releaseStorageHosts...)...)
}

func validateOfficialURL(rawURL string, hosts ...string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" || parsed.User != nil {
		// Redacted keeps embedded credentials out of the error text.
		return fmt.Errorf("unsafe URL %q", parsed.Redacted())
	}
	if !slices.Contains(hosts, parsed.Hostname()) {
		return fmt.Errorf("unexpected host %q", parsed.Hostname())
	}
	return nil
}

// doValidated sends a GET for rawURL and returns the response before its
// status is checked. The initial URL and every redirect target must pass
// validate before they are requested, and at most maxRedirects hops are
// followed. The caller's client and its redirect policy are left intact.
func doValidated(ctx context.Context, client *http.Client, rawURL string, validate func(string) error) (*http.Response, error) {
	if err := validate(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	// The client's default redirect policy would follow a redirect to any
	// host, so every hop must pass the same validation as the initial URL.
	// The copy keeps the caller's client and its redirect policy intact.
	sender := *client
	sender.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := validate(req.URL.String()); err != nil {
			return fmt.Errorf("redirect rejected: %w", err)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		if client.CheckRedirect == nil {
			return nil
		}
		return client.CheckRedirect(req, via)
	}
	return sender.Do(req)
}

// DownloadProgress is one report of how far a download has got. Total is
// zero when the server did not state the size of the file.
type DownloadProgress struct {
	Downloaded int64
	Total      int64
}

// DownloadProgressFunc receives the progress of a download. It is called on
// the goroutine that downloads, at most ten times a second and once more when
// the last byte has been read, so it must return quickly. The last report
// does not mean that the file is in place: the download can still fail after
// it, so a caller must rely on the returned error.
type DownloadProgressFunc func(DownloadProgress)

// downloadReportInterval is the shortest time between two progress reports.
const downloadReportInterval = 100 * time.Millisecond

// DownloadFile downloads rawURL into destination and returns the hex SHA-256
// of the written file. See DownloadFileWithProgress.
func DownloadFile(ctx context.Context, client *http.Client, rawURL, destination string) (string, error) {
	return DownloadFileWithProgress(ctx, client, rawURL, destination, nil)
}

// DownloadFileWithProgress downloads rawURL into destination, reports its
// progress to report while it runs (nil is allowed) and returns the hex
// SHA-256 of the written file. The content is streamed to a temporary file
// next to destination and renamed into place, so a failed download leaves an
// existing destination untouched and removes the temporary file.
// The download ignores client.Timeout, which is sized for metadata requests,
// and runs under its own downloadTimeout deadline instead; an earlier caller
// deadline or cancellation still applies and client is left unmodified.
func DownloadFileWithProgress(ctx context.Context, client *http.Client, rawURL, destination string, report DownloadProgressFunc) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	// The copy keeps the caller's transport and redirect policy but drops
	// its overall timeout, which would cut off a large download.
	sender := *client
	sender.Timeout = 0
	resp, err := doValidated(ctx, &sender, rawURL, validateDownloadURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", rawURL, resp.Status)
	}
	// The size counts only when the server states a usable one.
	total := int64(0)
	if resp.ContentLength > 0 && resp.ContentLength <= maxArchiveBytes {
		total = resp.ContentLength
	}
	temporary := destination + ".part"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	// io.Writer is the declared type so the progress writer can replace it.
	writer := io.Writer(io.MultiWriter(file, hash))
	if report != nil {
		writer = &progressWriter{writer: writer, report: report, total: total}
	}
	// Read one byte past the limit so an oversized archive is an error rather
	// than a silent truncation.
	written, copyErr := io.Copy(writer, io.LimitReader(resp.Body, maxArchiveBytes+1))
	if report != nil && copyErr == nil {
		report(DownloadProgress{Downloaded: written, Total: total})
	}
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(temporary)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(temporary)
		return "", closeErr
	}
	if written > maxArchiveBytes {
		_ = os.Remove(temporary)
		return "", fmt.Errorf("download exceeds %d bytes", maxArchiveBytes)
	}
	if err := os.Rename(temporary, destination); err != nil {
		_ = os.Remove(temporary)
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// progressWriter counts what is written and reports it at most once per
// downloadReportInterval.
type progressWriter struct {
	writer     io.Writer
	report     DownloadProgressFunc
	total      int64
	downloaded int64
	lastReport time.Time
}

func (p *progressWriter) Write(data []byte) (int, error) {
	n, err := p.writer.Write(data)
	p.downloaded += int64(n)
	if err != nil {
		return n, err
	}
	now := time.Now()
	if p.lastReport.IsZero() || now.Sub(p.lastReport) >= downloadReportInterval {
		p.lastReport = now
		p.report(DownloadProgress{Downloaded: p.downloaded, Total: p.total})
	}
	return n, err
}

// VerifySHA256 checks a downloaded file against an expected hex digest.
func VerifySHA256(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, maxArchiveBytes+1))
	if err != nil {
		return err
	}
	if written > maxArchiveBytes {
		return fmt.Errorf("%s exceeds %d bytes", filepath.Base(path), maxArchiveBytes)
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return fmt.Errorf("sha256 mismatch for %s", filepath.Base(path))
	}
	return nil
}
