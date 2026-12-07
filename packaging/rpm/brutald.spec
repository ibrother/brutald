%global debug_package %{nil}
%global __os_install_post %{nil}
%define _build_id_links none

Name:           brutald
Version:        %{_version}
Release:        1%{?dist}
Summary:        Dynamic tcp-brutal rule daemon for sing-box and Xray

License:        GPL-3.0-or-later
URL:            https://github.com/ibrother/brutald

# Static pure-Go binary (CGO_ENABLED=0); skip host ELF dependency scanning so
# cross-architecture rpmbuild (--target aarch64-linux on x86_64) works cleanly.
AutoReqProv:    no
Recommends:     systemd

%description
brutald connects to sing-box (1.14+ native API) and/or Xray (StatsService)
gRPC APIs to observe authenticated client public IP addresses and dynamically
manages tcp-brutal kernel pacing rules and congestion-control routes.

%prep
# Pre-built static Go binary is provided via %{_binary_path}.

%build
# Nothing to compile inside rpmbuild; binary was cross-compiled by Go.

%install
install -D -m 0755 "%{_binary_path}" "%{buildroot}/usr/bin/brutald"
install -d -m 0755 "%{buildroot}/usr/lib/systemd/system"
sed 's|ExecStart=/usr/local/bin/brutald|ExecStart=/usr/bin/brutald|g' \
  "%{_src_dir}/deploy/brutald.service" > "%{buildroot}/usr/lib/systemd/system/brutald.service"
chmod 0644 "%{buildroot}/usr/lib/systemd/system/brutald.service"
install -D -m 0644 "%{_src_dir}/deploy/config.toml" "%{buildroot}/etc/brutald/config.toml"
install -d -m 0750 "%{buildroot}/var/lib/brutald"
install -D -m 0644 "%{_src_dir}/LICENSE" "%{buildroot}/usr/share/licenses/brutald/LICENSE"

%files
%license /usr/share/licenses/brutald/LICENSE
%attr(0755,root,root) /usr/bin/brutald
%attr(0644,root,root) /usr/lib/systemd/system/brutald.service
%dir %attr(0755,root,root) /etc/brutald
%config(noreplace) %attr(0644,root,root) /etc/brutald/config.toml
%dir %attr(0750,root,root) /var/lib/brutald

%post
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi
if [ "$1" -eq 1 ]; then
  cat <<'MSG'
brutald installed.
Next steps:
  1. Ensure the tcp_brutal kernel module is loaded (/proc/net/tcp_brutal/rules).
  2. Edit /etc/brutald/config.toml as needed.
  3. Enable and start the service:
       sudo systemctl enable --now brutald.service
MSG
fi

%preun
if [ "$1" -eq 0 ]; then
  if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl stop brutald.service >/dev/null 2>&1 || true
    systemctl disable brutald.service >/dev/null 2>&1 || true
  fi
fi

%postun
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
  if [ "$1" -ge 1 ]; then
    systemctl try-restart brutald.service >/dev/null 2>&1 || true
  fi
fi
