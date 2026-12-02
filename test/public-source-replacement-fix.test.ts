import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync, execFileSync } from 'node:child_process';

function fixture(
  t: any,
  options: {
    disabled?: boolean;
    answer?: string;
    noScan?: boolean;
    scanFails?: boolean;
    terms?: boolean;
    claude?: boolean;
    alias?: boolean;
  } = {},
) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'public-fix-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const p = (...parts: string[]) => path.join(dir, ...parts);
  for (const name of [
    'source',
    'public',
    'bin',
    'home',
    'home/.issue-desk',
    'runs',
  ])
    fs.mkdirSync(p(name), { recursive: true, mode: 0o700 });
  const git = (repo: string, ...args: string[]) =>
    execFileSync('git', ['-C', p(repo), ...args], { encoding: 'utf8' }).trim();
  for (const repo of ['source', 'public']) {
    git(repo, 'init', '-q');
    git(repo, 'config', 'user.name', 'Fixture');
    git(repo, 'config', 'user.email', 'fixture@example.invalid');
    fs.writeFileSync(
      p(repo, 'file.txt'),
      repo === 'source'
        ? 'new source\nprivate-reject-word\nghp_' + 'A'.repeat(36) + '\n'
        : 'public base\n',
    );
    git(repo, 'add', '.');
    git(repo, 'commit', '-qm', 'fixture');
  }
  const source = {
    repo: p('source'),
    paths: ['file.txt'],
    replacements: [
      {
        path: 'file.txt',
        from: 'old private source\n',
        to: 'old public version\n',
      },
    ],
    reject: ['private-reject-word'],
    ci: 'intake',
    verify: 'intake',
    image: 'example@sha256:' + 'a'.repeat(64),
  };
  if (options.terms)
    Object.assign(source, {
      paths: [],
      replacements: [],
      terms: [{ from: 'private-reject-word', to: 'public-word' }],
    });
  if (options.alias)
    Object.assign(source, { outputs: { 'file.txt': 'published/file.txt' } });
  const registration = {
    source,
    ref: 'HEAD',
    publicRepo: p('public'),
    publicRef: 'HEAD',
  };
  const registry = p('registry.json'),
    jobs = p('jobs.json');
  const original = Buffer.from(JSON.stringify({ alpha: registration }));
  fs.writeFileSync(registry, original, { mode: 0o600 });
  fs.writeFileSync(
    jobs,
    JSON.stringify({ alpha: { entry: 'public-source', registry } }),
    { mode: 0o600 },
  );
  fs.writeFileSync(p('scan.json'), JSON.stringify({ exceptions: [] }), {
    mode: 0o600,
  });
  const desk = {
    status: 200,
    bodyType: 'json',
    redacted: false,
    body: {
      disables: options.disabled
        ? [{ provider: 'codex' }, { provider: 'claude' }]
        : [],
      providers: [
        { id: 'codex', ready: !options.claude },
        { id: 'claude', ready: true },
      ],
    },
  };
  fs.writeFileSync(
    p('home/.issue-desk/desk-pc'),
    '#!/bin/sh\nprintf %s ' + JSON.stringify(JSON.stringify(desk)) + '\n',
    { mode: 0o700 },
  );
  fs.writeFileSync(
    p('bin/docker'),
    `#!${process.execPath}\nconst a=process.argv; if(a.includes('inspect')) process.stdout.write('null'); else if(a.includes('format')) process.stdout.write('{}'); else if(a.includes('dir')) { if (${options.scanFails ? 'true' : 'false'}) process.exit(1); process.stdout.write('[]'); }\n`,
    { mode: 0o700 },
  );
  fs.writeFileSync(
    p('bin/codex'),
    `#!${process.execPath}\nconst fs=require('fs'); let s=''; process.stdin.on('data',x=>s+=x); process.stdin.on('end',()=>{fs.writeFileSync(${JSON.stringify(p('ai-input'))},JSON.stringify({args:process.argv.slice(2),stdin:s})); const a=process.argv; fs.writeFileSync(a[a.indexOf('-o')+1],JSON.stringify({content:${JSON.stringify(options.answer ?? 'safe public version\n')}}));});\n`,
    { mode: 0o700 },
  );
  fs.writeFileSync(
    p('bin/claude'),
    `#!${process.execPath}\nconst fs=require('fs'); let s=''; process.stdin.on('data',x=>s+=x); process.stdin.on('end',()=>{fs.writeFileSync(${JSON.stringify(p('ai-input'))},JSON.stringify({args:process.argv.slice(2),stdin:s})); process.stdout.write(JSON.stringify({structured_output:{content:${JSON.stringify(options.answer ?? 'safe public version\n')}}}));});\n`,
    { mode: 0o700 },
  );
  const result = spawnSync(
    'sh',
    [path.resolve('deploy/nas/run-public-source-preparation.sh'), '--all'],
    {
      encoding: 'utf8',
      env: {
        ...process.env,
        HOME: p('home'),
        PATH: p('bin') + ':' + process.env.PATH,
        JOBS_REGISTRY: jobs,
        PREPARATION_ROOT: p('runs'),
        PUBLIC_SOURCE_SCAN_CONFIG: options.noScan ? '' : p('scan.json'),
      },
    },
  );
  const run = fs.readdirSync(p('runs')).find((n) => n.startsWith('run-'));
  return { dir, p, result, registry, original, run: run ? p('runs', run) : '' };
}

test('衝突を修復し検査後に登録と控えを保存する', (t) => {
  const f = fixture(t);
  assert.equal(f.result.status, 0, f.result.stdout + f.result.stderr);
  assert.match(f.result.stdout, /alpha: prepared/);
  const replacement = JSON.parse(fs.readFileSync(f.registry, 'utf8')).alpha
    .source.replacements[0];
  assert.match(replacement.from, /new source/);
  assert.equal(replacement.to, 'safe public version\n');
  const record = JSON.parse(
    fs.readFileSync(path.join(f.run, 'alpha.registry-update.json'), 'utf8'),
  );
  assert.deepEqual(record.files, ['file.txt']);
  assert.deepEqual(
    fs.readFileSync(path.join(f.dir, record.backup)),
    f.original,
  );
  assert.equal(
    fs.statSync(path.join(f.dir, record.backup)).mode & 0o777,
    0o600,
  );
});

test('禁止語の残る回答は失敗し登録を変更しない', (t) => {
  const f = fixture(t, { answer: 'private-reject-word\n' });
  assert.equal(f.result.status, 1);
  assert.match(f.result.stdout, /alpha: 失敗/);
  assert.deepEqual(fs.readFileSync(f.registry), f.original);
});

test('両AIが無効なら元の衝突を表示し呼び出さない', (t) => {
  const f = fixture(t, { disabled: true });
  assert.equal(f.result.status, 1);
  assert.match(f.result.stdout, /失敗（置換元と3方向マージが衝突: file\.txt）/);
  assert.equal(fs.existsSync(f.p('ai-input')), false);
  assert.deepEqual(fs.readFileSync(f.registry), f.original);
});

test('AI入力には禁止語と資格情報と置換元と入力リポジトリを含めない', (t) => {
  const f = fixture(t);
  assert.equal(f.result.status, 0, f.result.stderr + f.result.stdout);
  const captured = JSON.parse(fs.readFileSync(f.p('ai-input'), 'utf8'));
  const input = [captured.stdin, ...captured.args].join('\n');
  for (const secret of [
    'private-reject-word',
    'ghp_' + 'A'.repeat(36),
    'old private source\n',
    f.p('source'),
  ])
    assert.equal(input.includes(secret), false);
});

test('機密検査が未設定または失敗なら登録を更新しない', (t) => {
  for (const option of [{ noScan: true }, { scanFails: true }]) {
    const f = fixture(t, option);
    assert.equal(f.result.status, option.noScan ? 0 : 1, f.result.stderr);
    assert.deepEqual(fs.readFileSync(f.registry), f.original);
    assert.equal(
      fs.existsSync(path.join(f.run, 'alpha.registry-update.json')),
      false,
    );
  }
});

test('対応表方式の自動収録ファイルも修復して検査する', (t) => {
  const f = fixture(t, { terms: true });
  assert.equal(f.result.status, 0, f.result.stderr + f.result.stdout);
  const source = JSON.parse(fs.readFileSync(f.registry, 'utf8')).alpha.source;
  assert.deepEqual(source.paths, ['file.txt']);
  assert.equal(source.replacements[0].to, 'safe public version\n');
  assert.equal(
    fs.readFileSync(path.join(f.run, 'alpha.tree/file.txt'), 'utf8'),
    'safe public version\n',
  );
  assert.match(f.result.stdout, /alpha: prepared/);
});

test('公開名を元のパスに戻してClaudeの構造化回答で修復する', (t) => {
  const f = fixture(t, { alias: true, claude: true });
  assert.equal(f.result.status, 0, f.result.stderr + f.result.stdout);
  const record = JSON.parse(
    fs.readFileSync(path.join(f.run, 'alpha.registry-update.json'), 'utf8'),
  );
  assert.deepEqual(record.files, ['file.txt']);
  assert.equal(
    fs.readFileSync(path.join(f.run, 'alpha.tree/published/file.txt'), 'utf8'),
    'safe public version\n',
  );
});
