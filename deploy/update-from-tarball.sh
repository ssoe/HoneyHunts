#!/usr/bin/env bash
set -euo pipefail

# Put this script next to huntme-discord-linux-amd64.tar.gz on your Debian VPS and run:
#   chmod +x update-from-tarball.sh
#   sudo ./update-from-tarball.sh
#
# Or pass an explicit tarball path:
#   sudo ./update-from-tarball.sh /tmp/huntme-discord-linux-amd64.tar.gz

if [[ $EUID -ne 0 ]]; then
  exec sudo "$0" "$@"
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARBALL="${1:-${SCRIPT_DIR}/huntme-discord-linux-amd64.tar.gz}"

if [[ ! -f "${TARBALL}" ]]; then
  echo "Tarball not found: ${TARBALL}" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "==> Extracting ${TARBALL}..."
tar -xzf "${TARBALL}" -C "${TMP_DIR}"

chmod +x "${TMP_DIR}/deploy/install-debian.sh"
"${TMP_DIR}/deploy/install-debian.sh"

if systemctl is-active --quiet huntme-discord.service; then
  sleep 1
  echo "==> Recent huntme-discord logs:"
  journalctl -u huntme-discord.service -n 15 --no-pager || true
fi
