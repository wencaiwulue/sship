package update

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testVersion = "v1.3.1+202612081200"

// testBinary is the content stored as bin/sship in every test archive.
var testBinary = []byte("new binary")

// testInstaller returns an installer for a fresh executable whose downloaded
// binary reports version.
func testInstaller(t *testing.T, version string) (*Installer, string) {
	t.Helper()
	executable := filepath.Join(t.TempDir(), "sship")
	output := ""
	if version != "" {
		output = "Version: " + version + "\n"
	}
	return &Installer{
		Executable: executable,
		GOOS:       "linux",
		GOARCH:     "amd64",
		RunVersion: func(string) (string, error) { return output, nil },
	}, executable
}

func testArchive(t *testing.T) string {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	binary := []byte("new binary")
	file, _ := writer.Create("bin/sship")
	_, _ = file.Write(binary)
	checksum, _ := writer.Create("checksums.txt")
	_, _ = fmt.Fprintf(checksum, "%x  bin/sship\n", sha256.Sum256(binary))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "release.zip")
	if err := os.WriteFile(path, buffer.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// archiveEntry is one zip entry; a zero mode selects the writer default.
type archiveEntry struct {
	name string
	data []byte
	mode fs.FileMode
}

func writeArchive(t *testing.T, entries ...archiveEntry) string {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(entry.mode)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "release.zip")
	if err := os.WriteFile(path, buffer.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func releaseEntries(checksum string) []archiveEntry {
	return []archiveEntry{
		{name: "bin/sship", data: testBinary, mode: 0755},
		{name: "checksums.txt", data: []byte(checksum + "  bin/sship\n"), mode: 0644},
	}
}

// archiveWithExtraEntry returns a valid release archive with one extra entry.
func archiveWithExtraEntry(t *testing.T, name string, data []byte, mode fs.FileMode) string {
	t.Helper()
	entries := releaseEntries(fmt.Sprintf("%x", sha256.Sum256(testBinary)))
	return writeArchive(t, append(entries, archiveEntry{name: name, data: data, mode: mode})...)
}

// archiveWithChecksum returns a release archive whose checksums.txt records
// the given digest for bin/sship.
func archiveWithChecksum(t *testing.T, checksum string) string {
	t.Helper()
	return writeArchive(t, releaseEntries(checksum)...)
}

func TestInstallerRejectsWrongBinaryVersion(t *testing.T) {
	archive := testArchive(t)
	installer := &Installer{Executable: t.TempDir() + "/sship", GOOS: "linux", GOARCH: "amd64", RunVersion: func(string) (string, error) { return "Version: v9.9.9\n", nil }}
	if err := installer.Install(archive, "v1.3.1+202612081200"); err == nil {
		t.Fatal("wrong embedded version must fail")
	}
}

func TestInstallerRestoresOldExecutable(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "sship")
	oldBytes := []byte("old binary")
	if err := os.WriteFile(executable, oldBytes, 0700); err != nil {
		t.Fatal(err)
	}
	archive := testArchive(t)
	oldRename := renameFile
	calls := 0
	renameFile = func(oldPath, newPath string) error {
		calls++
		if calls == 2 {
			return errors.New("injected replacement failure")
		}
		return os.Rename(oldPath, newPath)
	}
	t.Cleanup(func() { renameFile = oldRename })
	installer := &Installer{Executable: executable, GOOS: "linux", GOARCH: "amd64", RunVersion: func(string) (string, error) { return "Version: v1.3.1+202612081200\n", nil }}
	if err := installer.Install(archive, "v1.3.1+202612081200"); err == nil {
		t.Fatal("replacement should fail")
	}
	got, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(oldBytes) {
		t.Fatal("old executable was not restored")
	}
}

// When the replacement and the rollback both fail, the error reports both
// causes and names the backup so the user can still find the old executable.
func TestInstallerReportsFailedRollback(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "sship")
	oldBytes := []byte("old binary")
	if err := os.WriteFile(executable, oldBytes, 0700); err != nil {
		t.Fatal(err)
	}
	replacementErr := errors.New("injected replacement failure")
	rollbackErr := errors.New("injected rollback failure")
	calls := 0
	var backupPath string
	oldRename := renameFile
	renameFile = func(oldPath, newPath string) error {
		calls++
		switch calls {
		case 2:
			return replacementErr
		case 3:
			backupPath = oldPath
			return rollbackErr
		}
		return os.Rename(oldPath, newPath)
	}
	t.Cleanup(func() { renameFile = oldRename })
	installer := &Installer{Executable: executable, GOOS: "linux", GOARCH: "amd64", RunVersion: func(string) (string, error) { return "Version: " + testVersion + "\n", nil }}
	err := installer.Install(testArchive(t), testVersion)
	if err == nil {
		t.Fatal("replacement and rollback should fail")
	}
	if !errors.Is(err, replacementErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("error does not report both failures: %v", err)
	}
	if !strings.Contains(err.Error(), backupPath) {
		t.Fatalf("error does not name the backup %q: %v", backupPath, err)
	}
	got, readErr := os.ReadFile(backupPath)
	if readErr != nil || string(got) != string(oldBytes) {
		t.Fatalf("old executable is not kept at the backup: %q, %v", got, readErr)
	}
}

// The replacement keeps the permission bits of the executable it replaces.
func TestInstallerPreservesExecutableMode(t *testing.T) {
	installer, executable := testInstaller(t, testVersion)
	if err := os.WriteFile(executable, []byte("old binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(testArchive(t), testVersion); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("executable mode is %v, want -rwxr-xr-x", info.Mode().Perm())
	}
}

// An executable whose mode cannot be read is not replaced.
func TestInstallerRejectsUnreadableExecutableMode(t *testing.T) {
	dir := t.TempDir()
	// A dangling symlink can be renamed but not stat'ed.
	executable := filepath.Join(dir, "sship")
	if err := os.Symlink(filepath.Join(dir, "missing"), executable); err != nil {
		t.Fatal(err)
	}
	installer, _ := testInstaller(t, testVersion)
	installer.Executable = executable
	err := installer.Install(testArchive(t), testVersion)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an executable with an unreadable mode was accepted: %v", err)
	}
	if _, statErr := os.Lstat(executable); statErr != nil {
		t.Fatalf("executable was moved aside: %v", statErr)
	}
}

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

// A binary entry that is a symlink is rejected even when its content would
// pass the checksum: extracting it as a regular file must never succeed.
func TestInstallerRejectsSymlinkBinary(t *testing.T) {
	entries := releaseEntries(fmt.Sprintf("%x", sha256.Sum256(testBinary)))
	entries[0].mode = fs.ModeSymlink | 0777
	installer, _ := testInstaller(t, testVersion)
	err := installer.Install(writeArchive(t, entries...), testVersion)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlinked binary was accepted: %v", err)
	}
}

func TestInstallerRejectsIncompleteArchive(t *testing.T) {
	cases := map[string][]archiveEntry{
		"missing binary":     {{name: "checksums.txt", data: []byte("x  bin/sship\n"), mode: 0644}},
		"missing checksums":  {{name: "bin/sship", data: testBinary, mode: 0755}},
		"checksum list only": {{name: "bin/sship", data: testBinary, mode: 0755}, {name: "checksums.txt", data: []byte("deadbeef  README.md\n"), mode: 0644}},
		"not an archive":     nil,
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			archive := writeArchive(t, entries...)
			if name == "not an archive" {
				archive = filepath.Join(t.TempDir(), "release.zip")
				if err := os.WriteFile(archive, []byte("not a zip"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			installer, _ := testInstaller(t, testVersion)
			if err := installer.Install(archive, testVersion); err == nil {
				t.Fatal("incomplete archive was accepted")
			}
		})
	}
}

// A verified archive replaces the executable and leaves no temporary or
// backup file behind.
func TestInstallerReplacesExecutable(t *testing.T) {
	installer, executable := testInstaller(t, testVersion)
	if err := os.WriteFile(executable, []byte("old binary"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(testArchive(t), testVersion); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(testBinary) {
		t.Fatalf("executable was not replaced, got %q", got)
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("executable mode is %v, want -rwx------", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(executable))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sship" {
		t.Fatalf("installation left files behind: %v", entries)
	}
}

// A binary whose version command cannot be run is never installed.
func TestInstallerRejectsUnverifiableBinary(t *testing.T) {
	installer, executable := testInstaller(t, "")
	installer.RunVersion = func(string) (string, error) { return "", errors.New("exec: not executable") }
	if err := os.WriteFile(executable, []byte("old binary"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(testArchive(t), testVersion); err == nil {
		t.Fatal("a binary that cannot report its version was accepted")
	}
	got, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old binary" {
		t.Fatal("executable was modified before the version check")
	}
}

// publishedEntries is the exact layout .github/workflows/upload_release.yml
// packs: the binary under bin/, three documentation files and a checksums.txt
// holding the bare hash of the binary. docs optionally prefixes every path
// with "./" as some zip tools do.
func publishedEntries(binaryName, checksum string, dotted bool) []archiveEntry {
	prefix := ""
	if dotted {
		prefix = "./"
	}
	return []archiveEntry{
		{name: prefix + binaryName, data: testBinary, mode: 0755},
		{name: prefix + "LICENSE", data: []byte("MIT License\n"), mode: 0644},
		{name: prefix + "README.md", data: []byte("# sship\n"), mode: 0644},
		{name: prefix + "README_ZH.md", data: []byte("# sship\n"), mode: 0644},
		{name: prefix + "checksums.txt", data: []byte(checksum + "\n"), mode: 0644},
	}
}

// The archive the release workflow publishes installs: the documentation
// entries are tolerated and nothing but the executable is written.
func TestInstallerAcceptsPublishedArchive(t *testing.T) {
	for name, dotted := range map[string]bool{"plain paths": false, "dot-prefixed paths": true} {
		t.Run(name, func(t *testing.T) {
			installer, executable := testInstaller(t, testVersion)
			if err := os.WriteFile(executable, []byte("old binary"), 0700); err != nil {
				t.Fatal(err)
			}
			checksum := fmt.Sprintf("%x", sha256.Sum256(testBinary))
			archive := writeArchive(t, publishedEntries("bin/sship", checksum, dotted)...)
			if err := installer.Install(archive, testVersion); err != nil {
				t.Fatalf("published archive was rejected: %v", err)
			}
			got, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(testBinary) {
				t.Fatalf("executable was not replaced, got %q", got)
			}
			entries, err := os.ReadDir(filepath.Dir(executable))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "sship" {
				t.Fatalf("documentation entries were extracted: %v", entries)
			}
		})
	}
}

// Windows archives carry bin/sship.exe; other platforms carry bin/sship. The
// other name is not a substitute, and both checksum formats work for either.
func TestInstallerSelectsBinaryForGOOS(t *testing.T) {
	checksum := fmt.Sprintf("%x", sha256.Sum256(testBinary))
	for _, tc := range []struct {
		goos, binaryName string
	}{
		{"windows", "bin/sship.exe"},
		{"linux", "bin/sship"},
		{"darwin", "bin/sship"},
	} {
		for _, form := range []string{"bare", "two-column"} {
			t.Run(tc.goos+" "+form, func(t *testing.T) {
				installer, executable := testInstaller(t, testVersion)
				installer.GOOS = tc.goos
				if err := os.WriteFile(executable, []byte("old binary"), 0700); err != nil {
					t.Fatal(err)
				}
				text := checksum
				if form == "two-column" {
					text = checksum + "  " + tc.binaryName
				}
				archive := writeArchive(t, publishedEntries(tc.binaryName, text, false)...)
				if err := installer.Install(archive, testVersion); err != nil {
					t.Fatalf("archive for %s was rejected: %v", tc.goos, err)
				}
				got, err := os.ReadFile(executable)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(testBinary) {
					t.Fatalf("executable was not replaced, got %q", got)
				}
			})
		}
	}

	other := map[string]string{"windows": "bin/sship", "linux": "bin/sship.exe"}
	for goos, wrongName := range other {
		t.Run(goos+" wrong binary name", func(t *testing.T) {
			installer, _ := testInstaller(t, testVersion)
			installer.GOOS = goos
			archive := writeArchive(t, publishedEntries(wrongName, checksum, false)...)
			if err := installer.Install(archive, testVersion); err == nil {
				t.Fatalf("%s archive with %q was accepted", goos, wrongName)
			}
		})
	}
}

// A documentation entry that is a symlink is still rejected.
func TestInstallerRejectsSymlinkDocument(t *testing.T) {
	checksum := fmt.Sprintf("%x", sha256.Sum256(testBinary))
	for _, name := range []string{"LICENSE", "README.md", "README_ZH.md"} {
		entries := publishedEntries("bin/sship", checksum, false)
		entries[1] = archiveEntry{name: name, data: nil, mode: fs.ModeSymlink | 0777}
		installer, _ := testInstaller(t, testVersion)
		err := installer.Install(writeArchive(t, entries...), testVersion)
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlinked %s was accepted: %v", name, err)
		}
	}
}

func TestReadChecksum(t *testing.T) {
	valid := fmt.Sprintf("%x", sha256.Sum256(testBinary))
	other := "0000000000000000000000000000000000000000000000000000000000000001"
	cases := map[string]struct {
		text       string
		binaryName string
		want       string
		invalid    bool
	}{
		"bare hash":                     {text: valid + "\n", binaryName: "bin/sship", want: valid},
		"bare hash without newline":     {text: valid, binaryName: "bin/sship", want: valid},
		"bare hash with CRLF":           {text: valid + "\r\n", binaryName: "bin/sship", want: valid},
		"hash and binary":               {text: valid + "  bin/sship\n", binaryName: "bin/sship", want: valid},
		"hash and windows binary":       {text: valid + "  bin/sship.exe\n", binaryName: "bin/sship.exe", want: valid},
		"hash and binary, single space": {text: valid + " bin/sship\n", binaryName: "bin/sship", want: valid},
		"hash for another file ignored": {text: other + "  README.md\n" + valid + "  bin/sship\n", binaryName: "bin/sship", want: valid},
		"bare hash, other file ignored": {text: other + "  README.md\n" + valid + "\n", binaryName: "bin/sship", want: valid},
		"empty file":                    {text: "", binaryName: "bin/sship", invalid: true},
		"no hash for the binary":        {text: other + "  README.md\n", binaryName: "bin/sship", invalid: true},
		"hash for another binary":       {text: other + "  bin/sship\n", binaryName: "bin/sship.exe", invalid: true},
		"two hashes for the binary":     {text: valid + "  bin/sship\n" + other + "  bin/sship\n", binaryName: "bin/sship", invalid: true},
		"bare hash and named hash":      {text: valid + "\n" + other + "  bin/sship\n", binaryName: "bin/sship", invalid: true},
		"two bare hashes":               {text: valid + "\n" + other + "\n", binaryName: "bin/sship", invalid: true},
		"short hash":                    {text: valid[:63] + "\n", binaryName: "bin/sship", invalid: true},
		"non-hex hash":                  {text: "g" + valid[1:] + "  bin/sship\n", binaryName: "bin/sship", invalid: true},
		"three fields":                  {text: valid + " bin/sship extra\n", binaryName: "bin/sship", invalid: true},
		"filename only":                 {text: "bin/sship\n", binaryName: "bin/sship", invalid: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "checksums.txt")
			if err := os.WriteFile(path, []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readChecksum(path, tc.binaryName)
			if tc.invalid {
				if err == nil {
					t.Fatalf("checksums.txt %q was accepted as %s", tc.text, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("checksums.txt %q was rejected: %v", tc.text, err)
			}
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
