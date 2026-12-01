#!/bin/sh
# The intake uses its own Antigravity login. Nothing from /state, the other AI
# homes, or the intake application is visible to the provider process.
set -eu
umask 077
profile=/data/agy/antigravity-cli
token=$profile/antigravity-oauth-token
binary=/opt/agent-tools/lib/antigravity/antigravity
[ -f "$token" ] && [ ! -L "$token" ] && [ -s "$token" ] || {
  printf '%s\n' 'Antigravity authentication required' >&2
  exit 78
}
policy=/app/deploy/nas/antigravity-intake-settings.json
# The intake holds the shared lock from authentication through execution.
if [ "$#:${1:-}" = 1:--check-auth ]; then
  set -- --print /usage --output-format json
fi
# Copy only the credential into a private directory. Bind that directory at a
# separate path to support atomic token replacement. Profile data is call-local.
scratch=/dev/shm/issue-desk-antigravity
[ ! -L "$scratch" ] && mkdir -p -- "$scratch" || exit 1
# The runner holds the shared lock. Remove copies left by an abrupt shutdown.
for stale in "$scratch"/call.*; do
  [ -d "$stale" ] && [ ! -L "$stale" ] || continue
  rm -rf -- "$stale"
done
work=$(mktemp -d "$scratch/call.XXXXXX")
saved_token=
cleanup() {
  rm -rf -- "$work"
  if [ -n "$saved_token" ]; then
    rm -f -- "$saved_token"
  fi
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cp -- "$token" "$work/antigravity-oauth-token"
# The writable tmpfs directory also lets the CLI replace the token by rename.
status=0
/opt/agent-tools/lib/antigravity/bwrap --unshare-all --share-net --die-with-parent --new-session \
  --ro-bind /usr/lib /usr/lib --ro-bind-try /usr/lib64 /usr/lib64 \
  --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
  --ro-bind /etc/ld.so.cache /etc/ld.so.cache \
  --ro-bind /etc/ssl/certs /etc/ssl/certs --ro-bind /etc/resolv.conf /etc/resolv.conf \
  --ro-bind /etc/hosts /etc/hosts --ro-bind /etc/nsswitch.conf /etc/nsswitch.conf \
  --dev /dev --tmpfs /tmp --dir /workspace --chdir /workspace \
  --dir /home/node --tmpfs /home/node/.gemini/config \
  --bind "$work" /home/node/.gemini/antigravity-cli \
  --ro-bind "$policy" /home/node/.gemini/antigravity-cli/settings.json \
  --ro-bind "$binary" /antigravity --remount-ro / --clearenv \
  --setenv HOME /home/node --setenv TMPDIR /tmp --setenv PATH /nonexistent \
  --setenv TZ "${TZ:-Asia/Tokyo}" --setenv AGY_CLI_DISABLE_AUTO_UPDATE true \
  /antigravity "$@" || status=$?
updated=$work/antigravity-oauth-token
if [ -f "$updated" ] && [ ! -L "$updated" ] && [ -s "$updated" ] && ! cmp -s "$updated" "$token"; then
  saved_token=$(mktemp "$profile/.intake-token.XXXXXX")
  cp -- "$updated" "$saved_token"
  mv -f -- "$saved_token" "$token"
  saved_token=
fi
exit "$status"
