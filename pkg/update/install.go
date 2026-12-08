package update

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxArchiveEntries and maxBinaryBytes bound what the installer reads: an
// official CLI archive holds the binary, its checksums and three
// documentation files.
const maxArchiveEntries = 5
const maxBinaryBytes = 128 << 20

// releaseDocuments are the documentation files the release workflow packs
// next to the binary. They are optional and never extracted.
var releaseDocuments = map[string]bool{
	"LICENSE":      true,
	"README.md":    true,
	"README_ZH.md": true,
}

// releaseBinaryName returns the archive path of the CLI executable for goos.
func releaseBinaryName(goos string) string {
	if goos == "windows" {
		return "bin/sship.exe"
	}
	return "bin/sship"
}

// renameFile is a test seam for the replacement step.
var renameFile = os.Rename

// Installer replaces one local sship executable with the binary of a
// downloaded, verified release archive. GOOS and GOARCH record the platform
// the archive was selected for.
type Installer struct {
	Executable   string
	GOOS, GOARCH string
	// RunVersion runs the extracted binary's version command. A nil
	// RunVersion executes the binary.
	RunVersion func(path string) (string, error)
}

// Install extracts archive next to the executable, verifies the binary
// against checksums.txt and its reported version, then replaces the
// executable, keeping its permission bits. Nothing is written over the
// executable until the new binary has passed every check; if the replacement
// fails the previous executable is put back. When that rollback fails too,
// the error names the backup that still holds the previous executable.
// Temporary files are removed.
func (i *Installer) Install(archive, expectedVersion string) error {
	dir := filepath.Dir(i.Executable)
	temporaryDir, err := os.MkdirTemp(dir, ".sship-update-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temporaryDir) }()
	binaryName := releaseBinaryName(i.GOOS)
	binaryPath, checksumPath, err := extractRelease(archive, temporaryDir, binaryName)
	if err != nil {
		return err
	}
	checksum, err := readChecksum(checksumPath, binaryName)
	if err != nil {
		return err
	}
	if err := VerifySHA256(binaryPath, checksum); err != nil {
		return err
	}
	run := i.RunVersion
	if run == nil {
		run = runVersionCommand
	}
	output, err := run(binaryPath)
	if err != nil {
		return fmt.Errorf("verify downloaded binary: %w", err)
	}
	actual, err := ParseVersionOutput(output)
	if err != nil {
		return err
	}
	if actual.Raw != expectedVersion {
		return fmt.Errorf("downloaded version %s, want %s", actual.Raw, expectedVersion)
	}
	// The mode is read before anything is moved; an unreadable mode is an
	// error rather than a silent default.
	info, err := os.Stat(i.Executable)
	if err != nil {
		return fmt.Errorf("read mode of %s: %w", i.Executable, err)
	}
	mode := info.Mode().Perm()
	backup, err := os.CreateTemp(dir, ".sship-backup-")
	if err != nil {
		return err
	}
	backupPath := backup.Name()
	_ = backup.Close()
	_ = os.Remove(backupPath)
	if err := renameFile(i.Executable, backupPath); err != nil {
		return err
	}
	if err := replaceFile(binaryPath, i.Executable, mode); err != nil {
		if rollbackErr := renameFile(backupPath, i.Executable); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("restoring the previous executable failed, it is kept at %s: %w", backupPath, rollbackErr))
		}
		return err
	}
	_ = os.Remove(backupPath)
	return nil
}

// replaceFile gives the extracted binary the permission bits of the executable
// it replaces, then moves it into place.
func replaceFile(binaryPath, executable string, mode fs.FileMode) error {
	if err := os.Chmod(binaryPath, mode); err != nil {
		return err
	}
	return renameFile(binaryPath, executable)
}

func runVersionCommand(path string) (string, error) {
	output, err := exec.Command(path, "version").CombinedOutput()
	return string(output), err
}

// extractRelease writes only the binary and checksums.txt out of the
// archive, skipping the documentation files. Traversal, symlinks, oversized
// entries and anything unexpected are rejected.
func extractRelease(archive, destination, binaryName string) (binaryPath, checksumPath string, err error) {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return "", "", err
	}
	defer reader.Close()
	if len(reader.File) > maxArchiveEntries {
		return "", "", fmt.Errorf("archive has too many entries")
	}
	for _, file := range reader.File {
		if file.UncompressedSize64 > maxBinaryBytes {
			return "", "", fmt.Errorf("archive entry %q is too large", file.Name)
		}
		// Zip names are slash-separated; cleaning them with the host
		// separator would keep bin/sship from matching on Windows.
		name := filepath.ToSlash(filepath.Clean(file.Name))
		isBinary := name == binaryName
		if !isBinary && name != "checksums.txt" && !releaseDocuments[name] {
			return "", "", fmt.Errorf("unexpected archive entry %q", file.Name)
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("symlink archive entry %q", file.Name)
		}
		if releaseDocuments[name] {
			continue
		}
		path := filepath.Join(destination, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", "", err
		}
		source, err := file.Open()
		if err != nil {
			return "", "", err
		}
		target, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0700)
		if err != nil {
			_ = source.Close()
			return "", "", err
		}
		_, copyErr := io.Copy(target, io.LimitReader(source, maxBinaryBytes))
		closeTargetErr := target.Close()
		_ = source.Close()
		if copyErr != nil {
			return "", "", copyErr
		}
		if closeTargetErr != nil {
			return "", "", closeTargetErr
		}
		if isBinary {
			binaryPath = path
		} else {
			checksumPath = path
		}
	}
	if binaryPath == "" || checksumPath == "" {
		return "", "", fmt.Errorf("archive is missing binary or checksums")
	}
	return binaryPath, checksumPath, nil
}

// readChecksum returns the hex SHA-256 that checksums.txt records for the
// binary. The release workflow writes the bare hash; the two-column
// `<hash>  <name>` form is accepted too. Lines for other files are ignored,
// and exactly one valid hash for the binary must remain.
func readChecksum(path, binaryName string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var checksum string
	for _, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) > 2 {
			return "", fmt.Errorf("invalid checksums.txt")
		}
		if len(fields) == 2 && fields[1] != binaryName {
			continue
		}
		digest, err := hex.DecodeString(fields[0])
		if err != nil || len(digest) != sha256.Size {
			return "", fmt.Errorf("invalid checksums.txt")
		}
		if checksum != "" {
			return "", fmt.Errorf("checksums.txt records %s more than once", binaryName)
		}
		checksum = fields[0]
	}
	if checksum == "" {
		return "", fmt.Errorf("checksums.txt has no sha256 for %s", binaryName)
	}
	return checksum, nil
}
