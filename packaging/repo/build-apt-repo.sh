#!/usr/bin/env bash
set -euo pipefail

# Generate APT repository metadata (Packages, Packages.gz, Release, Release.gpg, InRelease)
# for Debian 13 (trixie), Ubuntu 26.04 (resolute), and Ubuntu 26.10 (stonking)
# from the shared static-binary pool at apt/pool/main/.
#
# Required environment variables:
#   APT_DIR             Path to the apt/ directory inside gh-pages
#   GPG_KEY_ID          GPG key fingerprint / ID used for signing
#   GPG_PASSPHRASE_FILE Path to passphrase file (empty file if key has no passphrase)

: "${APT_DIR:?APT_DIR must be set}"
: "${GPG_KEY_ID:?GPG_KEY_ID must be set}"
: "${GPG_PASSPHRASE_FILE:?GPG_PASSPHRASE_FILE must be set}"

SUITES=(
  "trixie:Debian 13"
  "resolute:Ubuntu 26.04"
  "stonking:Ubuntu 26.10"
)
ARCHES=("amd64" "arm64")

cd "${APT_DIR}"
if [ ! -d "pool/main" ]; then
  echo "ERROR: ${APT_DIR}/pool/main does not exist" >&2
  exit 1
fi

rm -rf dists

for entry in "${SUITES[@]}"; do
  suite="${entry%%:*}"
  label="${entry#*:}"

  for arch in "${ARCHES[@]}"; do
    bin_dir="dists/${suite}/main/binary-${arch}"
    mkdir -p "${bin_dir}"
    dpkg-scanpackages --multiversion --arch "${arch}" pool/main > "${bin_dir}/Packages"
    gzip -9 -k -f -n "${bin_dir}/Packages"
  done

  release_dir="dists/${suite}"
  apt-ftparchive \
    -o "APT::FTPArchive::Release::Origin=brutald" \
    -o "APT::FTPArchive::Release::Label=brutald" \
    -o "APT::FTPArchive::Release::Suite=${suite}" \
    -o "APT::FTPArchive::Release::Codename=${suite}" \
    -o "APT::FTPArchive::Release::Architectures=amd64 arm64" \
    -o "APT::FTPArchive::Release::Components=main" \
    -o "APT::FTPArchive::Release::Description=brutald APT repository (${label} - ${suite})" \
    release "${release_dir}" > "${release_dir}/Release"

  gpg --batch --yes \
    --pinentry-mode loopback \
    --passphrase-file "${GPG_PASSPHRASE_FILE}" \
    --digest-algo SHA256 \
    --local-user "${GPG_KEY_ID}" \
    --armor --detach-sign \
    --output "${release_dir}/Release.gpg" \
    "${release_dir}/Release"

  gpg --batch --yes \
    --pinentry-mode loopback \
    --passphrase-file "${GPG_PASSPHRASE_FILE}" \
    --digest-algo SHA256 \
    --local-user "${GPG_KEY_ID}" \
    --clearsign \
    --output "${release_dir}/InRelease" \
    "${release_dir}/Release"

  echo "Generated and signed APT metadata for suite: ${suite} (${label})"
done
