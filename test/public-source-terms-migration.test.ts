import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import {
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  readFileSync,
  statSync,
  rmSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

test('旧登録を移行し公開木の差分を安全に一覧する', () => {
  const root = mkdtempSync(join(tmpdir(), 'terms-migration-'));
  try {
    const repo = join(root, 'repo'),
      bin = join(root, 'bin');
    mkdirSync(repo);
    mkdirSync(bin);
    const git = (...args: string[]) =>
      execFileSync('git', ['-C', repo, ...args], { encoding: 'utf8' }).trim();
    git('init', '-q');
    git('config', 'user.name', 'Test');
    git('config', 'user.email', 'test@example.invalid');
    const original = 'name internal-token\n';
    const section = 'heading\nprivate section\nend\n';
    writeFileSync(join(repo, 'terms.txt'), original);
    writeFileSync(join(repo, 'section.txt'), section);
    git('add', '.');
    git('commit', '-qm', 'fixture');
    const sha = git('rev-parse', 'HEAD');
    writeFileSync(
      join(bin, 'docker'),
      '#!/bin/sh\ncase " $* " in *" inspect "*) echo null;; esac\nexit 0\n',
      { mode: 0o755 },
    );
    const registry = join(root, 'registry.json'),
      output = join(root, 'migrated.json');
    const entry = {
      source: {
        repo,
        paths: ['terms.txt', 'section.txt'],
        replacements: [
          { path: 'terms.txt', from: original, to: 'name public-token\n' },
          { path: 'section.txt', from: section, to: 'heading\nend\n' },
        ],
        reject: [],
        ci: 'worker',
        verify: 'worker',
        image: 'example@sha256:' + '0'.repeat(64),
      },
      ref: 'HEAD',
      publicRepo: '/unused',
      publicRef: 'HEAD',
    };
    const originalRegistry = JSON.stringify({ example: entry });
    writeFileSync(registry, originalRegistry);
    const result = spawnSync(
      process.execPath,
      [
        resolve('scripts/migrate-public-source-terms.cjs'),
        '--registry',
        registry,
        '--target',
        'example',
        '--sha',
        sha,
        '--output',
        output,
      ],
      {
        encoding: 'utf8',
        env: { ...process.env, PATH: bin + ':' + process.env.PATH },
      },
    );
    assert.equal(result.status, 0, result.stderr);
    const migrated = JSON.parse(readFileSync(output, 'utf8')).example.source;
    assert.deepEqual(migrated.terms, [
      { from: 'internal-token', to: 'public-token' },
    ]);
    assert.deepEqual(migrated.exclude, ['section.txt']);
    assert.equal(statSync(output).mode & 0o777, 0o600);
    assert.equal(readFileSync(registry, 'utf8'), originalRegistry);
    const differences = result.stdout
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.ok(
      differences.some(
        (item) =>
          item.path === 'section.txt' &&
          item.type === 'deleted' &&
          item.removed === 2,
      ),
    );
    assert.doesNotMatch(
      result.stdout + result.stderr,
      /internal-token|private section/,
    );
    const again = spawnSync(
      process.execPath,
      [
        resolve('scripts/migrate-public-source-terms.cjs'),
        '--registry',
        registry,
        '--target',
        'example',
        '--sha',
        sha,
        '--output',
        output,
      ],
      {
        encoding: 'utf8',
        env: { ...process.env, PATH: bin + ':' + process.env.PATH },
      },
    );
    assert.notEqual(again.status, 0);
    assert.deepEqual(
      JSON.parse(readFileSync(output, 'utf8')).example.source,
      migrated,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
