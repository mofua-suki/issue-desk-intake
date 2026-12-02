import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  copyFileSync,
  chmodSync,
  existsSync,
  linkSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from 'node:fs';
import path from 'node:path';
import { createHash } from 'node:crypto';

const root = path.resolve(import.meta.dirname, '..');
function fixture() {
  const dir = mkdtempSync(path.join(root, '.sending-timer-'));
  const nas = path.join(dir, 'deploy/nas');
  const scripts = path.join(dir, 'scripts');
  mkdirSync(nas, { recursive: true });
  mkdirSync(scripts);
  for (const name of [
    'run-public-source-preparation.sh',
    'run-public-source-sending.sh',
  ])
    copyFileSync(path.join(root, 'deploy/nas', name), path.join(nas, name));
  copyFileSync(
    path.join(root, 'scripts/update-public-source-policy.cjs'),
    path.join(scripts, 'update-public-source-policy.cjs'),
  );
  const runs = path.join(dir, 'runs');
  mkdirSync(runs, { mode: 0o700 });
  const log = path.join(dir, 'calls');
  writeFileSync(
    path.join(scripts, 'run-public-source-jobs.sh'),
    `#!/bin/sh\nprintf 'prepare:%s\\n' "\${GH_TOKEN-unset}" >> '${log}'\nwhile [ "$#" -gt 0 ]; do case "$1" in --output) out=$2; shift 2;; *) shift;; esac; done\nmkdir "$out"\n[ ! -f '${dir}/fail' ]\n`,
  );
  writeFileSync(
    path.join(scripts, 'review-public-source-candidates.cjs'),
    `
const fs = require('node:fs');
const path = require('node:path');
const { createHash } = require('node:crypto');
if (require.main !== module) {
  module.exports = require(${JSON.stringify(path.join(root, 'scripts/review-public-source-candidates.cjs'))});
} else {
const dir = process.argv[process.argv.indexOf('--prepared-dir') + 1];
const jobs = JSON.parse(fs.readFileSync(process.argv[process.argv.indexOf('--registry') + 1]));
if (fs.existsSync(dir)) {
  for (const name of fs.readdirSync(dir)) {
    if (!name.endsWith('.json') || name.endsWith('.ai-review.json')) continue;
    if (!Object.hasOwn(jobs, name.slice(0, -5))) continue;
    const bytes = fs.readFileSync(path.join(dir, name));
    const candidate = JSON.parse(bytes);
    if (candidate.status !== 'prepared') continue;
    const review = { target: candidate.target, status: 'clean', commit: candidate.commit,
      candidateSha256: createHash('sha256').update(bytes).digest('hex'), findings: fs.existsSync(${JSON.stringify(path.join(dir, 'note'))}) ? [{kind:'internal-endpoint',path:'README.md'}] : [] };
    fs.writeFileSync(path.join(dir, candidate.target + '.ai-review.json'), JSON.stringify(review), { mode: 0o600 });
  }
}
}
`,
  );
  writeFileSync(
    path.join(scripts, 'run-approved-public-source-jobs.cjs'),
    `
const fs = require('node:fs');
fs.appendFileSync(${JSON.stringify(log)}, JSON.stringify({args: process.argv.slice(2), env: process.env}) + '\\n');
const status = fs.readFileSync(${JSON.stringify(path.join(dir, 'status'))}, 'utf8').trim();
console.log('one: ' + status);
process.exitCode = status === 'waiting' ? 2 : status === 'failed' ? 1 : 0;
`,
  );
  writeFileSync(path.join(dir, 'status'), 'merged');
  writeFileSync(
    path.join(dir, 'jobs'),
    JSON.stringify({
      one: {
        entry: 'public-source',
        registry: path.join(dir, 'registry.json'),
      },
    }),
    { mode: 0o600 },
  );
  const env = {
    ...process.env,
    JOBS_REGISTRY: path.join(dir, 'jobs'),
    PREPARATION_ROOT: runs,
    SEND_PREPARED_DIR: path.join(dir, 'approved'),
    SEND_CONFIRMATIONS_DIR: path.join(dir, 'confirmations'),
    SEND_ISSUER_REGISTRY: path.join(dir, 'issuer'),
    GH_TOKEN: 'synthetic-secret',
  };
  const run = (
    name: string,
    values: Record<string, string> = {},
    args = ['--all'],
  ) =>
    spawnSync('sh', [path.join(nas, name), ...args], {
      env: { ...env, ...values },
      encoding: 'utf8',
    });
  return { dir, log, env, run };
}

test('引数なしの送信', () => {
  const f = fixture();
  try {
    const result = f.run('run-public-source-sending.sh', {}, []);
    assert.equal(result.status, 1);
    assert.match(result.stderr, /--target/);
    assert.equal(existsSync(f.log), false);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('準備の対象が intake だけのとき --all と --target worker は送らない', () => {
  const f = fixture();
  try {
    mkdirSync(f.env.SEND_PREPARED_DIR);
    writeFileSync(
      f.env.JOBS_REGISTRY,
      JSON.stringify({ intake: {}, worker: {} }),
    );
    writeFileSync(path.join(f.env.SEND_PREPARED_DIR, 'intake.json'), '{}');
    for (const args of [['--all'], ['--target', 'worker']]) {
      const result = f.run('run-public-source-sending.sh', {}, args);
      assert.equal(result.status, 1, result.stderr);
      assert.equal(existsSync(f.log), false);
    }
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('--target intake だけを送る', () => {
  const f = fixture();
  try {
    mkdirSync(f.env.SEND_PREPARED_DIR);
    writeFileSync(
      f.env.JOBS_REGISTRY,
      JSON.stringify({ intake: {}, worker: {} }),
    );
    for (const id of ['intake', 'worker'])
      writeFileSync(path.join(f.env.SEND_PREPARED_DIR, id + '.json'), '{}');
    const result = f.run('run-public-source-sending.sh', {}, [
      '--target',
      'intake',
    ]);
    assert.equal(result.status, 0, result.stderr);
    const args = JSON.parse(readFileSync(f.log, 'utf8')).args;
    assert.deepEqual(args.slice(8), ['--target', 'intake']);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('安全でない元レジストリではレビューも方針更新も送信もしない', () => {
  for (const unsafe of ['permissions', 'symlink', 'hardlink'] as const) {
    const f = fixture();
    try {
      mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
      const policy = path.join(f.dir, 'policy');
      const before = JSON.stringify({
        target: 'intake',
        configSha256: 'a'.repeat(64),
      });
      writeFileSync(policy, before, { mode: 0o600 });
      writeFileSync(
        f.env.JOBS_REGISTRY,
        JSON.stringify({ intake: { policy } }),
      );
      writeFileSync(
        path.join(f.env.SEND_PREPARED_DIR, 'intake.json'),
        JSON.stringify({
          target: 'intake',
          status: 'prepared',
          commit: 'b'.repeat(40),
          configSha256: 'c'.repeat(64),
        }),
        { mode: 0o600 },
      );
      writeFileSync(
        path.join(f.env.SEND_PREPARED_DIR, 'intake.registry-update.json'),
        JSON.stringify({
          target: 'intake',
          changed: ['source.paths'],
          beforeConfigSha256: 'a'.repeat(64),
          afterConfigSha256: 'c'.repeat(64),
        }),
        { mode: 0o600 },
      );
      if (unsafe === 'permissions') chmodSync(f.env.JOBS_REGISTRY, 0o622);
      else if (unsafe === 'symlink') {
        const actual = path.join(f.dir, 'actual-jobs');
        copyFileSync(f.env.JOBS_REGISTRY, actual);
        rmSync(f.env.JOBS_REGISTRY);
        symlinkSync(actual, f.env.JOBS_REGISTRY);
      } else {
        linkSync(f.env.JOBS_REGISTRY, path.join(f.dir, 'jobs-link'));
      }
      const result = f.run('run-public-source-sending.sh', {}, [
        '--target',
        'intake',
      ]);
      assert.equal(result.status, 1, unsafe);
      assert.equal(
        existsSync(path.join(f.env.SEND_PREPARED_DIR, 'intake.ai-review.json')),
        false,
        unsafe,
      );
      assert.equal(readFileSync(policy, 'utf8'), before, unsafe);
      assert.equal(existsSync(f.log), false, unsafe);
    } finally {
      rmSync(f.dir, { recursive: true, force: true });
    }
  }
});

test('初期 PATH に Node がなくても HOME の固定版で送信する', () => {
  const f = fixture();
  try {
    const home = path.join(f.dir, 'home');
    const bin = path.join(f.dir, 'bin');
    mkdirSync(path.join(home, '.local/bin'), { recursive: true });
    mkdirSync(bin);
    symlinkSync(process.execPath, path.join(home, '.local/bin/node'));
    for (const name of ['sh', 'mktemp', 'dirname', 'rm', 'env'])
      symlinkSync(`/usr/bin/${name}`, path.join(bin, name));
    mkdirSync(f.env.SEND_PREPARED_DIR);
    writeFileSync(path.join(f.env.SEND_PREPARED_DIR, 'one.json'), '{}');
    const result = f.run('run-public-source-sending.sh', {
      HOME: home,
      PATH: bin,
    });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(JSON.parse(readFileSync(f.log, 'utf8')).args.at(-1), '--all');
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('準備後に承認済み保存先で一巡し、待ちと失敗は同じ候補で再実行する', () => {
  const f = fixture();
  try {
    mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
    writeFileSync(path.join(f.env.SEND_PREPARED_DIR, 'one.json'), '{}');
    // The service does not supply credentials to preparation.
    const prep = f.run('run-public-source-preparation.sh', { GH_TOKEN: '' });
    assert.equal(prep.status, 0, prep.stderr);
    for (const [status, code] of [
      ['merged', 0],
      ['waiting', 2],
      ['failed', 1],
      ['published', 0],
    ] as const) {
      writeFileSync(path.join(f.dir, 'status'), status);
      const result = f.run('run-public-source-sending.sh');
      assert.equal(result.status, code, result.stderr);
      assert.match(result.stdout, new RegExp(`one: ${status}`));
      assert.doesNotMatch(result.stdout + result.stderr, /synthetic-secret/);
    }
    const calls = readFileSync(f.log, 'utf8').trim().split('\n');
    assert.equal(calls[0], 'prepare:');
    assert.equal(calls.length, 5);
    for (const line of calls.slice(1)) {
      const call = JSON.parse(line);
      assert.deepEqual(call.args, [
        '--registry',
        f.env.JOBS_REGISTRY,
        '--prepared-dir',
        f.env.SEND_PREPARED_DIR,
        '--confirmations-dir',
        f.env.SEND_CONFIRMATIONS_DIR,
        '--issuer-registry',
        f.env.SEND_ISSUER_REGISTRY,
        '--all',
      ]);
      assert.equal(call.env.GH_TOKEN, undefined);
      assert.doesNotMatch(line, /synthetic-secret/);
    }
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('指定対象だけをレビューして方針更新し送信する', () => {
  const f = fixture();
  try {
    const scripts = path.join(f.dir, 'scripts');
    for (const name of [
      'run-approved-public-source-jobs.cjs',
      'public-source-release-policy.cjs',
    ])
      copyFileSync(path.join(root, 'scripts', name), path.join(scripts, name));
    const repo = path.join(f.dir, 'repo');
    mkdirSync(repo);
    const git = (...args: string[]) => {
      const result = spawnSync('git', ['-C', repo, ...args], {
        encoding: 'utf8',
      });
      assert.equal(result.status, 0, result.stderr);
      return result.stdout.trim();
    };
    git('init', '-q');
    git('config', 'user.name', 'Fixture');
    git('config', 'user.email', 'fixture@example.invalid');
    writeFileSync(path.join(repo, 'README.md'), 'before\n');
    git('add', '.');
    git('commit', '-qm', 'base');
    git('branch', '-M', 'main');
    const base = git('rev-parse', 'HEAD');
    writeFileSync(path.join(repo, 'README.md'), 'after\n');
    git('add', '.');
    const tree = git('write-tree');
    const commitResult = spawnSync(
      'git',
      ['-C', repo, 'commit-tree', tree, '-p', base],
      { input: 'candidate\n', encoding: 'utf8' },
    );
    assert.equal(commitResult.status, 0, commitResult.stderr);
    const entry = {
      source: { repo, paths: ['README.md'], ci: 'intake', verify: 'intake' },
      ref: 'refs/heads/main',
      publicRepo: repo,
      publicRef: 'refs/heads/main',
      send: { repository: 'example/project', base: 'refs/heads/main' },
    };
    const config = createHash('sha256')
      .update(
        JSON.stringify({
          target: 'one',
          ...entry,
          source: { ...entry.source, sha: undefined },
        }),
      )
      .digest('hex');
    const old = 'a'.repeat(64);
    const policy = path.join(f.dir, 'policy');
    const registry = path.join(f.dir, 'registry');
    const write = (file: string, value: unknown) =>
      writeFileSync(file, JSON.stringify(value), { mode: 0o600 });
    write(registry, { one: entry });
    const workerPolicy = path.join(f.dir, 'worker-policy');
    write(f.env.JOBS_REGISTRY, {
      one: { entry: 'public-source', registry, policy },
      worker: { entry: 'public-source', registry, policy: workerPolicy },
    });
    write(policy, {
      target: 'one',
      repository: entry.send.repository,
      base: entry.send.base,
      publicRepo: repo,
      publicRef: entry.publicRef,
      sourceRepo: repo,
      sourceRef: entry.ref,
      preparedRoot: f.dir,
      configSha256: old,
      generatorSha256: 'b'.repeat(64),
      ciSha256: 'c'.repeat(64),
      ci: 'intake',
      verify: 'intake',
      paths: ['README.md'],
    });
    mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
    mkdirSync(path.join(f.env.SEND_PREPARED_DIR, 'one.tree'), { mode: 0o700 });
    mkdirSync(f.env.SEND_CONFIRMATIONS_DIR, { mode: 0o700 });
    write(f.env.SEND_ISSUER_REGISTRY, {});
    write(path.join(f.env.SEND_PREPARED_DIR, 'one.json'), {
      target: 'one',
      status: 'prepared',
      commit: commitResult.stdout.trim(),
      inputSha: base,
      publicBase: base,
      generatedTree: tree,
      configSha256: config,
      generatorSha256: 'b'.repeat(64),
      ciSha256: 'c'.repeat(64),
    });
    write(path.join(f.env.SEND_PREPARED_DIR, 'one.registry-update.json'), {
      target: 'one',
      changed: ['source.paths'],
      beforeConfigSha256: old,
      afterConfigSha256: config,
    });
    const workerCandidate = JSON.parse(
      readFileSync(path.join(f.env.SEND_PREPARED_DIR, 'one.json'), 'utf8'),
    );
    workerCandidate.target = 'worker';
    write(path.join(f.env.SEND_PREPARED_DIR, 'worker.json'), workerCandidate);
    write(path.join(f.env.SEND_PREPARED_DIR, 'worker.registry-update.json'), {
      target: 'worker',
      changed: ['source.paths'],
      beforeConfigSha256: old,
      afterConfigSha256: config,
    });
    const workerPolicyData = JSON.parse(readFileSync(policy, 'utf8'));
    workerPolicyData.target = 'worker';
    write(workerPolicy, workerPolicyData);
    const workerBefore = readFileSync(workerPolicy, 'utf8');
    writeFileSync(path.join(f.dir, 'note'), '');
    writeFileSync(
      path.join(scripts, 'publish-public-source.sh'),
      `#!/bin/sh\nprintf '{"status":"preview","target":"one","confirmation":"${'d'.repeat(64)}","repository":"example/project","head":"${commitResult.stdout.trim()}","base":"${base}","tree":"${tree}"}\\n'\n`,
    );
    writeFileSync(
      path.join(scripts, 'issue-public-source-github-app.cjs'),
      "process.stdout.write('issued');",
    );
    writeFileSync(
      path.join(scripts, 'run-public-source-jobs.cjs'),
      `require('node:fs').appendFileSync(${JSON.stringify(f.log)}, 'sent\\n'); console.log('merged');`,
    );
    const result = f.run('run-public-source-sending.sh', {}, [
      '--target',
      'one',
    ]);
    assert.equal(JSON.parse(readFileSync(policy, 'utf8')).configSha256, config);
    assert.equal(
      existsSync(path.join(f.env.SEND_PREPARED_DIR, 'worker.ai-review.json')),
      false,
    );
    assert.equal(readFileSync(workerPolicy, 'utf8'), workerBefore);
    assert.equal(result.status, 0, result.stderr + result.stdout);
    assert.equal(
      result.stdout,
      'one: AI検査の注意 1件（送信は止めない）\none: merged\n',
    );
    assert.equal(readFileSync(f.log, 'utf8'), 'sent\n');
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('成功した準備だけを最新候補として送信する', () => {
  const f = fixture();
  try {
    const config = {
      SEND_PREPARED_DIR: '',
      SEND_PREPARATION_ROOT: f.env.PREPARATION_ROOT,
    };
    const record = path.join(f.env.PREPARATION_ROOT, '.latest-prepared');
    for (let i = 0; i < 2; i++) {
      assert.equal(f.run('run-public-source-preparation.sh').status, 0);
      assert.equal(f.run('run-public-source-sending.sh', config).status, 0);
    }
    const sent = readFileSync(f.log, 'utf8')
      .trim()
      .split('\n')
      .filter((x) => x.startsWith('{'))
      .map((x) => JSON.parse(x).args[3]);
    assert.equal(sent.length, 2);
    assert.notEqual(sent[0], sent[1]);
    writeFileSync(path.join(f.dir, 'fail'), '');
    assert.notEqual(f.run('run-public-source-preparation.sh').status, 0);
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    rmSync(path.join(f.dir, 'fail'));
    assert.equal(f.run('run-public-source-preparation.sh').status, 0);
    utimesSync(record, 1, 1);
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    writeFileSync(record, '../outside\n');
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    rmSync(record);
    symlinkSync(sent[0], record);
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    rmSync(record);
    mkdirSync(record);
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    rmSync(record, { recursive: true });
    const linkName = 'run-123-456';
    symlinkSync(sent[0], path.join(f.env.PREPARATION_ROOT, linkName));
    writeFileSync(record, linkName + '\n', { mode: 0o600 });
    assert.notEqual(f.run('run-public-source-sending.sh', config).status, 0);
    const locked = spawnSync(
      'flock',
      [
        '-n',
        f.env.PREPARATION_ROOT,
        'sh',
        path.join(f.dir, 'deploy/nas/run-public-source-sending.sh'),
        '--all',
      ],
      { env: { ...f.env, ...config }, encoding: 'utf8' },
    );
    assert.notEqual(locked.status, 0);
    assert.equal(
      readFileSync(f.log, 'utf8')
        .trim()
        .split('\n')
        .filter((x) => x.startsWith('{')).length,
      2,
    );
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('未設定なら送信せず、不完全または相対パスの設定は送信前に失敗する', () => {
  const f = fixture();
  try {
    const empty = {
      SEND_PREPARED_DIR: '',
      SEND_CONFIRMATIONS_DIR: '',
      SEND_ISSUER_REGISTRY: '',
    };
    assert.equal(
      f.run('run-public-source-preparation.sh', { GH_TOKEN: '' }).status,
      0,
    );
    assert.equal(f.run('run-public-source-sending.sh', empty).status, 0);
    for (const values of [
      { ...empty, SEND_PREPARED_DIR: '/approved' },
      { SEND_CONFIRMATIONS_DIR: 'relative' },
      { JOBS_REGISTRY: '' },
    ]) {
      const result = f.run('run-public-source-sending.sh', values);
      assert.notEqual(result.status, 0);
      assert.doesNotMatch(
        result.stdout + result.stderr,
        /synthetic-secret|relative/,
      );
    }
    assert.equal(existsSync(f.log), true);
    assert.equal(readFileSync(f.log, 'utf8').trim().split('\n').length, 1);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('実際の一巡入口は登録対象を検査し、承認済み候補だけを送る', () => {
  const f = fixture();
  try {
    const scripts = path.join(f.dir, 'scripts');
    copyFileSync(
      path.join(root, 'scripts/run-approved-public-source-jobs.cjs'),
      path.join(scripts, 'run-approved-public-source-jobs.cjs'),
    );
    copyFileSync(
      path.join(root, 'scripts/public-source-release-policy.cjs'),
      path.join(scripts, 'public-source-release-policy.cjs'),
    );
    writeFileSync(
      path.join(scripts, 'publish-public-source.sh'),
      `#!/bin/sh\nprintf '{"status":"preview","target":"%s","confirmation":"${'a'.repeat(64)}"}\\n' "$3"\n`,
    );
    mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
    mkdirSync(f.env.SEND_CONFIRMATIONS_DIR, { mode: 0o700 });
    const registry = path.join(f.dir, 'registry');
    const jobs = Object.fromEntries(
      ['one', 'two'].map((id) => [id, { entry: 'public-source', registry }]),
    );
    writeFileSync(f.env.JOBS_REGISTRY, JSON.stringify(jobs), { mode: 0o600 });
    writeFileSync(registry, JSON.stringify({ one: {}, two: {} }), {
      mode: 0o600,
    });
    writeFileSync(f.env.SEND_ISSUER_REGISTRY, '{}', { mode: 0o600 });
    for (const id of ['one', 'two']) {
      mkdirSync(path.join(f.env.SEND_PREPARED_DIR, id + '.tree'), {
        mode: 0o700,
      });
      writeFileSync(
        path.join(f.env.SEND_PREPARED_DIR, id + '.json'),
        JSON.stringify({
          target: id,
          status: 'prepared',
          commit: 'a'.repeat(40),
        }),
        { mode: 0o600 },
      );
      writeFileSync(
        path.join(f.env.SEND_CONFIRMATIONS_DIR, id),
        'a'.repeat(64),
        { mode: 0o600 },
      );
    }
    writeFileSync(
      path.join(scripts, 'issue-public-source-github-app.cjs'),
      "process.stdout.write('issued-secret');",
    );
    writeFileSync(
      path.join(scripts, 'run-public-source-jobs.cjs'),
      `
const fs = require('node:fs');
const input = fs.readFileSync(0, 'utf8');
if (input !== 'issued-secret' || JSON.stringify(process.env).includes(input) || process.argv.join(' ').includes(input)) process.exit(1);
fs.appendFileSync(${JSON.stringify(f.log)}, process.argv[6] + '\\n');
console.log('merged');
`,
    );
    const result = f.run('run-public-source-sending.sh');
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, 'one: merged\ntwo: merged\n');
    assert.equal(readFileSync(f.log, 'utf8'), 'one\ntwo\n');
    assert.doesNotMatch(
      result.stdout + result.stderr + readFileSync(f.log, 'utf8'),
      /issued-secret|synthetic-secret/,
    );
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('実際の一巡と送信入口は確認値の不一致を拒否し非準備候補を発行しない', () => {
  const f = fixture();
  try {
    const scripts = path.join(f.dir, 'scripts');
    for (const name of [
      'run-approved-public-source-jobs.cjs',
      'public-source-release-policy.cjs',
      'run-public-source-jobs.cjs',
      'run-public-source-jobs-send.cjs',
    ])
      copyFileSync(path.join(root, 'scripts', name), path.join(scripts, name));
    mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
    mkdirSync(f.env.SEND_CONFIRMATIONS_DIR, { mode: 0o700 });
    const ids = ['mismatch', 'no-diff', 'skipped'];
    const registry = path.join(f.dir, 'registry');
    writeFileSync(
      f.env.JOBS_REGISTRY,
      JSON.stringify(
        Object.fromEntries(
          ids.map((id) => [id, { entry: 'public-source', registry }]),
        ),
      ),
      { mode: 0o600 },
    );
    writeFileSync(
      registry,
      JSON.stringify(Object.fromEntries(ids.map((id) => [id, {}]))),
      { mode: 0o600 },
    );
    writeFileSync(f.env.SEND_ISSUER_REGISTRY, '{}', { mode: 0o600 });
    for (const id of ids) {
      mkdirSync(path.join(f.env.SEND_PREPARED_DIR, id + '.tree'), {
        mode: 0o700,
      });
      writeFileSync(
        path.join(f.env.SEND_PREPARED_DIR, id + '.json'),
        JSON.stringify({
          target: id,
          status: id === 'mismatch' ? 'prepared' : id,
        }),
        { mode: 0o600 },
      );
      writeFileSync(
        path.join(f.env.SEND_CONFIRMATIONS_DIR, id),
        'a'.repeat(64),
        { mode: 0o600 },
      );
    }
    writeFileSync(
      path.join(scripts, 'issue-public-source-github-app.cjs'),
      `require('node:fs').appendFileSync(${JSON.stringify(f.log)}, process.argv[3] + '\\n'); process.stdout.write('issued');`,
    );
    writeFileSync(
      path.join(scripts, 'publish-public-source.sh'),
      `#!/bin/sh\ncase "$*" in *--confirm*) echo sent >> '${f.log}';; *) printf '{"status":"preview","target":"mismatch","confirmation":"%064d"}\\n' 0;; esac\n`,
    );
    const result = f.run('run-public-source-sending.sh');
    assert.equal(result.status, 1);
    assert.equal(
      result.stdout,
      'mismatch: failed（preview）\nno-diff: failed（policy）\nskipped: failed（policy）\n',
    );
    assert.equal(existsSync(f.log), false);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('定時の待ち設定は範囲内だけを一巡入口へ渡す', () => {
  const f = fixture();
  try {
    mkdirSync(f.env.SEND_PREPARED_DIR);
    writeFileSync(path.join(f.env.SEND_PREPARED_DIR, 'one.json'), '{}');
    for (const value of ['1', '3600']) {
      assert.equal(
        f.run('run-public-source-sending.sh', { SEND_WAIT_SECONDS: value })
          .status,
        0,
      );
      const call = JSON.parse(
        readFileSync(f.log, 'utf8').trim().split('\n').at(-1)!,
      );
      assert.deepEqual(call.args.slice(-2), ['--wait-seconds', value]);
    }
    const before = readFileSync(f.log, 'utf8');
    for (const value of ['', '0', '3601', '-1', '1.5', '01', 'abc'])
      assert.notEqual(
        f.run('run-public-source-sending.sh', { SEND_WAIT_SECONDS: value })
          .status,
        0,
      );
    assert.equal(readFileSync(f.log, 'utf8'), before);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('待ち対象だけ同じ候補で再確認し、変更や期限では再送しない', () => {
  for (const scenario of [
    'failed',
    'skipped',
    'candidate',
    'base',
    'confirmation',
    'preview',
    'deadline',
    'deadline-only',
  ]) {
    const f = fixture();
    try {
      const scripts = path.join(f.dir, 'scripts');
      for (const name of [
        'run-approved-public-source-jobs.cjs',
        'public-source-release-policy.cjs',
      ])
        copyFileSync(
          path.join(root, 'scripts', name),
          path.join(scripts, name),
        );
      mkdirSync(f.env.SEND_PREPARED_DIR, { mode: 0o700 });
      mkdirSync(f.env.SEND_CONFIRMATIONS_DIR, { mode: 0o700 });
      const registry = path.join(f.dir, 'registry');
      writeFileSync(
        f.env.JOBS_REGISTRY,
        JSON.stringify(
          Object.fromEntries(
            ['one', 'two'].map((id) => [
              id,
              { entry: 'public-source', registry },
            ]),
          ),
        ),
        { mode: 0o600 },
      );
      writeFileSync(registry, JSON.stringify({ one: {}, two: {} }), {
        mode: 0o600,
      });
      writeFileSync(f.env.SEND_ISSUER_REGISTRY, '{}', { mode: 0o600 });
      for (const id of ['one', 'two']) {
        mkdirSync(path.join(f.env.SEND_PREPARED_DIR, id + '.tree'), {
          mode: 0o700,
        });
        const evidence =
          id === 'two' &&
          (scenario === 'skipped' || scenario === 'deadline-only')
            ? {
                target: id,
                status: 'skipped',
                inputSha: '1'.repeat(40),
                configSha256: '2'.repeat(64),
                generatorSha256: '3'.repeat(64),
                ciSha256: '4'.repeat(64),
                treeSha256: '5'.repeat(64),
              }
            : {
                target: id,
                status: 'prepared',
                commit: 'a'.repeat(40),
                publicBase: 'b'.repeat(40),
              };
        writeFileSync(
          path.join(f.env.SEND_PREPARED_DIR, id + '.json'),
          JSON.stringify(evidence),
          { mode: 0o600 },
        );
        writeFileSync(
          path.join(f.env.SEND_CONFIRMATIONS_DIR, id),
          'a'.repeat(64),
          { mode: 0o600 },
        );
      }
      writeFileSync(
        path.join(scripts, 'publish-public-source.sh'),
        `#!/bin/sh\nhead=$(cat '${f.env.SEND_PREPARED_DIR}/one.json')\nnode -e 'const e=JSON.parse(process.argv[1]); console.log(JSON.stringify({status:"preview",target:process.argv[2],confirmation:"a".repeat(64),head:e.commit,base:e.publicBase,extra:process.argv[3]}))' "$head" "$3" "$(cat '${f.dir}/preview' 2>/dev/null || :)"\n`,
      );
      writeFileSync(
        path.join(scripts, 'issue-public-source-github-app.cjs'),
        "process.stdout.write('issued');",
      );
      writeFileSync(
        path.join(scripts, 'run-public-source-jobs.cjs'),
        `
const fs = require('node:fs');
const id = process.argv[6], log = ${JSON.stringify(f.log)}, dir = ${JSON.stringify(f.env.SEND_PREPARED_DIR)}, scenario = ${JSON.stringify(scenario)};
const evidence = JSON.parse(fs.readFileSync(dir + '/' + id + '.json'));
let calls = fs.existsSync(log) ? fs.readFileSync(log, 'utf8') : '';
fs.appendFileSync(log, id + ':' + evidence.commit + '\\n');
if (id === 'two') { console.log('failed'); process.exit(1); }
if (!calls.includes('one:')) {
  if (scenario === 'candidate' || scenario === 'base') { evidence[scenario === 'candidate' ? 'commit' : 'publicBase'] = 'c'.repeat(40); fs.writeFileSync(dir + '/one.json', JSON.stringify(evidence)); }
  if (scenario === 'confirmation') fs.writeFileSync(${JSON.stringify(path.join(f.env.SEND_CONFIRMATIONS_DIR, 'one'))}, 'b'.repeat(64));
  if (scenario === 'preview') fs.writeFileSync(${JSON.stringify(path.join(f.dir, 'preview'))}, 'changed');
  console.log('waiting'); process.exit(2);
}
console.log('merged');
`,
      );
      const result = f.run('run-public-source-sending.sh', {
        SEND_WAIT_SECONDS: scenario.startsWith('deadline') ? '1' : '2',
      });
      const calls = readFileSync(f.log, 'utf8').trim().split('\n');
      assert.equal(
        calls.filter((x) => x.startsWith('two:')).length,
        scenario === 'skipped' || scenario === 'deadline-only' ? 0 : 1,
        scenario,
      );
      assert.deepEqual(
        calls.filter((x) => x.startsWith('one:')),
        Array(scenario === 'failed' || scenario === 'skipped' ? 2 : 1).fill(
          'one:' + 'a'.repeat(40),
        ),
        scenario,
      );
      assert.match(
        result.stdout,
        scenario.startsWith('deadline')
          ? /one: waiting/
          : scenario === 'failed' || scenario === 'skipped'
            ? /one: merged/
            : /one: failed/,
      );
      assert.equal(
        result.status,
        scenario === 'skipped' ? 0 : scenario === 'deadline-only' ? 2 : 1,
      );
    } finally {
      rmSync(f.dir, { recursive: true, force: true });
    }
  }
});
