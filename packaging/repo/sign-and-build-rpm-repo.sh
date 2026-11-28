#!/usr/bin/env bash
set -euo pipefail

# Runs inside a fedora:latest container to:
#   mode=sign-rpms:      GPG-sign all .rpm files under TARGET_DIR using rpmsign (SHA-256)
#   mode=build-repodata: Run createrepo_c on every rpm/fedora/<ver>/<arch> dir and sign repomd.xml
#   mode=verify:         Import gpg.key and verify all signed RPMs and repomd.xml.asc signatures
#
# Environment variables:
#   MODE                 sign-rpms | build-repodata | verify
#   TARGET_DIR           Directory containing RPMs (or rpm/fedora root)
#   GPG_PRIVATE_KEY_FILE Path to ASCII-armored private key (for sign-rpms / build-repodata)
#   GPG_PASSPHRASE_FILE  Path to passphrase file (for sign-rpms / build-repodata)
#   GPG_PUBLIC_KEY_FILE  Path to ASCII-armored public key (for verify)

: "${MODE:?MODE must be set}"
: "${TARGET_DIR:?TARGET_DIR must be set}"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

setup_gpg() {
  : "${GPG_PRIVATE_KEY_FILE:?GPG_PRIVATE_KEY_FILE must be set}"
  : "${GPG_PASSPHRASE_FILE:?GPG_PASSPHRASE_FILE must be set}"

  export GNUPGHOME="${WORK_DIR}/gnupg"
  mkdir -p "${GNUPGHOME}"
  chmod 700 "${GNUPGHOME}"
  printf 'allow-loopback-pinentry\n' > "${GNUPGHOME}/gpg-agent.conf"

  gpg --batch --quiet --pinentry-mode loopback --passphrase-file "${GPG_PASSPHRASE_FILE}" \
    --import "${GPG_PRIVATE_KEY_FILE}"

  KEY_FPR="$(gpg --list-secret-keys --with-colons | awk -F: '$1 == "fpr" { print $10; exit }')"
  if [ -z "${KEY_FPR}" ]; then
    echo "ERROR: Could not extract GPG key fingerprint" >&2
    exit 1
  fi

  cat > "${HOME}/.rpmmacros" <<EOF
%_signature gpg
%_gpg_name ${KEY_FPR}
%_gpg_digest_algo sha256
%_gpg_sign_cmd_extra_args --batch --pinentry-mode loopback --passphrase-file ${GPG_PASSPHRASE_FILE} --digest-algo sha256
EOF
}

case "${MODE}" in
  sign-rpms)
    setup_gpg
    mapfile -t rpms < <(find "${TARGET_DIR}" -type f -name '*.rpm' | sort)
    if [ "${#rpms[@]}" -eq 0 ]; then
      echo "ERROR: No RPM files found under ${TARGET_DIR}" >&2
      exit 1
    fi
    for rpm_file in "${rpms[@]}"; do
      echo "Signing RPM: ${rpm_file}"
      rpmsign --addsign "${rpm_file}"
    done
    ;;

  build-repodata)
    setup_gpg
    found=0
    for fc_dir in "${TARGET_DIR}"/*; do
      [ -d "${fc_dir}" ] || continue
      for arch_dir in "${fc_dir}"/*; do
        [ -d "${arch_dir}" ] || continue
        if ! find "${arch_dir}" -maxdepth 1 -name '*.rpm' | grep -q .; then
          continue
        fi
        found=1
        echo "Building repodata for ${arch_dir}..."
        rm -rf "${arch_dir}/repodata"
        createrepo_c --general-compress-type=gz "${arch_dir}"
        gpg --batch --yes \
          --pinentry-mode loopback \
          --passphrase-file "${GPG_PASSPHRASE_FILE}" \
          --digest-algo SHA256 \
          --local-user "${KEY_FPR}" \
          --armor --detach-sign \
          --output "${arch_dir}/repodata/repomd.xml.asc" \
          "${arch_dir}/repodata/repomd.xml"
      done
    done
    if [ "${found}" -eq 0 ]; then
      echo "ERROR: No RPM repository directories found under ${TARGET_DIR}" >&2
      exit 1
    fi
    ;;

  verify)
    : "${GPG_PUBLIC_KEY_FILE:?GPG_PUBLIC_KEY_FILE must be set}"
    rpmkeys --import "${GPG_PUBLIC_KEY_FILE}"

    export GNUPGHOME="${WORK_DIR}/gnupg"
    mkdir -p "${GNUPGHOME}"
    chmod 700 "${GNUPGHOME}"
    gpg --batch --quiet --import "${GPG_PUBLIC_KEY_FILE}"

    while IFS= read -r rpm_file; do
      echo "Verifying RPM signature: ${rpm_file}"
      rpmkeys --checksig "${rpm_file}"
    done < <(find "${TARGET_DIR}" -type f -name '*.rpm' | sort)

    while IFS= read -r asc_file; do
      xml_file="${asc_file%.asc}"
      echo "Verifying repodata signature: ${asc_file}"
      gpg --batch --verify "${asc_file}" "${xml_file}"
    done < <(find "${TARGET_DIR}" -type f -name 'repomd.xml.asc' | sort)
    ;;

  *)
    echo "ERROR: Unknown MODE=${MODE}" >&2
    exit 1
    ;;
esac
