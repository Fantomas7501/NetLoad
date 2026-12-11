#!/usr/bin/env bash
set -euo pipefail

PREFIX="/usr/local"
PURGE=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix) PREFIX="$2"; shift 2 ;;
    --purge)  PURGE=1; shift ;;
    -h|--help)
      echo "Usage: sudo ./uninstall.sh [--prefix /usr/local] [--purge]"
      exit 0
      ;;
    *) echo "Unknown option: $1" >&2; exit 1 ;;
  esac
done

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Error: please run uninstall.sh as root (e.g. sudo ./uninstall.sh)" >&2
  exit 1
fi

if [[ -d /run/systemd/system ]] && command -v systemctl >/dev/null 2>&1; then
  systemctl stop netload.service 2>/dev/null || true
  systemctl disable netload.service 2>/dev/null || true
  rm -f /etc/systemd/system/netload.service
  systemctl daemon-reload 2>/dev/null || true
fi

rm -f "${PREFIX}/bin/netload"

if [[ "${PURGE}" -eq 1 ]]; then
  rm -rf /etc/netload /var/lib/netload
  echo "NetLoad binary, service, configuration, and historical database purged."
else
  echo "NetLoad binary and service removed."
  echo "Configuration (/etc/netload) and database (/var/lib/netload) were kept. Re-run with --purge to delete them."
fi
