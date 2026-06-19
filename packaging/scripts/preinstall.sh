#!/bin/sh

set -eu

service_name="prometheus-package-exporter"
service_user="prometheus-package-exporter"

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

if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet "$service_name" 2>/dev/null; then
    systemctl stop "$service_name" 2>/dev/null || true
fi

if command -v rc-service >/dev/null 2>&1 && rc-service "$service_name" status >/dev/null 2>&1; then
    rc-service "$service_name" stop >/dev/null 2>&1 || true
fi
