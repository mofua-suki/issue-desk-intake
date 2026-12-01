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
// 実物と同じく、範囲に api_key の語を含む。秘匿の除外に当たらずに返ることを確かめる。
const claudeURL =
  'https://claude.com/cai/oauth/authorize?code=true&response_type=code&scope=org%3Acreate_api_key+user%3Aprofile+user%3Ainference&state=st1';
// 接続先のdockerを偽物にし、Workerの容器の中で流す部分を手元で動かす。
// 容器の中の固定のパス（agyと作業場所）だけを一時ディレクトリへ読み替える。
function setup(options: { claude: 'claude.ai' | 'api_key' | 'broken' }) {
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
      `exec sh -c "$(printf '%s' "$9" | sed -e 's#/tmp/issue-desk-claude-login#${work}#g')"`,
    ].join('\n'),
  );
  // claude auth login は、URLを出して貼られたコードを待つ。
  script(
    'claude',
    [
      'if [ "$2" = status ]; then',
      options.claude === 'broken'
        ? "  echo 'error' >&2; exit 1"
        : `  printf '{"loggedIn": true, "authMethod": "%s"}\\n' '${options.claude}'; exit 0`,
      'fi',
      `printf 'visit:\\n %s\\nPaste code here if prompted > ' '${claudeURL}'`,
      'code=; while c=$(dd bs=1 count=1 2>/dev/null) && [ -n "$c" ] && [ "$c" != "$(printf \'\\r\')" ]; do code=$code$c; done',
      "[ \"$code\" = 'good#st1' ] && { printf 'Login successful.\\n'; exit 0; }",
      'exit 1',
    ].join('\n'),
  );
  // scriptは端末を作らず、指定のコマンドを流して出力を記録に書く。止められたら中のagyも止める。
  script(
    'script',
    '[ "$1" = -qfc ] || exit 43\nexec 4<&0\nsh -c "$2" <&4 4<&- >"$3" 2>&1 &\nchild=$!\ntrap \'kill $child 2>/dev/null; exit 143\' TERM\nwait $child',
  );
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

test('Claudeの入り直しの固定操作はWorkerを動かす5台に限った個別許可の操作で、自動承認しない', () => {
  for (const operation of ['ai-claude-login-start', 'ai-claude-login-finish']) {
    assert.deepEqual(policy.operationHosts[operation], hosts);
    assert.ok(!policy.readOnlyOperations.includes(operation));
    assert.ok(Buffer.byteLength(policy.operations[operation]) <= 4000);
  }
});

test('claude.aiでログイン中のClaudeは入り直しを始めてURLを返し、貼ったコードで入り直す', (t) => {
  const s = setup({ claude: 'claude.ai' });
  t.after(s.cleanup);
  const start = s.run('ai-claude-login-start');
  assert.equal(start.status, 0, start.stderr);
  assert.deepEqual(body(start.stdout), [
    `claude: url=${claudeURL}`,
    'verify=0',
  ]);
  assert.deepEqual(body(s.run('ai-claude-login-finish').stdout), [
    'claude: 承認待ち',
    'verify=0',
  ]);
  const finish = s.run('ai-claude-login-finish', 'good#st1\n');
  assert.equal(finish.status, 0, finish.stderr);
  assert.deepEqual(body(finish.stdout), ['claude: 入り直し済み', 'verify=0']);
});

test('ほかの方式でログイン中のClaudeは入り直さず、状態を読めなければその旨を返す', (t) => {
  const s = setup({ claude: 'api_key' });
  t.after(s.cleanup);
  assert.deepEqual(body(s.run('ai-claude-login-start').stdout), [
    'claude: claude.aiでログインしていないため入り直さない',
    'verify=0',
  ]);
  const broken = setup({ claude: 'broken' });
  t.after(broken.cleanup);
  assert.match(
    broken.run('ai-claude-login-start').stdout,
    /^claude: 状態を読めません$/m,
  );
  assert.match(
    broken.run('ai-claude-login-finish').stdout,
    /^claude: 入り直しを始めていません$/m,
  );
});

test('Claudeのコードに許さない文字が混じれば渡さず、終了コード2で止める', (t) => {
  const s = setup({ claude: 'claude.ai' });
  t.after(s.cleanup);
  assert.equal(s.run('ai-claude-login-start').status, 0);
  const finish = s.run('ai-claude-login-finish', 'good;rm -rf x\n');
  assert.equal(finish.status, 2, finish.stderr);
  assert.match(finish.stdout, /^claude: コードの形式が不正$/m);
  assert.match(finish.stdout, /\nverify=2\n$/);
});
