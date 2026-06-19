package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

type pkgInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch"`
}

type pkgUpdate struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Available string `json:"available"`
	Arch      string `json:"arch"`
	Origin    string `json:"origin,omitempty"`
}

type originArchCount struct {
	Origin string `json:"origin"`
	Arch   string `json:"arch"`
	Count  int    `json:"count"`
}

type originCount struct {
	Origin string `json:"origin"`
	Count  int    `json:"count"`
}

type aptExtras struct {
	UpgradesPending   []originArchCount `json:"upgrades_pending,omitempty"`
	UpgradesHeld      []originArchCount `json:"upgrades_held,omitempty"`
	AutoremovePending int               `json:"autoremove_pending"`
	CacheTimestamp    int64             `json:"cache_timestamp"`
	RebootRequired    bool              `json:"reboot_required"`
}

type rpmExtras struct {
	UpgradesPending []originCount `json:"upgrades_pending,omitempty"`
	RebootRequired  *bool         `json:"reboot_required,omitempty"`
}

type pacmanExtras struct {
	UpdatesPending          int `json:"updates_pending"`
	UpdatesPendingFromCache int `json:"updates_pending_from_cache"`
}

type apkExtras struct {
	UpdatesPending int `json:"updates_pending"`
}

type extraData struct {
	Apt    *aptExtras    `json:"apt,omitempty"`
	Rpm    *rpmExtras    `json:"rpm,omitempty"`
	Pacman *pacmanExtras `json:"pacman,omitempty"`
	Apk    *apkExtras    `json:"apk,omitempty"`
}

type cacheData struct {
	GeneratedAt      int64       `json:"generated_at"`
	RefreshAt        int64       `json:"refresh_at"`
	RefreshOK        bool        `json:"refresh_ok"`
	RefreshError     string      `json:"refresh_error"`
	UpdateCheckOK    *bool       `json:"update_check_ok,omitempty"`
	UpdateCheckError string      `json:"update_check_error,omitempty"`
	Manager          string      `json:"manager"`
	Installed        []pkgInfo   `json:"installed"`
	Updates          []pkgUpdate `json:"updates"`
	Extras           extraData   `json:"extras"`
}

type packageManager interface {
	Name() string
	Refresh(ctx context.Context) error
	Installed(ctx context.Context) ([]pkgInfo, error)
	Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error)
}

type extraMetricsProvider interface {
	Extras(ctx context.Context, installed map[string]pkgInfo, updates []pkgUpdate) (extraData, error)
}

type aptManager struct {
	aptGetPath string
	aptPath    string
	statusPath string
}

func (m *aptManager) Name() string {
	return "apt"
}

func (m *aptManager) Refresh(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, m.aptGetPath, "update", "-y")
	cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	return cmd.Run()
}

func (m *aptManager) Installed(ctx context.Context) ([]pkgInfo, error) {
	data, err := os.ReadFile(m.statusPath)
	if err != nil {
		return nil, err
	}
	return parseDpkgStatus(data), nil
}

func (m *aptManager) Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error) {
	cmd := exec.CommandContext(ctx, m.aptPath, "list", "--upgradable")
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return parseAptUpgradable(string(out), installed), nil
}

func (m *aptManager) Extras(ctx context.Context, installed map[string]pkgInfo, updates []pkgUpdate) (extraData, error) {
	pending, held, err := aptUpgradeCounts(ctx, m.aptGetPath)
	if err != nil {
		return extraData{}, err
	}
	autoremove, err := aptAutoremovePending(ctx, m.aptGetPath)
	if err != nil {
		return extraData{}, err
	}
	extras := &aptExtras{
		UpgradesPending:   pending,
		UpgradesHeld:      held,
		AutoremovePending: autoremove,
		CacheTimestamp:    aptCacheTimestamp(),
		RebootRequired:    fileExists("/run/reboot-required"),
	}
	return extraData{Apt: extras}, nil
}

type rpmManager struct {
	rpmPath string
	dnfPath string
	yumPath string
}

func (m *rpmManager) Name() string {
	return "rpm"
}

func (m *rpmManager) Refresh(ctx context.Context) error {
	if m.dnfPath != "" {
		cmd := exec.CommandContext(ctx, m.dnfPath, "-q", "makecache")
		return cmd.Run()
	}
	if m.yumPath != "" {
		cmd := exec.CommandContext(ctx, m.yumPath, "-q", "makecache")
		return cmd.Run()
	}
	return nil
}

func (m *rpmManager) Installed(ctx context.Context) ([]pkgInfo, error) {
	cmd := exec.CommandContext(ctx, m.rpmPath, "-qa", "--qf", "%{NAME}\t%{VERSION}-%{RELEASE}\t%{ARCH}\n")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseRpmInstalled(string(out)), nil
}

func (m *rpmManager) Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error) {
	checker := ""
	args := rpmCheckUpdateArgs()

	if m.dnfPath != "" {
		checker = m.dnfPath
	} else if m.yumPath != "" {
		checker = m.yumPath
	}

	if checker == "" {
		return nil, nil
	}

	output, err := rpmCheckUpdateOutput(ctx, checker, args)
	if err != nil {
		return nil, err
	}
	return parseRpmUpdates(output, installed), nil
}

func (m *rpmManager) Extras(ctx context.Context, installed map[string]pkgInfo, updates []pkgUpdate) (extraData, error) {
	rebootRequired, ok := needsRestarting(ctx)

	extras := &rpmExtras{
		UpgradesPending: rpmUpgradeCounts(updates),
	}
	if ok {
		extras.RebootRequired = &rebootRequired
	}
	return extraData{Rpm: extras}, nil
}

type pacmanManager struct {
	pacmanPath string
}

func (m *pacmanManager) Name() string {
	return "pacman"
}

func (m *pacmanManager) Refresh(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, m.pacmanPath, "-Sy")
	return cmd.Run()
}

func (m *pacmanManager) Installed(ctx context.Context) ([]pkgInfo, error) {
	cmd := exec.CommandContext(ctx, m.pacmanPath, "-Q")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parsePacmanInstalled(string(out)), nil
}

func (m *pacmanManager) Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error) {
	output, err := pacmanUpdatesOutput(ctx, m.pacmanPath)
	if err != nil {
		return nil, err
	}
	return parsePacmanUpdates(output, installed), nil
}

func (m *pacmanManager) Extras(ctx context.Context, installed map[string]pkgInfo, updates []pkgUpdate) (extraData, error) {
	extras := &pacmanExtras{
		UpdatesPending:          len(updates),
		UpdatesPendingFromCache: 1,
	}
	return extraData{Pacman: extras}, nil
}

type apkManager struct {
	apkPath       string
	installedPath string
}

func (m *apkManager) Name() string {
	return "apk"
}

func (m *apkManager) Refresh(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, m.apkPath, "update")
	return cmd.Run()
}

func (m *apkManager) Installed(ctx context.Context) ([]pkgInfo, error) {
	data, err := os.ReadFile(m.installedPath)
	if err != nil {
		return nil, err
	}
	return parseApkInstalled(string(data)), nil
}

func (m *apkManager) Updates(ctx context.Context, installed map[string]pkgInfo) ([]pkgUpdate, error) {
	cmd := exec.CommandContext(ctx, m.apkPath, "version", "-l", "<")
	out, err := cmd.CombinedOutput()
	updates := parseApkUpdates(string(out), installed)
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || apkVersionOutputHasError(string(out)) {
			return nil, fmt.Errorf("apk version failed: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return updates, nil
}

func (m *apkManager) Extras(ctx context.Context, installed map[string]pkgInfo, updates []pkgUpdate) (extraData, error) {
	return extraData{Apk: &apkExtras{UpdatesPending: len(updates)}}, nil
}

type exporterConfig struct {
	listenAddr            string
	manager               string
	cacheDir              string
	cacheTTL              time.Duration
	refreshInterval       time.Duration
	refreshTimeout        time.Duration
	commandTimeout        time.Duration
	perPackage            bool
	perPackageUpdates     bool
	allowlistPath         string
	packageRegex          string
	installedPackageRegex string
	updatePackageRegex    string
	maxPackages           int
	installedMaxPackages  int
	updateMaxPackages     int
}

type packageCollector struct {
	cfg                     *exporterConfig
	manager                 packageManager
	allowlist               map[string]struct{}
	installedPackagePattern *regexp.Regexp
	updatePackagePattern    *regexp.Regexp

	installedTotalDesc                *prometheus.Desc
	updateTotalDesc                   *prometheus.Desc
	refreshTimeDesc                   *prometheus.Desc
	refreshOkDesc                     *prometheus.Desc
	updateCheckOkDesc                 *prometheus.Desc
	cacheAgeDesc                      *prometheus.Desc
	packageInfoDesc                   *prometheus.Desc
	updateInfoDesc                    *prometheus.Desc
	installedFilteredDesc             *prometheus.Desc
	updatesFilteredDesc               *prometheus.Desc
	aptUpgradesPendingDesc            *prometheus.Desc
	aptUpgradesHeldDesc               *prometheus.Desc
	aptAutoremovePendingDesc          *prometheus.Desc
	aptCacheTimestampDesc             *prometheus.Desc
	rebootRequiredDesc                *prometheus.Desc
	pacmanUpdatesPendingDesc          *prometheus.Desc
	pacmanUpdatesPendingFromCacheDesc *prometheus.Desc
	apkUpdatesPendingDesc             *prometheus.Desc
	yumUpgradesPendingDesc            *prometheus.Desc
	scrapeSuccessDesc                 *prometheus.Desc
	scrapeDurationDesc                *prometheus.Desc
}

func newCollector(cfg *exporterConfig, manager packageManager) *packageCollector {
	allowlist := readAllowlist(cfg.allowlistPath)
	pattern := compileOptionalPattern(cfg.packageRegex)
	installedPattern := pattern
	if strings.TrimSpace(cfg.installedPackageRegex) != "" {
		installedPattern = compileOptionalPattern(cfg.installedPackageRegex)
	}
	updatePattern := pattern
	if strings.TrimSpace(cfg.updatePackageRegex) != "" {
		updatePattern = compileOptionalPattern(cfg.updatePackageRegex)
	}

	return &packageCollector{
		cfg:                     cfg,
		manager:                 manager,
		allowlist:               allowlist,
		installedPackagePattern: installedPattern,
		updatePackagePattern:    updatePattern,
		installedTotalDesc: prometheus.NewDesc(
			"package_installed_total",
			"Total installed packages.",
			[]string{"manager"},
			nil,
		),
		updateTotalDesc: prometheus.NewDesc(
			"package_updates_total",
			"Total available updates.",
			[]string{"manager"},
			nil,
		),
		refreshTimeDesc: prometheus.NewDesc(
			"package_refresh_timestamp",
			"Last refresh timestamp (Unix seconds).",
			[]string{"manager"},
			nil,
		),
		refreshOkDesc: prometheus.NewDesc(
			"package_refresh_success",
			"Whether last refresh succeeded (1) or not (0).",
			[]string{"manager"},
			nil,
		),
		updateCheckOkDesc: prometheus.NewDesc(
			"package_update_check_success",
			"Whether last package update check succeeded (1) or not (0).",
			[]string{"manager"},
			nil,
		),
		cacheAgeDesc: prometheus.NewDesc(
			"package_cache_age_seconds",
			"Age of cached data in seconds.",
			[]string{"manager"},
			nil,
		),
		packageInfoDesc: prometheus.NewDesc(
			"package_installed_info",
			"Installed package info (1).",
			[]string{"manager", "package", "version", "arch"},
			nil,
		),
		updateInfoDesc: prometheus.NewDesc(
			"package_update_info",
			"Package update info (1).",
			[]string{"manager", "package", "installed", "available", "arch"},
			nil,
		),
		installedFilteredDesc: prometheus.NewDesc(
			"package_exporter_installed_filtered_count",
			"Installed packages dropped from package_installed_info by package filters or max-packages.",
			[]string{"manager"},
			nil,
		),
		updatesFilteredDesc: prometheus.NewDesc(
			"package_exporter_updates_filtered_count",
			"Update packages dropped from package_update_info by package filters or max-packages.",
			[]string{"manager"},
			nil,
		),
		aptUpgradesPendingDesc: prometheus.NewDesc(
			"apt_upgrades_pending",
			"Apt packages pending updates by origin.",
			[]string{"origin", "arch"},
			nil,
		),
		aptUpgradesHeldDesc: prometheus.NewDesc(
			"apt_upgrades_held",
			"Apt packages pending updates but held back.",
			[]string{"origin", "arch"},
			nil,
		),
		aptAutoremovePendingDesc: prometheus.NewDesc(
			"apt_autoremove_pending",
			"Apt packages pending autoremoval.",
			nil,
			nil,
		),
		aptCacheTimestampDesc: prometheus.NewDesc(
			"apt_package_cache_timestamp_seconds",
			"Apt update last run time.",
			nil,
			nil,
		),
		rebootRequiredDesc: prometheus.NewDesc(
			"node_reboot_required",
			"Node reboot is required for software updates.",
			nil,
			nil,
		),
		pacmanUpdatesPendingDesc: prometheus.NewDesc(
			"pacman_updates_pending",
			"Number of pending updates from pacman.",
			nil,
			nil,
		),
		pacmanUpdatesPendingFromCacheDesc: prometheus.NewDesc(
			"pacman_updates_pending_from_cache",
			"Whether pending pacman updates information is from cache.",
			nil,
			nil,
		),
		apkUpdatesPendingDesc: prometheus.NewDesc(
			"apk_updates_pending",
			"Number of pending updates from apk.",
			nil,
			nil,
		),
		yumUpgradesPendingDesc: prometheus.NewDesc(
			"yum_upgrades_pending",
			"Yum package pending updates by origin.",
			[]string{"origin"},
			nil,
		),
		scrapeSuccessDesc: prometheus.NewDesc(
			"package_exporter_scrape_success",
			"Whether the last scrape succeeded (1) or not (0).",
			nil,
			nil,
		),
		scrapeDurationDesc: prometheus.NewDesc(
			"package_exporter_scrape_duration_seconds",
			"Duration of the last scrape in seconds.",
			nil,
			nil,
		),
	}
}

func (c *packageCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.installedTotalDesc
	ch <- c.updateTotalDesc
	ch <- c.refreshTimeDesc
	ch <- c.refreshOkDesc
	ch <- c.updateCheckOkDesc
	ch <- c.cacheAgeDesc
	ch <- c.packageInfoDesc
	ch <- c.updateInfoDesc
	ch <- c.installedFilteredDesc
	ch <- c.updatesFilteredDesc
	ch <- c.aptUpgradesPendingDesc
	ch <- c.aptUpgradesHeldDesc
	ch <- c.aptAutoremovePendingDesc
	ch <- c.aptCacheTimestampDesc
	ch <- c.rebootRequiredDesc
	ch <- c.pacmanUpdatesPendingDesc
	ch <- c.pacmanUpdatesPendingFromCacheDesc
	ch <- c.apkUpdatesPendingDesc
	ch <- c.yumUpgradesPendingDesc
	ch <- c.scrapeSuccessDesc
	ch <- c.scrapeDurationDesc
}

func (c *packageCollector) Collect(ch chan<- prometheus.Metric) {
	start := time.Now()
	success := 1.0

	data, err := c.collectData()
	if err != nil {
		success = 0
		log.Printf("collect failed: %v", err)
	}

	managerName := c.manager.Name()
	ch <- prometheus.MustNewConstMetric(c.installedTotalDesc, prometheus.GaugeValue, float64(len(data.Installed)), managerName)
	ch <- prometheus.MustNewConstMetric(c.updateTotalDesc, prometheus.GaugeValue, float64(len(data.Updates)), managerName)

	refreshValue := float64(0)
	if data.RefreshAt > 0 {
		refreshValue = float64(data.RefreshAt)
	}
	ch <- prometheus.MustNewConstMetric(c.refreshTimeDesc, prometheus.GaugeValue, refreshValue, managerName)
	ch <- prometheus.MustNewConstMetric(c.refreshOkDesc, prometheus.GaugeValue, boolToFloat(data.RefreshOK), managerName)
	updateCheckOK := true
	if data.UpdateCheckOK != nil {
		updateCheckOK = *data.UpdateCheckOK
	}
	ch <- prometheus.MustNewConstMetric(c.updateCheckOkDesc, prometheus.GaugeValue, boolToFloat(updateCheckOK), managerName)

	cacheAge := float64(0)
	if data.GeneratedAt > 0 {
		cacheAge = float64(time.Now().Unix() - data.GeneratedAt)
	}
	ch <- prometheus.MustNewConstMetric(c.cacheAgeDesc, prometheus.GaugeValue, cacheAge, managerName)

	filteredInstalled, installedFilteredCount := c.filterPackages(data.Installed)
	filteredUpdates, updatesFilteredCount := c.filterUpdates(data.Updates)
	ch <- prometheus.MustNewConstMetric(c.installedFilteredDesc, prometheus.GaugeValue, float64(installedFilteredCount), managerName)
	ch <- prometheus.MustNewConstMetric(c.updatesFilteredDesc, prometheus.GaugeValue, float64(updatesFilteredCount), managerName)

	if c.cfg.perPackage {
		for _, info := range filteredInstalled {
			ch <- prometheus.MustNewConstMetric(c.packageInfoDesc, prometheus.GaugeValue, 1, managerName, info.Name, info.Version, info.Arch)
		}
	}

	if c.cfg.perPackageUpdates {
		for _, update := range filteredUpdates {
			ch <- prometheus.MustNewConstMetric(c.updateInfoDesc, prometheus.GaugeValue, 1, managerName, update.Name, update.Installed, update.Available, update.Arch)
		}
	}

	if data.Extras.Apt != nil {
		for _, item := range data.Extras.Apt.UpgradesPending {
			ch <- prometheus.MustNewConstMetric(c.aptUpgradesPendingDesc, prometheus.GaugeValue, float64(item.Count), item.Origin, item.Arch)
		}
		for _, item := range data.Extras.Apt.UpgradesHeld {
			ch <- prometheus.MustNewConstMetric(c.aptUpgradesHeldDesc, prometheus.GaugeValue, float64(item.Count), item.Origin, item.Arch)
		}
		ch <- prometheus.MustNewConstMetric(c.aptAutoremovePendingDesc, prometheus.GaugeValue, float64(data.Extras.Apt.AutoremovePending))
		if data.Extras.Apt.CacheTimestamp > 0 {
			ch <- prometheus.MustNewConstMetric(c.aptCacheTimestampDesc, prometheus.GaugeValue, float64(data.Extras.Apt.CacheTimestamp))
		}
		ch <- prometheus.MustNewConstMetric(c.rebootRequiredDesc, prometheus.GaugeValue, boolToFloat(data.Extras.Apt.RebootRequired))
	}

	if data.Extras.Rpm != nil {
		if len(data.Extras.Rpm.UpgradesPending) == 0 {
			ch <- prometheus.MustNewConstMetric(c.yumUpgradesPendingDesc, prometheus.GaugeValue, 0, "")
		} else {
			for _, item := range data.Extras.Rpm.UpgradesPending {
				ch <- prometheus.MustNewConstMetric(c.yumUpgradesPendingDesc, prometheus.GaugeValue, float64(item.Count), item.Origin)
			}
		}
		if data.Extras.Rpm.RebootRequired != nil {
			ch <- prometheus.MustNewConstMetric(c.rebootRequiredDesc, prometheus.GaugeValue, boolToFloat(*data.Extras.Rpm.RebootRequired))
		}
	}

	if data.Extras.Pacman != nil {
		ch <- prometheus.MustNewConstMetric(c.pacmanUpdatesPendingDesc, prometheus.GaugeValue, float64(data.Extras.Pacman.UpdatesPending))
		ch <- prometheus.MustNewConstMetric(c.pacmanUpdatesPendingFromCacheDesc, prometheus.GaugeValue, float64(data.Extras.Pacman.UpdatesPendingFromCache))
	}
	if data.Extras.Apk != nil {
		ch <- prometheus.MustNewConstMetric(c.apkUpdatesPendingDesc, prometheus.GaugeValue, float64(data.Extras.Apk.UpdatesPending))
	}

	ch <- prometheus.MustNewConstMetric(c.scrapeSuccessDesc, prometheus.GaugeValue, success)
	ch <- prometheus.MustNewConstMetric(c.scrapeDurationDesc, prometheus.GaugeValue, time.Since(start).Seconds())
}

func (c *packageCollector) collectData() (cacheData, error) {
	cachePath := filepath.Join(c.cfg.cacheDir, fmt.Sprintf("packages-%s.json", c.manager.Name()))
	now := time.Now().Unix()

	if data, ok := loadCache(cachePath, c.cfg.cacheTTL); ok {
		return data, nil
	}

	if err := ensureDir(c.cfg.cacheDir); err != nil {
		log.Printf("cache dir error: %v", err)
	}

	refreshAt := int64(0)
	refreshOK := true
	refreshErrMsg := ""

	if c.cfg.refreshInterval > 0 {
		lastRefresh := int64(0)
		if data, ok := loadCacheRaw(cachePath); ok {
			lastRefresh = data.RefreshAt
		}
		if lastRefresh == 0 || now-lastRefresh >= int64(c.cfg.refreshInterval.Seconds()) {
			ctx, cancel := context.WithTimeout(context.Background(), c.cfg.refreshTimeout)
			defer cancel()
			if err := c.manager.Refresh(ctx); err != nil {
				refreshOK = false
				refreshErrMsg = err.Error()
			} else {
				refreshAt = now
			}
		} else {
			refreshAt = lastRefresh
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.commandTimeout)
	defer cancel()
	installed, err := c.manager.Installed(ctx)
	if err != nil {
		return cacheData{}, err
	}

	installedMap := make(map[string]pkgInfo, len(installed))
	for _, info := range installed {
		installedMap[info.Name] = info
	}

	updateCheckOK := true
	updateCheckErrMsg := ""
	updates, err := c.manager.Updates(ctx, installedMap)
	if err != nil {
		updateCheckOK = false
		updateCheckErrMsg = err.Error()
		log.Printf("update check failed: %v", err)
	}

	var extras extraData
	if provider, ok := c.manager.(extraMetricsProvider); ok {
		managerExtras, err := provider.Extras(ctx, installedMap, updates)
		if err != nil {
			log.Printf("extra metrics failed: %v", err)
		} else {
			extras = managerExtras
		}
	}

	data := cacheData{
		GeneratedAt:      now,
		RefreshAt:        refreshAt,
		RefreshOK:        refreshOK,
		RefreshError:     refreshErrMsg,
		UpdateCheckOK:    &updateCheckOK,
		UpdateCheckError: updateCheckErrMsg,
		Manager:          c.manager.Name(),
		Installed:        installed,
		Updates:          updates,
		Extras:           extras,
	}

	if err := saveCache(cachePath, data); err != nil {
		log.Printf("cache write error: %v", err)
	}

	return data, nil
}

func (c *packageCollector) filterPackages(items []pkgInfo) ([]pkgInfo, int) {
	filtered := make([]pkgInfo, 0, len(items))
	for _, item := range items {
		if !c.allowed(item.Name, c.installedPackagePattern) {
			continue
		}
		filtered = append(filtered, item)
	}

	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	maxPackages := c.effectiveMaxPackages(c.cfg.installedMaxPackages)
	if maxPackages > 0 && len(filtered) > maxPackages {
		return filtered[:maxPackages], len(items) - maxPackages
	}

	return filtered, len(items) - len(filtered)
}

func (c *packageCollector) filterUpdates(items []pkgUpdate) ([]pkgUpdate, int) {
	filtered := make([]pkgUpdate, 0, len(items))
	for _, item := range items {
		if !c.allowed(item.Name, c.updatePackagePattern) {
			continue
		}
		filtered = append(filtered, item)
	}

	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	maxPackages := c.effectiveMaxPackages(c.cfg.updateMaxPackages)
	if maxPackages > 0 && len(filtered) > maxPackages {
		return filtered[:maxPackages], len(items) - maxPackages
	}

	return filtered, len(items) - len(filtered)
}

func (c *packageCollector) effectiveMaxPackages(specific int) int {
	if specific > 0 {
		return specific
	}
	return c.cfg.maxPackages
}

func (c *packageCollector) allowed(name string, pattern *regexp.Regexp) bool {
	if len(c.allowlist) > 0 {
		if _, ok := c.allowlist[name]; !ok {
			return false
		}
	}
	if pattern != nil && !pattern.MatchString(name) {
		return false
	}
	return true
}

func compileOptionalPattern(pattern string) *regexp.Regexp {
	if strings.TrimSpace(pattern) == "" {
		return nil
	}
	return regexp.MustCompile(pattern)
}

func readAllowlist(path string) map[string]struct{} {
	result := map[string]struct{}{}
	if strings.TrimSpace(path) == "" {
		return result
	}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("allowlist read error: %v", err)
		return result
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		result[line] = struct{}{}
	}
	return result
}

func parseDpkgStatus(data []byte) []pkgInfo {
	var list []pkgInfo
	var pkg pkgInfo
	status := ""

	flush := func() {
		if pkg.Name == "" {
			return
		}
		if strings.Contains(status, "install ok installed") {
			list = append(list, pkg)
		}
		pkg = pkgInfo{}
		status = ""
	}

	reader := bufio.NewScanner(strings.NewReader(string(data)))
	for reader.Scan() {
		line := reader.Text()
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "Package:") {
			pkg.Name = strings.TrimSpace(strings.TrimPrefix(line, "Package:"))
			continue
		}
		if strings.HasPrefix(line, "Version:") {
			pkg.Version = strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
			continue
		}
		if strings.HasPrefix(line, "Architecture:") {
			pkg.Arch = strings.TrimSpace(strings.TrimPrefix(line, "Architecture:"))
			continue
		}
		if strings.HasPrefix(line, "Status:") {
			status = strings.TrimSpace(strings.TrimPrefix(line, "Status:"))
			continue
		}
	}
	flush()

	return list
}

func parseAptUpgradable(output string, installed map[string]pkgInfo) []pkgUpdate {
	var updates []pkgUpdate
	scanner := bufio.NewScanner(strings.NewReader(output))
	re := regexp.MustCompile(`(?i)upgradable from:\s*([^\]]+)`)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Listing") || strings.HasPrefix(line, "WARNING") || strings.HasPrefix(line, "N:") || strings.HasPrefix(line, "E:") || strings.HasPrefix(line, "W:") {
			continue
		}
		fields := strings.Fields(line)
		if !looksLikeAptUpdateLine(fields) {
			continue
		}
		nameField := fields[0]
		name := strings.SplitN(nameField, "/", 2)[0]
		available := fields[1]

		arch := ""
		if len(fields) >= 3 && !strings.HasPrefix(fields[2], "[") {
			arch = fields[2]
		}

		installedVersion := ""
		if match := re.FindStringSubmatch(line); len(match) == 2 {
			installedVersion = match[1]
		} else if info, ok := installed[name]; ok {
			installedVersion = info.Version
		}

		updates = append(updates, pkgUpdate{
			Name:      name,
			Installed: installedVersion,
			Available: available,
			Arch:      arch,
		})
	}
	return updates
}

func looksLikeAptUpdateLine(fields []string) bool {
	if len(fields) < 2 {
		return false
	}
	if !strings.Contains(fields[0], "/") {
		return false
	}
	return true
}

func parseRpmInstalled(output string) []pkgInfo {
	var list []pkgInfo
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) < 3 {
			continue
		}
		list = append(list, pkgInfo{
			Name:    fields[0],
			Version: fields[1],
			Arch:    fields[2],
		})
	}
	return list
}

func parseRpmUpdates(output string, installed map[string]pkgInfo) []pkgUpdate {
	var updates []pkgUpdate
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Last metadata") || strings.HasPrefix(line, "Obsoleting") {
			break
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		nameArch := fields[0]
		available := fields[1]
		origin := ""
		if len(fields) >= 3 {
			origin = fields[2]
		}
		name := nameArch
		arch := ""
		if idx := strings.LastIndex(nameArch, "."); idx > 0 {
			name = nameArch[:idx]
			arch = nameArch[idx+1:]
		}
		installedVersion := ""
		if info, ok := installed[name]; ok {
			installedVersion = info.Version
			if arch == "" {
				arch = info.Arch
			}
		}
		updates = append(updates, pkgUpdate{
			Name:      name,
			Installed: installedVersion,
			Available: available,
			Arch:      arch,
			Origin:    origin,
		})
	}
	return updates
}

func rpmUpgradeCounts(updates []pkgUpdate) []originCount {
	counts := map[string]int{}
	for _, update := range updates {
		counts[update.Origin]++
	}
	return sortOriginCounts(counts)
}

func parsePacmanInstalled(output string) []pkgInfo {
	var list []pkgInfo
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) < 2 {
			fields = strings.Fields(scanner.Text())
		}
		if len(fields) < 2 {
			continue
		}
		info := pkgInfo{
			Name:    fields[0],
			Version: fields[1],
		}
		if len(fields) > 2 {
			info.Arch = fields[2]
		}
		list = append(list, info)
	}
	return list
}

func parsePacmanUpdates(output string, installed map[string]pkgInfo) []pkgUpdate {
	var updates []pkgUpdate
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "warning:") || strings.HasPrefix(line, "error:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		if strings.Contains(name, "/") {
			parts := strings.SplitN(name, "/", 2)
			name = parts[1]
		}

		installedVersion := ""
		available := ""
		for idx, field := range fields {
			if field == "->" && idx > 0 && idx+1 < len(fields) {
				installedVersion = fields[idx-1]
				available = fields[idx+1]
				break
			}
		}
		if available == "" {
			available = fields[1]
		}
		if installedVersion == "" {
			if info, ok := installed[name]; ok {
				installedVersion = info.Version
			}
		}

		updates = append(updates, pkgUpdate{
			Name:      name,
			Installed: installedVersion,
			Available: available,
			Arch:      "",
		})
	}
	return updates
}

func parseApkInstalled(output string) []pkgInfo {
	var list []pkgInfo
	var pkg pkgInfo

	flush := func() {
		if pkg.Name == "" {
			pkg = pkgInfo{}
			return
		}
		list = append(list, pkg)
		pkg = pkgInfo{}
	}

	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "P:") {
			pkg.Name = strings.TrimSpace(strings.TrimPrefix(line, "P:"))
			continue
		}
		if strings.HasPrefix(line, "V:") {
			pkg.Version = strings.TrimSpace(strings.TrimPrefix(line, "V:"))
			continue
		}
		if strings.HasPrefix(line, "A:") {
			pkg.Arch = strings.TrimSpace(strings.TrimPrefix(line, "A:"))
			continue
		}
	}
	flush()
	return list
}

func parseApkUpdates(output string, installed map[string]pkgInfo) []pkgUpdate {
	tokens := make(map[string]pkgInfo, len(installed))
	for _, info := range installed {
		if info.Name == "" || info.Version == "" {
			continue
		}
		tokens[info.Name+"-"+info.Version] = info
	}

	var updates []pkgUpdate
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "WARNING:") || strings.HasPrefix(line, "Installed:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "<" {
			continue
		}
		info, ok := tokens[fields[0]]
		if !ok {
			continue
		}
		updates = append(updates, pkgUpdate{
			Name:      info.Name,
			Installed: info.Version,
			Available: fields[2],
			Arch:      info.Arch,
		})
	}
	return updates
}

func apkVersionOutputHasError(output string) bool {
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "ERROR:") || strings.HasPrefix(line, "error:") {
			return true
		}
	}
	return false
}

func aptUpgradeCounts(ctx context.Context, aptGetPath string) ([]originArchCount, []originArchCount, error) {
	holds := aptHeldPackages(ctx)
	infos, err := aptUpgradeInfos(ctx, aptGetPath)
	if err != nil {
		return nil, nil, err
	}
	pendingCounts := map[string]int{}
	heldCounts := map[string]int{}
	for _, info := range infos {
		key := info.Origin + "\x00" + info.Arch
		if _, ok := holds[info.Name]; ok {
			heldCounts[key]++
		} else {
			pendingCounts[key]++
		}
	}
	return sortOriginArchCounts(pendingCounts), sortOriginArchCounts(heldCounts), nil
}

func aptUpgradeInfos(ctx context.Context, aptGetPath string) ([]aptUpgradeInfo, error) {
	cmd := exec.CommandContext(ctx, aptGetPath, "-s", "upgrade")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return parseAptUpgradeInfos(string(out)), nil
}

func aptHeldPackages(ctx context.Context) map[string]struct{} {
	holds := map[string]struct{}{}
	path, err := exec.LookPath("apt-mark")
	if err != nil {
		return holds
	}
	cmd := exec.CommandContext(ctx, path, "showhold")
	out, err := cmd.Output()
	if err != nil {
		return holds
	}
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		name := strings.TrimSpace(scanner.Text())
		if name == "" {
			continue
		}
		holds[name] = struct{}{}
	}
	return holds
}

type aptUpgradeInfo struct {
	Name   string
	Origin string
	Arch   string
}

func parseAptUpgradeInfos(output string) []aptUpgradeInfo {
	var infos []aptUpgradeInfo
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "Inst ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[1]
		start := strings.Index(line, "(")
		end := strings.LastIndex(line, ")")
		if start == -1 || end <= start+1 {
			continue
		}
		details := strings.TrimSpace(line[start+1 : end])
		arch := ""
		if open := strings.LastIndex(details, "["); open != -1 {
			if close := strings.LastIndex(details, "]"); close > open {
				arch = strings.TrimSpace(details[open+1 : close])
				details = strings.TrimSpace(details[:open])
			}
		}
		parts := strings.Fields(details)
		if len(parts) == 0 {
			continue
		}
		candidate := parts[0]
		origin := strings.TrimSpace(strings.TrimPrefix(details, candidate))
		infos = append(infos, aptUpgradeInfo{
			Name:   name,
			Origin: origin,
			Arch:   arch,
		})
	}
	return infos
}

func aptAutoremovePending(ctx context.Context, aptGetPath string) (int, error) {
	cmd := exec.CommandContext(ctx, aptGetPath, "-s", "autoremove")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return 0, err
	}
	return parseAptAutoremoveCount(string(out)), nil
}

func parseAptAutoremoveCount(output string) int {
	count := 0
	inList := false
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			if inList {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "The following packages will be REMOVED:") {
			inList = true
			remainder := strings.TrimSpace(strings.TrimPrefix(line, "The following packages will be REMOVED:"))
			if remainder != "" {
				count += len(strings.Fields(remainder))
			}
			continue
		}
		if inList {
			if strings.HasPrefix(line, "0 upgraded") || strings.HasPrefix(line, "The following") || strings.HasPrefix(line, "Summary") {
				break
			}
			count += len(strings.Fields(line))
		}
	}
	return count
}

func aptCacheTimestamp() int64 {
	if info, err := os.Stat("/var/lib/apt/periodic/update-success-stamp"); err == nil {
		return info.ModTime().Unix()
	}
	if info, err := os.Stat("/var/lib/apt/lists/partial"); err == nil {
		return info.ModTime().Unix()
	}
	return 0
}

func rpmCheckUpdateArgs() []string {
	return []string{"-q", "-C", "check-update"}
}

func rpmCheckUpdateOutput(ctx context.Context, checker string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, checker, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			if exitErr.ExitCode() != 100 {
				return "", fmt.Errorf("check-update failed: %w: %s", err, strings.TrimSpace(string(out)))
			}
		} else {
			return "", err
		}
	}
	return string(out), nil
}

func pacmanUpdatesOutput(ctx context.Context, pacmanPath string) (string, error) {
	cmd := exec.CommandContext(ctx, pacmanPath, "-Qu")
	out, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(out))
		if message == "" {
			return "", nil
		}
		return "", fmt.Errorf("pacman -Qu failed: %w: %s", err, message)
	}
	return string(out), nil
}

func needsRestarting(ctx context.Context) (bool, bool) {
	path, err := exec.LookPath("needs-restarting")
	if err != nil {
		return false, false
	}
	cmd := exec.CommandContext(ctx, path, "-r")
	err = cmd.Run()
	if err == nil {
		return false, true
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() != 0 {
		return true, true
	}
	return false, false
}

func sortOriginArchCounts(input map[string]int) []originArchCount {
	counts := make([]originArchCount, 0, len(input))
	for key, value := range input {
		parts := strings.SplitN(key, "\x00", 2)
		origin := parts[0]
		arch := ""
		if len(parts) == 2 {
			arch = parts[1]
		}
		counts = append(counts, originArchCount{Origin: origin, Arch: arch, Count: value})
	}
	sort.Slice(counts, func(i, j int) bool {
		if counts[i].Origin == counts[j].Origin {
			return counts[i].Arch < counts[j].Arch
		}
		return counts[i].Origin < counts[j].Origin
	})
	return counts
}

func sortOriginCounts(input map[string]int) []originCount {
	counts := make([]originCount, 0, len(input))
	for origin, value := range input {
		counts = append(counts, originCount{Origin: origin, Count: value})
	}
	sort.Slice(counts, func(i, j int) bool {
		return counts[i].Origin < counts[j].Origin
	})
	return counts
}

func ensureDir(path string) error {
	if path == "" {
		return errors.New("cache dir is empty")
	}
	return os.MkdirAll(path, 0750)
}

func loadCache(path string, ttl time.Duration) (cacheData, bool) {
	if path == "" {
		return cacheData{}, false
	}
	if ttl == 0 {
		return cacheData{}, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return cacheData{}, false
	}
	if ttl > 0 && time.Since(info.ModTime()) > ttl {
		return cacheData{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cacheData{}, false
	}
	var cache cacheData
	if err := json.Unmarshal(data, &cache); err != nil {
		return cacheData{}, false
	}
	return cache, true
}

func loadCacheRaw(path string) (cacheData, bool) {
	if path == "" {
		return cacheData{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cacheData{}, false
	}
	var cache cacheData
	if err := json.Unmarshal(data, &cache); err != nil {
		return cacheData{}, false
	}
	return cache, true
}

func saveCache(path string, data cacheData) error {
	if path == "" {
		return errors.New("cache path is empty")
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0600)
}

func boolToFloat(ok bool) float64 {
	if ok {
		return 1
	}
	return 0
}

func detectManager(name string) (packageManager, error) {
	if name == "" || name == "auto" {
		if exists("apt-get") && exists("apt") && fileExists("/var/lib/dpkg/status") {
			return &aptManager{
				aptGetPath: mustPath("apt-get"),
				aptPath:    mustPath("apt"),
				statusPath: "/var/lib/dpkg/status",
			}, nil
		}
		if exists("pacman") {
			return &pacmanManager{
				pacmanPath: mustPath("pacman"),
			}, nil
		}
		if exists("apk") && fileExists("/lib/apk/db/installed") {
			return &apkManager{
				apkPath:       mustPath("apk"),
				installedPath: "/lib/apk/db/installed",
			}, nil
		}
		if exists("dnf") && exists("rpm") {
			return &rpmManager{
				rpmPath: mustPath("rpm"),
				dnfPath: mustPath("dnf"),
			}, nil
		}
		if exists("yum") && exists("rpm") {
			return &rpmManager{
				rpmPath: mustPath("rpm"),
				yumPath: mustPath("yum"),
			}, nil
		}
		if exists("rpm") {
			return &rpmManager{
				rpmPath: mustPath("rpm"),
			}, nil
		}
		return nil, errors.New("no supported package manager found")
	}

	switch name {
	case "apt":
		if !exists("apt-get") || !exists("apt") {
			return nil, errors.New("apt not available")
		}
		return &aptManager{
			aptGetPath: mustPath("apt-get"),
			aptPath:    mustPath("apt"),
			statusPath: "/var/lib/dpkg/status",
		}, nil
	case "pacman":
		if !exists("pacman") {
			return nil, errors.New("pacman not available")
		}
		return &pacmanManager{
			pacmanPath: mustPath("pacman"),
		}, nil
	case "apk":
		if !exists("apk") || !fileExists("/lib/apk/db/installed") {
			return nil, errors.New("apk not available")
		}
		return &apkManager{
			apkPath:       mustPath("apk"),
			installedPath: "/lib/apk/db/installed",
		}, nil
	case "rpm", "dnf", "yum":
		if !exists("rpm") {
			return nil, errors.New("rpm not available")
		}
		manager := &rpmManager{
			rpmPath: mustPath("rpm"),
		}
		if name == "dnf" {
			manager.dnfPath = mustPath("dnf")
		} else if name == "yum" {
			manager.yumPath = mustPath("yum")
		} else {
			if exists("dnf") {
				manager.dnfPath = mustPath("dnf")
			} else if exists("yum") {
				manager.yumPath = mustPath("yum")
			}
		}
		return manager, nil
	default:
		return nil, fmt.Errorf("unsupported manager: %s", name)
	}
}

func exists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func mustPath(name string) string {
	path, _ := exec.LookPath(name)
	return path
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func rootHandler(name, metricsPath string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body>", name)
		fmt.Fprintf(w, "<h1>%s</h1>", name)
		fmt.Fprintf(w, "<p>Metrics: <a href=\"%s\">%s</a></p>", metricsPath, metricsPath)
		fmt.Fprintln(w, "</body></html>")
	}
}

func printVersion() {
	fmt.Printf("prometheus-package-exporter %s\n", version)
	fmt.Printf("commit: %s\n", commit)
	fmt.Printf("built: %s\n", date)
}

func main() {
	cfg := &exporterConfig{}
	showVersion := flag.Bool("version", false, "Print version information and exit.")
	flag.StringVar(&cfg.listenAddr, "listen-address", ":9120", "Address to listen on for /metrics.")
	flag.StringVar(&cfg.manager, "manager", "auto", "Package manager: auto, apt, pacman, apk, dnf, yum, rpm.")
	flag.StringVar(&cfg.cacheDir, "cache-dir", "/var/cache/prometheus-package-exporter", "Cache directory.")
	flag.DurationVar(&cfg.cacheTTL, "cache-ttl", 2*time.Minute, "Cache TTL for installed and update data.")
	flag.DurationVar(&cfg.refreshInterval, "refresh-interval", 0, "Repository refresh interval (0 disables).")
	flag.DurationVar(&cfg.refreshTimeout, "refresh-timeout", 2*time.Minute, "Timeout for repository refresh.")
	flag.DurationVar(&cfg.commandTimeout, "command-timeout", 15*time.Second, "Timeout for package commands.")
	flag.BoolVar(&cfg.perPackage, "per-package", false, "Expose per-package installed info.")
	flag.BoolVar(&cfg.perPackageUpdates, "per-package-updates", false, "Expose per-package update info.")
	flag.StringVar(&cfg.allowlistPath, "package-allowlist", "", "Path to allowlist file (one package per line).")
	flag.StringVar(&cfg.packageRegex, "package-regex", "", "Legacy regex filter for installed and update package names.")
	flag.StringVar(&cfg.installedPackageRegex, "installed-package-regex", "", "Regex filter for package_installed_info package names; overrides --package-regex for installed package metrics when set.")
	flag.StringVar(&cfg.updatePackageRegex, "update-package-regex", "", "Regex filter for package_update_info package names; overrides --package-regex for update package metrics when set.")
	flag.IntVar(&cfg.maxPackages, "max-packages", 0, "Limit number of per-package metrics (0 = no limit).")
	flag.IntVar(&cfg.installedMaxPackages, "installed-max-packages", 0, "Limit number of package_installed_info metrics; overrides --max-packages for installed package metrics when set.")
	flag.IntVar(&cfg.updateMaxPackages, "update-max-packages", 0, "Limit number of package_update_info metrics; overrides --max-packages for update package metrics when set.")
	flag.Parse()
	if *showVersion {
		printVersion()
		return
	}

	manager, err := detectManager(cfg.manager)
	if err != nil {
		log.Fatalf("manager detection failed: %v", err)
	}

	collector := newCollector(cfg, manager)
	prometheus.MustRegister(collector)

	http.HandleFunc("/", rootHandler("prometheus-package-exporter", "/metrics"))
	http.Handle("/metrics", promhttp.Handler())

	log.Printf("starting package exporter on %s (manager=%s)", cfg.listenAddr, manager.Name())
	log.Fatal(http.ListenAndServe(cfg.listenAddr, nil))
}
