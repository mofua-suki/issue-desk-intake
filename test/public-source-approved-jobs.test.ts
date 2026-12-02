import { test, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { createHash, generateKeyPairSync } from 'node:crypto';

const require = createRequire(import.meta.url);
const { run } = require('../scripts/run-approved-public-source-jobs.cjs');
function fixture(t: { after: (fn: () => void) => void }) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'approved-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const file = (...parts: string[]) => path.join(root, ...parts);
  const write = (name: string, value: string) => {
    fs.writeFileSync(file(name), value, { mode: 0o600 });
    if (
      /^prepared\/[^/]+\.json$/.test(name) &&
      !name.endsWith('.ai-review.json') &&
      !name.endsWith('.merged.json')
    ) {
      try {
        const evidence = JSON.parse(value);
        if (evidence.status === 'prepared')
          fs.writeFileSync(
            file(`prepared/${evidence.target}.ai-review.json`),
            JSON.stringify({
              target: evidence.target,
              status: 'clean',
              commit: evidence.commit,
              candidateSha256: createHash('sha256').update(value).digest('hex'),
              findings: [],
            }),
            { mode: 0o600 },
          );
      } catch {
        /* Invalid candidates remain invalid. */
      }
    }
  };
  for (const dir of ['scripts', 'prepared', 'confirmations'])
    fs.mkdirSync(file(dir), { mode: 0o700 });
  const targets = ['alpha', 'beta', 'gamma'];
  const jobs = Object.fromEntries(
    targets.map((target) => [
      target,
      { entry: 'public-source', registry: file('registry') },
    ]),
  );
  write('jobs', JSON.stringify(jobs));
  write(
    'registry',
    JSON.stringify(Object.fromEntries(targets.map((target) => [target, {}]))),
  );
  write('issuer', '{}');
  write(
    'scripts/publish-public-source.sh',
    `#!/bin/sh\nprintf '{"status":"preview","target":"%s","confirmation":"${'a'.repeat(64)}"}\\n' "$3"\n`,
  );
  for (const target of targets) {
    write(
      `prepared/${target}.json`,
      JSON.stringify({ target, status: 'prepared', commit: 'a'.repeat(40) }),
    );
    fs.mkdirSync(file('prepared', `${target}.tree`), { mode: 0o700 });
    write(`confirmations/${target}`, 'a'.repeat(64));
  }
  const args = [
    '--registry',
    file('jobs'),
    '--prepared-dir',
    file('prepared'),
    '--confirmations-dir',
    file('confirmations'),
    '--issuer-registry',
    file('issuer'),
  ];
  return { root, file, write, args };
}

test('指定した登録対象だけを処理し、未知の対象は拒否する', (t) => {
  const { root, file, write, args } = fixture(t);
  write(
    'prepared/alpha.json',
    JSON.stringify({
      target: 'alpha',
      status: 'skipped',
      inputSha: 'a'.repeat(40),
      configSha256: 'b'.repeat(64),
      generatorSha256: 'c'.repeat(64),
      ciSha256: 'd'.repeat(64),
      treeSha256:
        'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855',
    }),
  );
  fs.rmSync(file('prepared', 'alpha.tree'), { recursive: true });
  assert.equal(run([...args, '--target', 'alpha'], root), 0);
  assert.equal(
    run([...args, '--target', 'alpha', '--target', 'unknown'], root),
    1,
  );
});

test('approved targets are isolated, failures continue, and waiting can resume', (t) => {
  const { root, file, write, args } = fixture(t);
  write(
    'scripts/issue-public-source-github-app.cjs',
    `process.stdout.write('secret-' + process.argv[3]);`,
  );
  write(
    'scripts/run-public-source-jobs.cjs',
    `
    const fs = require('node:fs'), target = process.argv[6];
    const input = fs.readFileSync(0, 'utf8');
    if (input !== 'secret-' + target || process.argv.join(' ').includes('secret-') || JSON.stringify(process.env).includes('secret-')) process.exit(1);
    fs.appendFileSync(${JSON.stringify(file('calls'))}, target + '\\n');
    if (target === 'beta' && !fs.existsSync(${JSON.stringify(file('resume'))})) { console.log('waiting'); process.exit(2); }
    console.log('merged');
  `,
  );
  const invoke = () =>
    spawnSync(
      process.execPath,
      [
        '-e',
        `const {run}=require(${JSON.stringify(require.resolve('../scripts/run-approved-public-source-jobs.cjs'))}); process.exitCode=run(${JSON.stringify(args)},${JSON.stringify(root)});`,
      ],
      { encoding: 'utf8' },
    );
  write('confirmations/alpha', 'missing');
  let result = invoke();
  assert.equal(result.status, 1);
  assert.equal(
    result.stdout,
    'alpha: failed（policy）\nbeta: waiting\ngamma: merged\n',
  );
  assert.equal(result.stderr, '');
  assert.equal(fs.readFileSync(file('calls'), 'utf8'), 'beta\ngamma\n');
  write('confirmations/alpha', 'a'.repeat(64));
  write('resume', '');
  result = invoke();
  assert.equal(result.status, 0);
  assert.equal(result.stdout, 'alpha: merged\nbeta: merged\ngamma: merged\n');
  assert.equal(result.stderr, '');
  assert.equal(
    fs.readFileSync(file('calls'), 'utf8'),
    'beta\ngamma\nalpha\nbeta\ngamma\n',
  );
  for (const name of fs.readdirSync(root, { recursive: true })) {
    const p = file(String(name));
    if (fs.statSync(p).isFile() && !p.startsWith(file('scripts')))
      assert.equal(fs.readFileSync(p, 'utf8').includes('secret-'), false);
  }
});

test('失敗行に資格情報・登録の語・絶対パスを出さない', (t) => {
  const { root, file, write, args } = fixture(t);
  write(
    'jobs',
    JSON.stringify({
      alpha: { entry: 'public-source', registry: file('registry') },
    }),
  );
  write(
    'registry',
    JSON.stringify({ alpha: { forbidden: 'FORBIDDEN_FIXTURE', path: root } }),
  );
  const { privateKey } = generateKeyPairSync('rsa', { modulusLength: 2048 });
  write('key', privateKey.export({ type: 'pkcs8', format: 'pem' }).toString());
  write(
    'issuer',
    JSON.stringify({
      alpha: {
        id: 1,
        full_name: 'mofua-suki/issue-desk-intake',
        installationId: 1,
        appId: 1,
        credentialRef: 'FORBIDDEN_FIXTURE',
        keyPath: file('key'),
      },
    }),
  );
  const secret = `secret-token-xyz FORBIDDEN_FIXTURE ${root}`;
  const issuerModule = require.resolve(
    '../scripts/issue-public-source-github-app.cjs',
  );
  const invoke = () =>
    spawnSync(
      process.execPath,
      [
        '-e',
        `const {run}=require(${JSON.stringify(require.resolve('../scripts/run-approved-public-source-jobs.cjs'))}); process.exitCode=run(${JSON.stringify(args)},${JSON.stringify(root)});`,
      ],
      { encoding: 'utf8' },
    );
  for (const stage of ['preview', 'issue', 'send']) {
    write(
      'scripts/publish-public-source.sh',
      stage === 'preview'
        ? `#!/bin/sh\nprintf '%s\\n' ${JSON.stringify(secret)}; printf '%s\\n' ${JSON.stringify(secret)} >&2; exit 7\n`
        : `#!/bin/sh\nprintf '{"status":"preview","target":"alpha","confirmation":"${'a'.repeat(64)}"}\\n'\n`,
    );
    write(
      'scripts/issue-public-source-github-app.cjs',
      stage === 'issue'
        ? `const {run}=require(${JSON.stringify(issuerModule)}); process.stdout.write(${JSON.stringify(secret)}); run(process.argv.slice(2), async () => ({status:404}), process.stdout, s => process.stderr.write(s+'\\n')).then(code => process.exitCode=code);`
        : `process.stdout.write(${JSON.stringify(secret)});`,
    );
    write(
      'scripts/run-public-source-jobs.cjs',
      `console.log(${JSON.stringify(secret)}); console.error(${JSON.stringify(secret)}); process.exit(9);`,
    );
    const result = invoke();
    assert.equal(result.status, 1, stage);
    assert.equal(
      result.stdout,
      `alpha: failed（${stage}: ${stage === 'issue' ? 'http 404' : stage === 'preview' ? 'exit 7' : 'exit 9'}）\n`,
    );
    for (const value of ['secret-token-xyz', 'FORBIDDEN_FIXTURE', root]) {
      assert.equal(result.stdout.includes(value), false, stage);
      assert.equal(result.stderr.includes(value), false, stage);
    }
  }
});

test('unsafe inputs and changed previews never send', (t) => {
  const { root, file, write, args } = fixture(t);
  for (const name of [
    'run-public-source-jobs.cjs',
    'run-public-source-jobs-send.cjs',
  ])
    fs.copyFileSync(
      path.join(process.cwd(), 'scripts', name),
      file('scripts', name),
    );
  write(
    'scripts/issue-public-source-github-app.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('issued'))}, process.argv[3] + '\\n'); process.stdout.write('secret');`,
  );
  write(
    'scripts/publish-public-source.sh',
    `#!/bin/sh\ncase " $* " in *' --confirm '*) touch '${root}/sent';; esac\nprintf '%s\\n' '{"status":"preview","target":"alpha","confirmation":"${'b'.repeat(64)}"}'\n`,
  );
  write('prepared/alpha.json', '{"target":"other","status":"prepared"}');
  fs.chmodSync(file('prepared', 'beta.json'), 0o644);
  fs.unlinkSync(file('confirmations', 'gamma'));
  fs.symlinkSync(file('issuer'), file('confirmations', 'gamma'));
  assert.equal(run(args, root), 1);
  assert.equal(fs.existsSync(file('issued')), false);
  write('prepared/alpha.json', '{"target":"alpha","status":"prepared"}');
  assert.equal(run(args, root), 1);
  assert.equal(fs.existsSync(file('issued')), false);
  assert.equal(fs.existsSync(file('sent')), false);
});

test('valid no-diff and skipped targets bypass issuance while candidates proceed', (t) => {
  const { root, file, write, args } = fixture(t);
  const emptyTree =
    'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855';
  const evidence = (target: string, status: string) => ({
    target,
    status,
    inputSha: 'a'.repeat(40),
    configSha256: 'b'.repeat(64),
    generatorSha256: 'c'.repeat(64),
    ciSha256: 'd'.repeat(64),
    treeSha256: emptyTree,
    ...(status === 'no-diff'
      ? { publicTree: 'e'.repeat(40), generatedTree: 'e'.repeat(40) }
      : {}),
  });
  write(
    'scripts/issue-public-source-github-app.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('issued'))}, process.argv[3] + '\\n'); process.stdout.write('token');`,
  );
  write(
    'scripts/run-public-source-jobs.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('sent'))}, process.argv[6] + '\\n'); console.log('merged');`,
  );
  const invoke = () =>
    spawnSync(
      process.execPath,
      [
        '-e',
        `const {run}=require(${JSON.stringify(require.resolve('../scripts/run-approved-public-source-jobs.cjs'))}); process.exitCode=run(${JSON.stringify(args)},${JSON.stringify(root)});`,
      ],
      { encoding: 'utf8' },
    );
  write('prepared/alpha.json', JSON.stringify(evidence('alpha', 'no-diff')));
  write('prepared/beta.json', JSON.stringify(evidence('beta', 'skipped')));
  fs.rmSync(file('prepared', 'beta.tree'), { recursive: true });
  fs.unlinkSync(file('confirmations', 'alpha'));
  fs.unlinkSync(file('confirmations', 'beta'));
  write('prepared/alpha.merged.json', 'original');
  write('prepared/beta.merged.json', 'original');
  write(
    'jobs',
    JSON.stringify({
      alpha: { entry: 'public-source', registry: file('registry') },
      beta: { entry: 'public-source', registry: file('registry') },
    }),
  );
  let result = invoke();
  assert.equal(result.status, 0);
  assert.equal(result.stdout, 'alpha: no-diff\nbeta: skipped\n');
  assert.equal(fs.existsSync(file('issued')), false);
  assert.equal(fs.existsSync(file('sent')), false);
  assert.equal(
    fs.readFileSync(file('prepared', 'alpha.merged.json'), 'utf8'),
    'original',
  );
  assert.equal(
    fs.readFileSync(file('prepared', 'beta.merged.json'), 'utf8'),
    'original',
  );
  write(
    'jobs',
    JSON.stringify(
      Object.fromEntries(
        ['alpha', 'beta', 'gamma'].map((target) => [
          target,
          { entry: 'public-source', registry: file('registry') },
        ]),
      ),
    ),
  );
  result = invoke();
  assert.equal(result.status, 0);
  assert.equal(result.stdout, 'alpha: no-diff\nbeta: skipped\ngamma: merged\n');
  assert.equal(fs.readFileSync(file('issued'), 'utf8'), 'gamma\n');
  assert.equal(fs.readFileSync(file('sent'), 'utf8'), 'gamma\n');
  for (const bad of [
    { ...evidence('alpha', 'no-diff'), generatedTree: 'f'.repeat(40) },
    { ...evidence('other', 'no-diff') },
    { ...evidence('alpha', 'no-diff'), treeSha256: 'f'.repeat(64) },
    { ...evidence('alpha', 'no-diff'), commit: 'a'.repeat(40) },
    { ...evidence('alpha', 'skipped'), ciSha256: undefined },
  ]) {
    write('prepared/alpha.json', JSON.stringify(bad));
    assert.equal(run(args, root), 1);
  }
  write('prepared/alpha.json', JSON.stringify(evidence('alpha', 'no-diff')));
  write('prepared/alpha.tree/changed', 'corrupt');
  assert.equal(run(args, root), 1);
  fs.unlinkSync(file('prepared', 'alpha.tree', 'changed'));
  write('prepared/alpha.json', '{');
  assert.equal(run(args, root), 1);
  fs.unlinkSync(file('prepared', 'alpha.json'));
  assert.equal(run(args, root), 1);
});

test('autoPublish と AI検査済みの追加・削除と登録された公開範囲の送信判定', (t) => {
  const { root, file, write, args } = fixture(t);
  const repo = file('repo');
  fs.mkdirSync(repo);
  const git = (...argv: string[]) => {
    const r = spawnSync('git', ['-C', repo, ...argv], { encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.trim();
  };
  git('init', '-q');
  git('config', 'user.name', 'Fixture');
  git('config', 'user.email', 'fixture@example.invalid');
  fs.writeFileSync(path.join(repo, 'README.md'), 'old\n');
  fs.writeFileSync(path.join(repo, 'other.md'), 'old\n');
  fs.mkdirSync(path.join(repo, '.github', 'workflows'), { recursive: true });
  fs.writeFileSync(
    path.join(repo, '.github', 'workflows', 'verify.yml'),
    'old\n',
  );
  fs.writeFileSync(path.join(repo, '.github', 'CODEOWNERS'), 'old\n');
  git('add', '.');
  git('commit', '-qm', 'base');
  const base = git('rev-parse', 'HEAD');
  git('branch', '-M', 'main');
  const entry = {
    source: {
      repo,
      paths: ['README.md', 'other.md'],
      ci: 'intake',
      verify: 'intake',
    },
    ref: 'refs/heads/main',
    publicRepo: repo,
    publicRef: 'refs/heads/main',
    send: { repository: 'example/project', base: 'refs/heads/main' },
  };
  const policy = {
    target: 'alpha',
    repository: entry.send.repository,
    base: entry.send.base,
    publicRepo: repo,
    publicRef: entry.publicRef,
    sourceRepo: repo,
    sourceRef: entry.ref,
    preparedRoot: root,
    configSha256: createHash('sha256')
      .update(
        JSON.stringify({
          target: 'alpha',
          ...entry,
          source: { ...entry.source, sha: undefined },
        }),
      )
      .digest('hex'),
    generatorSha256: 'b'.repeat(64),
    ciSha256: 'c'.repeat(64),
    ci: 'intake',
    verify: 'intake',
    paths: ['README.md'],
  };
  write('registry', JSON.stringify({ alpha: entry }));
  write('policy', JSON.stringify(policy));
  write(
    'jobs',
    JSON.stringify({
      alpha: {
        entry: 'public-source',
        registry: file('registry'),
        policy: file('policy'),
      },
    }),
  );
  write(
    'scripts/issue-public-source-github-app.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('events'))}, 'issue\\n'); process.stdout.write('token');`,
  );
  for (const name of [
    'run-public-source-jobs.cjs',
    'run-public-source-jobs-send.cjs',
  ])
    fs.copyFileSync(path.resolve('scripts', name), file('scripts', name));
  write(
    'scripts/publish-public-source.sh',
    `#!/bin/sh\ncase " $* " in *' --confirm '*) cat >/dev/null; printf 'send\\n' >> '${file('events')}'; printf '{"status":"merged"}\\n'; exit 0;; esac\nnode - "$@" <<'NODE'\nconst fs = require('fs');\nconst args = process.argv.slice(2);\nfs.appendFileSync(${JSON.stringify(file('events'))}, 'preview\\n');\nif (fs.existsSync(${JSON.stringify(file('reject'))})) process.exit(1);\nconst e = JSON.parse(fs.readFileSync(args[args.indexOf('--candidate')+1]));\nif (fs.existsSync(${JSON.stringify(file('swap'))})) fs.writeFileSync(args[args.indexOf('--candidate')+1], JSON.stringify({...e, commit:'0'.repeat(40)}));\nconst changed = fs.existsSync(${JSON.stringify(file('late'))}) && fs.readFileSync(${JSON.stringify(file('events'))}, 'utf8').includes('issue');\nconsole.log(JSON.stringify({status:'preview', target:'alpha', repository:'example/project', head:e.commit, base:e.publicBase, tree:e.generatedTree, confirmation:(changed ? 'e' : 'd').repeat(64)}));\nNODE\n`,
  );
  const candidate = () => {
    const tree = git('write-tree');
    const r = spawnSync(
      'git',
      [
        '-C',
        repo,
        '-c',
        'user.name=Fixture',
        '-c',
        'user.email=fixture@example.invalid',
        'commit-tree',
        tree,
        '-p',
        base,
      ],
      { input: 'candidate\n', encoding: 'utf8' },
    );
    assert.equal(r.status, 0, r.stderr);
    const e = {
      target: 'alpha',
      status: 'prepared',
      inputSha: base,
      publicBase: base,
      commit: r.stdout.trim(),
      generatedTree: tree,
      configSha256: policy.configSha256,
      generatorSha256: policy.generatorSha256,
      ciSha256: policy.ciSha256,
    };
    write('prepared/alpha.json', JSON.stringify(e));
  };
  const check = (expected: string) => {
    fs.rmSync(file('events'), { force: true });
    const status = run(args, root);
    const events = fs.existsSync(file('events'))
      ? fs.readFileSync(file('events'), 'utf8')
      : '';
    assert.equal(events, expected);
    assert.equal(status, expected.endsWith('send\n') ? 0 : 1);
  };
  const invokeReviewed = () => {
    fs.rmSync(file('events'), { force: true });
    const output: string[] = [];
    const original = console.log;
    console.log = (...values: unknown[]) => output.push(values.join(' '));
    let status: number;
    try {
      status = run(args, root);
    } finally {
      console.log = original;
    }
    const events = fs.existsSync(file('events'))
      ? fs.readFileSync(file('events'), 'utf8')
      : '';
    return { status, output: output.join('\n'), events };
  };
  const scanFile = file('prepared', 'alpha.scan.json');
  const saveScan = () => {
    const bytes = fs.readFileSync(file('prepared', 'alpha.json'));
    write(
      'prepared/alpha.scan.json',
      JSON.stringify({
        target: 'alpha',
        status: 'clean',
        candidateSha256: createHash('sha256').update(bytes).digest('hex'),
        treeSha256: createHash('sha256').digest('hex'),
      }),
    );
  };
  const autoPolicy = {
    ...policy,
    autoPublish: true,
    configSha256: '1'.repeat(64),
    generatorSha256: '2'.repeat(64),
    ciSha256: '3'.repeat(64),
    initialCandidate: {},
  };
  write('policy', JSON.stringify(autoPolicy));
  fs.writeFileSync(path.join(repo, 'README.md'), 'changed\n');
  fs.rmSync(path.join(repo, 'other.md'));
  fs.writeFileSync(path.join(repo, 'new.md'), 'new\n');
  git('add', '-A');
  candidate();
  saveScan();
  let autoResult = invokeReviewed();
  assert.deepEqual(autoResult, {
    status: 0,
    output: 'alpha: merged',
    events: 'preview\nissue\npreview\nsend\n',
  });
  const scan = JSON.parse(fs.readFileSync(scanFile, 'utf8'));
  const reviewPath = file('prepared', 'alpha.ai-review.json');
  const review = JSON.parse(fs.readFileSync(reviewPath, 'utf8'));
  for (const bad of [
    {
      ...review,
      status: 'flagged',
      findings: [{ path: 'new.md', kind: 'other' }],
    },
    { ...review, status: 'failed' },
    null,
    { ...review, commit: '0'.repeat(40) },
    { ...review, candidateSha256: '0'.repeat(64) },
  ]) {
    fs.rmSync(reviewPath, { force: true });
    if (bad) write('prepared/alpha.ai-review.json', JSON.stringify(bad));
    autoResult = invokeReviewed();
    assert.equal(autoResult.status, 1);
    assert.match(autoResult.output, /^alpha: failed/);
    assert.equal(autoResult.events, '');
  }
  write('prepared/alpha.ai-review.json', JSON.stringify(review));
  for (const bad of [
    null,
    { ...scan, status: 'failed' },
    { ...scan, candidateSha256: '0'.repeat(64) },
    { ...scan, treeSha256: '0'.repeat(64) },
    'unsafe',
  ]) {
    fs.rmSync(scanFile, { force: true });
    if (bad) {
      write(
        'prepared/alpha.scan.json',
        JSON.stringify(bad === 'unsafe' ? scan : bad),
      );
      if (bad === 'unsafe') fs.chmodSync(scanFile, 0o644);
    }
    autoResult = invokeReviewed();
    assert.equal(autoResult.status, 1);
    assert.match(autoResult.output, /^alpha: failed/);
    assert.equal(autoResult.events, '');
  }
  fs.rmSync(scanFile, { force: true });
  saveScan();
  for (const invalid of [false, 'true']) {
    write('policy', JSON.stringify({ ...autoPolicy, autoPublish: invalid }));
    autoResult = invokeReviewed();
    assert.equal(autoResult.status, 1);
    assert.equal(autoResult.events, '');
  }
  for (const key of ['repository', 'base', 'target']) {
    write('policy', JSON.stringify({ ...autoPolicy, [key]: 'wrong' }));
    autoResult = invokeReviewed();
    assert.equal(autoResult.status, 1);
    assert.equal(autoResult.events, '');
  }
  write('policy', JSON.stringify(autoPolicy));
  for (const change of ['workflow', 'owners', 'link', 'binary']) {
    git('reset', '-q', '--hard', base);
    fs.rmSync(path.join(repo, 'new.md'), { force: true });
    if (change === 'workflow')
      fs.writeFileSync(
        path.join(repo, '.github/workflows/verify.yml'),
        'changed',
      );
    if (change === 'owners')
      fs.writeFileSync(path.join(repo, '.github/CODEOWNERS'), 'changed');
    if (change === 'link') {
      fs.unlinkSync(path.join(repo, 'README.md'));
      fs.symlinkSync('other.md', path.join(repo, 'README.md'));
    }
    if (change === 'executable')
      fs.chmodSync(path.join(repo, 'README.md'), 0o755);
    if (change === 'binary')
      fs.writeFileSync(path.join(repo, 'README.md'), Buffer.from([0]));
    git('add', '-A');
    candidate();
    saveScan();
    autoResult = invokeReviewed();
    assert.equal(autoResult.status, 1, change);
    assert.match(autoResult.output, /^alpha: failed/, change);
    assert.equal(autoResult.events, '', change);
  }

  for (const selectedPolicy of [
    policy,
    { ...policy, aiReviewedChanges: true },
  ]) {
    write('policy', JSON.stringify(selectedPolicy));
    for (const change of ['executable', 'policy']) {
      git('reset', '-q', '--hard', base);
      fs.rmSync(path.join(repo, 'new.md'), { force: true });
      fs.rmSync(path.join(repo, 'policy.md'), { force: true });
      if (change === 'executable')
        fs.chmodSync(path.join(repo, 'README.md'), 0o755);
      else fs.writeFileSync(path.join(repo, 'policy.md'), 'new\n');
      git('add', '-A');
      candidate();
      const rejected = invokeReviewed();
      assert.equal(rejected.status, 1);
      assert.equal(rejected.events, '');
    }
  }
  fs.rmSync(path.join(repo, 'policy.md'), { force: true });
  git('reset', '-q', '--hard', base);
  write('policy', JSON.stringify({ ...policy, aiReviewedChanges: true }));
  fs.writeFileSync(path.join(repo, 'README.md'), 'changed\n');
  fs.rmSync(path.join(repo, 'other.md'));
  fs.writeFileSync(path.join(repo, 'new.md'), 'new\n');
  git('add', '-A');
  candidate();
  let result = invokeReviewed();
  assert.equal(result.status, 0);
  assert.equal(result.output, 'alpha: merged');
  assert.equal(result.events, 'preview\nissue\npreview\nsend\n');
  const reviewFile = file('prepared', 'alpha.ai-review.json');
  const clean = JSON.parse(fs.readFileSync(reviewFile, 'utf8'));
  for (const bad of [
    {
      ...clean,
      status: 'flagged',
      findings: [{ path: 'new.md', kind: 'other' }],
    },
    { ...clean, status: 'failed' },
    null,
    { ...clean, candidateSha256: '0'.repeat(64) },
    { ...clean, commit: '0'.repeat(40) },
  ]) {
    if (bad) write('prepared/alpha.ai-review.json', JSON.stringify(bad));
    else fs.rmSync(reviewFile);
    result = invokeReviewed();
    assert.equal(result.status, 1);
    assert.match(result.output, /^alpha: failed/);
    assert.equal(result.events, '');
  }
  write('policy', JSON.stringify(policy));
  write('prepared/alpha.ai-review.json', JSON.stringify(clean));
  result = invokeReviewed();
  assert.equal(result.status, 1);
  assert.equal(result.output, 'alpha: failed（policy）');
  assert.equal(result.events, '');
  write('policy', JSON.stringify({ ...policy, aiReviewedChanges: true }));
  for (const change of ['workflow', 'link', 'executable', 'binary']) {
    git('reset', '-q', '--hard', base);
    fs.rmSync(path.join(repo, 'new.md'), { force: true });
    if (change === 'workflow')
      fs.writeFileSync(
        path.join(repo, '.github/workflows/verify.yml'),
        'changed',
      );
    if (change === 'link') {
      fs.unlinkSync(path.join(repo, 'README.md'));
      fs.symlinkSync('other.md', path.join(repo, 'README.md'));
    }
    if (change === 'executable')
      fs.chmodSync(path.join(repo, 'README.md'), 0o755);
    if (change === 'binary')
      fs.writeFileSync(path.join(repo, 'README.md'), Buffer.from([0]));
    git('add', '-A');
    candidate();
    result = invokeReviewed();
    assert.equal(result.status, 1, change);
    assert.equal(result.events, '', change);
  }
  git('reset', '-q', '--hard', base);
  write('policy', JSON.stringify(policy));
  fs.writeFileSync(path.join(repo, 'README.md'), 'approved\n');
  git('add', '.');
  candidate();
  check('preview\nissue\npreview\nsend\n');
  git('config', 'remote.fixture.promisor', 'true');
  check('');
  git('config', '--unset', 'remote.fixture.promisor');
  write('late', '');
  check('preview\nissue\npreview\n');
  fs.unlinkSync(file('late'));
  write('reject', '');
  check('preview\n');
  fs.unlinkSync(file('reject'));
  write('swap', '');
  check('preview\n');
  fs.unlinkSync(file('swap'));
  candidate();
  fs.chmodSync(file('policy'), 0o644);
  check('');
  fs.chmodSync(file('policy'), 0o600);
  write('policy', JSON.stringify({ ...policy, configSha256: '0'.repeat(64) }));
  check('');
  fs.unlinkSync(file('policy'));
  check('');
  write('policy', JSON.stringify(policy));
  fs.writeFileSync(path.join(repo, 'other.md'), 'unregistered\n');
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.rmSync(path.join(repo, 'README.md'));
  git('add', '-A');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.chmodSync(path.join(repo, 'README.md'), 0o755);
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.unlinkSync(path.join(repo, 'README.md'));
  fs.symlinkSync('other.md', path.join(repo, 'README.md'));
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.writeFileSync(
    path.join(repo, '.github', 'workflows', 'verify.yml'),
    'changed\n',
  );
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.writeFileSync(path.join(repo, 'new.md'), 'new\n');
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.writeFileSync(path.join(repo, 'README.md'), Buffer.from([0, 1]));
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.writeFileSync(path.join(repo, '.github', 'CODEOWNERS'), 'changed\n');
  git('add', '.');
  candidate();
  check('');
  git('reset', '-q', '--hard', base);
  fs.writeFileSync(path.join(repo, 'README.md'), 'approved\n');
  git('add', '.');
  candidate();
  git(
    'update-ref',
    'refs/heads/main',
    JSON.parse(fs.readFileSync(file('prepared', 'alpha.json'), 'utf8')).commit,
  );
  check('');
});

function regenerationFixture(t: TestContext, addedPaths: string[] = []) {
  const { root, file, write, args } = fixture(t);
  const source = file('source'),
    publicRepo = file('public'),
    bin = file('bin'),
    state = file('state');
  for (const dir of [source, publicRepo, bin, state])
    fs.mkdirSync(dir, { mode: 0o700 });
  const git = (repo: string, ...argv: string[]) => {
    const result = spawnSync('git', ['-C', repo, ...argv], {
      encoding: 'utf8',
    });
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  };
  for (const repo of [source, publicRepo]) {
    git(repo, 'init', '-q');
    git(repo, 'config', 'user.name', 'Fixture');
    git(repo, 'config', 'user.email', 'fixture@example.invalid');
    fs.writeFileSync(path.join(repo, 'README.md'), 'old\n');
    if (repo === publicRepo) {
      fs.mkdirSync(path.join(repo, '.github', 'workflows'), {
        recursive: true,
      });
      fs.copyFileSync(
        path.resolve('deploy/public/intake-verify.yml'),
        path.join(repo, '.github', 'workflows', 'verify.yml'),
      );
      fs.copyFileSync(
        path.resolve('deploy/public/LICENSE'),
        path.join(repo, 'LICENSE'),
      );
    }
    git(repo, 'add', '.');
    git(repo, 'commit', '-qm', 'base');
    git(repo, 'branch', '-M', 'main');
  }
  fs.writeFileSync(path.join(source, 'README.md'), 'approved\n');
  for (const name of addedPaths)
    fs.writeFileSync(path.join(source, name), 'added\n');
  git(source, 'add', '.');
  git(source, 'commit', '-qm', 'change');
  write(
    'bin/docker',
    '#!/bin/sh\ncase " $* " in *" inspect "*) printf null;; esac\n',
  );
  fs.chmodSync(file('bin', 'docker'), 0o700);
  const entry = {
    source: {
      repo: source,
      paths: ['README.md', ...addedPaths],
      replacements: [],
      reject: ['FORBIDDEN_FIXTURE'],
      ci: 'intake',
      verify: 'intake',
      image: 'example@sha256:' + 'a'.repeat(64),
    },
    ref: 'refs/heads/main',
    publicRepo,
    publicRef: 'refs/heads/main',
    send: {
      repository: 'example/project',
      base: 'refs/heads/main',
      credentialRef: 'fixture',
      stateDir: state,
    },
  };
  write('registry', JSON.stringify({ alpha: entry }));
  const env = { ...process.env, PATH: bin + ':' + process.env.PATH };
  const saveEvidence = (evidence: object) =>
    write('prepared/alpha.json', JSON.stringify(evidence));
  const prepare = () => {
    fs.rmSync(file('prepared', 'alpha.tree'), { recursive: true, force: true });
    const prepared = spawnSync(
      'sh',
      [
        file('scripts', 'publish-public-source.sh'),
        '--target',
        'alpha',
        '--registry',
        file('registry'),
        '--output',
        file('prepared', 'alpha.tree'),
      ],
      { env, encoding: 'utf8' },
    );
    assert.equal(prepared.status, 0, prepared.stderr);
    fs.chmodSync(file('prepared', 'alpha.tree'), 0o700);
    const evidence = JSON.parse(prepared.stdout);
    assert.equal(evidence.status, 'prepared');
    saveEvidence(evidence);
    return evidence;
  };
  const policyFor = (evidence: Record<string, string>) => ({
    target: 'alpha',
    repository: entry.send.repository,
    base: entry.send.base,
    publicRepo,
    publicRef: entry.publicRef,
    sourceRepo: source,
    sourceRef: entry.ref,
    preparedRoot: root,
    configSha256: evidence.configSha256,
    generatorSha256: evidence.generatorSha256,
    ciSha256: evidence.ciSha256,
    ci: 'intake',
    verify: 'intake',
    paths: ['README.md'],
  });
  const savePolicy = (policy: object) =>
    write('policy', JSON.stringify(policy));
  write(
    'jobs',
    JSON.stringify({
      alpha: {
        entry: 'public-source',
        registry: file('registry'),
        policy: file('policy'),
      },
    }),
  );
  for (const name of [
    'publish-public-source.sh',
    'build-public-source.sh',
    'public-source-send.cjs',
    'public-source-credentials.cjs',
    'public-source-merge.cjs',
    'public-source-ci.cjs',
    'public-source-verifier.mts',
  ])
    fs.copyFileSync(path.resolve('scripts', name), file('scripts', name));
  fs.mkdirSync(file('deploy', 'public'), { recursive: true });
  for (const name of ['LICENSE', 'intake-verify.yml'])
    fs.copyFileSync(
      path.resolve('deploy/public', name),
      file('deploy', 'public', name),
    );
  write(
    'scripts/issue-public-source-github-app.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('events'))}, 'issue\\n'); process.stdout.write('token');`,
  );
  write(
    'scripts/run-public-source-jobs.cjs',
    `require('node:fs').appendFileSync(${JSON.stringify(file('events'))}, 'send\\n'); console.log('merged');`,
  );
  const invoke = () =>
    spawnSync(
      process.execPath,
      [
        '-e',
        `const {run}=require(${JSON.stringify(require.resolve('../scripts/run-approved-public-source-jobs.cjs'))}); process.exitCode=run(${JSON.stringify(args)},${JSON.stringify(root)});`,
      ],
      { env, encoding: 'utf8' },
    );
  return {
    file,
    write,
    git,
    source,
    publicRepo,
    env,
    invoke,
    prepare,
    saveEvidence,
    policyFor,
    savePolicy,
  };
}

test('autoPublish sends executable files and names outside the ordinary allowlist', (t) => {
  const names = [
    'script.sh',
    'policy.md',
    'secret.md',
    'module.mts',
    'key.pub',
    'AGENTS.md',
  ];
  const { file, git, source, write, invoke, prepare, policyFor, savePolicy } =
    regenerationFixture(t, names);
  fs.chmodSync(path.join(source, 'README.md'), 0o755);
  fs.chmodSync(path.join(source, 'script.sh'), 0o755);
  git(source, 'add', '.');
  git(source, 'commit', '-qm', 'executable files');
  const evidence = prepare();
  for (const name of names)
    assert.equal(
      fs.readFileSync(file('prepared', 'alpha.tree', name), 'utf8'),
      'added\n',
    );
  for (const name of ['README.md', 'script.sh'])
    assert.ok(fs.statSync(file('prepared', 'alpha.tree', name)).mode & 0o111);
  savePolicy({ ...policyFor(evidence), autoPublish: true });
  write(
    'prepared/alpha.scan.json',
    JSON.stringify({
      target: 'alpha',
      status: 'clean',
      treeSha256: evidence.treeSha256,
      candidateSha256: createHash('sha256')
        .update(fs.readFileSync(file('prepared', 'alpha.json')))
        .digest('hex'),
    }),
  );
  const result = invoke();
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.equal(result.stdout, 'alpha: merged\n');
  assert.equal(fs.readFileSync(file('events'), 'utf8'), 'issue\nsend\n');
});

test('autoPublish accepts the actual prepared tree and rejects a changed tree', (t) => {
  const { file, write, invoke, prepare, policyFor, savePolicy } =
    regenerationFixture(t);
  const evidence = prepare();
  const { configSha256, generatorSha256, ciSha256, paths, ...identity } =
    policyFor(evidence);
  void configSha256;
  void generatorSha256;
  void ciSha256;
  void paths;
  savePolicy({ ...identity, autoPublish: true });
  write(
    'prepared/alpha.scan.json',
    JSON.stringify({
      target: 'alpha',
      status: 'clean',
      treeSha256: evidence.treeSha256,
      candidateSha256: createHash('sha256')
        .update(fs.readFileSync(file('prepared', 'alpha.json')))
        .digest('hex'),
    }),
  );
  let result = invoke();
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.equal(result.stdout, 'alpha: merged\n');
  assert.equal(fs.readFileSync(file('events'), 'utf8'), 'issue\nsend\n');
  write('events', '');
  fs.writeFileSync(file('prepared', 'alpha.tree', 'README.md'), 'tampered');
  result = invoke();
  assert.equal(result.status, 1);
  assert.match(result.stdout, /^alpha: failed/);
  assert.equal(fs.readFileSync(file('events'), 'utf8'), '');
});

test('real regeneration rejects forbidden data before app issuance', (t) => {
  const {
    file,
    git,
    source,
    invoke,
    prepare,
    saveEvidence,
    policyFor,
    savePolicy,
  } = regenerationFixture(t);
  const evidence = prepare();
  savePolicy(policyFor(evidence));
  let result = invoke();
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.equal(fs.readFileSync(file('events'), 'utf8'), 'issue\nsend\n');
  fs.unlinkSync(file('events'));
  fs.writeFileSync(path.join(source, 'README.md'), 'FORBIDDEN_FIXTURE\n');
  git(source, 'add', '.');
  git(source, 'commit', '-qm', 'forbidden');
  saveEvidence({ ...evidence, inputSha: git(source, 'rev-parse', 'HEAD') });
  result = invoke();
  assert.equal(result.status, 1);
  assert.equal(fs.existsSync(file('events')), false);
});

test('reviewed initial candidate policy gates issuance and falls back after the base advances', (t) => {
  const {
    file,
    write,
    git,
    source,
    publicRepo,
    env,
    invoke,
    prepare,
    saveEvidence,
    policyFor,
    savePolicy,
  } = regenerationFixture(t, ['new.md']);
  const reviewed = prepare();
  const { publicBase, inputSha, generatedTree } = reviewed;
  assert.equal(
    git(
      publicRepo,
      'diff',
      '--name-status',
      '--no-renames',
      publicBase,
      reviewed.commit,
    ),
    'M\tREADME.md\nA\tnew.md',
  );
  const initialCandidate = { publicBase, inputSha, generatedTree };
  const policy = { ...policyFor(reviewed), initialCandidate };
  savePolicy(policy);
  const check = (accepted: boolean, reason: string, failure = 'policy') => {
    write('events', '');
    const result = invoke();
    assert.equal(
      result.status,
      accepted ? 0 : 1,
      reason + '\n' + result.stdout + result.stderr,
    );
    assert.equal(
      result.stdout,
      accepted ? 'alpha: merged\n' : `alpha: failed（${failure}）\n`,
      reason,
    );
    assert.equal(
      fs.readFileSync(file('events'), 'utf8'),
      accepted ? 'issue\nsend\n' : '',
      reason,
    );
  };
  check(true, 'reviewed tree modifies README.md and adds new.md');

  const newCommit = (message: string) => {
    const result = spawnSync(
      'git',
      [
        '-C',
        publicRepo,
        'commit-tree',
        generatedTree,
        '-p',
        publicBase,
        '-m',
        message,
      ],
      {
        env: {
          ...env,
          GIT_AUTHOR_NAME: 'Public Source',
          GIT_AUTHOR_EMAIL: 'public-source@example.invalid',
          GIT_AUTHOR_DATE: '2000-01-02T03:04:05Z',
          GIT_COMMITTER_NAME: 'Public Source',
          GIT_COMMITTER_EMAIL: 'public-source@example.invalid',
          GIT_COMMITTER_DATE: '2000-01-02T03:04:05Z',
        },
        encoding: 'utf8',
      },
    );
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  };
  const reCreated = { ...reviewed, commit: newCommit('Prepare public source') };
  assert.notEqual(reCreated.commit, reviewed.commit);
  saveEvidence(reCreated);
  check(true, 'commit dates alone changed');
  saveEvidence({ ...reviewed, commit: newCommit('Different message') });
  check(false, 'same tree with different commit metadata', 'preview: exit 1');
  saveEvidence({ ...reviewed, commit: publicBase });
  check(false, 'claimed tree differs from the actual commit tree');
  git(
    publicRepo,
    'tag',
    '-a',
    '-m',
    'candidate alias',
    'reviewed-tag',
    reviewed.commit,
  );
  saveEvidence({
    ...reviewed,
    commit: git(publicRepo, 'rev-parse', 'refs/tags/reviewed-tag'),
  });
  check(false, 'a Git tag cannot replace the candidate commit');
  saveEvidence(reviewed);

  for (const key of ['configSha256', 'generatorSha256', 'ciSha256']) {
    savePolicy({ ...policy, [key]: 'f'.repeat(64) });
    check(false, `different ${key}`);
  }
  for (const key of ['ci', 'verify']) {
    savePolicy({ ...policy, [key]: 'worker' });
    check(false, `different ${key} mode`);
  }
  savePolicy({
    ...policy,
    initialCandidate: {
      ...initialCandidate,
      generatedTree: git(publicRepo, 'rev-parse', publicBase + '^{tree}'),
    },
  });
  check(false, 'different reviewed Git tree');
  savePolicy({
    ...policy,
    initialCandidate: { ...initialCandidate, commit: reviewed.commit },
  });
  check(false, 'unexpected field in the initial candidate policy');
  savePolicy(policy);

  git(source, 'commit', '--allow-empty', '-qm', 'different input');
  const differentInput = prepare();
  assert.notEqual(differentInput.inputSha, inputSha);
  assert.equal(differentInput.generatedTree, generatedTree);
  check(false, 'different input SHA with the same tree');
  git(source, 'reset', '--hard', inputSha);
  git(publicRepo, 'commit', '--allow-empty', '-qm', 'different public base');
  const differentBase = prepare();
  assert.notEqual(differentBase.publicBase, publicBase);
  assert.equal(differentBase.generatedTree, generatedTree);
  check(false, 'different public base with the same tree');
  git(publicRepo, 'reset', '--hard', publicBase);
  saveEvidence(reviewed);

  const docker = fs.readFileSync(file('bin', 'docker'), 'utf8');
  write('replacement.json', JSON.stringify(reCreated));
  write(
    'bin/docker',
    docker +
      `cp '${file('replacement.json')}' '${file('prepared', 'alpha.json')}'\n`,
  );
  check(false, 'candidate replaced during the real preview', 'preview');
  assert.equal(
    JSON.parse(fs.readFileSync(file('prepared', 'alpha.json'), 'utf8')).commit,
    reCreated.commit,
  );
  write('bin/docker', docker);

  git(publicRepo, 'merge', '--no-ff', '--no-edit', reviewed.commit);
  const mergedBase = git(publicRepo, 'rev-parse', 'HEAD');
  fs.writeFileSync(file('source', 'README.md'), 'after merge\n');
  git(source, 'commit', '-qam', 'allowed update');
  prepare();
  check(true, 'allowed existing file changes on the advanced base');

  git(publicRepo, 'rm', 'new.md');
  git(publicRepo, 'commit', '-qm', 'base without the new file');
  prepare();
  check(false, 'unknown addition on the advanced base');
  git(publicRepo, 'reset', '--hard', mergedBase);
  fs.writeFileSync(
    file('public', '.github', 'workflows', 'verify.yml'),
    'different workflow\n',
  );
  git(publicRepo, 'commit', '-qam', 'base with a different workflow');
  prepare();
  check(false, 'workflow change on the advanced base');
});

test('AI検査で問題なしの候補だけ発行と送信に進む', (t) => {
  const { file, write, invoke, prepare, policyFor, savePolicy } =
    regenerationFixture(t);
  const evidence = prepare();
  savePolicy(policyFor(evidence));
  const reviewFile = file('prepared', 'alpha.ai-review.json');
  const clean = JSON.parse(fs.readFileSync(reviewFile, 'utf8'));
  const notes = [
    { path: 'README.md', kind: 'internal-endpoint' },
    { path: 'README.md', kind: 'private-repository' },
  ];
  const cases = [
    {
      review: clean,
      output: 'alpha: merged\n',
      events: 'issue\nsend\n',
      code: 0,
    },
    {
      review: { ...clean, findings: notes },
      output: 'alpha: AI検査の注意 2件（送信は止めない）\nalpha: merged\n',
      events: 'issue\nsend\n',
      code: 0,
    },
    ...['credential', 'personal-name', 'personal-info'].flatMap((kind) =>
      (kind === 'personal-name' ? [notes] : [[], notes]).map((prefix) => ({
        review: {
          ...clean,
          status: 'flagged',
          findings: [...prefix, { path: 'README.md', kind }],
        },
        output:
          'alpha: failed（AI検査で指摘: ' +
          [...prefix, { path: 'README.md', kind }]
            .map((f) => `${f.path}: ${f.kind}`)
            .join(', ') +
          '）\n',
        events: '',
        code: 1,
      })),
    ),
    {
      review: {
        ...clean,
        status: 'flagged',
        findings: [{ path: 'README.md', kind: 'personal-name' }],
      },
      output: 'alpha: failed（AI検査で指摘: README.md: personal-name）\n',
      events: '',
      code: 1,
    },
    ...[
      { ...clean, status: 'failed' },
      { ...clean, findings: [{ path: 'README.md', kind: 'credential' }] },
      null,
      { ...clean, commit: '0'.repeat(40) },
      { ...clean, candidateSha256: '0'.repeat(64) },
      { ...clean, target: 'other' },
      'unsafe',
    ].map((review) => ({
      review,
      output: 'alpha: failed（AI検査未完了）\n',
      events: '',
      code: 1,
    })),
  ];
  for (const item of cases) {
    fs.rmSync(reviewFile, { force: true });
    if (item.review) {
      fs.writeFileSync(
        reviewFile,
        JSON.stringify(item.review === 'unsafe' ? clean : item.review),
        { mode: item.review === 'unsafe' ? 0o644 : 0o600 },
      );
    }
    write('events', '');
    const result = invoke();
    assert.equal(result.status, item.code, result.stderr);
    assert.equal(result.stdout, item.output);
    assert.equal(fs.readFileSync(file('events'), 'utf8'), item.events);
  }
});

test('送信の段は最小環境の前にAI検査を実行する', (t) => {
  const { root, file, write } = fixture(t);
  fs.mkdirSync(file('deploy', 'nas'), { recursive: true });
  fs.copyFileSync(
    path.resolve('deploy/nas/run-public-source-sending.sh'),
    file('deploy', 'nas', 'run-public-source-sending.sh'),
  );
  for (const [name, label] of [
    ['review-public-source-candidates.cjs', 'review'],
    ['run-approved-public-source-jobs.cjs', 'send'],
  ])
    write(
      'scripts/' + name,
      `require('fs').appendFileSync(${JSON.stringify(file('events'))}, JSON.stringify({label:${JSON.stringify(label)},args:process.argv.slice(2),home:process.env.HOME})+'\\n'); ${label === 'review' ? 'process.exit(1)' : ''}`,
    );
  const env = {
    ...process.env,
    HOME: root,
    JOBS_REGISTRY: file('jobs'),
    SEND_PREPARED_DIR: file('prepared'),
    SEND_CONFIRMATIONS_DIR: file('confirmations'),
    SEND_ISSUER_REGISTRY: file('issuer'),
    SEND_WAIT_SECONDS: '3',
  };
  const result = spawnSync(
    'sh',
    [file('deploy', 'nas', 'run-public-source-sending.sh'), '--all'],
    { env, encoding: 'utf8' },
  );
  assert.equal(result.status, 0, result.stderr);
  const events = fs
    .readFileSync(file('events'), 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line));
  assert.deepEqual(events, [
    {
      label: 'review',
      args: ['--registry', file('jobs'), '--prepared-dir', file('prepared')],
      home: root,
    },
    {
      label: 'send',
      args: [
        '--registry',
        file('jobs'),
        '--prepared-dir',
        file('prepared'),
        '--confirmations-dir',
        file('confirmations'),
        '--issuer-registry',
        file('issuer'),
        '--all',
        '--wait-seconds',
        '3',
      ],
      home: '/nonexistent',
    },
  ]);
});
