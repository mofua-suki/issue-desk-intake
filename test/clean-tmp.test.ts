import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  existsSync,
  symlinkSync,
  rmSync,
  copyFileSync,
  chmodSync,
} from 'node:fs';
import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { tmpdir } from 'node:os';

const script = path.resolve('scripts/clean-tmp.ts');
test('許可された2か所の下を消し、危険な指定は残す', () => {
  const home = mkdtempSync(path.join(tmpdir(), 'clean-home-'));
  const scratchBase = `/tmp/claude-${process.getuid!()}`;
  mkdirSync(scratchBase, { recursive: true });
  const scratch = mkdtempSync(path.join(scratchBase, 'clean-test-'));
  const repo = path.join(home, 'repo');
  const temporary = path.join(repo, '.tmp');
  const outside = path.join(home, 'outside');
  const deployment = path.join(home, 'Workspace', 'issue-desk-intake');
  try {
    mkdirSync(path.join(repo, '.git'), { recursive: true });
    mkdirSync(temporary);
    mkdirSync(outside);
    mkdirSync(path.join(deployment, '.git'), { recursive: true });
    mkdirSync(path.join(deployment, '.tmp'));
    writeFileSync(path.join(scratch, 'file'), 'scratch');
    mkdirSync(path.join(temporary, 'folder'));
    writeFileSync(path.join(temporary, 'folder', 'file'), 'work');
    const run = (cwd: string, ...args: string[]) =>
      spawnSync(process.execPath, [script, ...args], {
        cwd,
        env: { ...process.env, HOME: home },
        encoding: 'utf8',
      });
    const ok = run(
      repo,
      path.join(scratch, 'file'),
      path.join(temporary, 'folder'),
      path.join(temporary, 'missing'),
    );
    assert.equal(ok.status, 0, ok.stderr);
    assert.equal(existsSync(path.join(scratch, 'file')), false);
    assert.equal(existsSync(path.join(temporary, 'folder')), false);
    symlinkSync(outside, path.join(temporary, 'link'));
    mkdirSync(path.join(temporary, '.git'));
    writeFileSync(path.join(temporary, '.git', 'config'), 'protected');
    symlinkSync(path.join(temporary, '.git'), path.join(temporary, 'git-link'));
    const cases = [
      outside,
      temporary,
      scratchBase,
      `${temporary}/../.git`,
      path.join(temporary, 'link'),
      path.join(temporary, '.git'),
      path.join(temporary, 'git-link', 'config'),
      path.join(temporary, 'git-link', 'missing'),
      path.join(deployment, '.tmp'),
    ];
    for (const item of cases) {
      const result = run(repo, item);
      assert.equal(result.status, 1, item);
      assert.notEqual(result.stderr.trim(), '', item);
      if (!item.endsWith('/missing'))
        assert.equal(existsSync(item), true, item);
    }
    assert.equal(existsSync(path.join(temporary, '.git', 'config')), true);
    const deploymentFile = path.join(deployment, '.tmp', 'file');
    writeFileSync(deploymentFile, 'protected');
    const refused = run(deployment, deploymentFile);
    assert.equal(refused.status, 1);
    assert.notEqual(refused.stderr.trim(), '');
    assert.equal(existsSync(deploymentFile), true);
    const mixedFile = path.join(temporary, 'mixed');
    writeFileSync(mixedFile, 'remove');
    const mixed = run(repo, outside, mixedFile);
    assert.equal(mixed.status, 1);
    assert.equal(existsSync(outside), true);
    assert.equal(existsSync(mixedFile), false);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
    rmSync(home, { recursive: true, force: true });
  }
});

test('ホーム下のGitでない作業フォルダーだけで一時ファイルを片付ける', () => {
  const home = mkdtempSync(path.join(tmpdir(), 'clean-cwd-home-'));
  const outside = mkdtempSync(path.join(tmpdir(), 'clean-cwd-outside-'));
  const work = path.join(home, 'work');
  const deployment = path.join(home, 'Workspace', 'issue-desk-intake');
  const linked = path.join(home, 'linked');
  try {
    for (const dir of [work, outside, home, deployment]) {
      mkdirSync(path.join(dir, '.tmp'), { recursive: true });
      writeFileSync(path.join(dir, '.tmp', 'file'), 'temporary');
    }
    mkdirSync(path.join(work, '.tmp', 'folder'));
    writeFileSync(path.join(work, '.tmp', 'folder', 'file'), 'temporary');
    mkdirSync(linked);
    symlinkSync(path.join(outside, '.tmp'), path.join(linked, '.tmp'));
    const run = (cwd: string, ...args: string[]) =>
      spawnSync(process.execPath, [script, ...args], {
        cwd,
        env: { ...process.env, HOME: home },
        encoding: 'utf8',
      });
    const file = path.join(work, '.tmp', 'file');
    const folder = path.join(work, '.tmp', 'folder');
    const result = run(work, file, folder);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(existsSync(file), false);
    assert.equal(existsSync(folder), false);
    for (const dir of [outside, home, deployment, linked]) {
      const target = path.join(dir, '.tmp', 'file');
      const refused = run(dir, target);
      assert.equal(refused.status, 1, dir);
      assert.notEqual(refused.stderr.trim(), '', dir);
      assert.equal(existsSync(target), true, dir);
    }
  } finally {
    rmSync(home, { recursive: true, force: true });
    rmSync(outside, { recursive: true, force: true });
  }
});

test('両方の配布窓口は PATH より配布済み Node で片付ける', () => {
  const home = mkdtempSync(path.join(tmpdir(), 'clean-desk-'));
  const repo = path.join(home, 'repo');
  const bin = path.join(home, 'bin');
  const env = {
    ...process.env,
    HOME: home,
    DIR: repo,
    PATH: `${bin}:/usr/bin:/bin`,
  };
  try {
    mkdirSync(path.join(repo, 'deploy/nas'), { recursive: true });
    mkdirSync(path.join(repo, 'deploy/clients/remote-control'), {
      recursive: true,
    });
    mkdirSync(path.join(repo, '.git'));
    mkdirSync(path.join(repo, '.tmp'));
    mkdirSync(path.join(home, '.issue-desk'), { recursive: true });
    mkdirSync(path.join(home, '.local/bin'), { recursive: true });
    mkdirSync(bin);
    symlinkSync(process.execPath, path.join(home, '.local/bin/node'));
    writeFileSync(
      path.join(bin, 'node'),
      '#!/bin/sh\necho old-node >&2\nexit 42\n',
      { mode: 0o755 },
    );
    for (const name of ['update-desk-access.sh', 'update-desk-scripts.sh'])
      copyFileSync(
        path.resolve('deploy/nas', name),
        path.join(repo, 'deploy/nas', name),
      );
    copyFileSync(
      path.resolve('deploy/nas/desk-pc-routes.json'),
      path.join(repo, 'deploy/nas/desk-pc-routes.json'),
    );
    copyFileSync(
      path.resolve('deploy/clients/remote-control/desk-access.sh'),
      path.join(repo, 'deploy/clients/remote-control/desk-access.sh'),
    );
    writeFileSync(path.join(repo, 'deploy/nas/intake.sh'), 'exit 1\n');
    writeFileSync(
      path.join(home, '.issue-desk/scripts-root'),
      `${process.cwd()}\n`,
    );
    const install = spawnSync(
      'sh',
      [
        '-c',
        '. "$DIR/deploy/nas/update-desk-access.sh"; say() { :; }; desk_access',
      ],
      { env, encoding: 'utf8' },
    );
    assert.equal(install.status, 0, install.stderr);
    const linux = spawnSync(
      'sh',
      [
        '-c',
        '. "$1"; linux_desk_access_body',
        'sh',
        path.resolve('deploy/clients/remote-control/desk-access.sh'),
      ],
      { env, encoding: 'utf8' },
    );
    assert.equal(linux.status, 0, linux.stderr);
    const pcDesk = path.join(home, '.issue-desk/pc-desk');
    writeFileSync(pcDesk, linux.stdout);
    chmodSync(pcDesk, 0o700);
    for (const desk of [path.join(home, '.issue-desk/desk'), pcDesk]) {
      const target = path.join(repo, '.tmp', 'file');
      writeFileSync(target, 'temporary');
      const result = spawnSync(desk, ['clean-tmp.ts', target], {
        cwd: repo,
        env,
        encoding: 'utf8',
      });
      assert.equal(result.status, 0, result.stderr);
      assert.equal(existsSync(target), false);
      const work = path.join(home, 'consultation');
      mkdirSync(path.join(work, '.tmp'), { recursive: true });
      const consultationTarget = path.join(work, '.tmp', 'file');
      writeFileSync(consultationTarget, 'temporary');
      const consultation = spawnSync(
        desk,
        ['clean-tmp.ts', consultationTarget],
        {
          cwd: work,
          env,
          encoding: 'utf8',
        },
      );
      assert.equal(consultation.status, 0, consultation.stderr);
      assert.equal(existsSync(consultationTarget), false);
    }
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});
