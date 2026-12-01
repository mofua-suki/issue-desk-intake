import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';

const script = path.resolve('scripts/update-public-source-policy.cjs');
function fixture() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'policy-update-'));
  const prepared = path.join(dir, 'prepared');
  fs.mkdirSync(prepared, { mode: 0o700 });
  const write = (file: string, value: unknown) =>
    fs.writeFileSync(file, JSON.stringify(value), { mode: 0o600 });
  const old = 'a'.repeat(64),
    next = 'b'.repeat(64),
    commit = 'c'.repeat(40);
  const policy = path.join(dir, 'policy');
  const original = ` { "target": "alpha",\n "configSha256" : "${old}", "paths": ["a"], "extra": {"x": 1} }\n`;
  fs.writeFileSync(policy, original, { mode: 0o600 });
  const registry = path.join(dir, 'jobs.json');
  write(registry, { alpha: { policy } });
  const evidence = JSON.stringify({
    target: 'alpha',
    status: 'prepared',
    commit,
    configSha256: next,
  });
  fs.writeFileSync(path.join(prepared, 'alpha.json'), evidence, {
    mode: 0o600,
  });
  const record = {
    target: 'alpha',
    changed: ['source.replacements', 'source.paths'],
    beforeConfigSha256: old,
    afterConfigSha256: next,
  };
  const review = {
    target: 'alpha',
    status: 'clean',
    findings: [],
    commit,
    candidateSha256: createHash('sha256').update(evidence).digest('hex'),
  };
  const recordFile = path.join(prepared, 'alpha.registry-update.json');
  const reviewFile = path.join(prepared, 'alpha.ai-review.json');
  write(recordFile, record);
  write(reviewFile, review);
  return {
    dir,
    policy,
    original,
    old,
    next,
    record,
    review,
    recordFile,
    reviewFile,
    write,
    run: () =>
      spawnSync(
        process.execPath,
        [script, '--registry', registry, '--prepared-dir', prepared],
        { encoding: 'utf8' },
      ),
  };
}

test('clean review updates only the config hash and retains a private backup', (t) => {
  const f = fixture();
  t.after(() => fs.rmSync(f.dir, { recursive: true, force: true }));
  assert.equal(f.run().status, 0);
  assert.equal(
    fs.readFileSync(f.policy, 'utf8'),
    f.original.replace(f.old, f.next),
  );
  const backups = fs
    .readdirSync(f.dir)
    .filter((name) => name.startsWith('policy.backup-'));
  assert.equal(backups.length, 1);
  const backup = path.join(f.dir, backups[0]);
  assert.equal(fs.readFileSync(backup, 'utf8'), f.original);
  assert.equal(fs.statSync(backup).mode & 0o777, 0o600);
});

test('clean review with a note updates the policy', (t) => {
  const f = fixture();
  t.after(() => fs.rmSync(f.dir, { recursive: true, force: true }));
  f.write(f.reviewFile, {
    ...f.review,
    findings: [{ kind: 'internal-endpoint', path: 'README.md' }],
  });
  assert.equal(f.run().status, 0);
  assert.equal(
    fs.readFileSync(f.policy, 'utf8'),
    f.original.replace(f.old, f.next),
  );
});

test('other registry changes leave policy intact', (t) => {
  const f = fixture();
  t.after(() => fs.rmSync(f.dir, { recursive: true, force: true }));
  f.write(f.recordFile, {
    ...f.record,
    changed: ['source.paths', 'source.reject'],
  });
  assert.equal(f.run().status, 0);
  assert.equal(fs.readFileSync(f.policy, 'utf8'), f.original);
});

test('unclean, missing or mismatched AI reviews leave policy intact', (t) => {
  const f = fixture();
  t.after(() => fs.rmSync(f.dir, { recursive: true, force: true }));
  for (const review of [
    { ...f.review, status: 'flagged' },
    { ...f.review, status: 'failed' },
    null,
    { ...f.review, candidateSha256: 'd'.repeat(64) },
    { ...f.review, findings: [{ kind: 'other' }] },
    { ...f.review, findings: [{ kind: 'credential', path: 'README.md' }] },
    { ...f.review, commit: 'd'.repeat(40) },
  ]) {
    if (review) f.write(f.reviewFile, review);
    else fs.rmSync(f.reviewFile);
    assert.equal(f.run().status, 0);
    assert.equal(fs.readFileSync(f.policy, 'utf8'), f.original);
  }
});

test('missing registry update record leaves policy intact and succeeds', (t) => {
  const f = fixture();
  t.after(() => fs.rmSync(f.dir, { recursive: true, force: true }));
  fs.rmSync(f.recordFile);
  assert.equal(f.run().status, 0);
  assert.equal(fs.readFileSync(f.policy, 'utf8'), f.original);
});
