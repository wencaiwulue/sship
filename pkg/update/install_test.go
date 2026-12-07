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
