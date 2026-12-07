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

// maxArchiveEntries and maxBinaryBytes bound what the installer extracts: an
// official CLI archive holds the binary and its checksums.
const maxArchiveEntries = 4
const maxBinaryBytes = 128 << 20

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
// executable. Nothing is written over the executable until the new binary has
// passed every check; if the replacement fails the previous executable is put
// back and the original error is returned. Temporary files are removed.
func (i *Installer) Install(archive, expectedVersion string) error {
	dir := filepath.Dir(i.Executable)
	temporaryDir, err := os.MkdirTemp(dir, ".sship-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporaryDir)
	binaryPath, checksumPath, err := extractRelease(archive, temporaryDir)
	if err != nil {
		return err
	}
	checksum, err := readChecksum(checksumPath)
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

// extractRelease writes only bin/sship and checksums.txt out of the archive,
// rejecting traversal, symlinks, oversized entries and anything unexpected.
func extractRelease(archive, destination string) (binaryPath, checksumPath string, err error) {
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
		name := filepath.Clean(file.Name)
		if name != "bin/sship" && name != "checksums.txt" {
			return "", "", fmt.Errorf("unexpected archive entry %q", file.Name)
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("symlink archive entry %q", file.Name)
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
		if name == "bin/sship" {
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
// binary; any other layout is rejected.
func readChecksum(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(content))
	if len(fields) != 2 || fields[1] != "bin/sship" {
		return "", fmt.Errorf("invalid checksums.txt")
	}
	return fields[0], nil
}
