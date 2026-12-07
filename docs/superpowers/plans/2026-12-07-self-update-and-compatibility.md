# Self-Update and Compatibility Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add nonblocking client/server compatibility checks plus safe CLI and Android self-update.

**Architecture:** A shared `pkg/update` implements version rules, release metadata, verified downloads and safe archive installation. Engine exposes a bounded SSH version probe; the CLI and Android reuse it. Platform-specific executable replacement and APK installation remain in their frontends.

**Tech Stack:** Go 1.26.3, Cobra, SSH, GitHub Releases API, Android Kotlin/Compose, gomobile, FileProvider, PackageInstaller.

## Global Constraints

- Implement `docs/superpowers/specs/2026-12-07-self-update-and-compatibility-design.md`.
- Start implementation from `origin/master`; cherry-pick spec commit `8d772e5` before Task 1.
- Compatibility compares only `X.Y`; patch `Z` and build timestamps may differ.
- Full version is `vX.Y.Z+YYYYMMDDhhmm`; timestamps are UTC.
- Startup compatibility checks use the existing SSH connection but never query GitHub, download updates or block ordinary VPN. Existing `--install-server` behavior remains independent.
- `sship version --check` exits 0 compatible, 1 incompatible and 2 unknown/query failure; it does not create TUN or auto-install.
- `sship upgrade` updates only the local executable. It never issues remote-server commands.
- Android manually updates only itself. It never upgrades the remote server.
- Only official non-draft, non-prerelease `wencaiwulue/sship` releases are eligible.
- Every archive and APK requires SHA-256 verification; APK signing certificates must match the installed app.
- No arbitrary update URL, credential logging, sudo invocation or silent Android installation.
- Follow `AGENTS.md`, TDD, synchronous/idempotent cleanup and honest verification reporting.

## File Structure

- `pkg/update/version.go`: version parsing, ordering and compatibility.
- `pkg/update/server.go`: bounded SSH server-version probe and result classification.
- `pkg/update/metadata.go`: official release metadata, asset selection and verified download.
- `pkg/update/install.go`: safe archive extraction, binary verification and rollback replacement.
- `pkg/engine/version.go`, `engine.go`, `transport.go`, `runtime.go`: startup probe and `Info` fields.
- `pkg/mobile/mobile.go`: full app version, release tag and update wrappers for Kotlin.
- `cmd/sship/cmds/version.go`: full-version linker metadata and `version --check`.
- `cmd/sship/cmds/upgrade.go`: CLI self-update command.
- `android/app/src/main/java/dev/sship/app/AppUpdater.kt`: update state, download and installer handoff.
- `android/app/src/main/java/dev/sship/app/ApkVerifier.kt`: APK hash and signature verification.
- `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`: compatibility warning and conditional reset control.
- `android/app/src/main/AndroidManifest.xml`, `res/xml/update_paths.xml`: install permission and FileProvider.
- `.github/workflows/release.yml`, `upload_release.yml`: timestamp injection and final metadata.
- `README.md`, `README_ZH.md`: version checks and self-update documentation.

---

### Task 1: Version Rules and Release Metadata

**Files:**
- Create: `pkg/update/version.go`
- Create: `pkg/update/metadata.go`
- Create: `pkg/update/version_test.go`
- Create: `pkg/update/metadata_test.go`

**Interfaces:**
- Produces `ParseVersion`, `Version.Compare`, `Version.CompatibleWith`, `ParseVersionOutput`, `Metadata`, `Client.Latest`, `Client.Release`, `AssetName`, `DownloadFile`, `VerifySHA256`.

- [ ] **Step 1: Write failing version tests**

```go
package update

import "testing"

func TestVersionCompatibility(t *testing.T) {
	a, err := ParseVersion("v1.3.0+202612071530")
	if err != nil { t.Fatal(err) }
	b, err := ParseVersion("1.3.9")
	if err != nil { t.Fatal(err) }
	if !a.CompatibleWith(b) { t.Fatal("1.3.0 and 1.3.9 must be compatible") }
	c, err := ParseVersion("v1.4.0")
	if err != nil { t.Fatal(err) }
	if a.CompatibleWith(c) { t.Fatal("1.3 and 1.4 must be incompatible") }
	if _, err := ParseVersion("latest"); err == nil { t.Fatal("latest must be unknown") }
}

func TestVersionOrderingUsesTimestampAfterSemver(t *testing.T) {
	a := mustVersion(t, "v1.3.0+202612071530")
	b := mustVersion(t, "v1.3.0+202612081530")
	if !(a.Compare(b) < 0) { t.Fatal("later timestamp must be newer") }
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/update -count=1`
Expected: FAIL because the package and functions do not exist.

- [ ] **Step 3: Implement version parsing**

```go
package update

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var versionPattern = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:\+([0-9]{12}))?$`)

type Version struct {
	Major, Minor, Patch int
	Timestamp string
	Raw string
}

func ParseVersion(raw string) (Version, error) {
	m := versionPattern.FindStringSubmatch(raw)
	if m == nil { return Version{}, fmt.Errorf("invalid version %q", raw) }
	v := Version{Timestamp: m[4], Raw: raw}
	for index, destination := range []*int{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.Atoi(m[index+1])
		if err != nil { return Version{}, err }
		*destination = n
	}
	return v, nil
}

func (v Version) CompatibleWith(other Version) bool {
	return v.Major == other.Major && v.Minor == other.Minor
}

func (v Version) Compare(other Version) int {
	for _, pair := range [][2]int{{v.Major, other.Major}, {v.Minor, other.Minor}, {v.Patch, other.Patch}} {
		if pair[0] < pair[1] { return -1 }
		if pair[0] > pair[1] { return 1 }
	}
	if v.Timestamp < other.Timestamp { return -1 }
	if v.Timestamp > other.Timestamp { return 1 }
	return 0
}

func ParseVersionOutput(output string) (Version, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Version:") {
			return ParseVersion(strings.TrimSpace(strings.TrimPrefix(line, "Version:")))
		}
	}
	return Version{}, fmt.Errorf("no Version line in command output")
}
```

Add `strings` to imports and `mustVersion` in the test file:

```go
func mustVersion(t *testing.T, raw string) Version {
	t.Helper()
	v, err := ParseVersion(raw)
	if err != nil { t.Fatal(err) }
	return v
}
```

- [ ] **Step 4: Write failing metadata tests**

```go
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
	if err != nil { t.Fatal(err) }
	if _, err := metadata.Hash(AssetName(metadata.Tag, "linux", "amd64")); err == nil {
		t.Fatal("missing required asset hash must fail")
	}
}
```

- [ ] **Step 5: Verify RED**

Run: `go test ./pkg/update -run TestLatest -count=1`
Expected: FAIL because `NewClient` and `Latest` are undefined.

- [ ] **Step 6: Implement metadata and verified download**

```go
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
	"time"
)

const DefaultBaseURL = "https://api.github.com"
const DefaultDownloadBaseURL = "https://github.com/wencaiwulue/sship/releases/download"

var tagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

type Metadata struct {
	Tag string `json:"tag"`
	Version string `json:"version"`
	Assets map[string]string `json:"assets"`
}

type Client struct {
	BaseURL string
	DownloadBaseURL string
	HTTP *http.Client
}

func NewClient(baseURL string, client *http.Client) *Client {
	if client == nil { client = &http.Client{Timeout: 30 * time.Second} }
	return &Client{BaseURL: baseURL, DownloadBaseURL: DefaultDownloadBaseURL, HTTP: client}
}

func (c *Client) Release(ctx context.Context, tag string) (Metadata, error) {
	if !tagPattern.MatchString(tag) { return Metadata{}, fmt.Errorf("invalid release tag %q", tag) }
	url := fmt.Sprintf("%s/%s/release-metadata.json", c.DownloadBaseURL, tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil { return Metadata{}, err }
	resp, err := c.HTTP.Do(req)
	if err != nil { return Metadata{}, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return Metadata{}, fmt.Errorf("release metadata: %s", resp.Status) }
	var metadata Metadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&metadata); err != nil { return Metadata{}, err }
	if metadata.Tag != tag { return Metadata{}, fmt.Errorf("metadata tag %q does not match %q", metadata.Tag, tag) }
	if _, err := ParseVersion(metadata.Version); err != nil { return Metadata{}, err }
	return metadata, nil
}

func (c *Client) Latest(ctx context.Context) (Metadata, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/repos/wencaiwulue/sship/releases/latest", nil)
	if err != nil { return Metadata{}, err }
	resp, err := c.HTTP.Do(req)
	if err != nil { return Metadata{}, err }
	defer resp.Body.Close()
	var release struct { Tag string `json:"tag_name"`; Draft, Prerelease bool }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil { return Metadata{}, err }
	if release.Draft || release.Prerelease { return Metadata{}, fmt.Errorf("latest release is not stable") }
	return c.Release(ctx, release.Tag)
}

func AssetName(tag, goos, goarch string) string {
	return fmt.Sprintf("sship_%s_%s_%s.zip", tag, goos, goarch)
}

func (m Metadata) Hash(asset string) (string, error) {
	value, ok := m.Assets[asset]
	if !ok || len(value) != 71 || value[:7] != "sha256:" {
		return "", fmt.Errorf("missing sha256 for %s", asset)
	}
	return value[7:], nil
}

func DownloadFile(ctx context.Context, client *http.Client, rawURL, destination string) (string, error) {
	if err := validateDownloadURL(rawURL); err != nil { return "", err }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil { return "", err }
	resp, err := client.Do(req)
	if err != nil { return "", err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return "", fmt.Errorf("download %s: %s", rawURL, resp.Status) }
	temporary := destination + ".part"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil { return "", err }
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, 128<<20))
	closeErr := file.Close()
	if copyErr != nil { _ = os.Remove(temporary); return "", copyErr }
	if closeErr != nil { _ = os.Remove(temporary); return "", closeErr }
	if err := os.Rename(temporary, destination); err != nil { return "", err }
	return hex.EncodeToString(hash.Sum(nil)), nil
}

var validateDownloadURL = ValidateDownloadURL

func ValidateDownloadURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil { return err }
	if parsed.Scheme != "https" || parsed.User != nil {
		return fmt.Errorf("unsafe download URL %q", rawURL)
	}
	if parsed.Hostname() != "github.com" && parsed.Hostname() != "objects.githubusercontent.com" {
		return fmt.Errorf("unexpected download host %q", parsed.Hostname())
	}
	return nil
}

func VerifySHA256(path, expected string) error {
	file, err := os.Open(path)
	if err != nil { return err }
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, 128<<20)); err != nil { return err }
	if hex.EncodeToString(hash.Sum(nil)) != expected { return fmt.Errorf("sha256 mismatch for %s", filepath.Base(path)) }
	return nil
}
```

- [ ] **Step 7: Verify GREEN and commit**

Local HTTP fixture tests may override `validateDownloadURL` only in `_test.go` files to accept their `httptest` URL. Production code must always use `ValidateDownloadURL`.

Run: `go test ./pkg/update -count=1`
Expected: PASS.

```bash
git add pkg/update
git commit -m "feat: add version and release metadata rules" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```

---

### Task 2: Startup Compatibility and `version --check`

**Files:**
- Create: `pkg/update/server.go`
- Create: `pkg/update/server_test.go`
- Create: `pkg/engine/version_test.go`
- Modify: `pkg/engine/engine.go`
- Modify: `pkg/engine/transport.go`
- Modify: `pkg/engine/runtime.go`
- Modify: `cmd/sship/cmds/version.go`
- Modify: `cmd/sship/cmds/client.go`
- Modify: `pkg/config/client.go`
- Modify: `pkg/client/client.go`

**Interfaces:**
- Consumes Task 1 `ParseVersion`, `ParseVersionOutput` and `CompatibleWith`.
- Produces `CheckServerVersion(ctx, client, clientVersion) (ServerStatus, error)`, `Config.ClientVersion`, `Info.ServerVersion`, `Info.ServerCompatibility`.

- [ ] **Step 1: Write failing server-probe tests**

```go
func TestCheckServerVersionClassifiesCompatibility(t *testing.T) {
	old := remoteVersionProbe
	remoteVersionProbe = func(context.Context, *gossh.Client) (string, error) { return "Version: v1.2.3\n", nil }
	t.Cleanup(func() { remoteVersionProbe = old })
	status, err := CheckServerVersion(context.Background(), nil, "v1.3.0")
	if err != nil { t.Fatal(err) }
	if status.Compatibility != Incompatible { t.Fatalf("got %v", status.Compatibility) }
}

func TestCheckServerVersionUnknownDoesNotFailConnection(t *testing.T) {
	old := remoteVersionProbe
	remoteVersionProbe = func(context.Context, *gossh.Client) (string, error) { return "", errors.New("query failed") }
	t.Cleanup(func() { remoteVersionProbe = old })
	status, err := CheckServerVersion(context.Background(), nil, "v1.3.0")
	if err == nil || status.Compatibility != Unknown { t.Fatalf("status=%#v err=%v", status, err) }
}

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/update -run TestCheckServerVersion -count=1`
Expected: FAIL because the server probe is undefined.

- [ ] **Step 3: Implement the bounded probe**

```go
package update

import (
	"context"
	"fmt"
	"strings"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

type Compatibility int

const (
	Compatible Compatibility = iota
	Incompatible
	Unknown
)

type ServerStatus struct {
	ClientVersion, ServerVersion string
	Compatibility Compatibility
}

const serverVersionCommand = `if [ -x "$HOME/.local/bin/sship" ]; then "$HOME/.local/bin/sship" version; elif command -v sship >/dev/null 2>&1; then sship version; else exit 127; fi`

var remoteVersionProbe = func(ctx context.Context, client *gossh.Client) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	session, err := client.NewSession()
	if err != nil { return "", err }
	defer session.Close()
	output := new(strings.Builder)
	session.Stdout = output
	stopClose := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stopClose()
	if err := session.Run(serverVersionCommand); err != nil { return "", err }
	return output.String(), nil
}

func CheckServerVersion(ctx context.Context, client *gossh.Client, clientVersion string) (ServerStatus, error) {
	status := ServerStatus{ClientVersion: clientVersion, Compatibility: Unknown}
	output, err := remoteVersionProbe(ctx, client)
	if err != nil { return status, err }
	server, err := ParseVersionOutput(output)
	if err != nil { return status, err }
	clientVersionParsed, err := ParseVersion(clientVersion)
	if err != nil { return status, err }
	status.ServerVersion = server.Raw
	if clientVersionParsed.CompatibleWith(server) { status.Compatibility = Compatible } else { status.Compatibility = Incompatible }
	return status, nil
}
```

- [ ] **Step 4: Write failing engine integration tests**

```go
func TestPrepareReportsServerCompatibilityWithoutBlocking(t *testing.T) {
	oldDial, oldRun, oldTunnel, oldProbe := dialSSHRemote, remoteRun, openTunnel, probeV6
	oldVersionProbe := serverVersionProbe
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel, probeV6 = oldDial, oldRun, oldTunnel, oldProbe
		serverVersionProbe = oldVersionProbe
	})
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return &gossh.Client{Conn: &fakeSSHConn{}}, nil
	}
	var peers []net.Conn
	t.Cleanup(func() { for _, peer := range peers { _ = peer.Close() } })
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		peers = append(peers, peer)
		return yamux.Client(tunnel, nil)
	}
	probeV6 = func(context.Context, *gossh.Client) (bool, error) { return false, nil }
	serverVersionProbe = func(context.Context, *gossh.Client, string) (update.ServerStatus, error) {
		return update.ServerStatus{ClientVersion: "v1.3.0", ServerVersion: "v1.2.3", Compatibility: update.Incompatible}, nil
	}
	remoteRun = func(_ context.Context, _ *gossh.Client, command string, _ map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}
	engine := New()
	defer engine.Close()
	info, err := engine.Prepare(context.Background(), Config{ClientVersion: "v1.3.0"}, nil)
	if err != nil { t.Fatal(err) }
	if info.ServerCompatibility != update.Incompatible || info.ServerVersion != "v1.2.3" {
		t.Fatalf("server compatibility=%v version=%q", info.ServerCompatibility, info.ServerVersion)
	}
}
```

- [ ] **Step 5: Verify RED**

Run: `go test ./pkg/engine -run TestPrepareReportsServerCompatibility -count=1`
Expected: FAIL because `Info.ServerCompatibility` does not exist.

- [ ] **Step 6: Integrate the probe**

In `pkg/engine/engine.go`, add to `Config`:

```go
ClientVersion string // full client version used only for compatibility reporting
```

In `pkg/engine/runtime.go`, extend `Info`:

```go
ServerVersion string
ServerCompatibility update.Compatibility
```

Add the `pkg/update` import and initialize `ServerCompatibility: update.Unknown` in every existing `Info` literal.

In `prepareTransport`, after the optional `serverinstall.Ensure` call and before reading `/etc/resolv.conf`, add:

```go
var serverVersionProbe = update.CheckServerVersion
```

Then call:

```go
serverStatus, statusErr := serverVersionProbe(ctx, client, cfg.ClientVersion)
if statusErr != nil {
	log.WithError(statusErr).Warn("could not determine server version")
} else if serverStatus.Compatibility == update.Incompatible {
	log.Warnf("client/server versions are incompatible: client=%s server=%s", serverStatus.ClientVersion, serverStatus.ServerVersion)
}
```

Add the logrus import and include `ServerVersion: serverStatus.ServerVersion, ServerCompatibility: serverStatus.Compatibility` in the returned `Info`.

- [ ] **Step 7: Add `version --check`**

Add `FullVersion string` to the linker variables in `cmd/sship/cmds/version.go` and make the local command print it. Add a `check` flag and use the existing SSH flags:

```go
func CmdVersion() *cobra.Command {
	var check bool
	var sshConf ssh.SshConfig
	cmd := &cobra.Command{
		Use: "version", Short: "Print client and server version information",
		RunE: func(cmd *cobra.Command, args []string) error {
			fullVersion := FullVersion
			if fullVersion == "" { fullVersion = Version }
			if !check {
				fmt.Printf("SSHVPN: CLI\n    Version: %s\n    Release: %s\n    Branch: %s\n    Git commit: %s\n    Built time: %s\n    Built OS/Arch: %s\n    Built Go version: %s\n", fullVersion, Version, Branch, GitCommit, reformatDate(BuildTime), OsArch, runtime.Version())
				return nil
			}
			cfg := config.DefaultClientConfig()
			cfg.SSH = sshConf
			if err := cfg.Apply(); err != nil { return err }
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			client, err := ssh.DialSshRemote(ctx, &cfg.SSH, nil)
			if err != nil { return err }
			defer client.Close()
			status, err := update.CheckServerVersion(ctx, client, fullVersion)
			fmt.Printf("Client: %s\nServer: %s\n", status.ClientVersion, status.ServerVersion)
			if err != nil { return err }
			switch status.Compatibility {
			case update.Compatible: fmt.Println("Compatible"); return nil
			case update.Incompatible: fmt.Println("Incompatible: major/minor versions differ; upgrade the client and server to compatible versions"); return ErrIncompatible
			default: return ErrUnknown
			}
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "query the remote server and check compatibility")
	addSshFlags(cmd, &sshConf)
	return cmd
}
```

Add `ClientVersion string `yaml:"-"`` to `config.ClientConfig`. In `CmdClient`, set both values:

```go
cfg.Version = Version // release tag for auto-install
cfg.ClientVersion = FullVersion // full version for compatibility
```

In `connectSession`, copy it into the engine config:

```go
ClientVersion: cfg.ClientVersion,
```

Define exported sentinel errors and map them in `main.go`:

```go
var ErrIncompatible = errors.New("client and server versions are incompatible")
var ErrUnknown = errors.New("server version is unknown")
```

```go
if errors.Is(err, cmds.ErrIncompatible) { os.Exit(1) }
if errors.Is(err, cmds.ErrUnknown) { os.Exit(2) }
```

Use the same version probe in startup without changing the client's `Version` auto-install value.

- [ ] **Step 8: Verify GREEN and commit**

Run: `go test ./pkg/update ./pkg/engine ./cmd/sship/cmds -count=1`
Expected: PASS.

```bash
git add pkg/update/server.go pkg/update/server_test.go pkg/engine cmd/sship/cmds/version.go cmd/sship/cmds/client.go pkg/config/client.go pkg/client/client.go cmd/sship/main.go
git commit -m "feat: check client and server compatibility" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```

---

### Task 3: CLI Self-Update

**Files:**
- Create: `pkg/update/install.go`
- Create: `pkg/update/install_test.go`
- Create: `cmd/sship/cmds/upgrade.go`
- Modify: `cmd/sship/main.go`
- Modify: `Makefile`

**Interfaces:**
- Consumes Task 1 metadata/download and Task 2 full-version output.
- Produces `Installer.Install`, `CmdUpgrade`, and `cmds.FullVersion` linker injection.

- [ ] **Step 1: Write failing installer tests**

```go
func TestInstallerRejectsWrongBinaryVersion(t *testing.T) {
	archive := testArchive(t)
	installer := &Installer{Executable: t.TempDir()+"/sship", GOOS: "linux", GOARCH: "amd64", RunVersion: func(string)(string,error){ return "Version: v9.9.9\n", nil }}
	if err := installer.Install(archive, "v1.3.1+202612081200"); err == nil {
		t.Fatal("wrong embedded version must fail")
	}
}

func TestInstallerRestoresOldExecutable(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "sship")
	oldBytes := []byte("old binary")
	if err := os.WriteFile(executable, oldBytes, 0700); err != nil { t.Fatal(err) }
	archive := testArchive(t)
	oldRename := renameFile
	calls := 0
	renameFile = func(oldPath, newPath string) error {
		calls++
		if calls == 2 { return errors.New("injected replacement failure") }
		return os.Rename(oldPath, newPath)
	}
	t.Cleanup(func() { renameFile = oldRename })
	installer := &Installer{Executable: executable, GOOS: "linux", GOARCH: "amd64", RunVersion: func(string)(string,error){ return "Version: v1.3.1+202612081200\n", nil }}
	if err := installer.Install(archive, "v1.3.1+202612081200"); err == nil { t.Fatal("replacement should fail") }
	got, err := os.ReadFile(executable)
	if err != nil { t.Fatal(err) }
	if string(got) != string(oldBytes) { t.Fatal("old executable was not restored") }
}
```

- [ ] **Step 2: Verify RED**

Add this shared archive helper to `install_test.go`:

```go
func testArchive(t *testing.T) string {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	binary := []byte("new binary")
	file, _ := writer.Create("bin/sship")
	_, _ = file.Write(binary)
	checksum, _ := writer.Create("checksums.txt")
	_, _ = fmt.Fprintf(checksum, "%x  bin/sship\n", sha256.Sum256(binary))
	if err := writer.Close(); err != nil { t.Fatal(err) }
	path := filepath.Join(t.TempDir(), "release.zip")
	if err := os.WriteFile(path, buffer.Bytes(), 0600); err != nil { t.Fatal(err) }
	return path
}
```

Add table-driven negative tests using small zip-builder helpers:

```go
func TestInstallerRejectsUnsafeArchive(t *testing.T) {
	for _, name := range []string{"../escape", "unexpected.txt"} {
		archive := archiveWithExtraEntry(t, name, []byte("x"), 0)
		if err := (&Installer{Executable: filepath.Join(t.TempDir(), "sship")}).Install(archive, "v1.3.1+202612081200"); err == nil {
			t.Fatalf("unsafe entry %q was accepted", name)
		}
	}
	symlink := archiveWithExtraEntry(t, "bin/sship-link", nil, fs.ModeSymlink|0777)
	if err := (&Installer{Executable: filepath.Join(t.TempDir(), "sship")}).Install(symlink, "v1.3.1+202612081200"); err == nil {
		t.Fatal("symlink was accepted")
	}
	wrongChecksum := archiveWithChecksum(t, "0000000000000000000000000000000000000000000000000000000000000000")
	if err := (&Installer{Executable: filepath.Join(t.TempDir(), "sship")}).Install(wrongChecksum, "v1.3.1+202612081200"); err == nil {
		t.Fatal("wrong checksum was accepted")
	}
}
```

Implement `archiveWithExtraEntry` and `archiveWithChecksum` with standard-library `archive/zip` and `crypto/sha256`, using the same binary bytes as `testArchive`.

Run: `go test ./pkg/update -run TestInstaller -count=1`
Expected: FAIL because `Installer` is undefined.

- [ ] **Step 3: Implement safe archive installation**

```go
package update

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxArchiveEntries = 4
const maxBinaryBytes = 128 << 20

var renameFile = os.Rename

type Installer struct {
	Executable string
	GOOS, GOARCH string
	RunVersion func(path string) (string, error)
}

func (i *Installer) Install(archive, expectedVersion string) (result error) {
	dir := filepath.Dir(i.Executable)
	temporaryDir, err := os.MkdirTemp(dir, ".sship-update-")
	if err != nil { return err }
	defer os.RemoveAll(temporaryDir)
	binaryPath, checksumPath, err := extractRelease(archive, temporaryDir)
	if err != nil { return err }
	checksum, err := readChecksum(checksumPath)
	if err != nil { return err }
	if err := VerifySHA256(binaryPath, checksum); err != nil { return err }
	run := i.RunVersion
	if run == nil { run = runVersionCommand }
	output, err := run(binaryPath)
	if err != nil { return fmt.Errorf("verify downloaded binary: %w", err) }
	actual, err := ParseVersionOutput(output)
	if err != nil { return err }
	if actual.Raw != expectedVersion { return fmt.Errorf("downloaded version %s, want %s", actual.Raw, expectedVersion) }
	backup, err := os.CreateTemp(dir, ".sship-backup-")
	if err != nil { return err }
	backupPath := backup.Name()
	_ = backup.Close()
	_ = os.Remove(backupPath)
	if err := renameFile(i.Executable, backupPath); err != nil { return err }
	if err := renameFile(binaryPath, i.Executable); err != nil {
		_ = renameFile(backupPath, i.Executable)
		return err
	}
	_ = os.Remove(backupPath)
	return nil
}

func runVersionCommand(path string) (string, error) {
	output, err := exec.Command(path, "version").CombinedOutput()
	return string(output), err
}

func extractRelease(archive, destination string) (binaryPath, checksumPath string, err error) {
	reader, err := zip.OpenReader(archive)
	if err != nil { return "", "", err }
	defer reader.Close()
	if len(reader.File) > maxArchiveEntries { return "", "", fmt.Errorf("archive has too many entries") }
	for _, file := range reader.File {
		if file.UncompressedSize64 > maxBinaryBytes { return "", "", fmt.Errorf("archive entry %q is too large", file.Name) }
		name := filepath.Clean(file.Name)
		if name != "bin/sship" && name != "checksums.txt" { return "", "", fmt.Errorf("unexpected archive entry %q", file.Name) }
		if file.Mode()&os.ModeSymlink != 0 { return "", "", fmt.Errorf("symlink archive entry %q", file.Name) }
		path := filepath.Join(destination, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { return "", "", err }
		source, err := file.Open()
		if err != nil { return "", "", err }
		target, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0700)
		if err != nil { source.Close(); return "", "", err }
		_, copyErr := io.Copy(target, io.LimitReader(source, maxBinaryBytes))
		closeTargetErr := target.Close()
		_ = source.Close()
		if copyErr != nil { return "", "", copyErr }
		if closeTargetErr != nil { return "", "", closeTargetErr }
		if name == "bin/sship" { binaryPath = path } else { checksumPath = path }
	}
	if binaryPath == "" || checksumPath == "" { return "", "", fmt.Errorf("archive is missing binary or checksums") }
	return binaryPath, checksumPath, nil
}

func readChecksum(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil { return "", err }
	fields := strings.Fields(string(content))
	if len(fields) != 2 || fields[1] != "bin/sship" { return "", fmt.Errorf("invalid checksums.txt") }
	return fields[0], nil
}
```

- [ ] **Step 4: Add the upgrade command**

```go
package cmds

import (
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"
	"github.com/wencaiwulue/sship/pkg/update"
)

func CmdUpgrade() *cobra.Command {
	var target string
	var dryRun bool
	cmd := &cobra.Command{
		Use: "upgrade", Short: "Upgrade this sship executable", SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			client := update.NewClient(update.DefaultBaseURL, nil)
			var metadata update.Metadata
			var err error
			if target == "" { metadata, err = client.Latest(cmd.Context()) } else { metadata, err = client.Release(cmd.Context(), target) }
			if err != nil { return err }
			if current, err := update.ParseVersion(FullVersion); err == nil {
				targetVersion, err := update.ParseVersion(metadata.Version)
				if err != nil { return err }
				if current.Compare(targetVersion) >= 0 {
					fmt.Printf("Current version %s is not older than target %s\n", current.Raw, targetVersion.Raw)
					return nil
				}
			}
			executable, err := os.Executable()
			if err != nil { return err }
			installer := &update.Installer{Executable: executable, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
			asset := update.AssetName(metadata.Tag, runtime.GOOS, runtime.GOARCH)
			expected, err := metadata.Hash(asset)
			if err != nil { return err }
			archiveURL := fmt.Sprintf("https://github.com/wencaiwulue/sship/releases/download/%s/%s", metadata.Tag, asset)
			if dryRun {
				fmt.Printf("Current: %s\nTarget: %s\nAsset: %s\n", FullVersion, metadata.Version, asset)
				return nil
			}
			archive := executable + ".download"
			actual, err := update.DownloadFile(cmd.Context(), client.HTTP, archiveURL, archive)
			if err != nil { return err }
			defer os.Remove(archive)
			if actual != expected { return fmt.Errorf("archive sha256 mismatch") }
			return installer.Install(archive, metadata.Version)
		},
	}
	cmd.Flags().StringVar(&target, "version", "", "target official release tag")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show upgrade plan without downloading or installing")
	return cmd
}
```

Register `cmds.CmdUpgrade()` in `main.go`. Add `FullVersion` to `Makefile` linker flags:

```make
FULL_VERSION = ${VERSION}+${BUILD_TIME}
LDFLAGS=--ldflags "\
 -X ${FOLDER}/cmds.Version=${VERSION} \
 -X ${FOLDER}/cmds.FullVersion=${FULL_VERSION} \
 ...
"
```

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test ./pkg/update ./cmd/sship/cmds -count=1`
Expected: PASS.

```bash
git add pkg/update/install.go pkg/update/install_test.go cmd/sship/cmds/upgrade.go cmd/sship/main.go Makefile
git commit -m "feat: add verified CLI self-update" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```

---

### Task 4: Android Compatibility and Error Guidance

**Files:**
- Modify: `pkg/mobile/mobile.go`
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`
- Modify: `android/app/build.gradle.kts`
- Modify: `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`

**Interfaces:**
- Consumes Task 2 `Info.ServerVersion` and `ServerCompatibility`.
- Produces `MobileConfig.AppVersion`, `MobileConfig.Version`, `Engine.ServerVersion()`, `Engine.ServerCompatibility()`, `VpnState.Connected.compatibilityWarning` and `peerErrorResettable`.

- [ ] **Step 1: Write failing mobile tests**

```go
func TestPrepareExposesServerCompatibility(t *testing.T) {
	coreEngine := &fakeCoreEngine{info: &core.Info{
		DNSServers: []string{"1.1.1.1"}, ServerVersion: "v1.2.3", ServerCompatibility: update.Incompatible,
	}}
	engine := NewEngine()
	engine.eng = coreEngine
	if _, err := engine.Prepare(&MobileConfig{Addr: "test.invalid:22", User: "u", Password: "p", AppVersion: "v1.3.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if engine.ServerVersion() != "v1.2.3" || engine.ServerCompatibility() != "incompatible" {
		t.Fatalf("server version=%q compatibility=%q", engine.ServerVersion(), engine.ServerCompatibility())
	}
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/mobile -run TestPrepareExposesServerCompatibility -count=1`
Expected: FAIL because the compatibility methods do not exist.

- [ ] **Step 3: Expose compatibility through mobile**

Add an `info *core.Info` field to the test `fakeCoreEngine` in `mobile_test.go`. Make its `Prepare` return `*f.info` when non-nil after setting `prepared=true`; otherwise retain the existing default `core.Info{DNSServers: []string{"1.1.1.1"}, RemoteIPv6: true}`.

Add to `MobileConfig`:

```go
AppVersion string // full versionName, including build timestamp
```

Set `Version: cfg.Version` and `ClientVersion: cfg.AppVersion` in the engine config so auto-install keeps the release tag while compatibility uses the full version. In `mobileConfig`, set both values explicitly:

```kotlin
setAppVersion(BuildConfig.VERSION_NAME)
setVersion(BuildConfig.VERSION_NAME.substringBefore('+'))
```

Enable `buildFeatures { buildConfig = true }` in `android/app/build.gradle.kts` if it is not already enabled.

Store `info.ServerVersion` and `info.ServerCompatibility` in the existing fingerprint mutex and add:

```go
func (e *Engine) ServerVersion() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.serverVersion
}

func (e *Engine) ServerCompatibility() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	switch e.serverCompatibility {
	case update.Compatible: return "compatible"
	case update.Incompatible: return "incompatible"
	default: return "unknown"
	}
}
```

- [ ] **Step 4: Write failing Kotlin tests**

```kotlin
@Test fun `reset is offered only for allocation errors`() {
    assertFalse(resettablePeerError("registration_failed: EOF"))
    assertTrue(resettablePeerError("duplicate_client: already registered"))
    assertTrue(resettablePeerError("address_conflict: preferred address taken"))
}

@Test fun `compatibility warning is visible without blocking connection`() {
    val warning = compatibilityWarning("v1.2.3", "incompatible")
    assertTrue(warning.contains("1.2.3"))
    assertTrue(warning.contains("Upgrade the server"))
}
```

- [ ] **Step 5: Verify RED**

Run: `cd android && gradle testDebugUnitTest`
Expected: FAIL because the new helpers and state fields do not exist.

- [ ] **Step 6: Implement Android compatibility and reset guidance**

Add to `VpnState.Connected`:

```kotlin
val compatibilityWarning: String? = null,
val peerErrorResettable: Boolean = false,
```

In `connectOnce`, after `prepare`, read `eng.serverVersion()` and `eng.serverCompatibility()`, construct the warning with `compatibilityWarning(...)`, and pass it into `Connected`.

In `handlePeerUpdate`, set `peerErrorResettable = resettablePeerError(errorMessage)` and change EOF text to:

```text
Peer registration failed: the server closed the control stream.
Check client/server compatibility with `sship version --check`.
An older server may not support peer sharing.
```

In `ConnectScreen`, always display `compatibilityWarning`, but display Reset only when `peerErrorResettable` is true.

- [ ] **Step 7: Verify GREEN and commit**

Run: `go test ./pkg/mobile -count=1 && cd android && gradle testDebugUnitTest`
Expected: PASS.

```bash
git add pkg/mobile android/app/src/main/java/dev/sship/app/SshipVpnService.kt android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt android/app/build.gradle.kts android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt
git commit -m "feat(android): report server compatibility" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```

---

### Task 5: Android Self-Update

**Files:**
- Create: `pkg/mobile/update.go`
- Create: `android/app/src/main/java/dev/sship/app/ApkVerifier.kt`
- Create: `android/app/src/main/java/dev/sship/app/AppUpdater.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`
- Modify: `android/app/src/main/AndroidManifest.xml`
- Create: `android/app/src/main/res/xml/update_paths.xml`
- Create: `android/app/src/test/java/dev/sship/app/AppUpdaterTest.kt`

**Interfaces:**
- Consumes Task 1 release metadata and verified download.
- Produces `Mobile.CheckAppUpdate`, `Mobile.DownloadAppUpdate`, `ApkVerifier.verify`, `AppUpdater.install`, and a manual Check for app updates button.

- [ ] **Step 1: Write failing update tests**

```kotlin
@Test fun `signature mismatch is rejected`() {
    val apk = File(context.cacheDir, "update.apk").apply { writeBytes("apk".toByteArray()) }
    val expectedHash = sha256(apk.readBytes())
    val verifier = ApkVerifier(
        context,
        installedSignature = sha256("aaa".toByteArray()),
        signatureFor = { sha256("bbb".toByteArray()) },
    )
    assertThrows(SecurityException::class.java) { verifier.verify(apk, expectedHash) }
}
```

- [ ] **Step 2: Verify RED**

Run: `cd android && gradle testDebugUnitTest`
Expected: FAIL because `ApkVerifier` does not exist.

- [ ] **Step 3: Add mobile update wrappers**

```go
type AppUpdate struct {
	CurrentVersion, TargetVersion, APKURL, APKSHA256 string
	UpdateAvailable bool
}

func CheckAppUpdate(currentVersion string) (*AppUpdate, error) {
	client := update.NewClient(update.DefaultBaseURL, nil)
	metadata, err := client.Latest(context.Background())
	if err != nil { return nil, err }
	current, currentErr := update.ParseVersion(currentVersion)
	target, err := update.ParseVersion(metadata.Version)
	if err != nil { return nil, err }
	asset := "sship-app_" + metadata.Tag + ".apk"
	checksum, err := metadata.Hash(asset)
	if err != nil { return nil, err }
	updateAvailable := currentErr != nil || current.Compare(target) < 0
	currentLabel := currentVersion
	if currentErr == nil { currentLabel = current.Raw }
	return &AppUpdate{
		CurrentVersion: currentLabel, TargetVersion: target.Raw,
		APKURL: "https://github.com/wencaiwulue/sship/releases/download/" + metadata.Tag + "/" + asset,
		APKSHA256: checksum, UpdateAvailable: updateAvailable,
	}, nil
}

func DownloadAppUpdate(appUpdate *AppUpdate, cacheDir string) (string, error) {
	if err := os.MkdirAll(filepath.Join(cacheDir, "updates"), 0700); err != nil { return "", err }
	destination := filepath.Join(cacheDir, "updates", "sship-update.apk")
	client := update.NewClient(update.DefaultBaseURL, nil)
	_, err := update.DownloadFile(context.Background(), client.HTTP, appUpdate.APKURL, destination)
	return destination, err
}
```

- [ ] **Step 4: Implement APK verification and installer handoff**

`ApkVerifier.verify(path, expectedHash)` computes SHA-256 and compares `expectedHash`. Its default `signatureFor` implementation reads `PackageManager.GET_SIGNING_CERTIFICATES` and returns the signing-certificate SHA-256 digest; tests inject a different reader. The verifier compares that reader's APK result with `installedSignature` before returning success.

`AppUpdater.install(path)` first checks `packageManager.canRequestPackageInstalls()` on Android 8+. If permission is absent, it launches `ACTION_MANAGE_UNKNOWN_APP_SOURCES` for this package and returns a `PermissionRequired` result instead of installing. After the user returns and clicks Update again, it builds a `FileProvider.getUriForFile(context, "${context.packageName}.updates", File(path))` URI, starts `ACTION_VIEW` with `application/vnd.android.package-archive` and `FLAG_GRANT_READ_URI_PERMISSION`, and logs cancellation/failure without changing VPN state.

Add `REQUEST_INSTALL_PACKAGES`, an `androidx.core.content.FileProvider` declaration and a private-cache `update_paths.xml` containing only:

```xml
<paths xmlns:android="http://schemas.android.com/apk/res/android">
    <cache-path name="updates" path="updates/" />
</paths>
```

Add a manual “Check for app updates” button. It calls `CheckAppUpdate(BuildConfig.VERSION_NAME)`, shows target version, asks confirmation, downloads, verifies and calls `AppUpdater.install`.

- [ ] **Step 5: Verify GREEN and commit**

Run: `cd android && gradle testDebugUnitTest lintDebug assembleDebug`
Expected: PASS.

```bash
git add pkg/mobile/update.go android/app/src/main android/app/src/test/java/dev/sship/app/AppUpdaterTest.kt
git commit -m "feat(android): add verified in-app updates" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```

---

### Task 6: Release Metadata, Docs and Final Verification

**Files:**
- Modify: `.github/workflows/release.yml`
- Modify: `.github/workflows/upload_release.yml`
- Modify: `README.md`
- Modify: `README_ZH.md`

**Interfaces:**
- Produces one UTC build timestamp per release, final `release-metadata.json`, and documentation for all new commands.

- [ ] **Step 1: Write release workflow tests**

Create a small `scripts/release-metadata-test.sh` that builds two fake hash artifacts and verifies the generated JSON has the expected tag, full version and asset hashes.

- [ ] **Step 2: Verify RED**

Run: `./scripts/release-metadata-test.sh`
Expected: FAIL because the metadata generator does not exist.

- [ ] **Step 3: Add timestamp and metadata publication**

In `release.yml`, before Release Note:

```yaml
- name: Set build timestamp
  run: echo "BUILD_TIMESTAMP=$(date -u +%Y%m%d%H%M)" >> "$GITHUB_ENV"
```

Add `buildTimestamp` to the repository-dispatch inputs. In `upload_release.yml`, pass it into each `make` invocation as `BUILD_TIME`. Change Android to:

```bash
-PversionNameOverride="${{ github.event.inputs.tag }}+${{ github.event.inputs.buildTimestamp }}"
```

Each asset job writes `<asset>.sha256` and uploads it as a workflow artifact. Add a `metadata` job with `needs: [build, android-apk]` that downloads all hash artifacts and creates `release-metadata.json`:

```json
{
  "tag": "${{ github.event.inputs.tag }}",
  "version": "${{ github.event.inputs.tag }}+${{ github.event.inputs.buildTimestamp }}",
  "assets": {
    "sship-app_v1.3.0.apk": "sha256:...",
    "sship_v1.3.0_linux_amd64.zip": "sha256:..."
  }
}
```

Generate the JSON with Python from actual files, not hardcoded hashes, and upload it with `gh release upload ... --clobber`.

- [ ] **Step 4: Update documentation**

Document `sship version`, `sship version --check`, `sship upgrade`, `--dry-run`, `--version`, the `X.Y` compatibility rule and the manual Android update flow. State explicitly that neither updater changes the remote server.

- [ ] **Step 5: Run final gates**

```bash
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
./scripts/release-metadata-test.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7 .github/workflows/release.yml .github/workflows/upload_release.yml
cd android && gradle testDebugUnitTest lintDebug assembleDebug
git diff --check
```

Expected: all executed commands PASS. Real-device installation remains separately recorded and is not claimed from Docker or local unit tests.

- [ ] **Step 6: Commit and finish**

```bash
git add .github/workflows/release.yml .github/workflows/upload_release.yml scripts/release-metadata-test.sh README.md README_ZH.md
git commit -m "feat: publish update metadata and document self-update" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
```
