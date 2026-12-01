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
const googleURL =
  'https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1-x.apps.googleusercontent.com&code_challenge=abc&state=s1';

// 接続先のdockerを偽物にし、Workerの容器の中で流す部分を手元で動かす。
// 容器の中の固定のパス（agyと作業場所）だけを一時ディレクトリへ読み替える。
function setup(options: { agy: 'signed' | 'unsigned' | 'error' }) {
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
      `exec sh -c "$(printf '%s' "$9" | sed -e 's#/opt/agent-tools/bin/agy#${bin}/agy#g' -e 's#/tmp/issue-desk-agy-login#${work}#g')"`,
    ].join('\n'),
  );
  // 画面版のagyは、ログイン方法の選択でEnterを待ち、URLを出してコードの入力を待つ。
  script(
    'agy',
    [
      'if [ "$1" = models ]; then',
      `  [ -f '${dir}/signed' ] && { echo gemini-model; exit 0; }`,
      options.agy === 'error'
        ? "  echo 'Error: connection reset' >&2; exit 1"
        : "  echo 'Error: Please sign in to view available models.'; exit 0",
      'fi',
      "printf ' > 1. Google OAuth\\n'",
      'dd bs=1 count=1 >/dev/null 2>&1',
      `printf '\\033]8;;${googleURL}\\007Click here\\033]8;;\\007\\n paste the authorization code below:\\n'`,
      'code=; while c=$(dd bs=1 count=1 2>/dev/null) && [ -n "$c" ] && [ "$c" != "$(printf \'\\r\')" ]; do code=$code$c; done',
      `[ "$code" = '4/good-code_1' ] && : >'${dir}/signed'`,
      'exec sleep 20',
    ].join('\n'),
  );
  // scriptは端末を作らず、指定のコマンドを流して出力を記録に書く。止められたら中のagyも止める。
  script(
    'script',
    '[ "$1" = -qfc ] || exit 43\nexec 4<&0\nsh -c "$2" <&4 4<&- >"$3" 2>&1 &\nchild=$!\ntrap \'kill $child 2>/dev/null; exit 143\' TERM\nwait $child',
  );
  script('worker', `echo "$@" >>'${dir}/prepare'`);
  if (options.agy === 'signed') writeFileSync(join(dir, 'signed'), '');
  const run = (operation: string, input = '') =>
    spawnSync('/bin/sh', ['-c', policy.operations[operation]], {
      encoding: 'utf8',
      input,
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

test('Antigravityのログインの固定操作はWorkerを動かす5台に限った個別許可の操作で、自動承認しない', () => {
  for (const operation of ['ai-agy-login-start', 'ai-agy-login-finish']) {
    assert.deepEqual(policy.operationHosts[operation], hosts);
    assert.ok(!policy.readOnlyOperations.includes(operation));
    assert.ok(Buffer.byteLength(policy.operations[operation]) <= 4000);
  }
});

test('未ログインのAntigravityは画面版でURLを返し、貼ったコードでログインする', (t) => {
  const s = setup({ agy: 'unsigned' });
  t.after(s.cleanup);
  const start = s.run('ai-agy-login-start');
  assert.equal(start.status, 0, start.stderr);
  assert.deepEqual(body(start.stdout), [
    `antigravity: url=${googleURL}`,
    'verify=0',
  ]);
  assert.deepEqual(body(s.run('ai-agy-login-finish').stdout), [
    'antigravity: 承認待ち',
    'verify=0',
  ]);
  const finish = s.run('ai-agy-login-finish', '4/good-code_1\n');
  assert.equal(finish.status, 0, finish.stderr);
  assert.deepEqual(body(finish.stdout), [
    'antigravity: ログイン済み',
    'verify=0',
  ]);
  // ログインの前後で管理設定からAntigravityの設定を整える。
  assert.equal(
    readFileSync(join(s.dir, 'prepare'), 'utf8').trim().split('\n').length,
    2,
  );
});

test('ログイン済みのAntigravityはログインを始めず、状態を読めなければログイン済みと扱わない', (t) => {
  const s = setup({ agy: 'signed' });
  t.after(s.cleanup);
  assert.deepEqual(body(s.run('ai-agy-login-start').stdout), [
    'antigravity: ログイン済み',
    'verify=0',
  ]);
  const e = setup({ agy: 'error' });
  t.after(e.cleanup);
  assert.match(
    e.run('ai-agy-login-start').stdout,
    /^antigravity: 状態を読めません\(1\)$/m,
  );
  assert.ok(!existsSync(join(e.work, 'agy.pid')));
  assert.match(
    e.run('ai-agy-login-finish').stdout,
    /^antigravity: ログインを始めていません$/m,
  );
});

test('Antigravityのコードに許さない文字が混じれば画面へ送らず、終了コード2で止める', (t) => {
  const s = setup({ agy: 'unsigned' });
  t.after(s.cleanup);
  assert.equal(s.run('ai-agy-login-start').status, 0);
  const finish = s.run('ai-agy-login-finish', '4/abc;rm -rf x\n');
  assert.equal(finish.status, 2, finish.stderr);
  assert.match(finish.stdout, /^antigravity: コードの形式が不正$/m);
  assert.match(finish.stdout, /\nverify=2\n$/);
});
