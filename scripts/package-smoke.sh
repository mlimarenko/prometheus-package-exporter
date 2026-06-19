#!/usr/bin/env bash

set -euo pipefail

package_dir="${1:-dist/packages}"
platform="${2:-linux/amd64}"

pick_one() {
  local pattern="$1"
  local matches=("$package_dir"/$pattern)
  if [[ ! -e "${matches[0]}" ]]; then
    echo "missing package matching $pattern in $package_dir" >&2
    exit 1
  fi
  printf '%s\n' "${matches[0]}"
}

deb_pkg="$(basename "$(pick_one '*.deb')")"
rpm_pkg="$(basename "$(pick_one '*.rpm')")"
apk_pkg="$(basename "$(pick_one '*.apk')")"
arch_pkg="$(basename "$(pick_one '*.pkg.tar.*')")"

run_smoke() {
  local image="$1"
  local manager="$2"
  local install_cmd="$3"
  local container=""
  local metrics=""

  container="$({
    docker run -d --platform "$platform" -v "$PWD/$package_dir:/packages:ro" "$image" \
      sh -c "$install_cmd && id prometheus-package-exporter && test -d /var/cache/prometheus-package-exporter && prometheus-package-exporter --manager=$manager --listen-address=:9120"
  })"

  for _ in $(seq 1 120); do
    if metrics="$(docker run --rm --platform "$platform" --network "container:$container" curlimages/curl:8.17.0 -fsS http://127.0.0.1:9120/metrics 2>/dev/null)"; then
      break
    fi
    sleep 1
  done

  if [ -z "$metrics" ]; then
    echo "failed to scrape metrics from $image" >&2
    docker logs "$container" 2>/dev/null || true
    docker rm -f "$container" >/dev/null 2>&1 || true
    exit 1
  fi

  docker rm -f "$container" >/dev/null 2>&1 || true

  printf '%s\n' "$metrics" | grep -q '^package_exporter_scrape_success 1$'
  printf '%s\n' "$metrics" | grep -q '^package_installed_total{manager="'
  printf '%s\n' "$metrics" | grep -q '^package_update_check_success{manager="'
}

docker run --rm --platform "$platform" -v "$PWD/$package_dir:/packages:ro" debian:bookworm-slim \
  sh -c "dpkg -i /packages/$deb_pkg && id prometheus-package-exporter && test -d /var/cache/prometheus-package-exporter && prometheus-package-exporter --version"
run_smoke debian:bookworm-slim apt "dpkg -i /packages/$deb_pkg"

docker run --rm --platform "$platform" -v "$PWD/$package_dir:/packages:ro" fedora:latest \
  sh -c "rpm -Uvh /packages/$rpm_pkg && id prometheus-package-exporter && test -d /var/cache/prometheus-package-exporter && prometheus-package-exporter --version"
run_smoke fedora:latest dnf "rpm -Uvh /packages/$rpm_pkg"

docker run --rm --platform "$platform" -v "$PWD/$package_dir:/packages:ro" alpine:latest \
  sh -c "apk add --allow-untrusted /packages/$apk_pkg && id prometheus-package-exporter && test -d /var/cache/prometheus-package-exporter && prometheus-package-exporter --version"
run_smoke alpine:latest apk "apk add --allow-untrusted /packages/$apk_pkg"

if [[ "$platform" == "linux/amd64" ]]; then
  docker run --rm --platform "$platform" -v "$PWD/$package_dir:/packages:ro" archlinux:latest \
    sh -c "pacman -U --noconfirm /packages/$arch_pkg && id prometheus-package-exporter && test -d /var/cache/prometheus-package-exporter && prometheus-package-exporter --version"
  run_smoke archlinux:latest pacman "pacman -U --noconfirm /packages/$arch_pkg"
else
  echo "skipping Arch Linux smoke test for $platform because archlinux:latest is linux/amd64-only"
fi
