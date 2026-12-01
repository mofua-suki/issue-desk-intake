import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import {
  run as review,
  reviewCriteria,
} from '../scripts/review-public-source-candidates.cjs';

const script = fileURLToPath(
  new URL('../scripts/review-public-source-candidates.cjs', import.meta.url),
);
function fixture(t: any) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'review-test-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const f = (...p: string[]) => path.join(root, ...p);
  for (const d of ['repo', 'prepared', 'bin', 'home', 'home/.issue-desk'])
    fs.mkdirSync(f(d), { mode: 0o700 });
  const git = (...args: string[]) => {
    const r = spawnSync('git', ['-C', f('repo'), ...args], {
      encoding: 'utf8',
      env: {
        ...process.env,
        GIT_CONFIG_NOSYSTEM: '1',
        GIT_CONFIG_GLOBAL: '/dev/null',
      },
    });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.trim();
  };
  git('init', '-q');
  git('config', 'user.name', 'Fixture');
  git('config', 'user.email', 'fixture@example.invalid');
  fs.writeFileSync(f('repo/README.md'), 'old\n');
  git('add', '.');
  git('commit', '-qm', 'base');
  const base = git('rev-parse', 'HEAD');
  fs.writeFileSync(f('repo/README.md'), 'public candidate line\n');
  git('add', '.');
  git('commit', '-qm', 'candidate');
  const evidence = {
    target: 'alpha',
    status: 'prepared',
    publicBase: base,
    commit: git('rev-parse', 'HEAD'),
    generatedTree: git('rev-parse', 'HEAD^{tree}'),
  };
  const bytes = JSON.stringify(evidence);
  fs.writeFileSync(f('prepared/alpha.json'), bytes, { mode: 0o600 });
  fs.writeFileSync(
    f('jobs.json'),
    JSON.stringify({
      alpha: { entry: 'public-source', registry: f('registry.json') },
    }),
    { mode: 0o600 },
  );
  fs.writeFileSync(
    f('registry.json'),
    JSON.stringify({
      alpha: {
        publicRepo: f('repo'),
        source: { repo: f('private-repo') },
        reject: ['private-reject-word'],
        replacements: [{ from: 'private-replacement-value' }],
      },
    }),
    { mode: 0o600 },
  );
  const executable = (file: string, content: string) =>
    fs.writeFileSync(file, content, { mode: 0o700 });
  const setDesk = (disables: string[] = [], failure = false) =>
    executable(
      f('home/.issue-desk/desk-pc'),
      failure
        ? '#!/bin/sh\nexit 1\n'
        : `#!/bin/sh\nprintf '%s' '${JSON.stringify({
            status: 200,
            body: {
              disables: disables.map((provider) => ({ provider })),
              providers: [
                { id: 'codex', ready: true },
                { id: 'claude', ready: true },
              ],
            },
            bodyType: 'json',
            redacted: false,
          })}'\n`,
    );
  setDesk();
  const fake = (name: string, body: string) =>
    executable(f('bin', name), `#!/usr/bin/env node\n${body}\n`);
  const args = ['--registry', f('jobs.json'), '--prepared-dir', f('prepared')];
  const run = (timeout?: number, inProcess = false) => {
    if (timeout !== undefined || inProcess) {
      const previousPath = process.env.PATH;
      const previousHome = process.env.HOME;
      try {
        process.env.PATH = f('bin') + ':' + previousPath;
        process.env.HOME = f('home');
        return { status: review(args, timeout), stderr: '' };
      } finally {
        if (previousPath === undefined) delete process.env.PATH;
        else process.env.PATH = previousPath;
        if (previousHome === undefined) delete process.env.HOME;
        else process.env.HOME = previousHome;
      }
    }
    return spawnSync(process.execPath, [script, ...args], {
      encoding: 'utf8',
      cwd: root,
      env: {
        ...process.env,
        PATH: f('bin') + ':' + process.env.PATH,
        HOME: f('home'),
        TEST_SECRET: 'fixture-token-secret',
      },
    });
  };
  const record = () =>
    JSON.parse(fs.readFileSync(f('prepared/alpha.ai-review.json'), 'utf8'));
  return { f, fake, setDesk, run, record, evidence, bytes, executable };
}
const codex = (response: string) =>
  `require('fs').writeFileSync(process.argv[process.argv.indexOf('-o')+1], ${JSON.stringify(response)});`;
test('公開候補の削除行をAIに送らない', (t) => {
  const x = fixture(t);
  const clean = JSON.stringify({ verdict: 'clean', findings: [] });
  const capture = `require('fs').writeFileSync(${JSON.stringify(x.f('capture'))}, require('fs').readFileSync(0, 'utf8'));`;
  x.fake('codex', `${capture} ${codex(clean)}`);
  x.fake('claude', `${capture} console.log(${JSON.stringify(clean)});`);
  for (const disabled of [[], ['codex']]) {
    x.setDesk(disabled);
    assert.equal(x.run().status, 0);
    const input = fs.readFileSync(x.f('capture'), 'utf8');
    assert.ok(!input.includes('\n-old\n'));
    assert.ok(input.includes('\n+public candidate line\n'));
    assert.ok(input.includes('\n--- a/README.md\n'));
    assert.ok(input.includes('\n+++ b/README.md\n'));
  }
});
test('対応表の置き換え先をAI入力へ渡す', (t) => {
  const x = fixture(t);
  const registry = JSON.parse(fs.readFileSync(x.f('registry.json'), 'utf8'));
  registry.alpha.source.terms = [
    { from: 'private-term-secret', to: 'public-term-name' },
  ];
  fs.writeFileSync(x.f('registry.json'), JSON.stringify(registry));
  const clean = JSON.stringify({ verdict: 'clean', findings: [] });
  const capture = `require('fs').writeFileSync(${JSON.stringify(x.f('capture'))}, require('fs').readFileSync(0, 'utf8'));`;
  x.fake('codex', `${capture} ${codex(clean)}`);
  x.fake('claude', `${capture} console.log(${JSON.stringify(clean)});`);
  for (const disabled of [[], ['codex']]) {
    x.setDesk(disabled);
    assert.equal(x.run().status, 0);
    const input = fs.readFileSync(x.f('capture'), 'utf8');
    assert.ok(input.includes('public-term-name'));
    assert.ok(!input.includes('private-term-secret'));
  }
});
test('両方のAIに同じ基準を渡し、判定基準の変更を反映する', (t) => {
  const x = fixture(t);
  const clean = JSON.stringify({ verdict: 'clean', findings: [] });
  const capture = `require('fs').writeFileSync(${JSON.stringify(x.f('capture'))}, require('fs').readFileSync(0, 'utf8'));`;
  x.fake('codex', `${capture} ${codex(clean)}`);
  x.fake('claude', `${capture} console.log(${JSON.stringify(clean)});`);
  const inputs = (inProcess: boolean) =>
    [[], ['codex']].map((disabled) => {
      x.setDesk(disabled);
      assert.equal(x.run(undefined, inProcess).status, 0);
      return fs.readFileSync(x.f('capture'), 'utf8');
    });
  const baseline = inputs(false);
  assert.equal(baseline[0], baseline[1]);
  assert.deepEqual(inputs(true), baseline);
  for (const key of ['flag', 'ignore'] as const) {
    const original = reviewCriteria[key];
    try {
      reviewCriteria[key] = original + ' Changed criterion.';
      const changed = inputs(true);
      assert.equal(changed[0], changed[1]);
      assert.notEqual(changed[0], baseline[0]);
    } finally {
      reviewCriteria[key] = original;
    }
  }
});
test('公開登録のリポジトリでAI検査する', (t) => {
  const x = fixture(t);
  x.fake('codex', codex(JSON.stringify({ verdict: 'clean', findings: [] })));
  assert.equal(x.run().status, 0);
  assert.equal(x.record().status, 'clean');
  assert.equal(x.record().reason, null);
});
test('ホーム外からの検査でもホームで実行先を取得する', (t) => {
  const x = fixture(t);
  x.executable(
    x.f('home/.issue-desk/desk-pc'),
    `#!/bin/sh\n[ "$PWD" = "$HOME" ] || exit 1\nprintf '%s' '${JSON.stringify({
      status: 200,
      bodyType: 'json',
      redacted: false,
      body: {
        disables: [],
        providers: [
          { id: 'codex', ready: true },
          { id: 'claude', ready: true },
        ],
      },
    })}'\n`,
  );
  x.fake('codex', codex(JSON.stringify({ verdict: 'clean', findings: [] })));
  assert.equal(x.run().status, 0);
  assert.equal(x.record().provider, 'codex');
  assert.notEqual(x.record().reason, 'unavailable');
});
test('止めない種類の指摘を記録してAI検査を完了する', (t) => {
  const x = fixture(t);
  const findings = [
    { path: 'README.md', kind: 'internal-endpoint' },
    { path: 'README.md', kind: 'private-repository' },
  ];
  x.fake('codex', codex(JSON.stringify({ verdict: 'flagged', findings })));
  const result = x.run();
  assert.equal(result.status, 0, result.stderr);
  assert.equal(x.record().status, 'clean');
  assert.deepEqual(x.record().findings, findings);
});

test('AI検査の結果を候補に結び付けて記録する', (t) => {
  const x = fixture(t);
  for (const [response, status, reason, exit] of [
    [
      JSON.stringify({
        verdict: 'flagged',
        findings: [{ path: 'README.md', kind: 'personal-name' }],
      }),
      'flagged',
      null,
      1,
    ],
    ['bad json', 'failed', 'invalid-answer', 1],
  ] as const) {
    x.fake('codex', codex(response));
    const r = x.run();
    assert.equal(r.status, exit, r.stderr);
    const record = x.record();
    assert.equal(record.status, status);
    assert.equal(record.reason, reason);
    assert.equal(record.commit, x.evidence.commit);
    assert.equal(
      record.candidateSha256,
      createHash('sha256').update(x.bytes).digest('hex'),
    );
    assert.equal(
      fs.statSync(x.f('prepared/alpha.ai-review.json')).mode & 0o777,
      0o600,
    );
    if (status === 'flagged') {
      assert.deepEqual(record.findings, [
        { path: 'README.md', kind: 'personal-name' },
      ]);
      assert.ok(!JSON.stringify(record).includes('public candidate line'));
    }
  }
  x.fake(
    'codex',
    codex(
      JSON.stringify({
        verdict: 'flagged',
        findings: [{ path: 'secret-value', kind: 'credential' }],
      }),
    ),
  );
  assert.equal(x.run().status, 1);
  assert.equal(x.record().reason, 'invalid-answer');
  assert.equal(JSON.stringify(x.record()).includes('secret-value'), false);
  x.fake('codex', 'process.exit(1);');
  assert.equal(x.run().status, 1);
  assert.equal(x.record().status, 'failed');
  assert.equal(x.record().reason, 'error');
  x.fake('codex', 'setInterval(() => {}, 1000);');
  assert.equal(x.run(100).status, 1);
  assert.equal(x.record().status, 'failed');
  assert.equal(x.record().reason, 'timeout');
});
test('AI検査は無効の設定に従って実行先を選ぶ', (t) => {
  const x = fixture(t);
  const clean = JSON.stringify({ verdict: 'clean', findings: [] });
  x.fake(
    'codex',
    `require('fs').appendFileSync(${JSON.stringify(x.f('calls'))},'codex\\n'); ${codex(clean)}`,
  );
  x.fake(
    'claude',
    `require('fs').appendFileSync(${JSON.stringify(x.f('calls'))},'claude\\n'); console.log(${JSON.stringify(
      JSON.stringify({ type: 'result', structured_output: JSON.parse(clean) }),
    )});`,
  );
  for (const [disabled, expected] of [
    [[], 'codex'],
    [['codex'], 'claude'],
  ] as [string[], string][]) {
    x.setDesk(disabled);
    fs.rmSync(x.f('calls'), { force: true });
    assert.equal(x.run().status, 0);
    assert.equal(x.record().provider, expected);
    assert.equal(x.record().status, 'clean');
    assert.equal(fs.readFileSync(x.f('calls'), 'utf8'), expected + '\n');
  }
  for (const [response, status, reason, exit, findings] of [
    [
      {
        type: 'result',
        subtype: 'success',
        is_error: false,
        structured_output: {
          verdict: 'flagged',
          findings: [{ path: 'README.md', kind: 'personal-name' }],
        },
      },
      'flagged',
      null,
      1,
      [{ path: 'README.md', kind: 'personal-name' }],
    ],
    [
      { type: 'result', subtype: 'success', is_error: false },
      'failed',
      'invalid-answer',
      1,
      [],
    ],
  ] as const) {
    x.fake(
      'claude',
      `console.log(${JSON.stringify(JSON.stringify(response))});`,
    );
    assert.equal(x.run().status, exit);
    const record = x.record();
    assert.equal(record.provider, 'claude');
    assert.equal(record.status, status);
    assert.equal(record.reason, reason);
    if (status === 'flagged') assert.deepEqual(record.findings, findings);
  }
  for (const mode of ['disabled', 'failure', 'invalid', 'redacted']) {
    fs.rmSync(x.f('calls'), { force: true });
    if (mode === 'disabled') x.setDesk(['codex', 'claude']);
    else if (mode === 'failure') x.setDesk([], true);
    else if (mode === 'redacted')
      x.executable(
        x.f('home/.issue-desk/desk-pc'),
        `#!/bin/sh\nprintf '%s' '${JSON.stringify({
          status: 200,
          bodyType: 'json',
          redacted: true,
          body: {
            disables: [],
            providers: [
              { id: 'codex', ready: true },
              { id: 'claude', ready: true },
            ],
          },
        })}'\n`,
      );
    else
      x.executable(
        x.f('home/.issue-desk/desk-pc'),
        '#!/bin/sh\nprintf invalid\n',
      );
    assert.equal(x.run().status, 1);
    assert.equal(x.record().status, 'failed');
    assert.equal(
      x.record().reason,
      mode === 'disabled' ? 'disabled' : 'unavailable',
    );
    assert.equal(fs.existsSync(x.f('calls')), false);
  }
});
test('AI検査の入力に非公開の登録と資格情報を含めない', (t) => {
  const x = fixture(t);
  const clean = JSON.stringify({ verdict: 'clean', findings: [] });
  x.fake(
    'codex',
    `const fs=require('fs'); const input=fs.readFileSync(0,'utf8'); fs.writeFileSync(${JSON.stringify(x.f('capture'))},JSON.stringify({input,args:process.argv,env:process.env,cwd:process.cwd(),files:fs.readdirSync('.')})); ${codex(clean)}`,
  );
  assert.equal(x.run().status, 0);
  const capture = fs.readFileSync(x.f('capture'), 'utf8');
  const parsed = JSON.parse(capture);
  for (const secret of [
    'private-reject-word',
    'private-replacement-value',
    x.f('repo'),
    x.f('private-repo'),
    x.f('jobs.json'),
    'fixture-token-secret',
  ])
    assert.equal(capture.includes(secret), false);
  assert.ok(parsed.input.includes('+public candidate line'));
  assert.deepEqual(parsed.files, []);
  assert.equal(fs.existsSync(parsed.cwd), false);
});
