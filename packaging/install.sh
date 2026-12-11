#!/usr/bin/env bash
set -euo pipefail

PREFIX="/usr/local"
CONFIG_DIR="/etc/netload"
SYSTEMD_DIR="/etc/systemd/system"
ENABLE_SERVICE=0
INSTALL_SYSTEMD=1
DRY_RUN=0

usage() {
  cat <<EOF
Usage: sudo ./install.sh [options]

Options:
  --prefix DIR       Install binary into DIR/bin (default: /usr/local)
  --enable           Enable and start netload.service immediately
  --no-systemd       Skip installing the systemd unit file
  --dry-run          Print actions without modifying the system
  -h, --help         Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)      PREFIX="$2"; shift 2 ;;
    --enable)      ENABLE_SERVICE=1; shift ;;
    --no-systemd)  INSTALL_SYSTEMD=0; shift ;;
    --dry-run)     DRY_RUN=1; shift ;;
    -h|--help)     usage; exit 0 ;;
    *)             echo "Unknown option: $1" >&2; usage; exit 1 ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_SRC="${SCRIPT_DIR}/netload"
BIN_DST="${PREFIX}/bin/netload"
CFG_SRC="${SCRIPT_DIR}/netload.json"
CFG_DST="${CONFIG_DIR}/netload.json"
SVC_SRC="${SCRIPT_DIR}/netload.service"
SVC_DST="${SYSTEMD_DIR}/netload.service"

if [[ ! -x "${BIN_SRC}" ]]; then
  echo "Error: netload binary not found next to install.sh (${BIN_SRC})" >&2
  exit 1
fi

if [[ "${DRY_RUN}" -eq 0 && "$(id -u)" -ne 0 ]]; then
  echo "Error: please run install.sh as root (e.g. sudo ./install.sh)" >&2
  exit 1
fi

run() {
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    echo "[dry-run] $*"
  else
    "$@"
  fi
}

echo "Installing NetLoad to ${BIN_DST}..."
run install -Dm755 "${BIN_SRC}" "${BIN_DST}"

if command -v setcap >/dev/null 2>&1; then
  run setcap cap_net_raw,cap_net_admin=eip "${BIN_DST}"
else
  echo "Warning: 'setcap' not found (install libcap2-bin / libcap) — systemd ambient capabilities will still apply."
fi

if [[ ! -f "${CFG_DST}" ]]; then
  echo "Installing default configuration to ${CFG_DST}..."
  run install -Dm644 "${CFG_SRC}" "${CFG_DST}"
else
  echo "Preserving existing configuration at ${CFG_DST}."
fi

if [[ "${INSTALL_SYSTEMD}" -eq 1 && -d /run/systemd/system ]]; then
  echo "Installing systemd service to ${SVC_DST}..."
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    echo "[dry-run] render ${SVC_SRC} -> ${SVC_DST} (ExecStart=${BIN_DST})"
  else
    sed "s|/usr/local/bin/netload|${BIN_DST}|g; s|/usr/bin/netload|${BIN_DST}|g" "${SVC_SRC}" > "${SVC_DST}"
    chmod 644 "${SVC_DST}"
  fi
  run systemctl daemon-reload
  if [[ "${ENABLE_SERVICE}" -eq 1 ]]; then
    run systemctl enable --now netload.service
  fi
fi

echo
echo "NetLoad installation complete."
echo "  Binary : ${BIN_DST}"
echo "  Config : ${CFG_DST}"
if [[ "${INSTALL_SYSTEMD}" -eq 1 && -d /run/systemd/system ]]; then
  if [[ "${ENABLE_SERVICE}" -eq 1 ]]; then
    echo "  Status : systemctl status netload"
  else
    echo "  Start  : sudo systemctl enable --now netload"
  fi
fi
echo "  Demo   : ${BIN_DST} --demo --listen 127.0.0.1:8080"
