#!/usr/bin/env bash
# Turns a new Ubuntu 24.04 machine (2 CPUs, 4 GB) into the public demo, reset every two hours. Paste this where the
# cloud provider asks for a startup script or user data, or run it as root:
#   #!/bin/bash
#   export DOMAIN=spend.example.com
#   curl -fsSL https://raw.githubusercontent.com/QuangNg14/spend-guard/main/scripts/demo-server.sh | bash
# DOMAIN must point at the machine. Without it the demo uses a free sslip.io name made from the machine's address.
# Running it again updates the demo to the latest version, and changes the name if DOMAIN is set.
set -euo pipefail

main() {
  local dir=/opt/spend-guard
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -q
  apt-get install -yq ca-certificates cron curl docker.io docker-buildx docker-compose-v2 git util-linux
  systemctl enable --now docker cron

  if [ ! -e /swapfile ]; then # building the image needs more memory than running it
    fallocate -l 2G /swapfile
    chmod 600 /swapfile
    mkswap /swapfile
    swapon /swapfile
    echo '/swapfile none swap sw 0 0' >>/etc/fstab
  fi

  if [ -d "$dir/.git" ]; then
    git -C "$dir" pull --ff-only
  else
    git clone --depth 1 https://github.com/QuangNg14/spend-guard "$dir"
  fi
  cd "$dir"
  # The database is new after every reset, so its password can be too.
  local domain=${DOMAIN:-$(sed -n 's/^DOMAIN=//p' .env 2>/dev/null || true)}
  if [ -z "$domain" ]; then domain=$(curl -4fsS -m 10 https://api.ipify.org | tr . -).sslip.io; fi
  (umask 077 && printf 'DOMAIN=%s\nPOSTGRES_PASSWORD=%s\n' "$domain" "$(openssl rand -hex 24)" >.env)
  export DOMAIN=$domain

  docker build -t spend-guard .
  flock /run/spend-guard-demo.lock scripts/demo.sh
  cat >/etc/cron.d/spend-guard-demo <<CRON
0 */2 * * * root flock -n /run/spend-guard-demo.lock $dir/scripts/demo.sh 2>&1 | logger -t spend-guard-demo
CRON
  echo "the demo is at https://$domain"
}

main # after the whole file has arrived, so a broken download runs nothing
