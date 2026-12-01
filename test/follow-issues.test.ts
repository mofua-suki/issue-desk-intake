import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {
  follow,
  followIssue,
  parseFollowArgs,
  type Issue,
} from '../scripts/follow-issues.ts';

const hour = 3600000;
const issue = (status: string, extra: Partial<Issue> = {}): Issue => ({
  desk: 7,
  title: '題',
  state: 'open',
  status,
  updatedAt: 't1',
  ...extra,
});

test('保留・失敗・未知の状態は要対処として理由つきで1回だけ出す', () => {
  const first = followIssue(
    undefined,
    issue('review_held', { result: { error: '削除の承認待ち' } }),
    0,
    hour,
  );
  assert.match(
    first.line!,
    /^【要対処】共通番号7: 状態=review_held 理由: 削除の承認待ち/,
  );
  assert.equal(
    followIssue(
      first.next,
      issue('review_held', {
        updatedAt: 't2',
        result: { error: '削除の承認待ち' },
      }),
      1,
      hour,
    ).line,
    null,
  );
  assert.match(
    followIssue(first.next, issue('failed'), 2, hour).line!,
    /^【要対処】/,
  );
  for (const status of ['waiting', 'stopped', 'new_unknown_status', ''])
    assert.match(
      followIssue(undefined, issue(status), 0, hour).line!,
      /^【要対処】/,
      status,
    );
});

test('未了の最終承認はIDの変更を通知し、順序や更新時刻だけでは通知しない', () => {
  const a = {
    id: 'merge',
    headSha: '12345678aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  };
  const b = {
    id: 'deploy',
    headSha: 'abcdef0122222222222222222222222222222222',
  };
  const held = (pendingFinalApprovals: (typeof a)[], updatedAt = 't1') =>
    issue('review_held', {
      result: { message: '承認待ち' },
      pendingFinalApprovals,
      updatedAt,
    });
  const first = followIssue(undefined, held([a, b]), 0, hour);
  assert.match(first.line!, /未了の最終承認: 2件（abcdef01, 12345678）/);
  assert.equal(followIssue(first.next, held([b, a], 't2'), 1, hour).line, null);
  assert.match(
    followIssue(first.next, held([b, { ...a, id: 'other' }]), 2, hour).line!,
    /^【要対処】/,
  );
});

test('旧状態ファイルから再開し、空または未指定の承認では通知しない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-approval-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state.json');
  fs.writeFileSync(
    file,
    JSON.stringify({
      issues: { '7': { mark: 'open/review_held/', since: 0 } },
    }),
  );
  const empty = runtime([
    () => issue('review_held', { pendingFinalApprovals: [] }),
  ]);
  assert.equal(await follow(options(file), empty.io), 3);
  assert.equal(
    empty.lines.filter((line) => line.startsWith('【要対処】')).length,
    0,
  );
  const absent = runtime([() => issue('review_held')]);
  assert.equal(await follow(options(file), absent.io), 3);
  assert.equal(
    absent.lines.filter((line) => line.startsWith('【要対処】')).length,
    0,
  );
});

test('見張りの連続読取と張り直しで最終承認のhead変更だけを通知する', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-head-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state.json');
  const old = {
    id: 'merge',
    headSha: 'aaaaaaaa11111111111111111111111111111111',
  };
  const updated = {
    ...old,
    headSha: 'aaaaaaaa22222222222222222222222222222222',
  };
  let reads = 0;
  const run = runtime([
    () =>
      issue('review_held', {
        pendingFinalApprovals: [reads++ === 0 ? old : updated],
      }),
  ]);
  assert.equal(await follow(options(file), run.io), 3);
  const notices = run.lines.filter((line) => line.startsWith('【要対処】'));
  assert.equal(notices.length, 2);
  assert.match(notices[0], /1件（aaaaaaaa）/);
  assert.match(notices[1], /1件（aaaaaaaa）/);
  const resumed = runtime([
    () => issue('review_held', { pendingFinalApprovals: [updated] }),
  ]);
  assert.equal(await follow(options(file), resumed.io), 3);
  assert.equal(
    resumed.lines.filter((line) => line.startsWith('【要対処】')).length,
    0,
  );
});

test('進行中の状態は黙り、更新が止まったら停滞を1回だけ出す', () => {
  const first = followIssue(undefined, issue('running'), 0, hour);
  assert.equal(first.line, null);
  assert.equal(
    followIssue(first.next, issue('running'), hour - 1, hour).line,
    null,
  );
  const stalled = followIssue(first.next, issue('running'), hour, hour);
  assert.match(stalled.line!, /^【停滞】共通番号7: 状態=running のまま 60 分/);
  assert.equal(
    followIssue(stalled.next, issue('running'), hour * 2, hour).line,
    null,
  );
  const moved = followIssue(
    stalled.next,
    issue('publishing', { updatedAt: 't2' }),
    hour * 2,
    hour,
  );
  assert.equal(moved.line, null);
  assert.equal(moved.next.stallNoticed, false);
});

test('マージ・クローズは完了として1回だけ出す', () => {
  const merged = followIssue(
    undefined,
    issue('running', { pr: { merged: true } }),
    0,
    hour,
  );
  assert.match(merged.line!, /^【完了】/);
  assert.equal(
    followIssue(merged.next, issue('completed'), 1, hour).line,
    null,
  );
  assert.match(
    followIssue(undefined, issue('queued', { state: 'closed' }), 0, hour).line!,
    /^【完了】/,
  );
});

function runtime(reads: (() => Issue)[], step = 60000) {
  let clock = 0;
  const lines: string[] = [];
  return {
    lines,
    io: {
      read: async () => reads[0](),
      print: (line: string) => lines.push(line),
      now: () => clock,
      sleep: async () => {
        clock += step;
      },
    },
  };
}
const options = (stateFile: string, runMs = 180000) => ({
  desks: [7],
  stateFile,
  intervalMs: 60000,
  stallMs: hour,
  runMs,
});

for (const status of ['waiting', 'review_held']) {
  test(`${status}の公開理由が変わるたびに要対処を1回出す`, async (t) => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-reason-'));
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
    const reasons = [
      '実装が未完了です。原因を確認して再開する',
      '固定検証が失敗しました。失敗箇所を確認する',
    ];
    let reads = 0;
    const run = runtime([
      () =>
        issue(status, {
          error: reasons[reads++ === 0 ? 0 : 1],
          result: { error: '旧形式の理由' },
        }),
    ]);
    assert.equal(
      await follow(options(path.join(dir, 'state.json')), run.io),
      3,
    );
    assert.ok(reads >= 3);
    assert.deepEqual(
      run.lines.filter((line) => line.startsWith('【要対処】')),
      reasons.map(
        (reason) => `【要対処】共通番号7: 状態=${status} 理由: ${reason}（題）`,
      ),
    );
  });
}

test('公開理由が空白なら旧形式の理由を出す', () => {
  const { line } = followIssue(
    undefined,
    issue('waiting', { error: ' \n ', result: { message: '旧形式の理由' } }),
    0,
    hour,
  );
  assert.equal(
    line,
    '【要対処】共通番号7: 状態=waiting 理由: 旧形式の理由（題）',
  );
});

test('全件完了で終わり、時間切れは張り直しを出して終わる。張り直しても同じ通知を出さない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state.json');
  const held = runtime([() => issue('review_held')]);
  assert.equal(await follow(options(file), held.io), 3);
  assert.equal(
    held.lines.filter((line) => line.startsWith('【要対処】')).length,
    1,
  );
  assert.match(held.lines.at(-1)!, /^【張り直し】/);
  const again = runtime([() => issue('review_held')]);
  assert.equal(await follow(options(file), again.io), 3);
  assert.equal(
    again.lines.filter((line) => line.startsWith('【要対処】')).length,
    0,
  );
  const done = runtime([() => issue('completed')]);
  assert.equal(await follow(options(file), done.io), 0);
  assert.match(done.lines.at(-1)!, /^【見張り終了】/);
});

test('通知に次の担当と次にすることを添える。担当が不明なら添えない', () => {
  const line = followIssue(
    undefined,
    issue('review_held', { nextActor: 'user', nextAction: '削除を承認する' }),
    0,
    hour,
  ).line!;
  assert.match(line, /（題） 次=利用者: 削除を承認する$/);
  assert.match(
    followIssue(undefined, issue('failed'), 0, hour).line!,
    /（題）$/,
  );
  const first = followIssue(
    undefined,
    issue('running', { nextActor: 'system', nextAction: '実行の完了を待つ' }),
    0,
    hour,
  );
  assert.match(
    followIssue(
      first.next,
      issue('running', { nextActor: 'system', nextAction: '実行の完了を待つ' }),
      hour,
      hour,
    ).line!,
    /次=受付: 実行の完了を待つ$/,
  );
});

test('残り全件が利用者の判断待ちなら、続けて2回読んでから1回だけ知らせて終わる', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const held = () =>
    issue('review_held', { nextActor: 'user', nextAction: '削除を承認する' });
  const waiting = runtime([held]);
  assert.equal(
    await follow(options(path.join(dir, 'a.json'), hour), waiting.io),
    0,
  );
  assert.equal(waiting.lines.length, 2);
  assert.match(waiting.lines[0], /^【要対処】/);
  assert.match(
    waiting.lines[1],
    /^【判断待ち】.*共通番号7（題） 次=利用者: 削除を承認する/,
  );
  assert.ok(!waiting.lines.some((line) => line.startsWith('【張り直し】')));
});

test('判断待ち以外が残る間は止めない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const cases: (() => Issue)[] = [
    () => issue('failed', { nextActor: 'ai', nextAction: '調べる' }),
    () => issue('running', { nextActor: 'user' }),
    () => issue('review_held'),
    () => {
      throw Error('受付に届きません');
    },
  ];
  for (const [index, read] of cases.entries()) {
    const run = runtime([read]);
    assert.equal(
      await follow(options(path.join(dir, `${index}.json`)), run.io),
      3,
      String(index),
    );
    assert.match(
      run.lines.at(-1)!,
      /^【張り直し】.*起動し直すだけで返答を終えて/,
    );
  }
  const mixed = runtime([() => issue('running')]);
  mixed.io.read = async (desk?: number) =>
    desk === 7
      ? issue('review_held', { nextActor: 'user' })
      : issue('running', { desk: 8, nextActor: 'system' });
  assert.equal(
    await follow(
      { ...options(path.join(dir, 'm.json')), desks: [7, 8] },
      mixed.io,
    ),
    3,
  );
});

test('読み取りの失敗は要対処なしとせず、続いたら読取失敗を1回出す', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const failing = runtime([
    () => {
      throw Error('受付に届きません');
    },
  ]);
  assert.equal(
    await follow(options(path.join(dir, 's.json'), 600000), failing.io),
    3,
  );
  assert.equal(
    failing.lines.filter((line) => line.startsWith('【読取失敗】')).length,
    1,
  );
  assert.ok(!failing.lines.some((line) => line.startsWith('【完了】')));
});

test('引数は共通番号と絶対パスを求める', () => {
  assert.deepEqual(
    parseFollowArgs(['--desk', '1,2', '--state', '/h/s']).desks,
    [1, 2],
  );
  for (const argv of [
    ['--state', '/h/s'],
    ['--desk', '1'],
    ['--desk', 'x', '--state', '/h/s'],
    ['--desk', '1', '--state', 'rel'],
  ])
    assert.throws(() => parseFollowArgs(argv));
});

test('交代終了前に通知状態を保存し、再開時に同じ通知を重ねない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-handoff-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state.json');
  const lines: string[] = [];
  const opts = { ...options(file), desks: [7, 8] };
  const first = {
    read: async (desk: number) => {
      if (desk === 8) throw Object.assign(Error('交代'), { nasHandoff: true });
      return issue('review_held');
    },
    print: (line: string) => lines.push(line),
    now: () => 0,
    sleep: async () => {},
  };
  assert.equal(await follow(opts, first), 75);
  assert.equal(lines.filter((line) => line.startsWith('【要対処】')).length, 1);
  assert.ok(JSON.parse(fs.readFileSync(file, 'utf8')).issues['7']);
  const next = {
    ...first,
    read: async (desk: number) => ({ ...issue('review_held'), desk }),
    now: () => 0,
    sleep: async () => {},
  };
  let reads = 0;
  const resumed = {
    ...next,
    read: async (desk: number) => {
      if (++reads > 2) return { ...issue('completed'), desk };
      return next.read(desk);
    },
  };
  assert.equal(await follow(opts, resumed), 0);
  assert.equal(
    lines.filter(
      (line) => line.includes('共通番号7') && line.startsWith('【要対処】'),
    ).length,
    1,
  );
});

test('窓口で渡された開始時刻からの期限を再開時に延長しない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-deadline-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const oldMode = process.env.ISSUE_DESK_NAS_HANDOFF,
    oldStart = process.env.ISSUE_DESK_NAS_STARTED;
  t.after(() => {
    if (oldMode === undefined) delete process.env.ISSUE_DESK_NAS_HANDOFF;
    else process.env.ISSUE_DESK_NAS_HANDOFF = oldMode;
    if (oldStart === undefined) delete process.env.ISSUE_DESK_NAS_STARTED;
    else process.env.ISSUE_DESK_NAS_STARTED = oldStart;
  });
  const oldRestarts = process.env.ISSUE_DESK_NAS_RESTARTS;
  t.after(() => {
    if (oldRestarts === undefined) delete process.env.ISSUE_DESK_NAS_RESTARTS;
    else process.env.ISSUE_DESK_NAS_RESTARTS = oldRestarts;
  });
  process.env.ISSUE_DESK_NAS_HANDOFF = 'read';
  process.env.ISSUE_DESK_NAS_STARTED = '100';
  process.env.ISSUE_DESK_NAS_RESTARTS = '1';
  let reads = 0;
  const io = {
    read: async () => {
      reads++;
      return issue('running');
    },
    print: () => {},
    now: () => 160000,
    sleep: async () => {},
  };
  assert.equal(await follow(options(path.join(dir, 's'), 60000), io), 3);
  assert.equal(reads, 0);
  // 窓口の最初の子は、起動時点で期限が過ぎていても一度読んでから張り直しを知らせる。
  process.env.ISSUE_DESK_NAS_RESTARTS = '0';
  assert.equal(await follow(options(path.join(dir, 's2'), 60000), io), 3);
  assert.equal(reads, 1);
});

test('判断待ち確認中の交代は保存して終了し、再開後に2回確認する', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-wait-handoff-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state.json');
  const lines: string[] = [];
  let count = 0;
  const held = () => issue('review_held', { nextActor: 'user' });
  const io = {
    read: async () => {
      if (++count === 2)
        throw Object.assign(Error('交代'), { nasHandoff: true });
      return held();
    },
    print: (line: string) => lines.push(line),
    now: () => 0,
    sleep: async () => {},
  };
  assert.equal(await follow(options(file), io), 75);
  assert.equal(count, 2);
  assert.ok(!lines.some((line) => line.startsWith('【判断待ち】')));
  let resumedReads = 0;
  assert.equal(
    await follow(options(file), {
      ...io,
      read: async () => {
        resumedReads++;
        return held();
      },
    }),
    0,
  );
  assert.equal(resumedReads, 2);
  assert.equal(lines.filter((line) => line.startsWith('【要対処】')).length, 1);
  assert.equal(
    lines.filter((line) => line.startsWith('【判断待ち】')).length,
    1,
  );
});

test('既定は2分ごとに読み、変化はその回に出し、変化が無ければ張り直しまで何も出さない', async (t) => {
  const parsed = parseFollowArgs(['--desk', '7', '--state', '/h/s']);
  assert.equal(parsed.runMs, 28 * 60000);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-default-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const run = async (file: string, statusAt: (ms: number) => string) => {
    let clock = 0;
    let reads = 0;
    const lines: { at: number; line: string }[] = [];
    const io = {
      read: async () => {
        reads++;
        return issue(statusAt(clock));
      },
      print: (line: string) => lines.push({ at: clock, line }),
      now: () => clock,
      sleep: async (ms: number) => {
        clock += ms;
      },
    };
    const code = await follow({ ...parsed, stateFile: file }, io);
    return { code, reads, lines };
  };
  const quiet = await run(path.join(dir, 'q.json'), () => 'running');
  assert.equal(quiet.code, 3);
  assert.equal(quiet.reads, 14);
  assert.equal(quiet.lines.length, 1);
  assert.match(
    quiet.lines[0].line,
    /^【張り直し】共通番号7 に新しい変化はありません。返答の文は一切書かず/,
  );
  const heldAt = 5 * 60000;
  const held = await run(path.join(dir, 'h.json'), (ms) =>
    ms >= heldAt ? 'review_held' : 'running',
  );
  const notice = held.lines.find((l) => l.line.startsWith('【要対処】'));
  assert.ok(notice, JSON.stringify(held.lines));
  const delay = notice.at - heldAt;
  assert.ok(delay <= 120000, `${delay}ms 遅れた`);
});

test('読み取りの失敗と判断待ちの確かめ直しは、長い間隔を待たず60秒後に読み直す', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-recheck-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const run = async (file: string, read: () => Issue) => {
    const sleeps: number[] = [];
    let clock = 0;
    const lines: string[] = [];
    const io = {
      read: async () => read(),
      print: (line: string) => lines.push(line),
      now: () => clock,
      sleep: async (ms: number) => {
        sleeps.push(ms);
        clock += ms;
      },
    };
    const code = await follow(
      {
        desks: [7],
        stateFile: file,
        intervalMs: 1800000,
        stallMs: hour,
        runMs: 28 * 60000,
      },
      io,
    );
    return { code, sleeps, lines };
  };
  const waiting = await run(path.join(dir, 'w.json'), () =>
    issue('review_held', { nextActor: 'user' }),
  );
  assert.equal(waiting.code, 0);
  assert.deepEqual(waiting.sleeps, [60000]);
  assert.match(waiting.lines.at(-1)!, /^【判断待ち】/);
  const failing = await run(path.join(dir, 'f.json'), () => {
    throw Error('受付に届きません');
  });
  assert.equal(failing.code, 3);
  assert.ok(failing.sleeps.every((ms) => ms <= 60000));
  assert.equal(
    failing.lines.filter((line) => line.startsWith('【読取失敗】')).length,
    1,
  );
});

test('下書きと共通番号の引数を単独・併用できる', () => {
  for (const args of [
    ['--draft', 'abc'],
    ['--desk', '7'],
    ['--draft', 'abc', '--desk', '7'],
  ])
    assert.doesNotThrow(() =>
      parseFollowArgs([...args, '--state', '/tmp/state']),
    );
  assert.throws(() => parseFollowArgs(['--state', '/tmp/state']), /使い方/);
});

test('相談の状態を保存して再開し、同じ要対処を重ねない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-draft-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  for (const [i, draft] of [
    { status: 'draft', questions: ['質問'] },
    { status: 'submit_error' },
    { status: 'error' },
    { status: 'stalled' },
    { status: 'draft', ready: false },
  ].entries()) {
    const file = path.join(dir, String(i));
    const opts = { ...options(file), desks: [], drafts: ['d'], stallMs: 60000 };
    const run = () => {
      const r = runtime([() => issue('running')]);
      return {
        ...r,
        io: {
          ...r.io,
          readDraft: async () => draft,
          resolve: async () => issue('running'),
        },
      };
    };
    const first = run();
    assert.equal(await follow(opts, first.io), 3);
    assert.equal(
      first.lines.filter((x) => x.startsWith('【要対処】')).length,
      1,
    );
    const again = run();
    assert.equal(await follow(opts, again.io), 3);
    assert.equal(
      again.lines.filter((x) => x.startsWith('【要対処】')).length,
      0,
    );
  }
});

test('起票結果が不明な相談を一度通知し、照合できたIssueは完了まで追う', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-submit-unknown-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const unknown = { status: 'submit_unknown', project: 'a/b' };
  const resolved: [string, number][] = [];
  type ReadDraft = NonNullable<Parameters<typeof follow>[1]['readDraft']>;
  const run = async (draft: Awaited<ReturnType<ReadDraft>>, file = 'state') => {
    const r = runtime([() => issue('completed')]);
    const exit = await follow(
      { ...options(path.join(dir, file)), desks: [], drafts: ['d'] },
      {
        ...r.io,
        readDraft: async (id) => (id === 'd' ? draft : { status: 'closed' }),
        resolve: async (project, number) => {
          resolved.push([project, number]);
          return issue('running');
        },
      },
    );
    return { exit, lines: r.lines };
  };

  for (const [i, ongoing] of [
    { executionActive: true },
    { executionScheduled: true },
    { retryAt: '2026-11-27T12:00:00Z' },
    { hasChildren: true },
    { splitChildren: ['child'] },
    { consultationChildren: ['child'] },
  ].entries()) {
    const watching = await run({ ...unknown, ...ongoing }, String(i));
    assert.equal(watching.exit, 3);
    assert.equal(watching.lines.length, 1);
    assert.match(watching.lines[0]!, /^【張り直し】/);
  }

  const first = await run(unknown);
  assert.equal(first.exit, 3);
  assert.equal(first.lines.length, 2);
  assert.match(
    first.lines[0]!,
    /^【要対処】下書きd: 起票結果を照合中です。再投稿せず、保存済みの相談とIssueを確認してください$/,
  );
  assert.match(first.lines[1]!, /^【張り直し】/);

  for (const draft of [
    unknown,
    { status: 'submitting', executionActive: true },
    { ...unknown, updatedAt: '2026-11-27T12:01:00Z' },
  ]) {
    const resumed = await run(draft);
    assert.equal(resumed.exit, 3);
    assert.equal(resumed.lines.length, 1);
    assert.match(resumed.lines[0]!, /^【張り直し】/);
  }
  assert.deepEqual(resolved, []);

  const done = await run({
    ...unknown,
    status: 'submitted',
    issue: { number: 42 },
  });
  assert.equal(done.exit, 0);
  assert.deepEqual(resolved, [['a/b', 42]]);
  assert.match(done.lines[0]!, /^【完了】共通番号7/);
  assert.match(done.lines[1]!, /^【見張り終了】/);

  const failed = { status: 'submit_error', error: '起票に失敗しました' };
  for (const draft of [failed, { status: 'submitting' }, failed]) {
    const retried = await run(draft, 'submit-error');
    assert.equal(retried.exit, 3);
    assert.equal(
      retried.lines.filter((line) => line.startsWith('【要対処】')).length,
      draft.status === 'submit_error' ? 1 : 0,
    );
  }
});

test('分割と複数起票を照合し未確定を再試行して完了まで追う', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-split-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  let attempts = 0;
  const resolved: string[] = [];
  const r = runtime([() => issue('completed')]);
  const io = {
    ...r.io,
    read: async (desk: number) => issue('completed', { desk }),
    readDraft: async (id: string) =>
      id === 'p'
        ? {
            status: 'submitted',
            project: 'a/b',
            splitChildren: ['c'],
            splitIssues: [{}],
            issues: [{ number: 1 }, { number: 2 }],
          }
        : {
            status: 'submitted',
            project: 'wrong/repo',
            issue: { project: 'c/d', number: 3 },
          },
    resolve: async (project: string, number: number) => {
      resolved.push(`${project}#${number}`);
      if (number === 2 && attempts++ === 0) throw Error('未確認');
      return issue('running', { desk: number });
    },
  };
  assert.equal(
    await follow(
      { ...options(path.join(dir, 'state')), desks: [], drafts: ['p'] },
      io,
    ),
    0,
  );
  assert.equal(r.lines.filter((x) => x.startsWith('【完了】')).length, 3);
  assert.ok(
    resolved.includes('a/b#1') &&
      resolved.includes('a/b#2') &&
      resolved.includes('c/d#3'),
  );
  assert.equal(resolved.filter((x) => x === 'a/b#2').length, 2);
  assert.match(r.lines.at(-1)!, /【見張り終了】/);
});

test('終了した親から両方の分割子を順に追い、張り直しでも子の変化を知らせる', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-children-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const opts = {
    ...options(path.join(dir, 'state'), 60000),
    desks: [],
    drafts: ['parent'],
  };
  const run = (childStatus: string) => {
    const reads: string[] = [];
    const r = runtime([() => issue('running')]);
    return {
      reads,
      lines: r.lines,
      io: {
        ...r.io,
        readDraft: async (id: string) => {
          reads.push(id);
          if (id === 'parent')
            return {
              status: 'closed',
              splitChildren: ['shared', 'parent'],
              consultationChildren: ['shared', '', 'parent', 'material'],
            };
          if (id === 'shared') return { status: 'thinking' };
          return childStatus === 'draft'
            ? { status: childStatus, questions: ['資料の範囲は？'] }
            : { status: childStatus, error: '起票できませんでした' };
        },
        resolve: async () => issue('running'),
      },
    };
  };
  const first = run('draft');
  assert.equal(await follow(opts, first.io), 3);
  assert.deepEqual(first.reads, ['parent', 'shared', 'material']);
  assert.deepEqual(
    JSON.parse(fs.readFileSync(opts.stateFile, 'utf8')).drafts.parent.children,
    ['shared', 'material'],
  );
  assert.match(first.lines[0], /【要対処】下書きmaterial: 質問/);
  assert.match(first.lines.at(-1)!, /^【張り直し】/);

  const resumed = run('draft');
  assert.equal(await follow(opts, resumed.io), 3);
  assert.deepEqual(resumed.reads, ['shared', 'material']);
  assert.equal(
    resumed.lines.some((line) => line.startsWith('【要対処】')),
    false,
  );

  const failed = run('submit_error');
  assert.equal(await follow(opts, failed.io), 3);
  assert.deepEqual(failed.reads, ['shared', 'material']);
  assert.match(failed.lines[0], /【要対処】下書きmaterial: 状態=submit_error/);
});

for (const parentFailure of [404, 503]) {
  test(`親が${parentFailure}でも保存済みの子の質問と完了を追う`, async (t) => {
    const dir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'follow-saved-children-'),
    );
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
    const opts = parseFollowArgs([
      '--draft',
      'parent',
      '--state',
      path.join(dir, 'state.json'),
      '--run',
      '1',
    ]);
    const run = (
      parent: 'initial' | 'unavailable' | 'closed',
      child: string,
    ) => {
      const reads: string[] = [];
      const r = runtime([() => issue('running')]);
      return {
        reads,
        lines: r.lines,
        io: {
          ...r.io,
          readDraft: async (id: string) => {
            reads.push(id);
            if (id === 'parent') {
              if (parent === 'unavailable') throw { status: parentFailure };
              return {
                status: parent === 'closed' ? 'closed' : 'draft',
                splitChildren: ['child'],
                consultationChildren: ['child'],
              };
            }
            assert.equal(id, 'child');
            return {
              status: child,
              splitChildren: ['parent'],
              questions: child === 'draft' ? ['資料の範囲は？'] : [],
            };
          },
          resolve: async () => issue('running'),
        },
      };
    };

    const initial = run('initial', 'thinking');
    assert.equal(await follow(opts, initial.io), 3);
    assert.deepEqual(initial.reads, ['parent', 'child']);

    const unavailable = run('unavailable', 'draft');
    assert.equal(await follow(opts, unavailable.io), 3);
    assert.deepEqual(unavailable.reads, ['parent', 'child']);
    assert.equal(
      unavailable.lines.filter((line) => line.includes('下書きchild: 質問'))
        .length,
      1,
    );
    assert.equal(
      unavailable.lines.some((line) =>
        line.includes('下書きparent: 相談が見つからない'),
      ),
      parentFailure === 404,
    );
    assert.match(unavailable.lines.at(-1)!, /^【張り直し】/);

    const resumed = run('unavailable', 'draft');
    assert.equal(await follow({ ...opts, runMs: 300000 }, resumed.io), 3);
    assert.equal(
      resumed.reads.filter((id) => id === 'parent').length,
      parentFailure === 404 ? 0 : 5,
    );
    assert.equal(
      resumed.lines.filter((line) =>
        line.startsWith('【読取失敗】下書きparent'),
      ).length,
      parentFailure === 404 ? 0 : 1,
    );
    assert.ok(resumed.lines.every((line) => !line.startsWith('【要対処】')));

    const completed = run('unavailable', 'closed');
    assert.equal(
      await follow(opts, completed.io),
      parentFailure === 404 ? 0 : 3,
    );
    assert.ok(completed.reads.includes('child'));
    assert.ok(
      completed.lines.every((line) => !line.startsWith('【読取失敗】')),
    );
    if (parentFailure === 404) {
      assert.deepEqual(completed.reads, ['child']);
      assert.match(completed.lines.at(-1)!, /^【見張り終了】/);
    } else {
      assert.match(completed.lines.at(-1)!, /^【張り直し】/);
      const recovered = run('closed', 'closed');
      assert.equal(await follow(opts, recovered.io), 0);
      assert.deepEqual(recovered.reads, ['parent']);
      assert.match(recovered.lines.at(-1)!, /^【見張り終了】/);
    }
  });
}

test('資料分割の未作成の子は、親の再開や張り直しのあとも追う', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-create-child-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  for (const status of ['thinking', 'error', 'stalled']) {
    const opts = {
      ...options(path.join(dir, status), 60000),
      desks: [],
      drafts: ['child', 'closed-parent', 'parent'],
    };
    const run = (childCreated: boolean, parentUnavailable = false) => {
      const r = runtime([() => issue('running')]);
      return {
        ...r,
        io: {
          ...r.io,
          readDraft: async (id: string) => {
            if (id === 'child') {
              if (!childCreated) throw { status: 404 };
              return { status: 'draft', questions: ['資料の範囲は？'] };
            }
            if (id === 'parent' && parentUnavailable) throw Error('通信失敗');
            return {
              status:
                id === 'closed-parent'
                  ? 'closed'
                  : childCreated
                    ? 'draft'
                    : status,
              consultationChildren: ['child'],
            };
          },
          resolve: async () => issue('running'),
        },
      };
    };
    const initial = run(false);
    assert.equal(await follow(opts, initial.io), 3);
    assert.ok(initial.lines.every((line) => !line.includes('下書きchild')));
    const unavailable = run(false, true);
    assert.equal(await follow(opts, unavailable.io), 3);
    assert.ok(unavailable.lines.every((line) => !line.includes('下書きchild')));
    const recovered = run(true);
    assert.equal(await follow(opts, recovered.io), 3);
    assert.ok(
      recovered.lines.some((line) => line.includes('下書きchild: 質問')),
    );
  }
});

test('子を先に読んでから親の作成完了を見たときは404を一度再照合する', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-child-race-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const opts = {
    ...options(path.join(dir, 'state'), 60000),
    desks: [],
    drafts: ['child', 'parent'],
  };
  let childReads = 0;
  const run = () => {
    const r = runtime([() => issue('running')]);
    return {
      ...r,
      io: {
        ...r.io,
        readDraft: async (id: string) => {
          if (id === 'parent')
            return { status: 'closed', consultationChildren: ['child'] };
          if (++childReads === 1) throw { status: 404 };
          return { status: 'draft', questions: ['資料の範囲は？'] };
        },
        resolve: async () => issue('running'),
      },
    };
  };
  const initial = run();
  assert.equal(await follow(opts, initial.io), 3);
  assert.ok(initial.lines.every((line) => !line.includes('下書きchild')));
  const resumed = run();
  assert.equal(await follow(opts, resumed.io), 3);
  assert.ok(resumed.lines.some((line) => line.includes('下書きchild: 質問')));
});

test('作成済みの子の404とTODOへの差し戻しは従来どおり追跡を終える', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-child-removed-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  for (const scenario of ['known', 'settled', 'filing', 'todo']) {
    const opts = {
      ...options(path.join(dir, scenario), 60000),
      desks: [],
      drafts: ['parent'],
    };
    let childReads = 0;
    const run = (childExists = false) => {
      const r = runtime([() => issue('running')]);
      return {
        ...r,
        io: {
          ...r.io,
          readDraft: async (id: string) => {
            if (id === 'parent')
              return scenario === 'filing'
                ? { status: 'thinking', splitChildren: ['child'] }
                : {
                    status: scenario === 'settled' ? 'closed' : 'thinking',
                    consultationChildren: ['child'],
                  };
            childReads++;
            if (childExists) return { status: 'thinking' };
            if (scenario === 'todo')
              throw { status: 409, code: 'draft_returned_to_todo' };
            throw { status: 404 };
          },
          resolve: async () => issue('running'),
        },
      };
    };
    if (scenario === 'known') assert.equal(await follow(opts, run(true).io), 3);
    const removed = run();
    assert.equal(
      await follow(opts, removed.io),
      scenario === 'settled' ? 0 : 3,
    );
    assert.equal(
      removed.lines.some((line) =>
        line.includes('下書きchild: 相談が見つからない'),
      ),
      scenario !== 'todo',
      scenario,
    );
    const readCount = childReads;
    await follow(opts, run().io);
    assert.equal(childReads, readCount, scenario);
  }
});

test('起票結果の照合失敗を再開後も一度だけ通知し、回復後の再発は再通知する', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-resolve-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, 'state');
  const opts = {
    ...options(file, 180000),
    desks: [],
    drafts: ['d'],
    intervalMs: 1800000,
  };
  const run = (resolve: () => Promise<Issue>) => {
    const r = runtime([() => issue('running')]);
    return {
      ...r,
      io: {
        ...r.io,
        readDraft: async () => ({
          status: 'submitted',
          project: 'a/b',
          issue: { number: 1 },
        }),
        resolve,
      },
    };
  };
  const fail = async (): Promise<Issue> => {
    throw Error('照合不可');
  };
  const first = run(fail);
  assert.equal(await follow(opts, first.io), 3);
  assert.equal(
    first.lines.filter((x) => x.startsWith('【読取失敗】')).length,
    0,
  );
  const resumed = run(fail);
  assert.equal(await follow(opts, resumed.io), 3);
  assert.equal(
    resumed.lines.filter((x) =>
      x.includes('起票結果の照合が5回続けてできません'),
    ).length,
    1,
  );
  const again = run(fail);
  assert.equal(await follow(opts, again.io), 3);
  assert.equal(
    again.lines.filter((x) => x.startsWith('【読取失敗】')).length,
    0,
  );
  // 一度照合できても未完了の分割子が残る場合、その後の未確認は新たな連続失敗になる。
  const recovered = run(async () => issue('running'));
  recovered.io.readDraft = async () => ({
    status: 'draft',
    project: 'a/b',
    issue: { number: 1 },
  });
  assert.equal(await follow({ ...opts, runMs: 60000 }, recovered.io), 3);
  const relapsed = run(fail);
  assert.equal(await follow({ ...opts, runMs: 300000 }, relapsed.io), 3);
  assert.equal(
    relapsed.lines.filter((x) => x.startsWith('【読取失敗】')).length,
    1,
  );
  assert.ok(!relapsed.lines.some((x) => x.startsWith('【見張り終了】')));
});

test('相談の終了と404は追跡を終え、他の失敗は読取失敗を出して続ける', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-end-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  for (const [id, response] of Object.entries({
    finished: { status: 'submitted', finishedWithoutIssue: true },
    todo: { status: 409, code: 'draft_returned_to_todo' },
    missing: { status: 404 },
  })) {
    const r = runtime([() => issue('running')]);
    const io = {
      ...r.io,
      readDraft: async () => {
        if (id !== 'finished') throw response;
        return response as any;
      },
      resolve: async () => issue('running'),
    };
    const opts = { ...options(path.join(dir, id)), desks: [], drafts: [id] };
    assert.equal(await follow(opts, io), 0);
    assert.match(r.lines.at(-1)!, /【見張り終了】/);
    if (id === 'missing') {
      assert.equal(
        r.lines.filter((x) =>
          x.includes(
            '相談が見つからない（破棄されたか、この接続では読めない）',
          ),
        ).length,
        1,
      );
      assert.equal(await follow(opts, io), 0);
      assert.equal(
        r.lines.filter((x) =>
          x.includes(
            '相談が見つからない（破棄されたか、この接続では読めない）',
          ),
        ).length,
        1,
      );
    }
  }
  const r = runtime([() => issue('running')]);
  assert.equal(
    await follow(
      {
        ...options(path.join(dir, 'failure'), 420000),
        desks: [],
        drafts: ['d'],
      },
      {
        ...r.io,
        readDraft: async () => {
          throw Error('通信失敗');
        },
        resolve: async () => issue('running'),
      },
    ),
    3,
  );
  assert.equal(r.lines.filter((x) => x.startsWith('【読取失敗】')).length, 1);
});

test('古い未確定相談は初回に停滞を知らせ、欠けた分割子は完了としない', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'follow-incomplete-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const lines: string[] = [];
  let now = Date.parse('2026-11-11T12:00:00Z');
  let reads = 0;
  const io = {
    read: async () => issue('running'),
    readDraft: async (id: string) =>
      id === 'old'
        ? { status: 'draft', ready: false, updatedAt: '2026-11-11T10:00:00Z' }
        : ++reads === 1
          ? {
              status: 'submitted',
              splitIssues: [{}],
              consultationChildren: ['child'],
            }
          : {
              status: 'submitted',
              splitIssues: [{}],
              splitChildren: ['child'],
            },
    resolve: async () => issue('running'),
    print: (line: string) => lines.push(line),
    now: () => now,
    sleep: async () => {
      now += 60000;
    },
  };
  assert.equal(
    await follow(
      { ...options(path.join(dir, 'old'), 60000), desks: [], drafts: ['old'] },
      io,
    ),
    3,
  );
  assert.match(lines[0], /【要対処】下書きold: 未確定のまま停滞/);
  lines.length = 0;
  assert.equal(
    await follow(
      {
        ...options(path.join(dir, 'handed-off'), 60000),
        desks: [],
        drafts: ['old'],
      },
      {
        ...io,
        readDraft: async (id: string) =>
          id === 'old'
            ? { ...(await io.readDraft(id)), consultationChildren: ['child'] }
            : { status: 'thinking' },
      },
    ),
    3,
  );
  assert.equal(
    lines.some((line) => line.startsWith('【要対処】')),
    false,
  );
  lines.length = 0;
  const incomplete = {
    ...io,
    readDraft: async (id: string) =>
      id === 'child'
        ? { status: 'submitted', finishedWithoutIssue: true }
        : io.readDraft(id),
  };
  assert.equal(
    await follow(
      { ...options(path.join(dir, 'split')), desks: [], drafts: ['parent'] },
      incomplete,
    ),
    0,
  );
  assert.equal(reads, 2);
  assert.match(lines.at(-1)!, /【見張り終了】/);
});
