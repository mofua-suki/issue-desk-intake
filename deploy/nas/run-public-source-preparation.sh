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
      [ "$#" -ge 2 ] || { echo '--target には対象名が必要です' >&2; exit 1; }
      case $2 in ''|*[!a-z0-9-]*|-*) echo '対象名が不正です' >&2; exit 1 ;; esac
      targets="$targets $2"; shift 2 ;;
    *) echo '不明な引数です' >&2; exit 1 ;;
  esac
done
if [ "$all" = false ] && [ -z "$targets" ]; then
  echo '--target または --all を指定してください' >&2; exit 1
fi
if [ "$all" = true ] && [ -n "$targets" ]; then
  echo '--target と --all は併用できません' >&2; exit 1
fi
fail() { echo '公開候補の準備設定または実行状態が不正です' >&2; exit 1; }
case ${JOBS_REGISTRY:-} in /*) ;; *) fail ;; esac
case ${PREPARATION_ROOT:-} in /*) ;; *) fail ;; esac
case ${PREVIOUS_DIR:-} in ''|/*) ;; *) fail ;; esac
[ ! -L "$PREPARATION_ROOT" ] && [ -d "$PREPARATION_ROOT" ] || fail
[ "$(realpath -e -- "$PREPARATION_ROOT")" = "$PREPARATION_ROOT" ] || fail
owner=$(stat -c %u -- "$PREPARATION_ROOT") || fail
mode=$(stat -c %a -- "$PREPARATION_ROOT") || fail
[ "$owner" = "$(id -u)" ] || fail
# Require exactly owner-only permissions, including no special bits.
[ "$mode" = 700 ] || fail
exec 9< "$PREPARATION_ROOT" || fail
flock -n 9 || { echo '公開候補の準備は実行中です' >&2; exit 1; }
config=$(mktemp -d "$PREPARATION_ROOT/.preparation-config.XXXXXXXX") || fail
record=
trap 'rm -rf -- "$config"; [ -z "$record" ] || rm -f -- "$record"' EXIT
trap 'exit 1' HUP INT TERM
# Invalid target selections must not invalidate the previous successful preparation.
if [ -z "$targets" ]; then rm -f -- "$PREPARATION_ROOT/.latest-prepared" || fail; fi
node - "$config" $targets <<'NODE' || fail
const fs = require('node:fs'), path = require('node:path');
try {
const [dir, ...requested] = process.argv.slice(2);
function read(file) {
  if (!path.isAbsolute(file) || fs.realpathSync(file) !== file) throw Error('configuration');
  const st = fs.lstatSync(file);
  if (!st.isFile() || st.uid !== process.getuid() || (st.mode & 0o077) || st.nlink !== 1) throw Error('configuration');
  return JSON.parse(fs.readFileSync(file, 'utf8'));
}
function object(value) { return value && typeof value === 'object' && !Array.isArray(value); }
function save(name, value) { fs.writeFileSync(path.join(dir, name), JSON.stringify(value) + '\n', {mode: 0o600, flag: 'wx'}); }
const jobs = requested.length ? read(process.env.JOBS_REGISTRY) : JSON.parse(fs.readFileSync(process.env.JOBS_REGISTRY, 'utf8'));
if (!object(jobs) || !Object.keys(jobs).length) throw Error('jobs');
const selected = requested.length ? [...new Set(requested)] : Object.keys(jobs);
if (selected.some(id => !Object.hasOwn(jobs, id))) throw Error('unknown target');
save('targets.json', selected);
if (requested.length) {
  const filter = obj => Object.fromEntries(Object.entries(obj).filter(([id]) => selected.includes(id)));
  save('jobs.json', filter(jobs));
  if (process.env.MIRROR_REFRESH_REGISTRY) {
    const mirrors = read(process.env.MIRROR_REFRESH_REGISTRY);
    if (!object(mirrors)) throw Error('mirrors');
    const filtered = filter(mirrors);
    if (Object.keys(filtered).length) save('mirrors.json', filtered);
  }
  if (process.env.PUBLIC_SOURCE_SCAN_CONFIG) {
    const scan = read(process.env.PUBLIC_SOURCE_SCAN_CONFIG);
    if (!object(scan) || !Array.isArray(scan.exceptions)) throw Error('scan');
    save('scan.json', {...scan, exceptions: scan.exceptions.filter(x => x && selected.includes(x.target))});
  }
}
} catch { process.exitCode = 1; }
NODE
if [ -n "$targets" ]; then
  JOBS_REGISTRY="$config/jobs.json"
  if [ -n "${MIRROR_REFRESH_REGISTRY:-}" ]; then
    if [ -f "$config/mirrors.json" ]; then MIRROR_REFRESH_REGISTRY="$config/mirrors.json"; else MIRROR_REFRESH_REGISTRY=; fi
  fi
  if [ -n "${PUBLIC_SOURCE_SCAN_CONFIG:-}" ]; then PUBLIC_SOURCE_SCAN_CONFIG="$config/scan.json"; fi
fi
rm -f -- "$PREPARATION_ROOT/.latest-prepared" || fail
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ -n "${MIRROR_REFRESH_REGISTRY:-}" ]; then
  case $MIRROR_REFRESH_REGISTRY in /*) ;; *) fail ;; esac
  node "$SCRIPT_DIR/../../scripts/refresh-public-source-mirrors.cjs" "$MIRROR_REFRESH_REGISTRY" "$JOBS_REGISTRY" || fail
fi
output="$PREPARATION_ROOT/run-$(date +%s)-$$"
if [ -n "${PREVIOUS_DIR:-}" ]; then
  sh "$SCRIPT_DIR/../../scripts/run-public-source-jobs.sh" --prepare --registry "$JOBS_REGISTRY" --output "$output" --previous-dir "$PREVIOUS_DIR"
else
  sh "$SCRIPT_DIR/../../scripts/run-public-source-jobs.sh" --prepare --registry "$JOBS_REGISTRY" --output "$output"
fi
if [ -n "${PUBLIC_SOURCE_SCAN_CONFIG:-}" ]; then
  case $PUBLIC_SOURCE_SCAN_CONFIG in /*) ;; *) fail ;; esac
  node "$SCRIPT_DIR/../../scripts/scan-public-source-candidates.cjs" "$PUBLIC_SOURCE_SCAN_CONFIG" "$JOBS_REGISTRY" "$output" || fail
  for pending in "$output"/*.registry-pending.json; do
    [ -f "$pending" ] || continue
    node "$SCRIPT_DIR/../../scripts/fix-public-source-replacements.cjs" --apply "$JOBS_REGISTRY" "$output" || fail
    break
  done
fi
mv -- "$config/targets.json" "$output.targets.json" || fail
record=$(mktemp "$PREPARATION_ROOT/.latest-prepared.XXXXXXXX") || fail
printf '%s\n' "${output##*/}" > "$record" || fail
mv -f -- "$record" "$PREPARATION_ROOT/.latest-prepared" || fail
