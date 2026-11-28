#!/usr/bin/env bash
set -euo pipefail

# Build an .rpm package for brutald inside the fedora:latest container.
# Supports both native and cross-arch builds via TARGET_ARCH (x86_64 or aarch64).
#
# Required environment variables:
#   BINARY       Path to the compiled brutald binary for TARGET_ARCH
#   VERSION      Upstream version string (without leading 'v', e.g. 1.0.0 or 1.0.0-rc.1)
#   OUT_DIR      Output root directory; writes <OUT_DIR>/<fcver>/<TARGET_ARCH>/brutald-*.rpm
#
# Optional environment variables:
#   TARGET_ARCH  RPM target architecture (x86_64 or aarch64; defaults to uname -m)
#   SRC_DIR      Repository root directory (defaults to current working directory)
#   VERIFY       Set to 1 to install and smoke-test when TARGET_ARCH matches host arch

: "${BINARY:?BINARY must be set}"
: "${VERSION:?VERSION must be set}"
: "${OUT_DIR:?OUT_DIR must be set}"

HOST_ARCH="$(uname -m)"
TARGET_ARCH="${TARGET_ARCH:-${HOST_ARCH}}"
SRC_DIR="${SRC_DIR:-$(pwd)}"
VERIFY="${VERIFY:-0}"

# Convert semver pre-release separator '-' to RPM '~' so 1.0.0 > 1.0.0~rc.1.
if [[ "${VERSION}" == *-* ]]; then
  RPM_VERSION="${VERSION%%-*}~${VERSION#*-}"
  RPM_VERSION="${RPM_VERSION//-/.}"
else
  RPM_VERSION="${VERSION}"
fi

FEDORA_VER="$(rpm --eval '%{fedora}')"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

mkdir -p "${WORK_DIR}"/{BUILD,BUILDROOT,RPMS,SOURCES,SPECS,SRPMS}

rpmbuild -bb \
  --target "${TARGET_ARCH}-linux" \
  --define "_topdir ${WORK_DIR}" \
  --define "_version ${RPM_VERSION}" \
  --define "_binary_path $(realpath "${BINARY}")" \
  --define "_src_dir $(realpath "${SRC_DIR}")" \
  "${SRC_DIR}/packaging/rpm/brutald.spec"

RPM_FILE="$(find "${WORK_DIR}/RPMS/${TARGET_ARCH}" -maxdepth 1 -name 'brutald-*.rpm' | head -n 1)"
if [ -z "${RPM_FILE}" ]; then
  echo "ERROR: No RPM file produced under ${WORK_DIR}/RPMS/${TARGET_ARCH}" >&2
  exit 1
fi

TARGET_OUT="${OUT_DIR}/${FEDORA_VER}/${TARGET_ARCH}"
mkdir -p "${TARGET_OUT}"
OUT_RPM="${TARGET_OUT}/$(basename "${RPM_FILE}")"
cp -f "${RPM_FILE}" "${OUT_RPM}"

echo "Built: ${OUT_RPM} (Fedora ${FEDORA_VER}, arch ${TARGET_ARCH})"
rpm -qip "${OUT_RPM}"
rpm -qlp "${OUT_RPM}"
rpm -qp --qf '%{ARCH}\n' "${OUT_RPM}" | grep -Fx "${TARGET_ARCH}"

if [ "${VERIFY}" = "1" ] && [ "${TARGET_ARCH}" = "${HOST_ARCH}" ]; then
  echo "Verifying native installation of ${OUT_RPM}..."
  dnf install -y --nogpgcheck "${OUT_RPM}"
  /usr/bin/brutald version | grep -F "${VERSION}"
  test -f /etc/brutald/config.toml
  grep -q 'ExecStart=/usr/bin/brutald' /usr/lib/systemd/system/brutald.service
  test -d /var/lib/brutald
  dnf remove -y brutald
  echo "Verification passed for ${OUT_RPM}"
fi
