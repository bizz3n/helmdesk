#!/usr/bin/env bash
# Install or update Remora on an Ubuntu 22.04+/Debian 12+ VPS.
#
#   sudo ./deploy/install.sh support.example.com     # first install
#   git pull && sudo ./deploy/install.sh             # update (domain is remembered)
#
# Installs Node.js 22, Go (to build the agents) and Caddy (automatic HTTPS), copies the app
# to /opt/remora, keeps data in /var/lib/remora and runs it as the "remora" service.
set -euo pipefail

GO_VERSION=1.26.0
APP=/opt/remora
DATA=/var/lib/remora
ENVFILE=/etc/remora/server.env
SRC=$(cd "$(dirname "$0")/.." && pwd)

die() { echo "error: $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "run with sudo"
command -v apt-get >/dev/null || die "this script supports Debian and Ubuntu"

DOMAIN=${1:-}
if [ -z "$DOMAIN" ] && [ -f "$ENVFILE" ]; then
  DOMAIN=$(sed -n 's#^PUBLIC_URL=https://##p' "$ENVFILE")
fi
[ -n "$DOMAIN" ] || die "usage: sudo $0 support.example.com"
[[ "$DOMAIN" =~ ^[A-Za-z0-9.-]+$ ]] || die "domain looks wrong: $DOMAIN"

echo "==> Packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq curl ca-certificates gnupg rsync debian-keyring debian-archive-keyring apt-transport-https >/dev/null

if ! node -v 2>/dev/null | grep -qE '^v(2[2-9]|[3-9][0-9])\.'; then
  echo "==> Node.js 22"
  curl -fsSL https://deb.nodesource.com/setup_22.x | bash - >/dev/null
  apt-get install -y -qq nodejs >/dev/null
fi

if ! /usr/local/go/bin/go version 2>/dev/null | grep -q "go$GO_VERSION "; then
  echo "==> Go $GO_VERSION (used to build the agents)"
  arch=$(dpkg --print-architecture)
  rm -rf /usr/local/go
  curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-$arch.tar.gz" | tar -C /usr/local -xz
fi

if ! command -v caddy >/dev/null; then
  echo "==> Caddy (HTTPS)"
  curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/gpg.key | gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt > /etc/apt/sources.list.d/caddy-stable.list
  apt-get update -qq && apt-get install -y -qq caddy >/dev/null
fi

echo "==> App files"
id remora >/dev/null 2>&1 || useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin remora
mkdir -p "$APP" "$DATA" /etc/remora
rsync -a --delete --exclude node_modules --exclude data --exclude .git --exclude agent/dist "$SRC/" "$APP/"
(cd "$APP/server" && npm ci --omit=dev --no-audit --no-fund --silent)
echo "==> Building agents"
PATH=/usr/local/go/bin:$PATH GOCACHE=/root/.cache/go-build bash "$APP/scripts/build-agents.sh" >/dev/null
chown -R remora:remora "$DATA"
chmod 750 "$DATA"

FIRST=0
if [ ! -f "$ENVFILE" ]; then
  FIRST=1
  ADMIN_PW=$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 16)
  cat > "$ENVFILE" <<ENV
PORT=8080
HOST=127.0.0.1
PUBLIC_URL=https://$DOMAIN
TRUST_PROXY=1
DATA_DIR=$DATA
AGENT_DIR=$APP/agent/dist
ADMIN_PASSWORD=$ADMIN_PW
ENV
  chmod 600 "$ENVFILE"
fi

echo "==> Services"
cp "$APP/deploy/remora.service" /etc/systemd/system/remora.service
systemctl daemon-reload
systemctl enable remora >/dev/null 2>&1
systemctl restart remora

CADDYFILE=/etc/caddy/Caddyfile
if ! grep -q "# remora" "$CADDYFILE" 2>/dev/null; then
  [ -f "$CADDYFILE" ] && cp "$CADDYFILE" "$CADDYFILE.bak.$(date +%s)"
  cat > "$CADDYFILE" <<CADDY
# remora
$DOMAIN {
	encode gzip
	reverse_proxy 127.0.0.1:8080
}
CADDY
  systemctl reload caddy || systemctl restart caddy
fi

if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then
  ufw allow 80/tcp >/dev/null; ufw allow 443/tcp >/dev/null
fi

for i in $(seq 1 20); do curl -fs http://127.0.0.1:8080/api/me >/dev/null && break; sleep 0.5; done
curl -fs http://127.0.0.1:8080/api/me >/dev/null || die "server did not start: journalctl -u remora"

if [ "$FIRST" = 1 ]; then
  # The password only matters for creating the first account; don't keep it on disk.
  sed -i '/^ADMIN_PASSWORD=/d' "$ENVFILE"
  cat <<DONE

Remora is running at https://$DOMAIN

  Username: admin
  Password: $ADMIN_PW      (shown once; you'll set up 2FA at first sign in)

If the page doesn't load yet: make sure the DNS A record for $DOMAIN points to this
server's IP address and ports 80 and 443 are open. Caddy gets the HTTPS certificate
automatically once DNS is right.
DONE
else
  echo; echo "Remora updated and restarted: https://$DOMAIN"
fi
