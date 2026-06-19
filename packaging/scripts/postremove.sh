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

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
fi

if is_remove_action && command -v rc-update >/dev/null 2>&1; then
    rc-update del "$service_name" default >/dev/null 2>&1 || true
fi
