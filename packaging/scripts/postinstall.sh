#!/bin/sh

set -eu

service_name="prometheus-package-exporter"
service_user="prometheus-package-exporter"
cache_dir="/var/cache/prometheus-package-exporter"

ensure_user() {
    if id -u "$service_user" >/dev/null 2>&1; then
        return 0
    fi

    if command -v groupadd >/dev/null 2>&1; then
        groupadd --system "$service_user" >/dev/null 2>&1 || true
    elif command -v addgroup >/dev/null 2>&1; then
        addgroup -S "$service_user" >/dev/null 2>&1 || true
    fi

    if command -v useradd >/dev/null 2>&1; then
        useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --gid "$service_user" "$service_user" >/dev/null 2>&1 \
            || useradd --system --no-create-home --home-dir /nonexistent --shell /sbin/nologin --gid "$service_user" "$service_user" >/dev/null 2>&1 \
            || true
    elif command -v adduser >/dev/null 2>&1; then
        adduser -S -D -H -h /nonexistent -s /sbin/nologin -G "$service_user" "$service_user" >/dev/null 2>&1 || true
    fi
}

ensure_user
install -d -m 0750 "$cache_dir" >/dev/null 2>&1 || mkdir -p "$cache_dir"
chown "$service_user:$service_user" "$cache_dir" >/dev/null 2>&1 || true

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    systemctl enable "$service_name" >/dev/null 2>&1 || true
    systemctl restart "$service_name" >/dev/null 2>&1 || systemctl start "$service_name" >/dev/null 2>&1 || true
fi

if command -v rc-update >/dev/null 2>&1 && command -v rc-service >/dev/null 2>&1; then
    rc-update add "$service_name" default >/dev/null 2>&1 || true
    rc-service "$service_name" restart >/dev/null 2>&1 || rc-service "$service_name" start >/dev/null 2>&1 || true
fi
