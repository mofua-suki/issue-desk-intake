#!/bin/sh
# Worker が固定テストの前に流す整形（fleet.json の formatCommand）。固定検証（scripts/verify.sh）が
# 検査する整形（TypeScript・JavaScript の prettier と Go の gofmt）を書き込みで行う。整形だけで
# 固定テストに落ちて、実装AIに直させるのを防ぐ。
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
NODE=${NODE:-node}
PNPM=${PNPM:-pnpm}
GOFMT=${GOFMT:-gofmt}
cd "$ROOT"
"$PNPM" --dir client install --frozen-lockfile --ignore-scripts --ignore-pnpmfile --config.minimum-release-age=20160 --config.confirmModulesPurge=false
"$NODE" scripts/check-ts-quality.ts format-write
"$GOFMT" -w server
