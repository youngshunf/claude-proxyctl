#!/bin/sh
set -eu

REPO_OWNER="${REPO_OWNER:-youngshunf}"
REPO_NAME="${REPO_NAME:-claude-proxyctl}"
REPO_REF="${REPO_REF:-main}"
RAW_BASE="${RAW_BASE:-https://raw.githubusercontent.com/${REPO_OWNER}/${REPO_NAME}/${REPO_REF}}"

INSTALL_ROOT="${HOME}/.local/share/claude-proxyctl"
BIN_DIR="${HOME}/.local/bin"
CLI_PATH="${BIN_DIR}/claude-proxyctl"
PY_PATH="${INSTALL_ROOT}/claude-proxyctl.py"
CLAUDE_DIR="${HOME}/.claude"

log() {
  printf '%s\n' "$*"
}

pick_python() {
  if [ -x /usr/bin/python3 ]; then
    printf '/usr/bin/python3'
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    command -v python3
    return 0
  fi
  if command -v python >/dev/null 2>&1; then
    command -v python
    return 0
  fi
  return 1
}

ensure_brew() {
  if command -v brew >/dev/null 2>&1; then
    return 0
  fi
  log "Homebrew not found. Installing Homebrew..."
  NONINTERACTIVE=1 /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"
  if [ -x /opt/homebrew/bin/brew ]; then
    eval "$(/opt/homebrew/bin/brew shellenv)"
  elif [ -x /usr/local/bin/brew ]; then
    eval "$(/usr/local/bin/brew shellenv)"
  fi
}

ensure_python() {
  if PYTHON_BIN="$(pick_python)"; then
    printf '%s' "$PYTHON_BIN"
    return 0
  fi
  ensure_brew
  log "Python runtime not found. Installing Python with Homebrew..."
  brew install python
  if PYTHON_BIN="$(pick_python)"; then
    printf '%s' "$PYTHON_BIN"
    return 0
  fi
  log "Python installation failed."
  exit 1
}

ensure_path_registration() {
  mkdir -p "$BIN_DIR"
  case ":${PATH}:" in
    *":${BIN_DIR}:"*) return 0 ;;
  esac
  for profile in "${HOME}/.zprofile" "${HOME}/.profile" "${HOME}/.zshrc"; do
    if [ ! -e "$profile" ]; then
      : > "$profile"
    fi
    if ! grep -F 'export PATH="$HOME/.local/bin:$PATH"' "$profile" >/dev/null 2>&1; then
      printf '\nexport PATH="$HOME/.local/bin:$PATH"\n' >> "$profile"
      return 0
    fi
  done
}

download_file() {
  src="$1"
  dst="$2"
  mkdir -p "$(dirname "$dst")"
  curl -fsSL "$src" -o "$dst"
}

main() {
  if [ "$(uname -s)" != "Darwin" ]; then
    log "claude-proxyctl currently supports macOS only."
    exit 1
  fi

  PYTHON_BIN="$(ensure_python)"
  log "Using Python: ${PYTHON_BIN}"

  mkdir -p "$INSTALL_ROOT" "$BIN_DIR" "$CLAUDE_DIR"

  download_file "${RAW_BASE}/bin/claude-proxyctl" "$CLI_PATH"
  download_file "${RAW_BASE}/lib/claude-proxyctl.py" "$PY_PATH"

  chmod +x "$CLI_PATH"
  ensure_path_registration

  log "Installed claude-proxyctl to ${CLI_PATH}"
  "$CLI_PATH" detect

  if [ "$#" -gt 0 ]; then
    "$CLI_PATH" apply "$@"
  fi
}

main "$@"
