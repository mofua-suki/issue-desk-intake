import { strict as assert } from 'node:assert';
import { spawnSync } from 'node:child_process';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const policy = JSON.parse(
  readFileSync(new URL('../host-ssh.json', import.meta.url), 'utf8'),
);
const hosts = ['gt12-pro', 'a9-max', 'x1-pro1', 'x1-pro2', 'nab-9s'];
const chatgpt = 'Logged in using ChatGPT';

// 接続先のdockerを偽物にし、Workerの容器の中で流す部分を手元で動かす。
// 容器の中の作業場所だけを一時ディレクトリへ読み替える。
function setup(codexStatus: string) {
  const dir = mkdtempSync(join(tmpdir(), 'ai-login-'));
  const bin = join(dir, 'bin');
  const work = join(dir, 'work');
  mkdirSync(bin);
  const script = (name: string, body: string) =>
    writeFileSync(join(bin, name), '#!/bin/sh\n' + body + '\n', {
      mode: 0o700,
    });
  script(
    'docker',
    [
      '[ "$1" = compose ] && [ "$2" = -f ] && [ "$3" = "$BOOTSTRAP_DIR/compose.yaml" ] && [ "$4" = exec ] && [ "$5" = -T ] && [ "$6" = issue-desk-client ] && [ "$7" = sh ] && [ "$8" = -c ] || exit 42',
      `exec sh -c "$(printf '%s' "$9" | sed -e 's#/tmp/issue-desk-ai-login#${work}#g')"`,
    ].join('\n'),
  );
  script(
    'codex',
    [
      'if [ "$2" = status ]; then',
      `  printf '%s\\n' '${codexStatus}' >&2`,
      `  [ "$(printf '%s' '${codexStatus}' | cut -c1-3)" != Not ]; exit`,
      'fi',
      "printf '1. Open this link\\n   \\033[94mhttps://auth.openai.com/codex/device\\033[0m\\n2. Enter this one-time code\\n   \\033[94mAB12-CD345\\033[0m\\n'",
      `i=0; while [ ! -f '${dir}/approve' ] && [ $i -lt 30 ]; do sleep 1; i=$((i+1)); done`,
      `[ -f '${dir}/approve' ] && printf 'Successfully logged in\\n'`,
    ].join('\n'),
  );
  const run = (operation: string) =>
    spawnSync('/bin/sh', ['-c', policy.operations[operation]], {
      encoding: 'utf8',
      timeout: 120000,
      env: {
        ...process.env,
        PATH: `${bin}:/usr/bin:/bin`,
        BOOTSTRAP_DIR: dir,
      },
    });
  const cleanup = () => {
    if (existsSync(work))
      for (const file of readdirSync(work).filter((f) => f.endsWith('.pid')))
        try {
          process.kill(Number(readFileSync(join(work, file), 'utf8')));
        } catch {
          // 既に終わっている。
        }
    // 止めた裏の処理が終了の印を書き終えるまで消し直す。
    rmSync(dir, {
      recursive: true,
      force: true,
      maxRetries: 10,
      retryDelay: 100,
    });
  };
  return { dir, work, run, cleanup };
}

const body = (stdout: string) => stdout.trim().split('\n').slice(1);

test('Codexの入り直しの固定操作はWorkerを動かす5台に限った個別許可の操作で、自動承認しない', () => {
  for (const operation of ['ai-login-start', 'ai-login-finish']) {
    assert.deepEqual(policy.operationHosts[operation], hosts);
    assert.ok(!policy.readOnlyOperations.includes(operation));
    assert.ok(Buffer.byteLength(policy.operations[operation]) <= 4000);
  }
});

test('ChatGPTでログイン中のCodexは入り直しを始めてURLとコードを返し、承認後に済みと返す', (t) => {
  const s = setup(chatgpt);
  t.after(s.cleanup);
  const start = s.run('ai-login-start');
  assert.equal(start.status, 0, start.stderr);
  assert.match(start.stdout, /^host: /);
  assert.deepEqual(body(start.stdout), [
    'codex: url=https://auth.openai.com/codex/device code=AB12-CD345',
    'verify=0',
  ]);
  assert.deepEqual(body(s.run('ai-login-finish').stdout), [
    'codex: 承認待ち',
    'verify=0',
  ]);
  writeFileSync(join(s.dir, 'approve'), '');
  for (let i = 0; i < 50; i++) {
    const out = join(s.work, 'codex.out');
    if (existsSync(out) && readFileSync(out, 'utf8').includes('Successfully'))
      break;
    spawnSync('sleep', ['0.2']);
  }
  assert.deepEqual(body(s.run('ai-login-finish').stdout), [
    'codex: 入り直し済み',
    'verify=0',
  ]);
});

test('APIキーでログイン中のCodexは入り直さず、使い回されたpidのプロセスを止めない', (t) => {
  const s = setup('Logged in using an API key');
  t.after(s.cleanup);
  // 子でないプロセスにして、止められたら回収されて消えるようにする。
  const other = Number(
    spawnSync('sh', ['-c', 'sleep 30 >/dev/null 2>&1 & echo $!'], {
      encoding: 'utf8',
    }).stdout.trim(),
  );
  t.after(() => process.kill(other));
  mkdirSync(s.work);
  writeFileSync(join(s.work, 'codex.pid'), String(other));
  // 前回の入り直しは終わっていて、そのpidが別のプロセスに使い回された状態。
  writeFileSync(join(s.work, 'codex.done'), '0\n');
  writeFileSync(join(s.work, 'codex.started'), '');
  const start = s.run('ai-login-start');
  assert.equal(start.status, 0, start.stderr);
  assert.deepEqual(body(start.stdout), [
    'codex: ChatGPTでログインしていないため入り直さない',
    'verify=0',
  ]);
  assert.doesNotThrow(() => process.kill(other, 0));
  assert.ok(!existsSync(join(s.work, 'codex.started')));
});

test('前回の入り直しで未ログインになったCodexは、次の開始でもう一度入り直す', (t) => {
  const s = setup('Not logged in');
  t.after(s.cleanup);
  mkdirSync(s.work);
  writeFileSync(join(s.work, 'codex.started'), '');
  assert.match(
    s.run('ai-login-start').stdout,
    /^codex: url=https:\/\/auth\.openai\.com\/codex\/device code=AB12-CD345$/m,
  );
});

test('Codexの状態を読めないときは入り直さず、入り直しの記録を残す', (t) => {
  const s = setup('unexpected output');
  t.after(s.cleanup);
  mkdirSync(s.work);
  writeFileSync(join(s.work, 'codex.started'), '');
  assert.match(s.run('ai-login-start').stdout, /^codex: 状態を読めません$/m);
  assert.ok(existsSync(join(s.work, 'codex.started')));
});
