#!/bin/sh
# Install alexcode from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/hmpippo/building-my-own-coding-agent/main/install.sh | sh
#
# Pin a version:   VERSION=v0.1.0 sh install.sh
# Custom location: ALEXCODE_INSTALL_DIR=$HOME/bin sh install.sh
set -eu

REPO="hmpippo/building-my-own-coding-agent"
BINARY="alexcode"

os="$(uname -s)"
case "$os" in
  Darwin) os="darwin" ;;
  Linux)  os="linux" ;;
  *)
    echo "alexcode: unsupported OS: $os (supported: macOS, Linux)" >&2
    exit 1
    ;;
esac

arch="$(uname -m)"
case "$arch" in
  x86_64 | amd64)  arch="amd64" ;;
  arm64 | aarch64) arch="arm64" ;;
  *)
    echo "alexcode: unsupported architecture: $arch (supported: amd64, arm64)" >&2
    exit 1
    ;;
esac

asset="${BINARY}_${os}_${arch}.tar.gz"

if [ -n "${VERSION:-}" ]; then
  base_url="https://github.com/${REPO}/releases/download/${VERSION}"
else
  base_url="https://github.com/${REPO}/releases/latest/download"
fi

if [ -n "${ALEXCODE_INSTALL_DIR:-}" ]; then
  install_dir="$ALEXCODE_INSTALL_DIR"
elif [ -w /usr/local/bin ]; then
  install_dir="/usr/local/bin"
else
  install_dir="$HOME/.local/bin"
fi

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

download() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$1" -o "$2"
  elif command -v wget >/dev/null 2>&1; then
    wget -q "$1" -O "$2"
  else
    echo "alexcode: need curl or wget to download" >&2
    exit 1
  fi
}

echo "Downloading ${asset}..."
download "${base_url}/${asset}" "${tmpdir}/${asset}"
download "${base_url}/checksums.txt" "${tmpdir}/checksums.txt"

echo "Verifying checksum..."
expected="$(grep "  ${asset}\$" "${tmpdir}/checksums.txt" | awk '{print $1}' || true)"
if [ -z "$expected" ]; then
  echo "alexcode: checksum for ${asset} not found in checksums.txt" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${tmpdir}/${asset}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  actual="$(shasum -a 256 "${tmpdir}/${asset}" | awk '{print $1}')"
else
  actual=""
  echo "warning: no sha256 tool found, skipping checksum verification" >&2
fi
if [ -n "$actual" ] && [ "$actual" != "$expected" ]; then
  echo "alexcode: checksum mismatch for ${asset}" >&2
  exit 1
fi

tar -xzf "${tmpdir}/${asset}" -C "${tmpdir}"
if [ ! -f "${tmpdir}/${BINARY}" ]; then
  echo "alexcode: ${BINARY} not found in archive" >&2
  exit 1
fi

mkdir -p "$install_dir"
install -m 755 "${tmpdir}/${BINARY}" "${install_dir}/${BINARY}"

echo "Installed ${BINARY} to ${install_dir}/${BINARY}"
case ":$PATH:" in
  *":${install_dir}:"*) ;;
  *)
    echo
    echo "Note: ${install_dir} is not in your PATH. Add it with:"
    echo "  export PATH=\"${install_dir}:\$PATH\""
    ;;
esac
