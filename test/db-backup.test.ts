import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';

const containerId = '1234567890abcdef'.repeat(4);

function runBackup(mode: string, container = 'target.db') {
  const dir = mkdtempSync(join(tmpdir(), 'db-backup-test-'));
  try {
    const bin = join(dir, 'bin');
    const backup = join(dir, 'backups');
    const calls = join(dir, 'calls');
    mkdirSync(bin);
    mkdirSync(backup);
    writeFileSync(
      join(backup, 'issue-desk-db-20200101-000000.dump'),
      'existing backup',
    );
    const before = snapshot(backup);
    const docker = join(bin, 'docker');
    writeFileSync(
      docker,
      `#!/bin/sh
printf '%s\\n' "$1" >> "$CALLS"
case "$1:$MODE" in
  ps:running) printf '%s\\n' 'abcdef0123456789 other-db running' '${containerId} target.db running' ;;
  ps:absent) printf '%s\\n' 'abcdef0123456789 targetXdb running' ;;
  ps:stopped) printf '%s\\n' '${containerId} target.db exited' ;;
  ps:paused) printf '%s\\n' '${containerId} target.db paused' ;;
  ps:connection) echo 'Cannot connect to Docker daemon' >&2; exit 1 ;;
  ps:permission) echo 'permission denied' >&2; exit 1 ;;
  exec:running) printf 'mock dump data' ;;
  *) exit 2 ;;
esac
`,
    );
    chmodSync(docker, 0o755);
    const result = spawnSync('sh', [resolve('deploy/nas/db-backup.sh')], {
      encoding: 'utf8',
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        ISSUE_DESK_DB_CONTAINER: container,
        ISSUE_DESK_DB_BACKUP_DIR: backup,
        MODE: mode,
        CALLS: calls,
      },
    });
    return {
      result,
      before,
      after: snapshot(backup),
      calls: readFileSync(calls, 'utf8').trim().split('\n'),
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function snapshot(dir: string) {
  return Object.fromEntries(
    readdirSync(dir)
      .sort()
      .map((name) => [name, readFileSync(join(dir, name), 'utf8')]),
  );
}

test('running database creates a nonempty backup', () => {
  for (const container of [
    'target.db',
    containerId,
    containerId.slice(0, 12),
  ]) {
    const { result, before, after, calls } = runBackup('running', container);
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /\[db-backup:success\]/);
    const added = Object.keys(after).filter((name) => !(name in before));
    assert.equal(added.length, 1);
    assert.match(added[0], /^issue-desk-db-\d{8}-\d{6}\.dump$/);
    assert.equal(after[added[0]], 'mock dump data');
    assert.deepEqual(calls, ['ps', 'exec']);
  }
});

test('absent and stopped databases leave backups unchanged', () => {
  for (const mode of ['absent', 'stopped']) {
    const { result, before, after, calls } = runBackup(mode);
    assert.equal(result.status, 0, mode);
    assert.match(result.stdout, /\[db-backup:skipped:not-running\]/, mode);
    assert.deepEqual(after, before, mode);
    assert.deepEqual(calls, ['ps'], mode);
  }
});

test('docker connection and permission failures fail without touching backups', () => {
  for (const [mode, reason] of [
    ['connection', /Cannot connect/],
    ['permission', /permission denied/],
  ] as const) {
    const { result, before, after, calls } = runBackup(mode);
    assert.notEqual(result.status, 0, mode);
    assert.match(result.stdout, /\[db-backup:failed\].*照会に失敗/, mode);
    assert.match(result.stderr, reason, mode);
    assert.doesNotMatch(
      result.stdout + result.stderr,
      /\[db-backup:skipped:not-running\]/,
      mode,
    );
    assert.deepEqual(after, before, mode);
    assert.deepEqual(calls, ['ps'], mode);
  }
});

test('paused database fails without touching backups', () => {
  const { result, before, after, calls } = runBackup('paused');
  assert.notEqual(result.status, 0);
  assert.match(result.stdout, /\[db-backup:failed\].*paused/);
  assert.doesNotMatch(
    result.stdout + result.stderr,
    /\[db-backup:skipped:not-running\]/,
  );
  assert.deepEqual(after, before);
  assert.deepEqual(calls, ['ps']);
});
