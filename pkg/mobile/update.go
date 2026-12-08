package mobile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wencaiwulue/sship/pkg/update"
)

// AppUpdate describes the newest official app release relative to the
// installed one. Plain exported fields only, for gomobile.
type AppUpdate struct {
	CurrentVersion  string
	TargetVersion   string
	APKURL          string
	APKSHA256       string
	UpdateAvailable bool
}

// latestRelease and downloadAppUpdate are test seams. pkg/update admits only
// the official GitHub hosts, so tests replace them to exercise this wrapper's
// decisions without the network; production always resolves the latest release
// and downloads through pkg/update's validated functions.
var (
	latestRelease = func(client *update.Client) (update.Metadata, error) {
		return client.Latest(context.Background())
	}
	downloadAppUpdate = update.DownloadFile
)

// CheckAppUpdate compares the installed app version with the newest official
// release. It is called only on a manual "Check for app updates" action and
// updates nothing by itself. An unparseable current version (debug builds)
// counts as outdated.
func CheckAppUpdate(currentVersion string) (*AppUpdate, error) {
	client := update.NewClient(update.DefaultBaseURL, nil)
	metadata, err := latestRelease(client)
	if err != nil {
		return nil, err
	}
	current, currentErr := update.ParseVersion(currentVersion)
	target, err := update.ParseVersion(metadata.Version)
	if err != nil {
		return nil, err
	}
	asset := "sship-app_" + metadata.Tag + ".apk"
	checksum, err := metadata.Hash(asset)
	if err != nil {
		return nil, err
	}
	updateAvailable := currentErr != nil || current.Compare(target) < 0
	currentLabel := currentVersion
	if currentErr == nil {
		currentLabel = current.Raw
	}
	return &AppUpdate{
		CurrentVersion: currentLabel, TargetVersion: target.Raw,
		APKURL:    "https://github.com/wencaiwulue/sship/releases/download/" + metadata.Tag + "/" + asset,
		APKSHA256: checksum, UpdateAvailable: updateAvailable,
	}, nil
}

// DownloadAppUpdate downloads the update APK into cacheDir/updates and returns
// its path. The file must match the release metadata's SHA-256, otherwise the
// download is an error and nothing is left behind.
func DownloadAppUpdate(appUpdate *AppUpdate, cacheDir string) (string, error) {
	if appUpdate == nil {
		return "", errors.New("no app update to download")
	}
	if cacheDir == "" {
		return "", errors.New("no cache directory for the app update")
	}
	directory := filepath.Join(cacheDir, "updates")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	destination := filepath.Join(directory, "sship-update.apk")
	client := update.NewClient(update.DefaultBaseURL, nil)
	digest, err := downloadAppUpdate(context.Background(), client.HTTP, appUpdate.APKURL, destination)
	if err != nil {
		return "", err
	}
	if digest != appUpdate.APKSHA256 {
		_ = os.Remove(destination)
		return "", fmt.Errorf("downloaded app update does not match the release sha256")
	}
	return destination, nil
}
