import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { spawn } from 'node:child_process';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const draft = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb';
const token = 'test_hint_secret';
const items = [
  ...Array.from({ length: 7 }, (_, i) => ({
    project: 'o/r',
    kind: i % 2 ? 'implementation' : 'request',
    at: `2026-01-0${i + 1}T00:00:00Z`,
    next: `request-${i}`,
  })),
  {
    project: '',
    kind: 'implementation',
    at: '2026-01-08T00:00:00Z',
    next: 'global',
  },
  {
    project: 'other/repo',
    kind: 'implementation',
    at: '2026-01-09T00:00:00Z',
    next: 'wrong-project',
  },
  {
    project: 'o/r',
    kind: 'reply',
    at: '2026-01-10T00:00:00Z',
    next: 'reply-only',
  },
];

async function fixture(t, mode = 'ok') {
  const dir = await mkdtemp(join(tmpdir(), 'hint-'));
  await writeFile(join(dir, 'token'), token);
  const requests = [];
  const pages = [];
  const server = createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req) body += chunk;
    const url = new URL(req.url!, 'http://localhost');
    requests.push(`${req.method} ${url.pathname}`);
    res.setHeader('content-type', 'application/json');
    if (url.pathname === '/api/failure-patterns') {
      pages.push(url.searchParams.get('page'));
      if (mode === 'pages') {
        const page = Number(url.searchParams.get('page'));
        return res.end(
          JSON.stringify({
            items: [
              {
                project: 'o/r',
                kind: 'reply',
                at: `2026-01-0${page}T00:00:00Z`,
                next: `page-${page}`,
              },
            ],
            hasMore: true,
          }),
        );
      }
      if (mode === 'timeout') return;
      if (mode === '500' || mode === '403') {
        res.writeHead(Number(mode));
        return res.end(token);
      }
      if (mode === 'invalid') return res.end('{');
      return res.end(
        JSON.stringify({
          items,
          total: items.length,
          page: 1,
          limit: 200,
          hasMore: false,
        }),
      );
    }
    if (url.pathname === '/api/issue')
      return res.end(
        JSON.stringify({
          project: 'o/r',
          number: 1,
          desk: 1,
          status: 'running',
          title: '題名',
          body: '本文',
          comments: [],
        }),
      );
    if (url.pathname === '/api/comment') return res.end('{}');
    if (req.method === 'POST' && url.pathname === '/api/issues')
      return res.end(
        JSON.stringify({ id: JSON.parse(body).id, status: 'draft' }),
      );
    if (req.method === 'POST' && url.pathname.endsWith('/chat'))
      return res.end(JSON.stringify({ id: draft, status: 'draft' }));
    if (url.pathname.startsWith('/api/drafts/'))
      return res.end(
        JSON.stringify({
          id: draft,
          project: 'o/r',
          status: 'draft',
          revision: 1,
          messages: [],
        }),
      );
    if (url.pathname === '/api/todos')
      return res.end(
        JSON.stringify({
          items: [],
          total: 0,
          page: 1,
          limit: 200,
          hasMore: false,
        }),
      );
    return res.end('[]');
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(async () => {
    server.closeAllConnections();
    await new Promise<void>((resolve) => server.close(() => resolve()));
    await rm(dir, { recursive: true, force: true });
  });
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const run = (script, args) =>
    new Promise<any>((resolve, reject) => {
      const child = spawn(
        process.execPath,
        [
          `scripts/${script}.ts`,
          ...args,
          '--url',
          `http://127.0.0.1:${address.port}`,
          '--token-file',
          join(dir, 'token'),
        ],
        {
          env: {
            ...process.env,
            HOME: dir,
            ISSUE_DESK_SENT_LEDGER: join(dir, 'ledger'),
          },
        },
      );
      let output = '';
      child.stdout.on('data', (data) => (output += data));
      child.stderr.on('data', (data) => (output += data));
      child.on('error', reject);
      child.on('close', (code) => resolve({ code, output }));
    });
  return { run, requests, pages, dir };
}
const fresh = ['--project', 'o/r', '--tier', 'light', '--text', '新しい依頼'];
const answer = ['--draft', draft, '--text', '回答'];
const reply = ['--project', 'o/r', '--number', '1', '--text', '回答'];

test('送信前に対象の新しい失敗パターンを表示する', async (t) => {
  const { run } = await fixture(t);
  for (const [script, args] of [
    ['create-issue', fresh],
    ['create-issue', answer],
    ['reply-issue', reply],
  ] as const) {
    const result = await run(script, args);
    assert.equal(result.code, 0, result.output);
    const lines = result.output
      .split('\n')
      .filter((line) => line.startsWith('失敗パターンの次の対応:'));
    const expected =
      script === 'reply-issue'
        ? ['reply-only', 'global', 'request-5', 'request-3', 'request-1']
        : ['global', 'request-6', 'request-5', 'request-4', 'request-3'];
    assert.deepEqual(
      lines.map((line) => line.split(': ').at(-1)),
      expected,
    );
    assert.ok(
      result.output.indexOf(lines[0]) <
        result.output.indexOf(
          script === 'reply-issue' ? 'を送りました' : '下書き:',
        ),
    );
  }
});

test('複数ページを読み最大3ページで打ち切る', async (t) => {
  const { run, pages } = await fixture(t, 'pages');
  const result = await run('reply-issue', reply);
  assert.equal(result.code, 0, result.output);
  assert.deepEqual(pages, ['1', '2', '3']);
  assert.deepEqual(
    result.output
      .split('\n')
      .filter((line) => line.startsWith('失敗パターンの次の対応:'))
      .map((line) => line.split(': ').at(-1)),
    ['page-3', 'page-2', 'page-1'],
  );
});

test('失敗パターン読取の失敗は送信を妨げず秘密を表示しない', async (t) => {
  for (const mode of ['500', '403', 'invalid', 'timeout']) {
    const { run, requests } = await fixture(t, mode);
    for (const [script, args, post] of [
      ['create-issue', fresh, 'POST /api/issues'],
      ['reply-issue', reply, 'POST /api/comment'],
    ] as const) {
      const start = requests.length;
      const result = await run(script, args);
      assert.equal(result.code, 0, `${mode}: ${result.output}`);
      assert.match(result.output, /失敗パターンを読めなかった/);
      assert.ok(!result.output.includes(token));
      assert.equal(
        requests.slice(start).filter((request) => request === post).length,
        1,
      );
    }
  }
});

test('対象外の経路は失敗パターンを読まない', async (t) => {
  const { run, requests, dir } = await fixture(t);
  for (const [script, args, route] of [
    [
      'create-issue',
      ['--check', draft, '--timeout', '1'],
      `GET /api/drafts/${draft}`,
    ],
    [
      'create-issue',
      ['--draft', draft, '--submit', '--timeout', '1'],
      `POST /api/drafts/${draft}/submit`,
    ],
    [
      'create-issue',
      ['--draft', draft, '--retry', '--timeout', '1'],
      `POST /api/drafts/${draft}/chat`,
    ],
    ['create-issue', [...fresh, '--check-only'], 'GET /api/todos'],
    [
      'reply-issue',
      [
        '--project',
        'o/r',
        '--number',
        '1',
        '--desk',
        '1',
        '--prepare',
        '--prepared',
        join(dir, 'prepared'),
      ],
      'GET /api/issue',
    ],
  ] as const) {
    const start = requests.length;
    await run(script, args);
    assert.equal(
      requests
        .slice(start)
        .filter((request) => request === 'GET /api/failure-patterns').length,
      0,
    );
    assert.ok(
      requests.slice(start).includes(route),
      `${script} ${args.join(' ')} did not reach ${route}`,
    );
  }
});
