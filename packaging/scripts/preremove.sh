#!/bin/sh

set -eu

service_name="prometheus-package-exporter"
action="${1:-}"

is_remove_action() {
    case "$action" in
        remove|purge|0|deinstall|uninstall)
            return 0
            ;;
        *)
            return 1
            ;;
    esac
}

if ! is_remove_action; then
    exit 0
fi

if command -v systemctl >/dev/null 2>&1; then
    systemctl stop "$service_name" >/dev/null 2>&1 || true
fi

if command -v rc-service >/dev/null 2>&1; then
    rc-service "$service_name" stop >/dev/null 2>&1 || true
fi
