#!/bin/sh
# Install scopus-mcp on macOS or Linux from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.sh | sh
#
# Environment:
#   SCOPUS_MCP_VERSION      version to install, e.g. 0.1.0 (default: latest)
#   SCOPUS_MCP_INSTALL_DIR  target folder (default: ~/.local/bin)
#   SCOPUS_MCP_DOWNLOAD_BASE  mirror serving <base>/v<version>/<files> (needs SCOPUS_MCP_VERSION)
set -eu

REPO="JOSETRA44/scopus-mcp-server"
INSTALL_DIR="${SCOPUS_MCP_INSTALL_DIR:-$HOME/.local/bin}"

say() { printf '%s\n' "$*" >&2; }
die() { say "error: $*"; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "'$1' is required"; }

need curl
need tar
need uname

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) die "unsupported CPU $(uname -m)" ;;
esac

version="${SCOPUS_MCP_VERSION:-}"
if [ -z "$version" ] && [ -n "${SCOPUS_MCP_DOWNLOAD_BASE:-}" ]; then
  die "SCOPUS_MCP_DOWNLOAD_BASE requires SCOPUS_MCP_VERSION"
fi
if [ -z "$version" ]; then
  # Follow the /releases/latest redirect instead of the rate-limited API.
  url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") ||
    die "cannot reach GitHub"
  version="${url##*/}"
fi
version="${version#v}"
case "$version" in
  "" | latest | releases) die "no published release found" ;;
esac

archive="scopus-mcp_${version}_${os}_${arch}.tar.gz"
base="${SCOPUS_MCP_DOWNLOAD_BASE:-https://github.com/$REPO/releases/download}/v${version}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading scopus-mcp ${version} for ${os}/${arch}…"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || die "download failed: $base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || die "cannot download checksums.txt"

expected=$(awk -v f="$archive" '$2 == f || $2 == "*"f { print $1 }' "$tmp/checksums.txt")
[ -n "$expected" ] || die "$archive is not listed in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$archive" | awk '{print $1}')
else
  need shasum
  actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')
fi
[ "$expected" = "$actual" ] || die "checksum mismatch for $archive"
say "Checksum verified."

tar -xzf "$tmp/$archive" -C "$tmp"
[ -f "$tmp/scopus-mcp" ] || die "archive does not contain scopus-mcp"
mkdir -p "$INSTALL_DIR"
# Replace atomically so a running client keeps its old inode.
cp "$tmp/scopus-mcp" "$INSTALL_DIR/.scopus-mcp.new"
chmod 755 "$INSTALL_DIR/.scopus-mcp.new"
mv -f "$INSTALL_DIR/.scopus-mcp.new" "$INSTALL_DIR/scopus-mcp"
# macOS: binaries downloaded with curl carry no quarantine flag, but clear it if present.
if [ "$os" = darwin ] && command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$INSTALL_DIR/scopus-mcp" 2>/dev/null || true
fi

say "Installed $INSTALL_DIR/scopus-mcp ($("$INSTALL_DIR/scopus-mcp" version))"
case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;
  *) say "Note: $INSTALL_DIR is not in your PATH. Add it, e.g.:"
     say "  echo 'export PATH=\"$INSTALL_DIR:\$PATH\"' >> ~/.profile" ;;
esac
say ""
say "Next: $INSTALL_DIR/scopus-mcp setup"
say "      (saves your Elsevier API key and configures Claude, Cursor, VS Code…)"
