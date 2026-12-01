import { strict as assert } from 'node:assert';
import { spawnSync } from 'node:child_process';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const operation = 'faces-colab-1127-publish';
const policy = JSON.parse(
  readFileSync(new URL('../host-ssh.json', import.meta.url), 'utf8'),
);

// 接続先の df と demo-image-generator の入口を偽物に置き換え、固定コマンドを手元の sh・python3 で流す。
// 偽の入口は受け取った引数を1行ずつ記録し、FAIL_SESSION のセッションだけ失敗する。
const fakeReview = [
  'import json, os, sys',
  'args = sys.argv[1:]',
  'session = args[args.index("--session") + 1]',
  'with open(os.environ["CALLS"], "a", encoding="utf-8") as out:',
  '    out.write(json.dumps({"cwd": os.getcwd(), "args": args}) + "\\n")',
  'if session == os.environ.get("FAIL_SESSION"):',
  '    sys.stderr.write("x" * 5000 + "\\npublish failed tail\\n")',
  '    sys.exit(1)',
].join('\n');

type Fixture = {
  dir: string;
  home: string;
  share: string;
  repo: string;
  calls: string;
  ledger: string;
};

function fixture(): Fixture {
  const dir = mkdtempSync(join(tmpdir(), 'faces-colab-1127-'));
  const home = join(dir, 'home');
  const share = join(dir, 'share');
  const repo = join(home, 'rc', 'demo-image-generator');
  for (const path of [
    join(dir, 'bin'),
    join(repo, '.venv', 'bin'),
    join(repo, 'scripts'),
  ])
    mkdirSync(path, { recursive: true });
  const df = [
    '#!/bin/sh',
    'if [ "$1" = -Pk ]; then',
    "  printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\n'",
    '  printf \'/dev/x 1 1 %s 1%% /\\n\' "$DF_AVAILABLE"',
    'else',
    "  printf '/dev/x 100G 1G 99G 1%% /\\n'",
    'fi',
  ].join('\n');
  writeFileSync(join(dir, 'bin', 'df'), df + '\n', { mode: 0o700 });
  writeFileSync(
    join(repo, '.venv', 'bin', 'python'),
    '#!/bin/sh\nexec python3 "$@"\n',
    { mode: 0o700 },
  );
  writeFileSync(join(repo, 'scripts', 'review_images.py'), fakeReview + '\n');
  // a は120件を載せ、うち1件は実在しない。載っていない画像も1枚置く。b は100件。
  for (const [folder, total] of [
    ['a', 120],
    ['b', 100],
  ] as const) {
    mkdirSync(join(share, folder), { recursive: true });
    const images = [];
    for (let n = 1; n <= total; n++) {
      const file = `${String(n).padStart(3, '0')}.png`;
      images.push({ number: n, file });
      if (!(folder === 'a' && n === 120))
        writeFileSync(join(share, folder, file), `${folder}${n}`);
    }
    writeFileSync(
      join(share, folder, 'captions.json'),
      JSON.stringify({ schema: 'imagegen.captions/1', images }),
    );
  }
  writeFileSync(join(share, 'a', 'not-in-captions.png'), 'x');
  return {
    dir,
    home,
    share,
    repo,
    calls: join(dir, 'calls.jsonl'),
    ledger: join(repo, 'runtime', 'reviews', 'colab-face-1127-ledger.txt'),
  };
}

function run(f: Fixture, env: Record<string, string> = {}) {
  return spawnSync('/bin/sh', ['-c', policy.operations[operation]], {
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: `${join(f.dir, 'bin')}:${process.env.PATH}`,
      HOME: f.home,
      FACES_COLAB_ROOT: f.share,
      CALLS: f.calls,
      DF_AVAILABLE: String(60 * 1024 * 1024),
      ...env,
    },
  });
}

function calls(f: Fixture): { cwd: string; args: string[] }[] {
  if (!existsSync(f.calls)) return [];
  return readFileSync(f.calls, 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line));
}

function option(args: string[], name: string) {
  const index = args.indexOf(name);
  assert.ok(index > 0, name);
  return args[index + 1];
}

function pagePaths(args: string[]) {
  const end = args.findIndex((arg) => arg.startsWith('--'));
  assert.equal(args[0], 'publish');
  return args.slice(1, end);
}

function ledgerRows(f: Fixture) {
  return readFileSync(f.ledger, 'utf8')
    .split('\n')
    .filter((line) => line !== '')
    .map((line) => line.split('\t'));
}

test('顔の候補のページ出しは X1-1 だけで使える個別許可の操作で、自動承認の対象にしない', () => {
  assert.deepEqual(policy.operationHosts[operation], ['x1-pro1']);
  assert.ok(!policy.readOnlyOperations.includes(operation));
});

test('captions に載った実在の画像を台帳の分を除いて99枚ずつ公開し、台帳の次の連番から付ける', () => {
  const f = fixture();
  try {
    mkdirSync(join(f.repo, 'runtime', 'reviews'), { recursive: true });
    const published = join(f.share, 'a', '001.png');
    writeFileSync(f.ledger, `2\t${published}\n`);
    const result = run(f);
    assert.equal(result.status, 0, result.stdout + result.stderr);
    assert.equal(result.stdout.trimEnd().split('\n').at(-1), 'verify=0');
    const made = calls(f);
    assert.deepEqual(
      made.map((call) => option(call.args, '--session')),
      ['colab-face-1127-p3', 'colab-face-1127-p4', 'colab-face-1127-p5'],
    );
    const pages = made.map((call) => pagePaths(call.args));
    assert.deepEqual(
      pages.map((page) => page.length),
      [99, 99, 20],
    );
    const all = pages.flat();
    assert.equal(new Set(all).size, 218);
    assert.ok(!all.includes(published));
    assert.ok(!all.includes(join(f.share, 'a', '120.png')));
    assert.ok(!all.includes(join(f.share, 'a', 'not-in-captions.png')));
    for (const call of made) {
      const session = option(call.args, '--session');
      assert.equal(call.cwd, f.repo);
      assert.equal(option(call.args, '--destination'), session);
      assert.equal(option(call.args, '--input-root'), f.share);
      assert.equal(option(call.args, '--mode'), 'sfw');
      assert.equal(option(call.args, '--page-series'), '4');
      assert.equal(
        option(call.args, '--page-title'),
        `顔の候補 ${session.slice('colab-face-1127-p'.length)}`,
      );
      assert.ok(option(call.args, '--page-instruction').length > 0);
      for (const flag of [
        '--no-classify',
        '--anonymize',
        '--page-pick-only',
        '--page-whole',
      ])
        assert.ok(call.args.includes(flag), flag);
    }
    const rows = ledgerRows(f);
    assert.equal(rows.length, 219);
    assert.deepEqual(
      rows.slice(1).map((row) => row[1]),
      all,
    );
    assert.deepEqual(rows.at(-1)?.[0], '5');

    rmSync(f.calls);
    const again = run(f);
    assert.equal(again.status, 0, again.stdout + again.stderr);
    assert.deepEqual(calls(f), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('同じ入力なら同じ並びのページになり、名前順のままにはしない', () => {
  const first = fixture();
  const second = fixture();
  try {
    assert.equal(run(first).status, 0);
    assert.equal(run(second).status, 0);
    const relative = (f: Fixture) =>
      calls(f).map((call) =>
        pagePaths(call.args).map((path) => path.slice(f.share.length)),
      );
    assert.deepEqual(relative(first), relative(second));
    const flat = relative(first).flat();
    assert.notDeepEqual(flat, [...flat].sort());
  } finally {
    rmSync(first.dir, { recursive: true, force: true });
    rmSync(second.dir, { recursive: true, force: true });
  }
});

test('ページの公開に失敗したら標準エラーの末尾を出して止め、成功した分だけを台帳に残す', () => {
  const f = fixture();
  try {
    const result = run(f, { FAIL_SESSION: 'colab-face-1127-p2' });
    assert.equal(result.status, 1, result.stdout + result.stderr);
    assert.match(result.stderr, /publish failed tail/);
    assert.ok(result.stderr.length < 2100);
    assert.equal(result.stdout.trimEnd().split('\n').at(-1), 'verify=1');
    assert.deepEqual(
      calls(f).map((call) => option(call.args, '--session')),
      ['colab-face-1127-p1', 'colab-face-1127-p2'],
    );
    const first = pagePaths(calls(f)[0].args);
    const failed = pagePaths(calls(f)[1].args);
    assert.deepEqual(
      ledgerRows(f).map((row) => row[1]),
      first,
    );

    // 途中で止まったページは、次の呼び出しで同じセッション・同じ画像で出し直してから残りを出す。
    // 共有に画像が増えていても、止まったページの中身は変えない。
    mkdirSync(join(f.share, 'c'));
    writeFileSync(join(f.share, 'c', '001.png'), 'c1');
    writeFileSync(
      join(f.share, 'c', 'captions.json'),
      JSON.stringify({ images: [{ number: 1, file: '001.png' }] }),
    );
    rmSync(f.calls);
    const again = run(f);
    assert.equal(again.status, 0, again.stdout + again.stderr);
    const retried = calls(f);
    assert.deepEqual(
      retried.map((call) => option(call.args, '--session')),
      ['colab-face-1127-p2', 'colab-face-1127-p3'],
    );
    assert.deepEqual(pagePaths(retried[0].args), failed);
    const all = [first, ...retried.map((call) => pagePaths(call.args))].flat();
    assert.equal(new Set(all).size, 220);
    assert.deepEqual(
      ledgerRows(f).map((row) => row[1]),
      all,
    );
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('止まったページの出し直しも失敗したら、その連番を捨てて次の呼び出しは新しい連番から出す', () => {
  const f = fixture();
  try {
    assert.equal(run(f, { FAIL_SESSION: 'colab-face-1127-p1' }).status, 1);
    const failed = pagePaths(calls(f)[0].args);
    rmSync(f.calls);
    const second = run(f, { FAIL_SESSION: 'colab-face-1127-p1' });
    assert.equal(second.status, 1, second.stdout + second.stderr);
    assert.deepEqual(
      calls(f).map((call) => option(call.args, '--session')),
      ['colab-face-1127-p1'],
    );
    assert.deepEqual(ledgerRows(f), [['1', '']]);

    rmSync(f.calls);
    const third = run(f, { FAIL_SESSION: 'colab-face-1127-p1' });
    assert.equal(third.status, 0, third.stdout + third.stderr);
    const made = calls(f);
    assert.equal(option(made[0].args, '--session'), 'colab-face-1127-p2');
    const all = made.flatMap((call) => pagePaths(call.args));
    assert.equal(new Set(all).size, 219);
    assert.ok(failed.every((path) => all.includes(path)));
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('ホームの空きが50GB未満なら何も公開せず終了コード3で止める', () => {
  const f = fixture();
  try {
    const result = run(f, { DF_AVAILABLE: String(50 * 1024 * 1024 - 1) });
    assert.equal(result.status, 3, result.stdout + result.stderr);
    assert.equal(result.stdout.trimEnd().split('\n').at(-1), 'verify=3');
    assert.deepEqual(calls(f), []);
    assert.ok(!existsSync(f.ledger));
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('共有の顔の候補が無ければ何も公開せず終了コード4で止める', () => {
  const f = fixture();
  try {
    const result = run(f, { FACES_COLAB_ROOT: join(f.dir, 'missing') });
    assert.equal(result.status, 4, result.stdout + result.stderr);
    assert.equal(result.stdout.trimEnd().split('\n').at(-1), 'verify=4');
    assert.deepEqual(calls(f), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});
