#!/usr/bin/env bash
# Starts the public demo (scripts/demo.sh) inside a codespace, over plain HTTP on port 80. GitHub's port forwarding adds
# HTTPS and lets only the codespace's owner in.
set -euo pipefail
cd "$(dirname "$0")/.."
until docker info >/dev/null 2>&1; do sleep 1; done # the daemon starts together with the container
# Kept in .env, so that scripts/demo.sh can start over with new data later.
(umask 077 && printf 'DOMAIN=:80\nPOSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)" >.env)
docker build -t spend-guard .
scripts/demo.sh
