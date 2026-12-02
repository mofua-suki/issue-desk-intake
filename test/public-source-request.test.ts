import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  readdirSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '..');
function fixture() {
  const dir = mkdtempSync(path.join(tmpdir(), 'request-test-'));
  const scripts = path.join(dir, 'scripts'),
    nas = path.join(dir, 'deploy/nas');
  const requests = path.join(dir, 'requests'),
    results = path.join(dir, 'results'),
    runs = path.join(dir, 'runs'),
    bin = path.join(dir, 'bin'),
    previous = path.join(dir, 'previous');
  for (const p of [scripts, nas, requests, results, runs, bin, previous])
    mkdirSync(p, { recursive: true, mode: 0o700 });
  for (const name of [
    'handle-public-source-requests.cjs',
    'run-public-source-jobs.sh',
    'run-public-source-jobs.cjs',
    'scan-public-source-candidates.cjs',
    'update-public-source-policy.cjs',
    'public-source-release-policy.cjs',
  ])
    copyFileSync(path.join(root, 'scripts', name), path.join(scripts, name));
  for (const name of [
    'run-public-source-preparation.sh',
    'run-public-source-sending.sh',
  ])
    copyFileSync(path.join(root, 'deploy/nas', name), path.join(nas, name));
  const preparation = path.join(nas, 'run-public-source-preparation.sh');
  renameSync(preparation, preparation + '.real');
  const prepArgs = path.join(dir, 'preparation-args');
  writeFileSync(
    preparation,
    `#!/bin/sh\nprintf '%s\\n' "$*" >> '${prepArgs}'\nexec sh '${preparation}.real' "$@"\n`,
  );
  const sending = path.join(nas, 'run-public-source-sending.sh');
  renameSync(sending, sending + '.real');
  const sendArgs = path.join(dir, 'sending-args');
  writeFileSync(
    sending,
    `#!/bin/sh\nprintf '%s\\n' "$*" >> '${sendArgs}'\nexec sh '${sending}.real' "$@"\n`,
  );
  const log = path.join(dir, 'calls'),
    sendLog = path.join(dir, 'send-calls'),
    release = path.join(dir, 'release'),
    block = path.join(dir, 'block');
  writeFileSync(
    path.join(scripts, 'publish-public-source.sh'),
    `#!/bin/sh
while [ "$#" -gt 0 ]; do
 case "$1" in --target) target=$2; shift 2;; --output) out=$2; shift 2;; --registry) registry=$2; shift 2;; *) shift;; esac
done
printf '%s\\n' "$target" >> '${log}'
while [ -f '${block}' ] && [ ! -f '${release}' ]; do sleep 0.05; done
mkdir "$out"
printf 'synthetic-value\\n' > "$out/item.txt"
node - "$target" "$out" "$registry" <<'NODE'
const fs = require('fs'), crypto = require('crypto');
const [target, out, registry] = process.argv.slice(2), b = fs.readFileSync(out + '/item.txt'), st = fs.statSync(out + '/item.txt');
const entry = JSON.parse(fs.readFileSync(registry))[target];
const configSha256 = crypto.createHash('sha256').update(JSON.stringify({target, ...entry, source: {...entry.source, sha: undefined}})).digest('hex');
const h = crypto.createHash('sha256');
h.update(JSON.stringify(['item.txt', st.mode & 511, 'f', b.length])); h.update('\\0'); h.update(b);
console.log(JSON.stringify({ target, status: 'prepared', treeSha256: h.digest('hex'), inputSha:'1'.padStart(40, '0'), configSha256, generatorSha256:'c'.repeat(64), ciSha256:'d'.repeat(64), publicTree:'e'.repeat(40), generatedTree:'f'.repeat(40), commit:'1'.repeat(40), publicBase:'1'.padStart(40, '0') }));
NODE
`,
    { mode: 0o700 },
  );
  writeFileSync(
    path.join(scripts, 'review-public-source-candidates.cjs'),
    'module.exports = { isBlockingFinding: () => true };\n',
  );
  writeFileSync(
    path.join(scripts, 'run-approved-public-source-jobs.cjs'),
    `
const fs = require('node:fs');
const args = process.argv.slice(2), jobs = JSON.parse(fs.readFileSync(args[args.indexOf('--registry') + 1]));
if (jobs.intake?.policy && JSON.parse(fs.readFileSync(jobs.intake.policy)).autoPublish === true) {
  const prepared = args[args.indexOf('--prepared-dir') + 1];
  const entry = JSON.parse(fs.readFileSync(jobs.intake.registry)).intake;
  const evidence = JSON.parse(fs.readFileSync(prepared + '/intake.json'));
  require('./public-source-release-policy.cjs').checkPolicy(jobs.intake.policy, 'intake', entry, evidence, prepared, (file) => fs.accessSync(file), process.env, true, true);
  fs.writeFileSync(${JSON.stringify(path.join(dir, 'received-policy.json'))}, JSON.stringify({ policy: fs.readFileSync(jobs.intake.policy, 'utf8'), prepared }));
}
fs.appendFileSync(${JSON.stringify(sendLog)}, JSON.stringify({ targets: Object.keys(jobs), args: args.slice(8) }) + '\\n');
const statuses = JSON.parse(fs.readFileSync(${JSON.stringify(path.join(dir, 'statuses.json'))}));
for (const id of Object.keys(jobs)) console.log(id + ': ' + statuses[id]);
process.exitCode = Object.values(statuses).some((x) => x === 'failed') ? 1 : Object.values(statuses).some((x) => x === 'waiting') ? 2 : 0;
`,
  );
  writeFileSync(path.join(bin, 'git'), '#!/bin/sh\nprintf "%040d\\n" 1\n', {
    mode: 0o700,
  });
  writeFileSync(path.join(bin, 'docker'), '#!/bin/sh\nprintf "[]\\n"\n', {
    mode: 0o700,
  });
  const registry = path.join(dir, 'registry.json'),
    jobs = path.join(dir, 'jobs.json'),
    policy = path.join(dir, 'policy.json'),
    scan = path.join(dir, 'scan.json');
  const source = {
    repo: dir,
    paths: ['README.md'],
    replacements: [],
    reject: [],
    ci: 'intake',
    verify: 'intake',
    image: 'example.invalid/check@sha256:' + '0'.repeat(64),
  };
  writeFileSync(
    registry,
    JSON.stringify({
      intake: { source, ref: 'HEAD', publicRepo: dir, publicRef: 'HEAD' },
      worker: { source, ref: 'HEAD', publicRepo: dir, publicRef: 'HEAD' },
    }),
    { mode: 0o600 },
  );
  writeFileSync(
    policy,
    JSON.stringify({ target: 'intake', configSha256: 'b'.repeat(64) }),
    { mode: 0o600 },
  );
  writeFileSync(
    jobs,
    JSON.stringify({
      intake: { entry: 'public-source', registry, policy },
      worker: { entry: 'public-source', registry },
    }),
    { mode: 0o600 },
  );
  writeFileSync(
    scan,
    JSON.stringify({
      exceptions: [
        {
          target: 'worker',
          path: 'item.txt',
          rule: 'example',
          sha256: '0'.repeat(64),
        },
      ],
    }),
    { mode: 0o600 },
  );
  writeFileSync(
    path.join(dir, 'statuses.json'),
    JSON.stringify({ intake: 'merged', worker: 'merged' }),
    { mode: 0o600 },
  );
  for (const id of ['intake', 'worker']) {
    mkdirSync(path.join(previous, id + '.tree'), { mode: 0o700 });
    writeFileSync(path.join(previous, id + '.merged.json'), 'previous-record', {
      mode: 0o600,
    });
    writeFileSync(
      path.join(previous, id + '.tree', 'item.txt'),
      'previous-tree',
      { mode: 0o600 },
    );
  }
  const env = {
    ...process.env,
    PATH: bin + ':' + process.env.PATH,
    JOBS_REGISTRY: jobs,
    PREPARATION_ROOT: runs,
    PREVIOUS_DIR: previous,
    PUBLIC_SOURCE_SCAN_CONFIG: scan,
    PUBLIC_SOURCE_REQUESTS_DIR: requests,
    PUBLIC_SOURCE_RESULTS_DIR: results,
    SEND_PREPARATION_ROOT: runs,
    SEND_CONFIRMATIONS_DIR: path.join(dir, 'confirmations'),
    SEND_ISSUER_REGISTRY: path.join(dir, 'issuer'),
  };
  const request = (value: string) =>
    writeFileSync(path.join(requests, 'x.request'), value, { mode: 0o600 });
  const run = () =>
    spawnSync(
      process.execPath,
      [path.join(scripts, 'handle-public-source-requests.cjs')],
      { env, encoding: 'utf8' },
    );
  const lines = (file: string) =>
    existsSync(file) ? readFileSync(file, 'utf8').trim().split('\n') : [];
  const output = () => {
    const dirs = readdirSync(runs).filter(
      (name) =>
        name.startsWith('.request-') && !name.startsWith('.request-config-'),
    );
    const work = path.join(runs, dirs.at(-1)!);
    return path.join(
      work,
      readFileSync(path.join(work, '.latest-prepared'), 'utf8').trim(),
    );
  };
  return {
    dir,
    scripts,
    nas,
    requests,
    results,
    runs,
    previous,
    registry,
    policy,
    jobs,
    scan,
    env,
    log,
    sendLog,
    sendArgs,
    prepArgs,
    block,
    release,
    request,
    run,
    lines,
    output,
  };
}

test('写した方針のpreparedRootは作業ディレクトリに合わせる', () => {
  const f = fixture();
  try {
    const registry = JSON.parse(readFileSync(f.registry, 'utf8'));
    const entry = registry.intake;
    entry.publicRef = 'refs/heads/main';
    entry.send = { repository: 'example/project', base: entry.publicRef };
    writeFileSync(f.registry, JSON.stringify(registry), { mode: 0o600 });
    writeFileSync(
      path.join(f.dir, 'bin', 'git'),
      `#!/bin/sh
case " $* " in
  *' diff-tree '*) printf ':000000 100644 0000000 1111111 A\\0item.txt\\0';;
  *' cat-file '*) printf 'content\\n';;
  *) printf '%040d\\n' 1;;
esac
`,
      { mode: 0o700 },
    );
    const policy = {
      target: 'intake',
      repository: entry.send.repository,
      base: entry.send.base,
      publicRepo: entry.publicRepo,
      publicRef: entry.publicRef,
      sourceRepo: entry.source.repo,
      sourceRef: entry.ref,
      preparedRoot: '/original/root',
      ci: entry.source.ci,
      verify: entry.source.verify,
      autoPublish: true,
    };
    writeFileSync(f.policy, JSON.stringify(policy), { mode: 0o600 });
    const before = readFileSync(f.policy, 'utf8');
    f.request('intake\n');
    const result = f.run();
    assert.equal(result.status, 0, result.stderr + result.stdout);
    const received = JSON.parse(
      readFileSync(path.join(f.dir, 'received-policy.json'), 'utf8'),
    );
    const copied = JSON.parse(received.policy);
    assert.equal(copied.preparedRoot, path.dirname(received.prepared));
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'intake.json'), 'utf8'))
        .status,
      'merged',
    );
    assert.equal(readFileSync(f.policy, 'utf8'), before);
    delete copied.preparedRoot;
    const original = JSON.parse(before);
    delete original.preparedRoot;
    assert.deepEqual(copied, original);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('対象指定の要求は指定対象だけを準備して送る', () => {
  const f = fixture();
  try {
    const files = [
      f.jobs,
      f.registry,
      f.policy,
      f.scan,
      path.join(f.previous, 'intake.merged.json'),
      path.join(f.previous, 'worker.merged.json'),
      path.join(f.previous, 'intake.tree', 'item.txt'),
      path.join(f.previous, 'worker.tree', 'item.txt'),
    ];
    const before = files.map((p) => readFileSync(p, 'utf8'));
    f.request('intake\n');
    const first = f.run();
    assert.equal(first.status, 0, first.stderr + first.stdout);
    assert.deepEqual(f.lines(f.log), ['intake']);
    assert.deepEqual(f.lines(f.prepArgs), ['--target intake']);
    assert.deepEqual(f.lines(f.sendArgs), ['--target intake']);
    assert.deepEqual(
      f.lines(f.sendLog).map((line) => JSON.parse(line)),
      [{ targets: ['intake'], args: ['--target', 'intake'] }],
    );
    assert.deepEqual(
      files.map((p) => readFileSync(p, 'utf8')),
      before,
    );
    f.request('all\n');
    const all = f.run();
    assert.equal(all.status, 0, all.stderr + all.stdout);
    assert.deepEqual(f.lines(f.log), ['intake', 'intake', 'worker']);
    assert.deepEqual(f.lines(f.prepArgs), [
      '--target intake',
      '--target intake --target worker',
    ]);
    assert.deepEqual(f.lines(f.sendArgs), ['--target intake', '--all']);
    assert.deepEqual(
      f.lines(f.sendLog).map((line) => JSON.parse(line)),
      [
        { targets: ['intake'], args: ['--target', 'intake'] },
        { targets: ['intake', 'worker'], args: ['--all'] },
      ],
    );
    assert.deepEqual(
      files.map((p) => readFileSync(p, 'utf8')),
      before,
    );
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('不正な要求は何も流さず理由だけを残す', () => {
  const f = fixture();
  try {
    for (const value of ['', 'missing', '../x', 'a/b', 'x'.repeat(65)]) {
      f.request(value);
      assert.equal(f.run().status, 0);
      assert.deepEqual(readdirSync(f.requests), []);
      const error = JSON.parse(
        readFileSync(path.join(f.results, '_request-error.json'), 'utf8'),
      );
      assert.deepEqual(Object.keys(error).sort(), ['finishedAt', 'reason']);
      assert.match(error.reason, /^invalid-(file|request)$/);
    }
    symlinkSync(f.jobs, path.join(f.requests, 'x.request'));
    assert.equal(f.run().status, 0);
    assert.deepEqual(readdirSync(f.requests), []);
    assert.deepEqual(f.lines(f.log), []);
    assert.deepEqual(f.lines(f.sendLog), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('prepare-onlyの要求は送信しない', () => {
  const f = fixture();
  try {
    f.request('all\nprepare-only\n');
    const r = f.run();
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.deepEqual(f.lines(f.log), ['intake', 'worker']);
    assert.deepEqual(f.lines(f.sendLog), []);
    for (const id of ['intake', 'worker'])
      for (const suffix of ['.json', '.tree', '.scan.json'])
        assert.ok(existsSync(path.join(f.output(), id + suffix)));
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('更新登録にない対象も準備する', () => {
  const f = fixture();
  try {
    const mirrors = path.join(f.dir, 'mirrors.json');
    writeFileSync(mirrors, JSON.stringify({ worker: {} }), { mode: 0o600 });
    Object.assign(f.env, { MIRROR_REFRESH_REGISTRY: mirrors });
    f.request('intake\nprepare-only\n');
    const r = f.run();
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.deepEqual(f.lines(f.log), ['intake']);
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'intake.json'), 'utf8'))
        .status,
      'prepared',
    );
    assert.ok(existsSync(path.join(f.output(), 'intake.tree', 'item.txt')));
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('完了した候補を削除し待機中の候補を保持する', () => {
  const f = fixture();
  try {
    for (let i = 0; i < 3; i++) {
      f.request('intake\n');
      const r = f.run();
      assert.equal(r.status, 0, r.stderr + r.stdout);
      assert.deepEqual(readdirSync(f.runs), []);
    }
    writeFileSync(
      path.join(f.dir, 'statuses.json'),
      JSON.stringify({ intake: 'waiting' }),
    );
    f.request('intake\n');
    assert.notEqual(f.run().status, 0);
    const candidate = path.join(f.output(), 'intake.tree', 'item.txt');
    assert.equal(readFileSync(candidate, 'utf8'), 'synthetic-value\n');
    f.request('worker\n');
    writeFileSync(
      path.join(f.dir, 'statuses.json'),
      JSON.stringify({ worker: 'merged' }),
    );
    assert.equal(f.run().status, 0);
    assert.equal(readFileSync(candidate, 'utf8'), 'synthetic-value\n');
    assert.equal(readdirSync(f.runs).length, 1);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('結果ファイルは対象ごとの最後の状態を0600で残す', () => {
  const f = fixture();
  try {
    f.request('intake\n');
    const r = f.run();
    assert.equal(r.status, 0, r.stderr + r.stdout);
    const file = path.join(f.results, 'intake.json'),
      result = JSON.parse(readFileSync(file, 'utf8'));
    assert.equal(result.status, 'merged');
    assert.equal(new Date(result.finishedAt).toISOString(), result.finishedAt);
    assert.equal(statSync(file).mode & 0o777, 0o600);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('準備の実行中に来た要求はbusyを残して流さない', async () => {
  const f = fixture();
  writeFileSync(f.block, '');
  const child = spawn(
    'sh',
    [path.join(f.nas, 'run-public-source-preparation.sh'), '--all'],
    { env: f.env, stdio: 'ignore' },
  );
  const done = new Promise<number | null>((resolve) =>
    child.once('exit', resolve),
  );
  try {
    while (!existsSync(f.log)) {
      if (child.exitCode !== null) throw Error('準備が開始前に終了しました');
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    assert.deepEqual(f.lines(f.log), ['intake']);
    const bypass = spawnSync(
      'sh',
      [
        '-c',
        'exec 9<"$1"; exec "$2" "$3" --locked intake send',
        'test',
        f.runs,
        process.execPath,
        path.join(f.scripts, 'handle-public-source-requests.cjs'),
      ],
      { env: f.env, encoding: 'utf8' },
    );
    assert.notEqual(bypass.status, 0);
    f.request('intake\n');
    assert.equal(f.run().status, 0);
    assert.deepEqual(f.lines(f.log), ['intake']);
    assert.deepEqual(f.lines(f.sendLog), []);
    assert.deepEqual(readdirSync(f.requests), []);
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'intake.json'), 'utf8'))
        .status,
      'busy',
    );
  } finally {
    writeFileSync(f.release, '');
    await done;
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('送信が部分失敗しても対象別の最終状態を残す', () => {
  const f = fixture();
  try {
    writeFileSync(
      path.join(f.dir, 'statuses.json'),
      JSON.stringify({ intake: 'merged', worker: 'failed' }),
    );
    f.request('all\n');
    const r = f.run();
    assert.notEqual(r.status, 0);
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'intake.json'), 'utf8'))
        .status,
      'merged',
    );
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'worker.json'), 'utf8'))
        .status,
      'failed',
    );
    assert.ok(existsSync(path.join(f.output(), 'worker.tree', 'item.txt')));
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('内部入口は準備ルートのロックなしでは処理しない', () => {
  const f = fixture();
  try {
    const result = spawnSync(
      process.execPath,
      [
        path.join(f.scripts, 'handle-public-source-requests.cjs'),
        '--locked',
        'intake',
        'send',
      ],
      { env: f.env, encoding: 'utf8' },
    );
    assert.notEqual(result.status, 0);
    assert.deepEqual(f.lines(f.log), []);
    assert.deepEqual(f.lines(f.sendLog), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('送信設定がない要求は準備結果を残す', () => {
  const f = fixture();
  try {
    const env = {
      ...f.env,
      SEND_PREPARATION_ROOT: '',
      SEND_CONFIRMATIONS_DIR: '',
      SEND_ISSUER_REGISTRY: '',
    };
    f.request('intake\n');
    const r = spawnSync(
      process.execPath,
      [path.join(f.scripts, 'handle-public-source-requests.cjs')],
      { env, encoding: 'utf8' },
    );
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.deepEqual(f.lines(f.sendLog), []);
    assert.equal(
      JSON.parse(readFileSync(path.join(f.results, 'intake.json'), 'utf8'))
        .status,
      'prepared',
    );
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});
