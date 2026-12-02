#!/bin/sh
set -eu
umask 077
PATH="$HOME/.local/bin:$PATH"
export PATH
targets=
all=false
while [ "$#" -gt 0 ]; do
  case $1 in
    --all) all=true; shift ;;
    --target)
      [ "$#" -ge 2 ] || { echo '対象名が必要です' >&2; exit 1; }
      case $2 in ''|*[!a-z0-9-]*|-*) echo '対象名が不正です' >&2; exit 1 ;; esac
      [ ${#2} -le 64 ] || { echo '対象名が不正です' >&2; exit 1; }
      targets="$targets $2"; shift 2 ;;
    *) echo '不明な引数です' >&2; exit 1 ;;
  esac
done
if { [ "$all" = false ] && [ -z "$targets" ]; } || { [ "$all" = true ] && [ -n "$targets" ]; }; then
  echo '--target または --all のどちらかを指定してください' >&2; exit 1
fi
# No sending configuration means preparation only. Partial configuration is an error.
if [ -z "${SEND_PREPARED_DIR:-}${SEND_PREPARATION_ROOT:-}${SEND_CONFIRMATIONS_DIR:-}${SEND_ISSUER_REGISTRY:-}" ]; then
  exit 0
fi
fail() { echo '公開送信の設定が不正です' >&2; exit 1; }
for value in "${JOBS_REGISTRY:-}" "${SEND_CONFIRMATIONS_DIR:-}" "${SEND_ISSUER_REGISTRY:-}"; do
  case "$value" in /*) ;; *) fail ;; esac
done
if [ -n "${SEND_PREPARATION_ROOT:-}" ]; then
  [ -z "${SEND_PREPARED_DIR:-}" ] || fail
  root=$SEND_PREPARATION_ROOT
  case $root in /*) ;; *) fail ;; esac
  [ ! -L "$root" ] && [ -d "$root" ] || fail
  [ "$(realpath -e -- "$root")" = "$root" ] || fail
  [ "$(stat -c %u -- "$root")" = "$(id -u)" ] && [ "$(stat -c %a -- "$root")" = 700 ] || fail
  exec 9< "$root" || fail
  flock -n 9 || fail
  record=$root/.latest-prepared
  [ ! -L "$record" ] && [ -f "$record" ] || fail
  [ "$(stat -c %u:%a:%h -- "$record")" = "$(id -u):600:1" ] || fail
  now=$(date +%s) || fail
  modified=$(stat -c %Y -- "$record") || fail
  [ "$modified" -le "$now" ] && [ $((now - modified)) -le 86400 ] || fail
  name=$(cat -- "$record") || fail
  [ "$(printf '%s\n' "$name" | wc -l)" -eq 1 ] || fail
  printf '%s\n' "$name" | LC_ALL=C grep -Eq '^run-[0-9]+-[0-9]+$' || fail
  [ "$(wc -c < "$record")" -eq "$((${#name} + 1))" ] || fail
  SEND_PREPARED_DIR=$root/$name
  [ ! -L "$SEND_PREPARED_DIR" ] && [ -d "$SEND_PREPARED_DIR" ] || fail
  [ "$(realpath -e -- "$SEND_PREPARED_DIR")" = "$SEND_PREPARED_DIR" ] || fail
  [ "$(stat -c %u:%a -- "$SEND_PREPARED_DIR")" = "$(id -u):700" ] || fail
else
  case ${SEND_PREPARED_DIR:-} in /*) ;; *) fail ;; esac
fi
# Verify the preparation selection before review, policy updates or sending.
selection_dir=$(mktemp -d "${TMPDIR:-/tmp}/public-source-selection.XXXXXXXX") || fail
trap 'rm -rf -- "$selection_dir"' 0
node - "$JOBS_REGISTRY" "$SEND_PREPARED_DIR" "$all" "$selection_dir/jobs.json" $targets <<'NODE' || { echo '準備済みの対象と送信対象が一致しません' >&2; exit 1; }
const fs = require('node:fs');
const path = require('node:path');
try {
  const [registry, dir, all, selection, ...requested] = process.argv.slice(2);
  if (!path.isAbsolute(registry) || fs.realpathSync(registry) !== path.normalize(registry)) throw Error();
  const registryStat = fs.lstatSync(registry);
  if (!registryStat.isFile() || registryStat.uid !== process.getuid() ||
      (registryStat.mode & 0o077) || registryStat.nlink !== 1) throw Error();
  const jobs = JSON.parse(fs.readFileSync(registry, 'utf8'));
  if (!jobs || typeof jobs !== 'object' || Array.isArray(jobs)) throw Error();
  const valid = id => typeof id === 'string' && /^[a-z0-9][a-z0-9-]{0,63}$/.test(id);
  const registered = Object.keys(jobs);
  if (!registered.length || !registered.every(valid)) throw Error();
  const record = dir + '.targets.json';
  let prepared;
  try {
    const st = fs.lstatSync(record);
    if (!st.isFile() || st.uid !== process.getuid() || (st.mode & 0o077) || st.nlink !== 1) throw Error();
    prepared = JSON.parse(fs.readFileSync(record, 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
    prepared = fs.readdirSync(dir).filter(name => /^[a-z0-9][a-z0-9-]{0,63}\.json$/.test(name)).map(name => name.slice(0, -5));
  }
  if (!Array.isArray(prepared) || !prepared.length || !prepared.every(valid) || new Set(prepared).size !== prepared.length) throw Error();
  if (all === 'true' ? registered.length !== prepared.length || registered.some(id => !prepared.includes(id)) :
      requested.some(id => !registered.includes(id) || !prepared.includes(id))) throw Error();
  const selected = all === 'true' ? registered : requested;
  fs.writeFileSync(selection, JSON.stringify(Object.fromEntries(selected.map(id => [id, jobs[id]]))), { mode: 0o600, flag: 'wx' });
} catch { process.exitCode = 1; }
NODE
set --
if [ "$all" = false ]; then
  for target in $targets; do set -- "$@" --target "$target"; done
else
  set -- --all
fi
if [ "${SEND_WAIT_SECONDS+x}" = x ]; then
  case $SEND_WAIT_SECONDS in ''|*[!0-9]*|0|0*) fail ;; esac
  [ ${#SEND_WAIT_SECONDS} -le 4 ] && [ "$SEND_WAIT_SECONDS" -le 3600 ] || fail
  set -- "$@" --wait-seconds "$SEND_WAIT_SECONDS"
fi
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
review_registry=$selection_dir/jobs.json
if [ "$all" = true ]; then review_registry=$JOBS_REGISTRY; fi
node "$SCRIPT_DIR/../../scripts/review-public-source-candidates.cjs" --registry "$review_registry" --prepared-dir "$SEND_PREPARED_DIR" || :
node "$SCRIPT_DIR/../../scripts/update-public-source-policy.cjs" --registry "$review_registry" --prepared-dir "$SEND_PREPARED_DIR" || :
rm -rf -- "$selection_dir"
trap - 0
# Pass only paths and a minimal environment; issuance stays inside the approved entry.
exec env -i PATH="$PATH" HOME=/nonexistent node "$SCRIPT_DIR/../../scripts/run-approved-public-source-jobs.cjs" \
  --registry "$JOBS_REGISTRY" --prepared-dir "$SEND_PREPARED_DIR" \
  --confirmations-dir "$SEND_CONFIRMATIONS_DIR" --issuer-registry "$SEND_ISSUER_REGISTRY" "$@"
