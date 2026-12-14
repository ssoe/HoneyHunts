#!/usr/bin/env bash
set -euo pipefail

# HuntMe Discord Debian 12/13 VPS Installer & Upgrader (Standalone SQLite — zero DB server needed)
# Run as root (or via sudo) from the extracted release bundle directory:
#   sudo ./deploy/install-debian.sh

if [[ $EUID -ne 0 ]]; then
  echo "Please run as root: sudo $0" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUNDLE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
INSTALL_DIR="/opt/huntme-discord"

echo "==> [1/5] Checking Debian packages (ca-certificates)..."
if ! dpkg -s ca-certificates >/dev/null 2>&1; then
  apt-get update -qq
  apt-get install -y -qq ca-certificates
fi

echo "==> [2/5] Ensuring system user 'huntme' and ${INSTALL_DIR}..."
if ! id -u huntme >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin huntme
fi
mkdir -p "${INSTALL_DIR}/data" "${INSTALL_DIR}/assets/maps"

echo "==> [3/5] Installing huntme-discord binary, seed data, and clean zone maps..."
systemctl stop huntme-discord.service 2>/dev/null || true
install -m 0755 -o huntme -g huntme "${BUNDLE_DIR}/huntme-discord" "${INSTALL_DIR}/huntme-discord"
cp -f "${BUNDLE_DIR}/data/"*.json "${INSTALL_DIR}/data/"
cp -f "${BUNDLE_DIR}/assets/maps/"*.jpg "${INSTALL_DIR}/assets/maps/"
chown -R huntme:huntme "${INSTALL_DIR}/data" "${INSTALL_DIR}/assets"

echo "==> [4/5] Checking ${INSTALL_DIR}/.env (existing .env and SQLite DBs are preserved)..."
if [[ ! -f "${INSTALL_DIR}/.env" ]]; then
  install -m 0600 -o huntme -g huntme "${SCRIPT_DIR}/.env.example" "${INSTALL_DIR}/.env"
  echo ""
  echo "=================================================================="
  echo " Created starter ${INSTALL_DIR}/.env from .env.example!"
  echo "   Edit ${INSTALL_DIR}/.env and fill in your DISCORD_TOKEN,"
  echo "   webhooks, and role IDs (or upload your existing discord/.env)."
  echo "   Tip: Set DEBUG_ONLY_MODE=\"true\" to test exclusively on DEBUG_URL."
  echo "=================================================================="
  echo ""
else
  chown huntme:huntme "${INSTALL_DIR}/.env"
  chmod 0600 "${INSTALL_DIR}/.env"
  echo "    Existing ${INSTALL_DIR}/.env preserved (upgrade mode)."
fi
chown huntme:huntme "${INSTALL_DIR}"

echo "==> [5/5] Installing systemd unit..."
install -m 0644 "${SCRIPT_DIR}/huntme-discord.service" /etc/systemd/system/huntme-discord.service
systemctl daemon-reload
systemctl enable huntme-discord.service

# Check whether at least one webhook (or DEBUG_URL) is configured before auto-starting.
HAS_WEBHOOK=false
if grep -Eq '^(WEBHOOK_URL|CWEBHOOK_URL|SWEBHOOK_URL|MWEBHOOK_URL|DEBUG_URL)="?https://' "${INSTALL_DIR}/.env"; then
  HAS_WEBHOOK=true
fi

if [[ "${HAS_WEBHOOK}" != "true" ]]; then
  echo "Installation complete! Service NOT started yet because no webhook URLs are configured in ${INSTALL_DIR}/.env."
  echo "  1) Edit or upload ${INSTALL_DIR}/.env"
  echo "  2) Start service: sudo systemctl start huntme-discord && sudo journalctl -u huntme-discord -f"
else
  echo "Starting huntme-discord..."
  systemctl restart huntme-discord.service
  sleep 1
  systemctl --no-pager status huntme-discord.service || true
fi
