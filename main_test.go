package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

type failingUpdatesManager struct{}

func (f failingUpdatesManager) Name() string {
	return "test"
}

func (f failingUpdatesManager) Refresh(ctx context.Context) error {
	return nil
}

func (f failingUpdatesManager) Installed(ctx context.Context) ([]pkgInfo, error) {
	return []pkgInfo{{Name: "bash", Version: "1", Arch: "amd64"}}, nil
}

func (f failingUpdatesManager) Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error) {
	return nil, errors.New("cache-only update check failed")
}

func TestParseAptUpgradableSkipsNonPackageLines(t *testing.T) {
	input := "Listing... Done\nWARNING: apt does not have a stable CLI interface. Use with caution in scripts.\nOutput list of packages... Done\n"
	updates := parseAptUpgradable(input, map[string]pkgInfo{})
	if len(updates) != 0 {
		t.Fatalf("expected no updates, got %d", len(updates))
	}
}

func TestParseAptUpgradableParsesUpdates(t *testing.T) {
	input := "vim/jammy-updates 2:8.2.3995-1ubuntu2.17 amd64 [upgradable from: 2:8.2.3995-1ubuntu2.14]\n"
	updates := parseAptUpgradable(input, map[string]pkgInfo{})
	if len(updates) != 1 {
		t.Fatalf("expected 1 update, got %d", len(updates))
	}
	got := updates[0]
	if got.Name != "vim" {
		t.Fatalf("expected name vim, got %q", got.Name)
	}
	if got.Available != "2:8.2.3995-1ubuntu2.17" {
		t.Fatalf("expected available version, got %q", got.Available)
	}
	if got.Installed != "2:8.2.3995-1ubuntu2.14" {
		t.Fatalf("expected installed version, got %q", got.Installed)
	}
	if got.Arch != "amd64" {
		t.Fatalf("expected arch amd64, got %q", got.Arch)
	}
}

func TestParseAptUpgradableUsesInstalledFallback(t *testing.T) {
	input := "bash/jammy 5.1-6ubuntu1 amd64\n"
	installed := map[string]pkgInfo{"bash": {Name: "bash", Version: "5.1-6ubuntu0", Arch: "amd64"}}
	updates := parseAptUpgradable(input, installed)
	if len(updates) != 1 {
		t.Fatalf("expected 1 update, got %d", len(updates))
	}
	got := updates[0]
	if got.Installed != "5.1-6ubuntu0" {
		t.Fatalf("expected installed fallback, got %q", got.Installed)
	}
}

func TestSpecificPackageRegexOverridesLegacyFilter(t *testing.T) {
	c := newCollector(&exporterConfig{
		packageRegex:          "^prometheus",
		installedPackageRegex: "^artix",
	}, nil)

	installed, droppedInstalled := c.filterPackages([]pkgInfo{
		{Name: "artix-pos", Version: "1", Arch: "amd64"},
		{Name: "prometheus-node-exporter", Version: "1", Arch: "amd64"},
		{Name: "bash", Version: "1", Arch: "amd64"},
	})
	if len(installed) != 1 || installed[0].Name != "artix-pos" {
		t.Fatalf("expected installed-specific regex to keep only artix-pos, got %#v", installed)
	}
	if droppedInstalled != 2 {
		t.Fatalf("expected 2 dropped installed packages, got %d", droppedInstalled)
	}

	updates, droppedUpdates := c.filterUpdates([]pkgUpdate{
		{Name: "artix-pos"},
		{Name: "prometheus-node-exporter"},
		{Name: "bash"},
	})
	if len(updates) != 1 || updates[0].Name != "prometheus-node-exporter" {
		t.Fatalf("expected updates to fall back to legacy regex, got %#v", updates)
	}
	if droppedUpdates != 2 {
		t.Fatalf("expected 2 dropped updates, got %d", droppedUpdates)
	}
}

func TestUpdatePackageRegexOverridesLegacyFilter(t *testing.T) {
	c := newCollector(&exporterConfig{
		packageRegex:       "^prometheus",
		updatePackageRegex: "^linux-image",
	}, nil)

	updates, dropped := c.filterUpdates([]pkgUpdate{
		{Name: "linux-image-amd64"},
		{Name: "prometheus-node-exporter"},
		{Name: "bash"},
	})
	if len(updates) != 1 || updates[0].Name != "linux-image-amd64" {
		t.Fatalf("expected update-specific regex to keep only linux-image-amd64, got %#v", updates)
	}
	if dropped != 2 {
		t.Fatalf("expected 2 dropped updates, got %d", dropped)
	}
}

func TestMaxPackagesReportsDroppedAfterFilter(t *testing.T) {
	c := newCollector(&exporterConfig{packageRegex: ".*", maxPackages: 2}, nil)

	installed, dropped := c.filterPackages([]pkgInfo{
		{Name: "zsh"},
		{Name: "bash"},
		{Name: "curl"},
	})
	if len(installed) != 2 {
		t.Fatalf("expected max-packages to keep 2 packages, got %d", len(installed))
	}
	if installed[0].Name != "bash" || installed[1].Name != "curl" {
		t.Fatalf("expected deterministic alphabetical truncation, got %#v", installed)
	}
	if dropped != 1 {
		t.Fatalf("expected 1 dropped package, got %d", dropped)
	}
}

func TestParsePacmanInstalledParsesDefaultQueryOutput(t *testing.T) {
	packages := parsePacmanInstalled("acl 2.3.2-2\narchlinux-keyring 20260612-1\n")
	if len(packages) != 2 {
		t.Fatalf("expected 2 packages, got %d", len(packages))
	}
	if packages[0].Name != "acl" || packages[0].Version != "2.3.2-2" {
		t.Fatalf("unexpected first package: %#v", packages[0])
	}
}

func TestParsePacmanUpdatesSkipsDatabaseWarnings(t *testing.T) {
	updates := parsePacmanUpdates("warning: database file for 'core' does not exist\n", map[string]pkgInfo{})
	if len(updates) != 0 {
		t.Fatalf("expected warnings to be skipped, got %#v", updates)
	}
}

func TestPacmanExtrasUseParsedUpdatesCount(t *testing.T) {
	extras, err := (&pacmanManager{}).Extras(nil, nil, []pkgUpdate{{Name: "linux"}})
	if err != nil {
		t.Fatalf("expected extras without pacman path error, got %v", err)
	}
	if extras.Pacman == nil || extras.Pacman.UpdatesPending != 1 {
		t.Fatalf("expected parsed updates count in pacman extras, got %#v", extras.Pacman)
	}
	if extras.Pacman.UpdatesPendingFromCache != 1 {
		t.Fatalf("expected pacman updates to use local cache by default, got %#v", extras.Pacman)
	}
}

func TestPacmanUpdatesOutputTreatsEmptyNonZeroAsNoUpdates(t *testing.T) {
	path := writeExecutable(t, "#!/bin/sh\nexit 1\n")
	output, err := pacmanUpdatesOutput(context.Background(), path)
	if err != nil {
		t.Fatalf("expected empty non-zero pacman output to mean no updates, got %v", err)
	}
	if output != "" {
		t.Fatalf("expected empty output, got %q", output)
	}
}

func TestPacmanUpdatesOutputReportsNonZeroOutput(t *testing.T) {
	path := writeExecutable(t, "#!/bin/sh\nprintf 'error: failed\\n'\nexit 1\n")
	_, err := pacmanUpdatesOutput(context.Background(), path)
	if err == nil {
		t.Fatal("expected non-empty non-zero pacman output to be an error")
	}
}

func writeExecutable(t *testing.T, content string) string {
	t.Helper()
	path := t.TempDir() + "/cmd"
	if err := os.WriteFile(path, []byte(content), 0755); err != nil {
		t.Fatalf("write test executable: %v", err)
	}
	return path
}

func TestCollectDataContinuesWhenUpdateCheckFails(t *testing.T) {
	c := newCollector(&exporterConfig{
		cacheDir:       t.TempDir(),
		cacheTTL:       0,
		commandTimeout: time.Second,
	}, failingUpdatesManager{})

	data, err := c.collectData()
	if err != nil {
		t.Fatalf("expected update check failure to keep scrape data, got %v", err)
	}
	if len(data.Installed) != 1 || data.Installed[0].Name != "bash" {
		t.Fatalf("expected installed packages to be collected, got %#v", data.Installed)
	}
	if len(data.Updates) != 0 {
		t.Fatalf("expected no updates after failed update check, got %#v", data.Updates)
	}
	if data.UpdateCheckOK == nil || *data.UpdateCheckOK {
		t.Fatalf("expected update check failure to be recorded, got %#v", data.UpdateCheckOK)
	}
	if data.UpdateCheckError == "" {
		t.Fatal("expected update check error to be recorded")
	}
}

func TestRpmCheckUpdateArgsUseCacheOnly(t *testing.T) {
	args := rpmCheckUpdateArgs()
	expected := []string{"-q", "-C", "check-update"}
	if len(args) != len(expected) {
		t.Fatalf("expected args %#v, got %#v", expected, args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Fatalf("expected args %#v, got %#v", expected, args)
		}
	}
}

func TestRpmUpdatesKeepOriginForExtras(t *testing.T) {
	updates := parseRpmUpdates("kernel.x86_64 1.2.3 updates\nopenssl.x86_64 3.0 security\n", map[string]pkgInfo{})
	if len(updates) != 2 {
		t.Fatalf("expected 2 rpm updates, got %#v", updates)
	}
	counts := rpmUpgradeCounts(updates)
	if len(counts) != 2 {
		t.Fatalf("expected 2 origin counts, got %#v", counts)
	}
	if counts[0] != (originCount{Origin: "security", Count: 1}) || counts[1] != (originCount{Origin: "updates", Count: 1}) {
		t.Fatalf("unexpected origin counts: %#v", counts)
	}
}

func TestParseApkInstalled(t *testing.T) {
	input := "P:alpine-baselayout\nV:3.7.2-r1\nA:x86_64\n\nP:libssl3\nV:3.5.6-r0\nA:x86_64\n"
	packages := parseApkInstalled(input)
	if len(packages) != 2 {
		t.Fatalf("expected 2 apk packages, got %d", len(packages))
	}
	if packages[1].Name != "libssl3" || packages[1].Version != "3.5.6-r0" || packages[1].Arch != "x86_64" {
		t.Fatalf("unexpected apk package: %#v", packages[1])
	}
}

func TestParseApkUpdates(t *testing.T) {
	installed := map[string]pkgInfo{
		"alpine-release": {Name: "alpine-release", Version: "3.24.0-r0", Arch: "x86_64"},
		"libssl3":        {Name: "libssl3", Version: "3.5.6-r0", Arch: "x86_64"},
	}
	input := "WARNING: opening from cache foo\nInstalled:                                Available:\nalpine-release-3.24.0-r0                < 3.24.1-r0\nlibssl3-3.5.6-r0                        < 3.5.7-r0\n"
	updates := parseApkUpdates(input, installed)
	if len(updates) != 2 {
		t.Fatalf("expected 2 apk updates, got %#v", updates)
	}
	if updates[0].Name != "alpine-release" || updates[0].Installed != "3.24.0-r0" || updates[0].Available != "3.24.1-r0" {
		t.Fatalf("unexpected apk update: %#v", updates[0])
	}
}

func TestApkVersionOutputHasError(t *testing.T) {
	if apkVersionOutputHasError("WARNING: opening from cache foo\n") {
		t.Fatal("expected apk warnings to be non-fatal")
	}
	if !apkVersionOutputHasError("ERROR: unable to select packages\n") {
		t.Fatal("expected apk errors to be fatal")
	}
}

func TestInstalledMaxPackagesDoesNotLimitUpdates(t *testing.T) {
	c := newCollector(&exporterConfig{packageRegex: ".*", installedMaxPackages: 1}, nil)

	installed, droppedInstalled := c.filterPackages([]pkgInfo{
		{Name: "bash"},
		{Name: "curl"},
	})
	if len(installed) != 1 || droppedInstalled != 1 {
		t.Fatalf("expected installed max to keep 1/drop 1, got kept=%d dropped=%d", len(installed), droppedInstalled)
	}

	updates, droppedUpdates := c.filterUpdates([]pkgUpdate{
		{Name: "bash"},
		{Name: "curl"},
	})
	if len(updates) != 2 || droppedUpdates != 0 {
		t.Fatalf("expected updates to be unlimited, got kept=%d dropped=%d", len(updates), droppedUpdates)
	}
}
