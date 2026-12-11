#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"
VERSION="${VERSION:-1.0.0}"
BUILD_TARGET="${1:-all}" # all | deb | tarball

GOARCH="${GOARCH:-$(go env GOARCH)}"
case "${GOARCH}" in
  amd64) DEB_ARCH="amd64" ;;
  arm64) DEB_ARCH="arm64" ;;
  arm)   DEB_ARCH="armhf" ;;
  386)   DEB_ARCH="i386" ;;
  *)     DEB_ARCH="${GOARCH}" ;;
esac

COMMIT="$(git -C "${ROOT_DIR}" rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

mkdir -p "${DIST_DIR}"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

echo "==> Building netload v${VERSION} (${GOARCH}, commit=${COMMIT})"
BIN_PATH="${WORK_DIR}/netload"
(
  cd "${ROOT_DIR}"
  CGO_ENABLED=1 GOARCH="${GOARCH}" go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
    -o "${BIN_PATH}" \
    ./cmd/netload
)

# Generate default package config using 'auto' interface detection for zero-config startup
DEFAULT_CFG="${WORK_DIR}/netload.json"
sed 's/"interfaces": \["eth0"\]/"interfaces": ["auto"]/' \
  "${ROOT_DIR}/deploy/netload.example.json" > "${DEFAULT_CFG}"

build_deb() {
  if ! command -v dpkg-deb >/dev/null 2>&1; then
    echo "Error: dpkg-deb not found; cannot build .deb package" >&2
    exit 1
  fi

  local pkg_root="${WORK_DIR}/deb"
  local deb_out="${DIST_DIR}/netload_${VERSION}_${DEB_ARCH}.deb"

  mkdir -p \
    "${pkg_root}/DEBIAN" \
    "${pkg_root}/usr/bin" \
    "${pkg_root}/etc/netload" \
    "${pkg_root}/lib/systemd/system" \
    "${pkg_root}/usr/share/doc/netload"

  install -m 755 "${BIN_PATH}" "${pkg_root}/usr/bin/netload"
  install -m 644 "${DEFAULT_CFG}" "${pkg_root}/etc/netload/netload.json"
  install -m 644 "${ROOT_DIR}/packaging/deb/netload.service" "${pkg_root}/lib/systemd/system/netload.service"
  install -m 644 "${ROOT_DIR}/README.md" "${pkg_root}/usr/share/doc/netload/README.md"

  install -m 755 "${ROOT_DIR}/packaging/deb/postinst" "${pkg_root}/DEBIAN/postinst"
  install -m 755 "${ROOT_DIR}/packaging/deb/prerm" "${pkg_root}/DEBIAN/prerm"
  install -m 755 "${ROOT_DIR}/packaging/deb/postrm" "${pkg_root}/DEBIAN/postrm"

  printf '/etc/netload/netload.json\n' > "${pkg_root}/DEBIAN/conffiles"
  chmod 644 "${pkg_root}/DEBIAN/conffiles"

  local installed_kb
  installed_kb="$(du -sk "${pkg_root}/usr" "${pkg_root}/etc" "${pkg_root}/lib" | awk '{s+=$1} END {print s}')"

  cat > "${pkg_root}/DEBIAN/control" <<EOF
Package: netload
Version: ${VERSION}
Section: net
Priority: optional
Architecture: ${DEB_ARCH}
Depends: libsqlite3-0, libcap2-bin
Installed-Size: ${installed_kb}
Maintainer: Fantomas7501 <noreply@github.com>
Homepage: https://github.com/Fantomas7501/NetLoad
Description: Linux VLAN and Internet activity monitor with Web GUI
 NetLoad monitors local Linux network interfaces (including 802.1Q / QinQ
 hardware-offloaded VLANs and VLAN sub-interfaces), separates Internet
 upload and download activity from local LAN traffic, records historical
 per-device SQLite traces, and serves an interactive graphical Web GUI.
EOF
  chmod 644 "${pkg_root}/DEBIAN/control"

  echo "==> Building Debian package: ${deb_out}"
  dpkg-deb --root-owner-group --build "${pkg_root}" "${deb_out}"
}

build_tarball() {
  local stage_name="netload-${VERSION}-linux-${GOARCH}"
  local stage_dir="${WORK_DIR}/${stage_name}"
  local tar_out="${DIST_DIR}/${stage_name}.tar.gz"

  mkdir -p "${stage_dir}"
  install -m 755 "${BIN_PATH}" "${stage_dir}/netload"
  install -m 755 "${ROOT_DIR}/packaging/install.sh" "${stage_dir}/install.sh"
  install -m 755 "${ROOT_DIR}/packaging/uninstall.sh" "${stage_dir}/uninstall.sh"
  install -m 644 "${DEFAULT_CFG}" "${stage_dir}/netload.json"
  install -m 644 "${ROOT_DIR}/deploy/netload.service" "${stage_dir}/netload.service"
  install -m 644 "${ROOT_DIR}/README.md" "${stage_dir}/README.md"

  echo "==> Building Linux tarball installer: ${tar_out}"
  tar -C "${WORK_DIR}" --owner=0 --group=0 -czf "${tar_out}" "${stage_name}"
}

case "${BUILD_TARGET}" in
  all)
    build_deb
    build_tarball
    ;;
  deb)
    build_deb
    ;;
  tarball)
    build_tarball
    ;;
  *)
    echo "Unknown build target: ${BUILD_TARGET} (expected all, deb, or tarball)" >&2
    exit 1
    ;;
esac

(
  cd "${DIST_DIR}"
  rm -f SHA256SUMS
  sha256sum netload* > SHA256SUMS
)

echo "==> Packaging complete. Artifacts in ${DIST_DIR}:"
ls -lh "${DIST_DIR}"
