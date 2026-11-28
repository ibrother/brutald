#!/usr/bin/env bash
set -euo pipefail

# Build a .tar.gz release bundle containing brutald, systemd service, default
# config, install.sh, LICENSE, and README.md.
#
# Required environment variables:
#   BINARY   Path to the compiled brutald binary
#   VERSION  Upstream version string (without leading 'v')
#   ARCH     Go/Debian arch name (amd64 or arm64)
#   OUT_DIR  Output directory for the generated .tar.gz file

: "${BINARY:?BINARY must be set}"
: "${VERSION:?VERSION must be set}"
: "${ARCH:?ARCH must be set}"
: "${OUT_DIR:?OUT_DIR must be set}"

SRC_DIR="${SRC_DIR:-$(pwd)}"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

BUNDLE_NAME="brutald_${VERSION}_linux_${ARCH}"
STAGE_DIR="${WORK_DIR}/${BUNDLE_NAME}"
mkdir -p "${STAGE_DIR}"

install -m 0755 "${BINARY}" "${STAGE_DIR}/brutald"
install -m 0644 "${SRC_DIR}/deploy/brutald.service" "${STAGE_DIR}/brutald.service"
install -m 0644 "${SRC_DIR}/deploy/config.toml" "${STAGE_DIR}/config.toml"
install -m 0755 "${SRC_DIR}/packaging/install.sh" "${STAGE_DIR}/install.sh"
install -m 0644 "${SRC_DIR}/LICENSE" "${STAGE_DIR}/LICENSE"
if [ -f "${SRC_DIR}/README.md" ]; then
  install -m 0644 "${SRC_DIR}/README.md" "${STAGE_DIR}/README.md"
fi

mkdir -p "${OUT_DIR}"
OUT_TAR="${OUT_DIR}/${BUNDLE_NAME}.tar.gz"
tar -C "${WORK_DIR}" --owner=0 --group=0 --numeric-owner -czf "${OUT_TAR}" "${BUNDLE_NAME}"

echo "Built: ${OUT_TAR}"
tar -tzvf "${OUT_TAR}"
