# prometheus-package-exporter

`prometheus-package-exporter` exports package inventory and pending-update metrics for Linux hosts.

It is designed to be safe for fleet-wide Prometheus scraping: by default it only reads local package-manager state and does not refresh repository metadata. If you want the exporter to refresh package-manager metadata itself, enable it explicitly with `--refresh-interval`.

## Features

- Counts installed packages and available updates.
- Optional per-package inventory metrics with package name, version and architecture labels.
- Optional per-package update metrics with installed and available versions.
- Read-only update checks by default.
- Optional package-manager metadata refresh on a configurable interval.
- Short-lived JSON cache to avoid running package commands on every scrape.
- Debian/Ubuntu APT support.
- Alpine APK support.
- Arch Linux pacman support.
- RHEL/Fedora/CentOS/Rocky/Alma RPM support through DNF/YUM/RPM.
- Systemd packages for Debian, RPM and Arch Linux systems.
- OpenRC package for Alpine.
- Example Grafana dashboard.

## Install

Download a package from the [latest GitHub Release](https://github.com/mlimarenko/prometheus-package-exporter/releases/latest) and install it with your system package manager.

Release assets are built for `linux/amd64` and `linux/arm64` and include Debian/RPM/Alpine/Arch packages plus raw binary tarballs.

Debian or Ubuntu:

```bash
sudo dpkg -i prometheus-package-exporter_*_amd64.deb
sudo systemctl status prometheus-package-exporter
```

Fedora, RHEL, CentOS, Rocky or AlmaLinux:

```bash
sudo dnf install ./prometheus-package-exporter-*.x86_64.rpm
sudo systemctl status prometheus-package-exporter
```

Alpine:

```bash
sudo apk add --allow-untrusted ./prometheus-package-exporter_*.apk
sudo rc-service prometheus-package-exporter status
```

Arch Linux:

```bash
sudo pacman -U ./prometheus-package-exporter-*.pkg.tar.zst
sudo systemctl status prometheus-package-exporter
```

The packaged service listens on `:9120` by default. Configure extra flags in the platform-specific defaults file:

- Debian/Ubuntu: `/etc/default/prometheus-package-exporter`
- RPM/Arch: `/etc/sysconfig/prometheus-package-exporter`
- Alpine: `/etc/conf.d/prometheus-package-exporter`

Example:

```sh
ARGS="--listen-address=:9120 --per-package-updates"
```

The packaged service runs as the dedicated `prometheus-package-exporter` user. The default listen address exposes metrics on all interfaces; firewall the port or set `--listen-address=127.0.0.1:9120` if only a local Prometheus agent should scrape it.

## Build From Source

```bash
go test ./...
go build -o prometheus-package-exporter .
./prometheus-package-exporter --version
./prometheus-package-exporter --listen-address=:9120
```

## Prometheus Scrape Config

```yaml
scrape_configs:
  - job_name: package-exporter
    scrape_interval: 1h
    static_configs:
      - targets:
          - host-a.example.net:9120
          - host-b.example.net:9120
```

Package inventory changes slowly, and per-package metrics can be high-cardinality. A 15 minute to 1 hour scrape interval is usually enough.

## Grafana Dashboard

An example dashboard is available at:

```text
examples/grafana/package-exporter-overview.json
```

Import it in Grafana with a Prometheus-compatible datasource. The dashboard uses only public exporter metrics and common `job` / `instance` labels.

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--listen-address` | `:9120` | HTTP listen address for `/metrics`. |
| `--manager` | `auto` | Package manager: `auto`, `apt`, `pacman`, `apk`, `dnf`, `yum`, `rpm`. |
| `--cache-dir` | `/var/cache/prometheus-package-exporter` | Directory for the exporter JSON cache. |
| `--cache-ttl` | `2m` | Cache TTL for installed-package and update data. `0` disables the cache. |
| `--refresh-interval` | `0` | Package-manager metadata refresh interval. `0` disables refresh. |
| `--refresh-timeout` | `2m` | Timeout for explicit metadata refresh commands. |
| `--command-timeout` | `15s` | Timeout for package inventory and update-check commands. |
| `--per-package` | `false` | Emit `package_installed_info` for installed packages. |
| `--per-package-updates` | `false` | Emit `package_update_info` for pending package updates. |
| `--package-allowlist` | empty | File with package names to keep in per-package metrics, one package per line. |
| `--package-regex` | empty | Legacy regex filter applied to installed and update package names. |
| `--installed-package-regex` | empty | Regex filter only for `package_installed_info`; overrides `--package-regex` for installed metrics. |
| `--update-package-regex` | empty | Regex filter only for `package_update_info`; overrides `--package-regex` for update metrics. |
| `--max-packages` | `0` | Legacy limit for per-package metrics. `0` means unlimited. |
| `--installed-max-packages` | `0` | Limit for `package_installed_info`; overrides `--max-packages` for installed metrics. |
| `--update-max-packages` | `0` | Limit for `package_update_info`; overrides `--max-packages` for update metrics. |
| `--version` | `false` | Print version information and exit. |

## Package Manager Behavior

The exporter has two separate concepts:

- Update check: read local package-manager state and report available updates.
- Metadata refresh: update the package-manager repository metadata cache.

Metadata refresh is disabled by default. Set `--refresh-interval=4h` or another duration if you want the exporter to run refresh commands itself.

Packaged services run without root privileges. Most default read-only checks work as an unprivileged user. Explicit metadata refresh commands usually require root permissions, so if you enable `--refresh-interval` you may need to adjust the service user, sudo policy, or package-manager permissions for your environment.

| Manager | Installed packages | Pending updates by default | Metadata refresh when `--refresh-interval` is set | Notes |
| --- | --- | --- | --- | --- |
| APT | Reads `/var/lib/dpkg/status`. | `apt list --upgradable`. | `apt-get update -y`. | Extra metrics use simulated `apt-get -s upgrade`, `apt-mark showhold`, and `/run/reboot-required`. |
| APK | Reads `/lib/apk/db/installed`. | `apk version -l '<'`. | `apk update`. | Warnings from cache-only APK output are tolerated. |
| pacman | `pacman -Q`. | `pacman -Qu`. | `pacman -Sy`. | The exporter does not call `checkupdates` by default. |
| DNF/YUM/RPM | `rpm -qa`. | `dnf -q -C check-update` or `yum -q -C check-update`. | `dnf -q makecache` or `yum -q makecache`. | Cache-only update-check failures are reported through `package_update_check_success=0` without failing the whole scrape. |

## Metrics

Core metrics:

| Metric | Labels | Description |
| --- | --- | --- |
| `package_installed_total` | `manager` | Number of installed packages. |
| `package_updates_total` | `manager` | Number of available package updates. |
| `package_refresh_timestamp` | `manager` | Unix timestamp of the last successful metadata refresh done by the exporter. `0` if refresh is disabled or never succeeded. |
| `package_refresh_success` | `manager` | Whether the last explicit metadata refresh succeeded. |
| `package_update_check_success` | `manager` | Whether the last package update check succeeded. |
| `package_cache_age_seconds` | `manager` | Age of the exporter JSON cache entry. |
| `package_exporter_installed_filtered_count` | `manager` | Installed packages omitted from `package_installed_info` by filters or limits. |
| `package_exporter_updates_filtered_count` | `manager` | Update packages omitted from `package_update_info` by filters or limits. |
| `package_exporter_scrape_success` | none | Whether package inventory collection succeeded. |
| `package_exporter_scrape_duration_seconds` | none | Duration of the collection phase. |

Optional per-package metrics:

| Metric | Labels | Description |
| --- | --- | --- |
| `package_installed_info` | `manager`, `package`, `version`, `arch` | Installed package inventory. Enabled with `--per-package`. |
| `package_update_info` | `manager`, `package`, `installed`, `available`, `arch` | Pending package update inventory. Enabled with `--per-package-updates`. |

APT extra metrics:

| Metric | Labels | Description |
| --- | --- | --- |
| `apt_upgrades_pending` | `origin`, `arch` | Pending APT upgrades by origin and architecture. |
| `apt_upgrades_held` | `origin`, `arch` | Pending APT upgrades held back. |
| `apt_autoremove_pending` | none | Packages pending autoremoval. |
| `apt_package_cache_timestamp_seconds` | none | Best-effort timestamp of the local APT cache. |
| `node_reboot_required` | none | `1` if `/run/reboot-required` exists. |

RPM extra metrics:

| Metric | Labels | Description |
| --- | --- | --- |
| `yum_upgrades_pending` | `origin` | Pending RPM updates by repository/origin. |
| `node_reboot_required` | none | Best-effort reboot-required signal from `needs-restarting -r`, when available. |

pacman and APK extra metrics:

| Metric | Labels | Description |
| --- | --- | --- |
| `pacman_updates_pending` | none | Number of pending pacman updates. |
| `pacman_updates_pending_from_cache` | none | Always `1`; pacman update checks use local sync databases by default. |
| `apk_updates_pending` | none | Number of pending APK updates. |

## Cardinality Notes

`package_installed_info` includes package versions. On a large fleet this can create many time series:

```text
hosts * installed_packages_per_host * versions_per_package
```

Recommended defaults for large fleets:

- Enable `--per-package-updates` if you need detailed pending-update inventory.
- Keep `--per-package` disabled unless you really need full installed-package inventory.
- If you enable `--per-package`, use `--installed-package-regex`, `--installed-max-packages`, or `--package-allowlist`.
- Use a longer scrape interval, for example `1h`.

## Packaging

GitHub Actions builds release artifacts for Linux `amd64` and `arm64`:

- `.deb` for Debian and Ubuntu.
- `.rpm` for Fedora, RHEL, CentOS, Rocky and AlmaLinux.
- `.apk` for Alpine.
- `.pkg.tar.zst` for Arch Linux.
- Raw `.tar.gz` binary archive.

Packages install a service and start it automatically when the host has systemd or OpenRC available.

## Development

```bash
go test ./...
CGO_ENABLED=0 go build -trimpath -o build/prometheus-package-exporter .
```

Package smoke tests are in `scripts/package-smoke.sh` and expect locally built package artifacts in `dist/packages`.

## License

Apache License 2.0. See `LICENSE`.
