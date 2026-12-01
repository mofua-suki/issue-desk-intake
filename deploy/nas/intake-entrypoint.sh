#!/bin/sh
set -eu
config=${ISSUE_DESK_CONFIG:-/state/config.local.json}
if [ ! -f "$config" ]; then
  echo 'Serverの設定ファイルがありません。' >&2
  exit 1
fi
mkdir -p /data/codex /data/claude
(umask 077; mkdir -p /data/agy/antigravity-cli)
if [ ! -e "$HOME/.gemini" ] && [ ! -L "$HOME/.gemini" ]; then
  ln -s /data/agy "$HOME/.gemini"
fi
if [ ! -e /data/agy/antigravity-cli/settings.json ]; then
  (umask 077; set -C; cat /app/deploy/nas/antigravity-intake-settings.json > /data/agy/antigravity-cli/settings.json) ||
    test -f /data/agy/antigravity-cli/settings.json
fi
exec /usr/local/bin/intake --config "$config" --application-dir /app --assets /app/client/dist
