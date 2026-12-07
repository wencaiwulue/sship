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
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.github.com"
const DefaultDownloadBaseURL = "https://github.com/wencaiwulue/sship/releases/download"

// maxMetadataBytes and maxArchiveBytes bound how much an updater reads from
// the network. Reads exceeding a limit fail instead of being truncated.
const maxMetadataBytes = 1 << 20
const maxArchiveBytes = 128 << 20

// maxRedirects bounds how many hops a download may follow, matching the
// default client policy that DownloadFile replaces.
const maxRedirects = 10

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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Metadata{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Metadata{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Metadata{}, fmt.Errorf("release metadata: %s", resp.Status)
	}
	var metadata Metadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBytes)).Decode(&metadata); err != nil {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/repos/wencaiwulue/sship/releases/latest", nil)
	if err != nil {
		return Metadata{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Metadata{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Metadata{}, fmt.Errorf("latest release: %s", resp.Status)
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBytes)).Decode(&release); err != nil {
		return Metadata{}, err
	}
	if release.Draft || release.Prerelease {
		return Metadata{}, fmt.Errorf("latest release is not stable")
	}
	return c.Release(ctx, release.Tag)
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

// validateDownloadURL is a test seam: only _test.go files may replace it so
// local HTTP fixtures work. Production code always goes through
// ValidateDownloadURL.
var validateDownloadURL = ValidateDownloadURL

// ValidateDownloadURL permits only HTTPS URLs on official GitHub Release
// storage, without embedded credentials.
func ValidateDownloadURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" || parsed.User != nil {
		// Redacted keeps embedded credentials out of the error text.
		return fmt.Errorf("unsafe download URL %q", parsed.Redacted())
	}
	if parsed.Hostname() != "github.com" && parsed.Hostname() != "objects.githubusercontent.com" {
		return fmt.Errorf("unexpected download host %q", parsed.Hostname())
	}
	return nil
}

// DownloadFile downloads rawURL into destination and returns the hex SHA-256
// of the written file. The content is streamed to a temporary file next to
// destination and renamed into place, so a failed download leaves an
// existing destination untouched and removes the temporary file.
func DownloadFile(ctx context.Context, client *http.Client, rawURL, destination string) (string, error) {
	if err := validateDownloadURL(rawURL); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	// The client's default redirect policy would follow a redirect to any
	// host, so every hop must pass the same validation as the initial URL.
	// The copy keeps the caller's client and its redirect policy intact.
	downloader := *client
	downloader.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := validateDownloadURL(req.URL.String()); err != nil {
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
	resp, err := downloader.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", rawURL, resp.Status)
	}
	temporary := destination + ".part"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	// Read one byte past the limit so an oversized archive is an error rather
	// than a silent truncation.
	written, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, maxArchiveBytes+1))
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
