#!/usr/bin/env bash
set -euo pipefail

# brutald installer / uninstaller for Linux (amd64 / arm64)
#
# Usage:
#   curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash
#   curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash -s -- --version v1.0.0
#   sudo ./install.sh --local
#   sudo ./install.sh --tarball ./brutald_1.0.0_linux_amd64.tar.gz
#   sudo ./install.sh --uninstall [--purge]

BASE_URL="${BRUTALD_BASE_URL:-https://ibrother.github.io/brutald}"
VERSION="${BRUTALD_VERSION:-}"
LOCAL_MODE=0
TARBALL_PATH=""
VERIFY_GPG=0
UNINSTALL=0
PURGE=0

BIN_PATH="/usr/local/bin/brutald"
SERVICE_PATH="/etc/systemd/system/brutald.service"
CONFIG_DIR="/etc/brutald"
CONFIG_PATH="${CONFIG_DIR}/config.toml"
STATE_DIR="/var/lib/brutald"

usage() {
  cat <<'EOF'
brutald installer

Options:
  --version <ver>     Install a specific version (e.g. 1.0.0 or v1.0.0). Defaults to latest.
  --base-url <url>    Override download base URL (default: https://ibrother.github.io/brutald).
  --verify-gpg        Verify SHA256SUMS.asc using the published GPG public key (requires gpg).
  --local             Install from the local extracted tarball directory containing this script.
  --tarball <path>    Install from a local brutald_*.tar.gz archive.
  --uninstall         Remove brutald binary and systemd unit (keeps /etc/brutald and /var/lib/brutald).
  --purge             With --uninstall, also delete /etc/brutald and /var/lib/brutald.
  -h, --help          Show this help message.
EOF
}

log() { printf '[brutald] %s\n' "$*"; }
err() { printf '[brutald] ERROR: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --version)
      [ $# -ge 2 ] || err "--version requires an argument"
      VERSION="$2"
      shift 2
      ;;
    --base-url)
      [ $# -ge 2 ] || err "--base-url requires an argument"
      BASE_URL="${2%/}"
      shift 2
      ;;
    --verify-gpg)
      VERIFY_GPG=1
      shift
      ;;
    --local)
      LOCAL_MODE=1
      shift
      ;;
    --tarball)
      [ $# -ge 2 ] || err "--tarball requires a file path"
      TARBALL_PATH="$2"
      shift 2
      ;;
    --uninstall)
      UNINSTALL=1
      shift
      ;;
    --purge)
      PURGE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      err "Unknown option: $1 (use --help for usage)"
      ;;
  esac
done

if [ "${EUID:-$(id -u)}" -ne 0 ]; then
  err "Please run as root (e.g. sudo bash ...)"
fi

has_systemd() {
  [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1
}

download() {
  local url="$1"
  local dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "${url}" -o "${dest}"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "${dest}" "${url}"
  else
    err "Neither curl nor wget is installed"
  fi
}

detect_arch() {
  local machine
  machine="$(uname -m)"
  case "${machine}" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) err "Unsupported architecture: ${machine} (supported: amd64, arm64)" ;;
  esac
}

do_uninstall() {
  if has_systemd; then
    systemctl stop brutald.service >/dev/null 2>&1 || true
    systemctl disable brutald.service >/dev/null 2>&1 || true
  fi

  rm -f "${BIN_PATH}" "${SERVICE_PATH}"

  if has_systemd; then
    systemctl daemon-reload >/dev/null 2>&1 || true
  fi

  if [ "${PURGE}" -eq 1 ]; then
    rm -rf "${CONFIG_DIR}" "${STATE_DIR}"
    log "Removed brutald, configuration (${CONFIG_DIR}), and state (${STATE_DIR})."
  else
    log "Removed brutald binary and systemd unit."
    log "Kept ${CONFIG_DIR} and ${STATE_DIR}. Re-run with --uninstall --purge to remove them."
  fi
}

install_from_dir() {
  local src_dir="$1"
  [ -f "${src_dir}/brutald" ] || err "Missing brutald binary in ${src_dir}"
  [ -f "${src_dir}/brutald.service" ] || err "Missing brutald.service in ${src_dir}"
  [ -f "${src_dir}/config.toml" ] || err "Missing config.toml in ${src_dir}"

  local is_upgrade=0
  if [ -x "${BIN_PATH}" ]; then
    is_upgrade=1
  fi

  install -D -m 0755 "${src_dir}/brutald" "${BIN_PATH}"
  install -D -m 0644 "${src_dir}/brutald.service" "${SERVICE_PATH}"
  install -d -m 0755 "${CONFIG_DIR}"
  install -d -m 0750 "${STATE_DIR}"

  if [ ! -f "${CONFIG_PATH}" ]; then
    install -m 0644 "${src_dir}/config.toml" "${CONFIG_PATH}"
    log "Installed default configuration to ${CONFIG_PATH}"
  else
    log "Existing configuration preserved at ${CONFIG_PATH}"
  fi

  if has_systemd; then
    systemctl daemon-reload
    if [ "${is_upgrade}" -eq 1 ]; then
      systemctl try-restart brutald.service || true
      log "Upgrade complete (restarted brutald.service if it was running)."
    else
      log "Installation complete."
    fi
  else
    log "Installation complete (systemd not detected)."
  fi

  log "Installed binary: $("${BIN_PATH}" version 2>/dev/null || echo "${BIN_PATH}")"

  if [ "${is_upgrade}" -eq 0 ]; then
    cat <<EOF

Next steps:
  1. Ensure the tcp_brutal kernel module is loaded (/proc/net/tcp_brutal/rules).
  2. Edit ${CONFIG_PATH} as needed.
  3. Enable and start the service:
       sudo systemctl enable --now brutald.service
EOF
  fi
}

if [ "${UNINSTALL}" -eq 1 ]; then
  do_uninstall
  exit 0
fi

if [ "${LOCAL_MODE}" -eq 1 ]; then
  SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  install_from_dir "${SCRIPT_DIR}"
  exit 0
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

if [ -n "${TARBALL_PATH}" ]; then
  [ -f "${TARBALL_PATH}" ] || err "Tarball not found: ${TARBALL_PATH}"
  tar -xzf "${TARBALL_PATH}" -C "${WORK_DIR}"
  EXTRACTED_DIR="$(find "${WORK_DIR}" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
  [ -n "${EXTRACTED_DIR}" ] || err "Failed to locate extracted directory in ${TARBALL_PATH}"
  install_from_dir "${EXTRACTED_DIR}"
  exit 0
fi

ARCH="$(detect_arch)"

if [ -z "${VERSION}" ]; then
  log "Fetching latest version from ${BASE_URL}/releases/latest.txt..."
  download "${BASE_URL}/releases/latest.txt" "${WORK_DIR}/latest.txt"
  VERSION="$(tr -d '[:space:]' < "${WORK_DIR}/latest.txt")"
fi

VERSION="${VERSION#v}"
[ -n "${VERSION}" ] || err "Could not determine brutald version"

TARBALL_NAME="brutald_${VERSION}_linux_${ARCH}.tar.gz"
RELEASE_URL="${BASE_URL}/releases/v${VERSION}"

log "Downloading ${TARBALL_NAME}..."
download "${RELEASE_URL}/${TARBALL_NAME}" "${WORK_DIR}/${TARBALL_NAME}"
download "${RELEASE_URL}/SHA256SUMS" "${WORK_DIR}/SHA256SUMS"

if [ "${VERIFY_GPG}" -eq 1 ]; then
  command -v gpg >/dev/null 2>&1 || err "--verify-gpg requires gpg to be installed"
  log "Verifying GPG signature on SHA256SUMS..."
  download "${RELEASE_URL}/SHA256SUMS.asc" "${WORK_DIR}/SHA256SUMS.asc"
  download "${BASE_URL}/gpg.key" "${WORK_DIR}/gpg.key"
  export GNUPGHOME="${WORK_DIR}/gnupg"
  mkdir -p "${GNUPGHOME}"
  chmod 700 "${GNUPGHOME}"
  gpg --batch --quiet --import "${WORK_DIR}/gpg.key"
  gpg --batch --verify "${WORK_DIR}/SHA256SUMS.asc" "${WORK_DIR}/SHA256SUMS"
fi

log "Verifying SHA256 checksum..."
(
  cd "${WORK_DIR}"
  grep "  ${TARBALL_NAME}\$" SHA256SUMS > SHA256SUMS.target || err "${TARBALL_NAME} not found in SHA256SUMS"
  sha256sum -c SHA256SUMS.target
)

tar -xzf "${WORK_DIR}/${TARBALL_NAME}" -C "${WORK_DIR}"
EXTRACTED_DIR="${WORK_DIR}/brutald_${VERSION}_linux_${ARCH}"
[ -d "${EXTRACTED_DIR}" ] || EXTRACTED_DIR="$(find "${WORK_DIR}" -mindepth 1 -maxdepth 1 -type d ! -name gnupg | head -n 1)"

install_from_dir "${EXTRACTED_DIR}"
