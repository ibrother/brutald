#!/usr/bin/env python3
"""Update the gh-pages software repository tree and retain only the latest N versions.

Expected artifacts layout under --artifacts-dir:
  deb/*.deb                       (universal static-Go brutald_<ver>-1_<arch>.deb)
  rpm/<fcver>/<rpmarch>/*.rpm     (already GPG-signed RPMs)
  tar/*.tar.gz                    (brutald_<ver>_linux_<arch>.tar.gz)

Produces / updates under --pages-dir:
  .nojekyll
  index.html
  gpg.key
  gpg.gpg
  install.sh
  releases/latest.txt
  releases/versions.json
  releases/v<VERSION>/*.tar.gz + SHA256SUMS
  apt/pool/main/b/brutald/*.deb
  rpm/fedora/<fcver>/<rpmarch>/*.rpm
  rpm/brutald.repo
"""

from __future__ import annotations

import argparse
import hashlib
import html
import json
import re
import shutil
from pathlib import Path
from typing import Any


SEMVER_RE = re.compile(
    r"^v?(?P<major>\d+)\.(?P<minor>\d+)\.(?P<patch>\d+)"
    r"(?:-(?P<pre>[0-9A-Za-z.-]+))?"
    r"(?:\+(?P<build>[0-9A-Za-z.-]+))?$"
)


def normalize_version(ver: str) -> str:
    return ver.strip().lstrip("v")


def deb_upstream_version(ver: str) -> str:
    v = normalize_version(ver)
    if "-" in v:
        head, tail = v.split("-", 1)
        return f"{head}~{tail.replace('-', '.')}"
    return v


def rpm_upstream_version(ver: str) -> str:
    v = normalize_version(ver)
    if "-" in v:
        head, tail = v.split("-", 1)
        return f"{head}~{tail.replace('-', '.')}"
    return v


def version_sort_key(ver: str) -> tuple[Any, ...]:
    """SemVer-aware sort key where stable > pre-release (e.g. 1.0.0 > 1.0.0-rc.1)."""
    v = normalize_version(ver)
    m = SEMVER_RE.match(v)
    if not m:
        parts = [
            (0, int(tok)) if tok.isdigit() else (1, tok)
            for tok in re.split(r"[._~-]", v)
            if tok
        ]
        return (0, (0, 0, 0), 0, parts, v)

    major, minor, patch = int(m.group("major")), int(m.group("minor")), int(m.group("patch"))
    pre = m.group("pre")
    if pre is None:
        return (1, (major, minor, patch), 1, [], v)

    pre_parts = [
        (0, int(tok)) if tok.isdigit() else (1, tok)
        for tok in pre.split(".")
    ]
    return (1, (major, minor, patch), 0, pre_parts, v)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def write_sha256sums(directory: Path, files: list[Path]) -> Path:
    out = directory / "SHA256SUMS"
    lines = [f"{sha256_file(p)}  {p.name}\n" for p in sorted(files, key=lambda x: x.name)]
    out.write_text("".join(lines), encoding="utf-8")
    return out


def discover_existing_versions(pages_dir: Path) -> set[str]:
    versions: set[str] = set()
    manifest = pages_dir / "releases" / "versions.json"
    if manifest.is_file():
        try:
            data = json.loads(manifest.read_text(encoding="utf-8"))
            if isinstance(data, list):
                for item in data:
                    if isinstance(item, str) and item.strip():
                        versions.add(normalize_version(item))
        except json.JSONDecodeError:
            pass

    releases_dir = pages_dir / "releases"
    if releases_dir.is_dir():
        for child in releases_dir.iterdir():
            if child.is_dir() and child.name.startswith("v") and len(child.name) > 1:
                versions.add(normalize_version(child.name))
    return versions


def extract_deb_upstream(filename: str) -> str | None:
    # brutald_<deb_upstream>-1~<distro>_<arch>.deb
    parts = filename.split("_")
    if len(parts) != 3 or parts[0] != "brutald":
        return None
    deb_ver = parts[1]
    if "-" in deb_ver:
        return deb_ver.rsplit("-", 1)[0]
    return deb_ver


def extract_rpm_upstream(filename: str) -> str | None:
    # brutald-<rpm_upstream>-1.fc45.x86_64.rpm
    if not filename.startswith("brutald-") or not filename.endswith(".rpm"):
        return None
    parts = filename.split("-")
    if len(parts) < 3:
        return None
    return parts[1]


def render_index_html(
    base_url: str,
    repo_slug: str,
    kept_versions: list[str],
    fedora_versions: list[str],
) -> str:
    latest = kept_versions[0]
    esc_base = html.escape(base_url)
    esc_repo = html.escape(repo_slug)
    esc_latest = html.escape(latest)

    version_items = []
    for ver in kept_versions:
        ev = html.escape(ver)
        version_items.append(
            f"<li><strong>v{ev}</strong> &mdash; "
            f'<a href="releases/v{ev}/brutald_{ev}_linux_amd64.tar.gz">linux_amd64.tar.gz</a> | '
            f'<a href="releases/v{ev}/brutald_{ev}_linux_arm64.tar.gz">linux_arm64.tar.gz</a> | '
            f'<a href="releases/v{ev}/SHA256SUMS">SHA256SUMS</a> | '
            f'<a href="releases/v{ev}/SHA256SUMS.asc">SHA256SUMS.asc</a></li>'
        )
    versions_html = "\n        ".join(version_items)
    fedora_label = ", ".join(f"Fedora {html.escape(fv)}" for fv in fedora_versions) or "Fedora latest"

    return f"""<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>brutald Package Repository</title>
  <style>
    :root {{ color-scheme: light dark; }}
    body {{
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      max-width: 860px;
      margin: 2rem auto;
      padding: 0 1rem;
      line-height: 1.6;
    }}
    pre {{
      padding: 0.9rem 1rem;
      border-radius: 8px;
      overflow-x: auto;
      background: rgba(127, 127, 127, 0.12);
    }}
    code {{ font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }}
    .meta {{ opacity: 0.8; }}
  </style>
</head>
<body>
  <h1>brutald Package Repository</h1>
  <p class="meta">
    Latest version: <strong>v{esc_latest}</strong> &middot;
    Architectures: <code>amd64</code> / <code>arm64</code> &middot;
    Source: <a href="https://github.com/{esc_repo}">github.com/{esc_repo}</a>
  </p>

  <h2>GPG Public Key &amp; Repository Files</h2>
  <ul>
    <li>ASCII-armored GPG key: <a href="gpg.key"><code>gpg.key</code></a></li>
    <li>Binary GPG keyring: <a href="gpg.gpg"><code>gpg.gpg</code></a></li>
    <li>Fedora DNF repo file: <a href="rpm/brutald.repo"><code>rpm/brutald.repo</code></a> ({fedora_label})</li>
    <li>Tarball install script: <a href="install.sh"><code>install.sh</code></a></li>
  </ul>

  <h2>Debian 13 / Ubuntu 26.04 / Ubuntu 26.10 (APT)</h2>
  <pre><code>sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL {esc_base}/gpg.key | sudo tee /etc/apt/keyrings/brutald.asc &gt;/dev/null
CODENAME="$(. /etc/os-release &amp;&amp; echo "$VERSION_CODENAME")"
sudo tee /etc/apt/sources.list.d/brutald.sources &gt;/dev/null &lt;&lt;EOF
Types: deb
URIs: {esc_base}/apt
Suites: ${{CODENAME}}
Components: main
Signed-By: /etc/apt/keyrings/brutald.asc
EOF
sudo apt-get update
sudo apt-get install -y brutald</code></pre>

  <h2>Fedora ({fedora_label}) (DNF)</h2>
  <pre><code>sudo curl -fsSL {esc_base}/rpm/brutald.repo -o /etc/yum.repos.d/brutald.repo
sudo dnf install -y brutald</code></pre>

  <h2>Tarball + Install Script</h2>
  <pre><code>curl -fsSL {esc_base}/install.sh | sudo bash</code></pre>

  <h2>Retained Tarball Releases</h2>
  <ul>
        {versions_html}
  </ul>
</body>
</html>
"""


def main() -> None:
    parser = argparse.ArgumentParser(description="Update gh-pages repository tree")
    parser.add_argument("--pages-dir", required=True, type=Path)
    parser.add_argument("--artifacts-dir", required=True, type=Path)
    parser.add_argument("--version", required=True)
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--repo-slug", default="ibrother/brutald")
    parser.add_argument("--keep-versions", type=int, default=2)
    parser.add_argument("--install-script", required=True, type=Path)
    parser.add_argument("--gpg-key-asc", required=True, type=Path)
    parser.add_argument("--gpg-key-gpg", required=True, type=Path)
    parser.add_argument("--release-out", type=Path, default=None)
    args = parser.parse_args()

    pages_dir: Path = args.pages_dir
    artifacts_dir: Path = args.artifacts_dir
    version = normalize_version(args.version)
    base_url = args.base_url.rstrip("/")
    keep_n = max(1, args.keep_versions)

    pages_dir.mkdir(parents=True, exist_ok=True)
    (pages_dir / ".nojekyll").write_text("", encoding="utf-8")

    # Determine retained versions (latest keep_n by SemVer)
    all_versions = discover_existing_versions(pages_dir)
    all_versions.add(version)
    sorted_versions = sorted(all_versions, key=version_sort_key, reverse=True)
    kept_versions = sorted_versions[:keep_n]
    kept_deb_upstreams = {deb_upstream_version(v) for v in kept_versions}
    kept_rpm_upstreams = {rpm_upstream_version(v) for v in kept_versions}

    print(f"Current version: {version}")
    print(f"Retained versions (max {keep_n}): {kept_versions}")

    # Copy top-level public assets
    shutil.copy2(args.gpg_key_asc, pages_dir / "gpg.key")
    shutil.copy2(args.gpg_key_gpg, pages_dir / "gpg.gpg")
    shutil.copy2(args.install_script, pages_dir / "install.sh")
    (pages_dir / "install.sh").chmod(0o755)

    # 1. Tarball releases
    releases_dir = pages_dir / "releases"
    releases_dir.mkdir(parents=True, exist_ok=True)
    ver_release_dir = releases_dir / f"v{version}"
    ver_release_dir.mkdir(parents=True, exist_ok=True)

    tar_src_dir = artifacts_dir / "tar"
    copied_tars: list[Path] = []
    if tar_src_dir.is_dir():
        for tar_file in sorted(tar_src_dir.glob("*.tar.gz")):
            dst = ver_release_dir / tar_file.name
            shutil.copy2(tar_file, dst)
            copied_tars.append(dst)

    if copied_tars:
        write_sha256sums(ver_release_dir, copied_tars)

    # Prune old tarball release directories
    for child in list(releases_dir.iterdir()):
        if child.is_dir() and child.name.startswith("v"):
            cver = normalize_version(child.name)
            if cver not in kept_versions:
                print(f"Pruning old release directory: {child}")
                shutil.rmtree(child)

    (releases_dir / "latest.txt").write_text(f"{kept_versions[0]}\n", encoding="utf-8")
    (releases_dir / "versions.json").write_text(
        json.dumps(kept_versions, indent=2) + "\n", encoding="utf-8"
    )

    # 2. APT pool (.deb)
    deb_src_root = artifacts_dir / "deb"
    copied_debs: list[Path] = []
    if deb_src_root.is_dir():
        dst_dir = pages_dir / "apt" / "pool" / "main" / "b" / "brutald"
        dst_dir.mkdir(parents=True, exist_ok=True)
        for deb_file in sorted(deb_src_root.rglob("*.deb")):
            dst = dst_dir / deb_file.name
            shutil.copy2(deb_file, dst)
            copied_debs.append(dst)

    apt_pool = pages_dir / "apt" / "pool"
    if apt_pool.is_dir():
        for deb_file in sorted(apt_pool.rglob("*.deb")):
            up = extract_deb_upstream(deb_file.name)
            if up is not None and up not in kept_deb_upstreams:
                print(f"Pruning old deb: {deb_file}")
                deb_file.unlink()

    # 3. DNF / RPM pool (.rpm)
    rpm_src_root = artifacts_dir / "rpm"
    copied_rpms: list[Path] = []
    if rpm_src_root.is_dir():
        for rpm_file in sorted(rpm_src_root.rglob("*.rpm")):
            rel = rpm_file.relative_to(rpm_src_root)
            # rel is <fcver>/<rpmarch>/<filename.rpm>
            if len(rel.parts) != 3:
                raise ValueError(f"Unexpected rpm path structure: {rel}")
            fcver, rpmarch, filename = rel.parts
            dst_dir = pages_dir / "rpm" / "fedora" / fcver / rpmarch
            dst_dir.mkdir(parents=True, exist_ok=True)
            dst = dst_dir / filename
            shutil.copy2(rpm_file, dst)
            copied_rpms.append(dst)

    rpm_fedora_root = pages_dir / "rpm" / "fedora"
    fedora_versions: list[str] = []
    if rpm_fedora_root.is_dir():
        for rpm_file in sorted(rpm_fedora_root.rglob("*.rpm")):
            up = extract_rpm_upstream(rpm_file.name)
            if up is not None and up not in kept_rpm_upstreams:
                print(f"Pruning old rpm: {rpm_file}")
                rpm_file.unlink()

        # Remove arch/fedora dirs that no longer contain any RPMs
        for fc_dir in sorted(rpm_fedora_root.iterdir()):
            if not fc_dir.is_dir():
                continue
            for arch_dir in sorted(fc_dir.iterdir()):
                if arch_dir.is_dir() and not list(arch_dir.glob("*.rpm")):
                    print(f"Removing empty RPM arch directory: {arch_dir}")
                    shutil.rmtree(arch_dir)
            if not any(fc_dir.iterdir()):
                print(f"Removing empty Fedora release directory: {fc_dir}")
                shutil.rmtree(fc_dir)
            else:
                fedora_versions.append(fc_dir.name)

    fedora_versions.sort(key=lambda s: int(s) if s.isdigit() else 0, reverse=True)

    # Write rpm/brutald.repo
    rpm_root = pages_dir / "rpm"
    rpm_root.mkdir(parents=True, exist_ok=True)
    (rpm_root / "brutald.repo").write_text(
        f"""[brutald]
name=brutald - tcp-brutal dynamic rule daemon for sing-box and Xray
baseurl={base_url}/rpm/fedora/$releasever/$basearch/
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey={base_url}/gpg.key
""",
        encoding="utf-8",
    )

    # Write static index.html
    (pages_dir / "index.html").write_text(
        render_index_html(base_url, args.repo_slug, kept_versions, fedora_versions),
        encoding="utf-8",
    )

    # Optional: assemble all current-version assets for GitHub Release
    if args.release_out is not None:
        rel_out: Path = args.release_out
        if rel_out.exists():
            shutil.rmtree(rel_out)
        rel_out.mkdir(parents=True, exist_ok=True)

        release_files: list[Path] = []
        for src in [*copied_debs, *copied_rpms, *copied_tars]:
            dst = rel_out / src.name
            shutil.copy2(src, dst)
            release_files.append(dst)

        for extra_src, extra_name in [
            (args.install_script, "install.sh"),
            (args.gpg_key_asc, "gpg.key"),
        ]:
            dst = rel_out / extra_name
            shutil.copy2(extra_src, dst)
            release_files.append(dst)

        write_sha256sums(rel_out, release_files)
        print(f"Prepared {len(release_files)} GitHub Release assets in {rel_out}")


if __name__ == "__main__":
    main()
