import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';

const stage = 'deploy/clients/bootstrap-ubuntu-start.sh';

function fixture(
  t,
  capabilities = '{"providersFileVersion":1,"reviewerFileVersion":1}',
) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'bootstrap-providers-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const bin = path.join(dir, 'bin');
  const state = path.join(dir, 'state');
  const trace = path.join(dir, 'trace');
  fs.mkdirSync(bin);
  fs.mkdirSync(state);
  for (const file of ['compose.yaml', '.env', 'trace']) {
    fs.writeFileSync(path.join(dir, file), '');
  }
  const scripts = {
    id: '#!/bin/sh\nprintf 1000',
    ip: '#!/bin/sh\nprintf "2: eth0    inet 192.0.2.2/24 scope global eth0\\n"',
    tailscale:
      '#!/bin/sh\nprintf \'{"TCP":{"8790":{"TCPForward":"127.0.0.1:8790"}}}\'',
    curl: '#!/bin/sh\nprintf "openai\\n" >> "$BOOTSTRAP_TEST_TRACE"',
    docker: `#!/bin/bash
for ((i=1; i<=$#; i++)); do
  if [[ \${!i} == --entrypoint ]]; then
    shift "$i"
    case $1 in
      node)
        source=$5
        source=\${source///state/$BOOTSTRAP_TEST_STATE}
        exec node "$3" -e "$source" "\${@:6}"
        ;;
      /usr/local/bin/worker)
        [[ $2 == issue-desk-client && $3 == version && $4 == --capabilities && $# == 4 ]] || exit 21
        if [[ $BOOTSTRAP_TEST_CAPABILITIES == docker-error ]]; then
          printf 'Docker daemon unavailable\\n' >&2
          exit 1
        fi
        if [[ -z $BOOTSTRAP_TEST_CAPABILITIES ]]; then
          printf 'flag provided but not defined: -capabilities\\n' >&2
          exit 1
        fi
        printf 'Container is starting\\n' >&2
        printf '%s\n' "$BOOTSTRAP_TEST_CAPABILITIES"
        exit
        ;;
      /usr/local/bin/desk)
        case $3 in
          doctor) exit 0 ;;
          get) printf 'fixture ends after login\\n' >&2; exit 22 ;;
        esac
        ;;
      test)
        case $4 in
          /data/codex/*) test -e "$BOOTSTRAP_TEST_STATE/codex-auth"; exit ;;
          /data/claude/*) test -e "$BOOTSTRAP_TEST_STATE/claude-auth"; exit ;;
        esac
        ;;
      /opt/agent-tools/bin/agy) test -e "$BOOTSTRAP_TEST_STATE/antigravity-auth"; exit ;;
      codex|claude)
        printf '%s\\n' "$1" >> "$BOOTSTRAP_TEST_TRACE"
        touch "$BOOTSTRAP_TEST_STATE/$1-auth"
        exit
        ;;
      sh)
        [[ $3 == -c ]] && exit 0
        printf 'antigravity\\n' >> "$BOOTSTRAP_TEST_TRACE"
        touch "$BOOTSTRAP_TEST_STATE/antigravity-auth"
        exit
        ;;
    esac
  fi
done
printf 'unexpected docker call\\n' >&2
exit 1
`,
  };
  for (const [name, source] of Object.entries(scripts)) {
    fs.writeFileSync(path.join(bin, name), source + '\n', { mode: 0o700 });
  }
  return {
    saved: path.join(state, 'providers.json'),
    reviewer: path.join(state, 'reviewer.json'),
    trace: () => fs.readFileSync(trace, 'utf8'),
    start(input, ...args) {
      return spawnSync('bash', [stage, dir, ...args], {
        env: {
          ...process.env,
          PATH: bin + ':' + process.env.PATH,
          BOOTSTRAP_HOST: 'test-host',
          BOOTSTRAP_TEST_STATE: state,
          BOOTSTRAP_TEST_TRACE: trace,
          BOOTSTRAP_TEST_CAPABILITIES: capabilities,
        },
        input,
        encoding: 'utf8',
      });
    },
  };
}

test('Ubuntuの対話選択はAntigravityだけを保存・ログインし再実行で再利用する', (t) => {
  const f = fixture(t);
  const first = f.start('3\n');
  assert.match(first.stderr, /fixture ends after login/);
  assert.deepEqual(JSON.parse(fs.readFileSync(f.saved, 'utf8')), [
    'antigravity',
  ]);
  assert.equal(f.trace(), 'antigravity\n');
  const second = f.start('');
  assert.match(second.stderr, /fixture ends after login/);
  assert.equal(f.trace(), 'antigravity\n');
  const changed = f.start('', '--providers', 'claude');
  assert.doesNotMatch(changed.stderr, /fixture ends after login/);
  assert.deepEqual(JSON.parse(fs.readFileSync(f.saved, 'utf8')), [
    'antigravity',
  ]);
  assert.equal(f.trace(), 'antigravity\n');
});

test('Ubuntuの明示選択は正規IDだけを保存し選択した複数のAIにログインする', (t) => {
  const f = fixture(t);
  const result = f.start('', '--providers', 'claude,codex');
  assert.match(result.stderr, /fixture ends after login/);
  assert.deepEqual(JSON.parse(fs.readFileSync(f.saved, 'utf8')), [
    'codex',
    'claude',
  ]);
  assert.equal(f.trace(), 'openai\ncodex\nclaude\n');
});

test('Ubuntuは壊れた保存、不正入力と中断で選択を上書きせずログイン前に止まる', (t) => {
  const f = fixture(t);
  for (const result of [
    f.start(''),
    f.start('1,1\n'),
    f.start('', '--providers', 'claude,unknown'),
  ]) {
    assert.notEqual(result.status, 0);
    assert.equal(fs.existsSync(f.saved), false);
    assert.equal(f.trace(), '');
  }
  fs.writeFileSync(f.saved, '[null]\n');
  const result = f.start('1\n');
  assert.notEqual(result.status, 0);
  assert.equal(fs.readFileSync(f.saved, 'utf8'), '[null]\n');
  assert.equal(f.trace(), '');
});

test('Ubuntuの先頭入口は不正な明示選択をSSHや段①より前に拒む', () => {
  const result = spawnSync(
    'bash',
    ['deploy/clients/bootstrap-ubuntu.sh', '--providers', 'codex,codex'],
    { encoding: 'utf8' },
  );
  assert.equal(result.status, 1);
  assert.match(result.stderr, /同じAIを2回/);
});

test('旧Workerで選択の指定・保存がないときは全種にログインし選択を書かない', (t) => {
  const f = fixture(t, '');
  const result = f.start('');
  assert.match(result.stderr, /fixture ends after login/);
  assert.equal(f.trace(), 'openai\ncodex\nclaude\nantigravity\n');
  assert.equal(fs.existsSync(f.saved), false);
});

test('WorkerがAI選択に未対応なら明示指定と保存済み選択を無視せず止まる', (t) => {
  const unsupported = fixture(t, '');
  const explicit = unsupported.start('', '--providers', 'codex');
  assert.notEqual(explicit.status, 0);
  assert.match(explicit.stderr, /対応したWorkerイメージが必要/);
  assert.equal(unsupported.trace(), '');
  assert.equal(fs.existsSync(unsupported.saved), false);

  const wrongVersion = fixture(t, '{"providersFileVersion":2}');
  fs.writeFileSync(wrongVersion.saved, '["antigravity"]\n');
  const saved = wrongVersion.start('');
  assert.notEqual(saved.status, 0);
  assert.match(saved.stderr, /対応したWorkerイメージが必要/);
  assert.equal(wrongVersion.trace(), '');
  assert.equal(
    fs.readFileSync(wrongVersion.saved, 'utf8'),
    '["antigravity"]\n',
  );
});

test('Ubuntuは選択済みの固定レビュー担当を保存し再実行で再利用する', (t) => {
  const f = fixture(t);
  const first = f.start(
    '',
    '--review-provider',
    'antigravity',
    '--providers',
    'codex,antigravity',
  );
  assert.match(first.stderr, /fixture ends after login/);
  assert.equal(JSON.parse(fs.readFileSync(f.reviewer, 'utf8')), 'antigravity');
  const second = f.start('');
  assert.match(second.stderr, /fixture ends after login/);
  const conflict = f.start('', '--review-provider', 'codex');
  assert.notEqual(conflict.status, 0);
  assert.equal(JSON.parse(fs.readFileSync(f.reviewer, 'utf8')), 'antigravity');
  assert.equal(f.trace(), 'openai\ncodex\nantigravity\nopenai\n');
});

test('Ubuntuは未選択のレビュー担当と役割ファイル未対応を保存・ログイン前に拒む', (t) => {
  const f = fixture(t);
  const outside = f.start('3\n', '--review-provider', 'claude');
  assert.match(outside.stderr, /選択したAI/);
  assert.equal(fs.existsSync(f.saved), false);
  assert.equal(fs.existsSync(f.reviewer), false);
  assert.equal(f.trace(), '');

  const unsupported = fixture(t, '{"providersFileVersion":1}');
  const explicit = unsupported.start(
    '',
    '--providers',
    'codex',
    '--review-provider',
    'opposite',
  );
  assert.match(explicit.stderr, /レビュー担当を使うには対応したWorker/);
  assert.equal(fs.existsSync(unsupported.saved), false);
  assert.equal(fs.existsSync(unsupported.reviewer), false);
  fs.writeFileSync(unsupported.reviewer, '"opposite"\n');
  const saved = unsupported.start('');
  assert.match(saved.stderr, /レビュー担当を使うには対応したWorker/);
  assert.equal(fs.readFileSync(unsupported.reviewer, 'utf8'), '"opposite"\n');
  assert.equal(unsupported.trace(), '');
});

test('Ubuntuはレビュー担当を省略すると共通設定を使い、oppositeの明示指定は保存する', (t) => {
  const unset = fixture(t);
  assert.match(
    unset.start('', '--providers', 'codex').stderr,
    /fixture ends after login/,
  );
  assert.equal(fs.existsSync(unset.reviewer), false);
  const opposite = fixture(t);
  assert.match(
    opposite.start('', '--providers', 'codex', '--review-provider', 'opposite')
      .stderr,
    /fixture ends after login/,
  );
  assert.equal(
    JSON.parse(fs.readFileSync(opposite.reviewer, 'utf8')),
    'opposite',
  );
});

test('Docker障害と不正なWorker機能応答では従来のログインに切り替えない', (t) => {
  for (const capabilities of ['docker-error', 'null']) {
    const f = fixture(t, capabilities);
    const result = f.start('');
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /Worker機能/);
    assert.equal(fs.existsSync(f.saved), false);
    assert.equal(fs.existsSync(f.reviewer), false);
    assert.equal(f.trace(), '');
  }
});
