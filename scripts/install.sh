#!/bin/bash
# Master ST installer — Ubuntu 22.04+ / Debian 12+
# one command: curl -fsSL https://github.com/abormze/master-st/releases/latest/download/install.sh | sudo bash
# usage: bash install.sh [port] [--passive]
#   --passive  never tune DVB adapters (safe to run next to Astra on the same cards)
# If /etc/astra/astra.conf exists and Master ST has no config yet, it is copied (channels, adapters).
# The admin password is then set to $MST_PASS (or a random one, printed at the end):
#   curl -fsSL .../install.sh | sudo MST_PASS=mypass bash
set -e
PORT=8000; EXTRA=""
for a in "$@"; do case "$a" in --passive|-passive) EXTRA="--passive";; *[!0-9]*|"") ;; *) PORT=$a;; esac; done
DIR=/opt/master-st
REL=${MST_RELEASE:-https://github.com/abormze/master-st/releases/latest/download}
[ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }
export DEBIAN_FRONTEND=noninteractive
if ! command -v curl >/dev/null || ! ldconfig -p | grep -q libdvbcsa; then
  apt-get update -qq; apt-get install -y -qq curl libdvbcsa1 >/dev/null || echo "warning: libdvbcsa1 not installed (BISS/CSA descrambling disabled)"
fi
if ss -ltn "sport = :$PORT" | grep -q LISTEN && ! systemctl is-active -q master-st; then
  echo "port $PORT is already in use (Astra?). run: bash install.sh <other-port>"; exit 1
fi
TMP=$(mktemp -d)
curl -fL --retry 3 -o "$TMP/master-st" "$REL/master-st-linux-amd64"
chmod 755 "$TMP/master-st"
"$TMP/master-st" -version
systemctl stop master-st 2>/dev/null || true
mkdir -p "$DIR" /etc/master-st
install -m 755 "$TMP/master-st" "$DIR/master-st"
rm -rf "$TMP"
if [ ! -f /etc/master-st/master-st.conf ] && [ -f /etc/astra/astra.conf ]; then
  cp /etc/astra/astra.conf /etc/master-st/master-st.conf; echo "imported /etc/astra/astra.conf"
  # Astra password hashes cannot be verified by Master ST: set the admin password again
  NP=${MST_PASS:-$(tr -dc 'A-Za-z0-9' </dev/urandom | head -c 12)}
  "$DIR/master-st" -c /etc/master-st/master-st.conf -reset-password admin "$NP" >/dev/null
  ADMINPASS=$NP
fi
"$DIR/master-st" init "$PORT" master-st $EXTRA
systemctl daemon-reload
systemctl enable --now master-st >/dev/null 2>&1
for i in $(seq 1 15); do curl -fs -o /dev/null "http://127.0.0.1:$PORT/" && break; sleep 1; done
IP=$(curl -fs -m 5 https://api.ipify.org || hostname -I | awk '{print $1}')
echo
echo "Master ST is running: http://$IP:$PORT"
echo "login: admin / ${ADMINPASS:-admin}"
echo "reset a password: $DIR/master-st -reset-password admin NEWPASS && systemctl restart master-st"
