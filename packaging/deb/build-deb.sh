#!/usr/bin/env bash
set -euo pipefail

# Build a .deb package for brutald (works natively or cross-arch for static Go binaries).
#
# Required environment variables:
#   BINARY   Path to the compiled brutald binary for the target architecture
#   VERSION  Upstream version string (without leading 'v', e.g. 1.0.0 or 1.0.0-rc.1)
#   ARCH     Debian architecture (amd64 or arm64)
#   OUT_DIR  Output directory for the generated .deb file
#
# Optional environment variables:
#   DISTRO_TAG  Optional distro suffix (e.g. deb13); omit for a universal static .deb
#   SRC_DIR     Repository root directory (defaults to current working directory)
#   VERIFY      Set to 1 to install and smoke-test the built .deb in-place

: "${BINARY:?BINARY must be set}"
: "${VERSION:?VERSION must be set}"
: "${ARCH:?ARCH must be set}"
: "${OUT_DIR:?OUT_DIR must be set}"

DISTRO_TAG="${DISTRO_TAG:-}"
SRC_DIR="${SRC_DIR:-$(pwd)}"
VERIFY="${VERIFY:-0}"

# Convert semver pre-release separator '-' to Debian '~' so 1.0.0 > 1.0.0~rc.1.
if [[ "${VERSION}" == *-* ]]; then
  DEB_UPSTREAM="${VERSION%%-*}~${VERSION#*-}"
  DEB_UPSTREAM="${DEB_UPSTREAM//-/.}"
else
  DEB_UPSTREAM="${VERSION}"
fi

if [ -n "${DISTRO_TAG}" ]; then
  DEB_VERSION="${DEB_UPSTREAM}-1~${DISTRO_TAG}"
else
  DEB_VERSION="${DEB_UPSTREAM}-1"
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

PKG_ROOT="${WORK_DIR}/brutald_${DEB_VERSION}_${ARCH}"
mkdir -p \
  "${PKG_ROOT}/DEBIAN" \
  "${PKG_ROOT}/usr/bin" \
  "${PKG_ROOT}/usr/lib/systemd/system" \
  "${PKG_ROOT}/etc/brutald" \
  "${PKG_ROOT}/usr/share/doc/brutald" \
  "${PKG_ROOT}/var/lib/brutald"

chmod 0750 "${PKG_ROOT}/var/lib/brutald"

install -m 0755 "${BINARY}" "${PKG_ROOT}/usr/bin/brutald"
sed 's|ExecStart=/usr/local/bin/brutald|ExecStart=/usr/bin/brutald|g' \
  "${SRC_DIR}/deploy/brutald.service" > "${PKG_ROOT}/usr/lib/systemd/system/brutald.service"
chmod 0644 "${PKG_ROOT}/usr/lib/systemd/system/brutald.service"

install -m 0644 "${SRC_DIR}/deploy/config.toml" "${PKG_ROOT}/etc/brutald/config.toml"
install -m 0644 "${SRC_DIR}/LICENSE" "${PKG_ROOT}/usr/share/doc/brutald/copyright"

INSTALLED_SIZE="$(du -sk "${PKG_ROOT}/usr" "${PKG_ROOT}/etc" "${PKG_ROOT}/var" | awk '{s+=$1} END {print s}')"

cat > "${PKG_ROOT}/DEBIAN/control" <<EOF
Package: brutald
Version: ${DEB_VERSION}
Architecture: ${ARCH}
Maintainer: ibrother <ibrother@users.noreply.github.com>
Section: net
Priority: optional
Installed-Size: ${INSTALLED_SIZE}
Recommends: systemd
Homepage: https://github.com/ibrother/brutald
Description: Dynamic tcp-brutal rule daemon for sing-box and Xray
 brutald connects to sing-box (1.14+ native API) and/or Xray (StatsService)
 gRPC APIs to observe authenticated client public IP addresses and dynamically
 manages tcp-brutal kernel pacing rules and congestion-control routes.
EOF

cat > "${PKG_ROOT}/DEBIAN/conffiles" <<'EOF'
/etc/brutald/config.toml
EOF

cat > "${PKG_ROOT}/DEBIAN/postinst" <<'EOF'
#!/bin/sh
set -e

case "$1" in
  configure)
    mkdir -p /var/lib/brutald
    chmod 0750 /var/lib/brutald

    if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
      systemctl daemon-reload >/dev/null 2>&1 || true
      if [ -n "${2:-}" ]; then
        systemctl try-restart brutald.service >/dev/null 2>&1 || true
      fi
    fi

    if [ -z "${2:-}" ]; then
      cat <<'MSG'
brutald installed.
Next steps:
  1. Ensure the tcp_brutal kernel module is loaded (/proc/net/tcp_brutal/rules).
  2. Edit /etc/brutald/config.toml as needed.
  3. Enable and start the service:
       sudo systemctl enable --now brutald.service
MSG
    fi
    ;;
esac

exit 0
EOF

cat > "${PKG_ROOT}/DEBIAN/prerm" <<'EOF'
#!/bin/sh
set -e

case "$1" in
  remove|deconfigure)
    if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
      systemctl stop brutald.service >/dev/null 2>&1 || true
      systemctl disable brutald.service >/dev/null 2>&1 || true
    fi
    ;;
esac

exit 0
EOF

cat > "${PKG_ROOT}/DEBIAN/postrm" <<'EOF'
#!/bin/sh
set -e

if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi

if [ "$1" = "purge" ]; then
  rm -rf /var/lib/brutald
  rmdir --ignore-fail-on-non-empty /etc/brutald 2>/dev/null || true
fi

exit 0
EOF

chmod 0755 \
  "${PKG_ROOT}/DEBIAN/postinst" \
  "${PKG_ROOT}/DEBIAN/prerm" \
  "${PKG_ROOT}/DEBIAN/postrm"

mkdir -p "${OUT_DIR}"
OUT_DEB="${OUT_DIR}/brutald_${DEB_VERSION}_${ARCH}.deb"
dpkg-deb --build --root-owner-group "${PKG_ROOT}" "${OUT_DEB}"

echo "Built: ${OUT_DEB}"
dpkg-deb --info "${OUT_DEB}"
dpkg-deb --contents "${OUT_DEB}"

if [ "${VERIFY}" = "1" ]; then
  echo "Verifying installation of ${OUT_DEB}..."
  dpkg -i "${OUT_DEB}"
  /usr/bin/brutald version | grep -F "${VERSION}"
  test -f /etc/brutald/config.toml
  grep -q 'ExecStart=/usr/bin/brutald' /usr/lib/systemd/system/brutald.service
  test -d /var/lib/brutald
  dpkg --purge brutald
  echo "Verification passed for ${OUT_DEB}"
fi
