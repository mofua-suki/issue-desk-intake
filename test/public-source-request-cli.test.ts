import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  readdirSync,
  readFileSync,
  statSync,
  rmSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { spawnSync } from 'node:child_process';

test('要求CLIは正しい名前だけ0600で書く', () => {
  const root = mkdtempSync(join(tmpdir(), 'public-request-'));
  try {
    const dir = join(root, 'requests');
    mkdirSync(dir, { mode: 0o700 });
    const registry = join(root, 'jobs.json');
    writeFileSync(registry, JSON.stringify({ intake: {}, worker: {} }), {
      mode: 0o600,
    });
    const run = (...args: string[]) =>
      spawnSync(
        process.execPath,
        [resolve('scripts/request-public-source.cjs'), ...args],
        {
          env: {
            ...process.env,
            JOBS_REGISTRY: registry,
            PUBLIC_SOURCE_REQUESTS_DIR: dir,
          },
          encoding: 'utf8',
        },
      );
    for (const target of ['intake', 'worker', 'all']) {
      const before = new Set(readdirSync(dir));
      assert.equal(run(target).status, 0);
      const created = readdirSync(dir).filter((name) => !before.has(name));
      assert.equal(created.length, 1);
      assert.match(created[0], /\.request$/);
      assert.equal(readFileSync(join(dir, created[0]), 'utf8'), target + '\n');
      assert.equal(statSync(join(dir, created[0])).mode & 0o777, 0o600);
    }
    for (const target of ['', 'unknown', 'a/b']) {
      const before = readdirSync(dir);
      assert.equal(run(target).status, 1);
      assert.deepEqual(readdirSync(dir), before);
    }
    const before = new Set(readdirSync(dir));
    assert.equal(run('intake', '--prepare-only').status, 0);
    const created = readdirSync(dir).filter((name) => !before.has(name));
    assert.equal(created.length, 1);
    assert.equal(
      readFileSync(join(dir, created[0]), 'utf8'),
      'intake\nprepare-only\n',
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
