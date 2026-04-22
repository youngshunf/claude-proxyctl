#!/bin/sh
set -eu

REPO_OWNER="${REPO_OWNER:-youngshunf}"
REPO_NAME="${REPO_NAME:-claude-proxyctl}"
REPO_REF="${REPO_REF:-main}"
RAW_BASE="${RAW_BASE:-}"

raw_base() {
  if [ -n "${RAW_BASE}" ]; then
    printf '%s' "$RAW_BASE"
    return 0
  fi
  printf 'https://raw.githubusercontent.com/%s/%s/%s' "$REPO_OWNER" "$REPO_NAME" "$REPO_REF"
}

log() {
  printf '%s\n' "$*"
}

platform_arch() {
  uname_s="$(uname -s)"
  uname_m="$(uname -m)"
  case "$uname_s" in
    Darwin) os="darwin" ;;
    MINGW*|MSYS*|CYGWIN*)
      os="windows"
      ;;
    *)
      log "Unsupported OS for install.sh: ${uname_s}"
      exit 1
      ;;
  esac

  case "$uname_m" in
    x86_64|amd64) arch="amd64" ;;
    arm64|aarch64) arch="arm64" ;;
    *)
      log "Unsupported architecture: ${uname_m}"
      exit 1
      ;;
  esac

  printf '%s %s' "$os" "$arch"
}

ensure_path_registration() {
  bin_dir="$1"
  case ":${PATH}:" in
    *":${bin_dir}:"*) return 0 ;;
  esac
  for profile in "${HOME}/.zprofile" "${HOME}/.profile" "${HOME}/.zshrc"; do
    [ -e "$profile" ] || : > "$profile"
    if ! grep -F "export PATH=\"${bin_dir}:\$PATH\"" "$profile" >/dev/null 2>&1; then
      printf '\nexport PATH="%s:$PATH"\n' "$bin_dir" >> "$profile"
      return 0
    fi
  done
}

download_asset() {
  url="$1"
  out="$2"
  curl -fsSL "$url" -o "$out"
}

main() {
  platform="$(platform_arch)"
  os="${platform%% *}"
  arch="${platform##* }"

  if [ "$os" = "windows" ]; then
    if command -v powershell.exe >/dev/null 2>&1; then
      exec powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "iwr -UseBasicParsing $(printf %s "$(raw_base)/install.ps1" | sed "s/'/''/g") | iex"
    fi
    log "Windows detected. Run install.ps1 with PowerShell."
    exit 1
  fi

  base="$(raw_base)"
  asset="claude-proxyctl-${os}-${arch}.tar.gz"
  tmpdir="$(mktemp -d)"
  trap 'rm -rf "$tmpdir"' EXIT INT TERM

  log "Downloading ${asset} ..."
  download_asset "${base}/dist/${asset}" "${tmpdir}/${asset}"

  install_root="${HOME}/.local/share/claude-proxyctl"
  bin_dir="${HOME}/.local/bin"
  mkdir -p "$install_root" "$bin_dir"

  tar -xzf "${tmpdir}/${asset}" -C "$tmpdir"
  install -m 755 "${tmpdir}/claude-proxyctl" "${bin_dir}/claude-proxyctl"
  install -m 755 "${tmpdir}/claude-proxyd" "${bin_dir}/claude-proxyd"
  ensure_path_registration "$bin_dir"

  log "Installed claude-proxyctl to ${bin_dir}/claude-proxyctl"
  log "Installed claude-proxyd to ${bin_dir}/claude-proxyd"
  "${bin_dir}/claude-proxyctl" detect

  if [ "$#" -gt 0 ]; then
    "${bin_dir}/claude-proxyctl" "$@"
  fi
}

main "$@"
