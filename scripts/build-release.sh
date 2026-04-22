#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"

mkdir -p "$DIST_DIR"
rm -f "$DIST_DIR"/*

build_unix() {
  os="$1"
  arch="$2"
  out_dir="$(mktemp -d)"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${out_dir}/claude-proxyctl" "${ROOT_DIR}/cmd/claude-proxyctl"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${out_dir}/claude-proxyd" "${ROOT_DIR}/cmd/claude-proxyd"
  tar -C "$out_dir" -czf "${DIST_DIR}/claude-proxyctl-${os}-${arch}.tar.gz" claude-proxyctl claude-proxyd
  rm -rf "$out_dir"
}

build_windows() {
  arch="$1"
  out_dir="$(mktemp -d)"
  GOOS=windows GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${out_dir}/claude-proxyctl.exe" "${ROOT_DIR}/cmd/claude-proxyctl"
  GOOS=windows GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${out_dir}/claude-proxyd.exe" "${ROOT_DIR}/cmd/claude-proxyd"
  (cd "$out_dir" && zip -q "${DIST_DIR}/claude-proxyctl-windows-${arch}.zip" claude-proxyctl.exe claude-proxyd.exe)
  rm -rf "$out_dir"
}

cd "$ROOT_DIR"
build_unix darwin amd64
build_unix darwin arm64
build_windows amd64
build_windows arm64

printf 'Built release artifacts in %s\n' "$DIST_DIR"
