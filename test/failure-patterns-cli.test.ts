import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { spawn } from 'node:child_process';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

async function run(args: string[], url: string, tokenFile: string) {
  const child = spawn(process.execPath, [
    'scripts/failure-patterns.ts',
    ...args,
    '--url',
    url,
    '--token-file',
    tokenFile,
  ]);
  let stdout = '',
    stderr = '';
  child.stdout.on('data', (chunk) => {
    stdout += chunk;
  });
  child.stderr.on('data', (chunk) => {
    stderr += chunk;
  });
  const code = await new Promise((resolve, reject) => {
    child.on('error', reject);
    child.on('close', resolve);
  });
  return { code, stdout, stderr };
}

test('失敗パターンの追加・絞り込み一覧・拒否をCLIから扱う', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'failure-cli-'));
  const tokenFile = join(dir, 'token');
  await writeFile(tokenFile, 'testtoken');
  const requests: {
    method: string;
    url: string;
    body: string;
    authorization?: string;
  }[] = [];
  const server = createServer(async (req, res) => {
    let body = '';
    for await (const chunk of req) body += chunk;
    requests.push({
      method: req.method!,
      url: req.url!,
      body,
      authorization: req.headers.authorization,
    });
    res.setHeader('content-type', 'application/json');
    if (req.url!.includes('denied')) {
      res.writeHead(403);
      res.end(JSON.stringify({ error: 'forbidden' }));
    } else if (req.method === 'POST')
      res.end(JSON.stringify({ record: JSON.parse(body), created: true }));
    else
      res.end(
        JSON.stringify({
          items: [],
          total: 7,
          page: 1,
          limit: 100,
          hasMore: false,
        }),
      );
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const url = `http://127.0.0.1:${address.port}`;
  try {
    const added = await run(
      [
        'add',
        '--id',
        'one',
        '--kind',
        'reply',
        '--what',
        '内容',
        '--cause',
        '原因',
        '--next',
        '対応',
        '--evidence',
        '根拠',
      ],
      url,
      tokenFile,
    );
    assert.equal(added.code, 0, added.stderr);
    assert.equal(requests[0].method, 'POST');
    assert.equal(requests[0].url, '/api/failure-patterns');
    assert.equal(requests[0].authorization, 'Bearer testtoken');
    assert.deepEqual(JSON.parse(requests[0].body), {
      id: 'one',
      kind: 'reply',
      what: '内容',
      cause: '原因',
      next: '対応',
      evidence: '根拠',
    });
    const listed = await run(
      ['list', '--kind', 'reply', '--project', 'owner/repo'],
      url,
      tokenFile,
    );
    assert.equal(listed.code, 0, listed.stderr);
    const query = new URL(requests[1].url, url);
    assert.equal(query.pathname, '/api/failure-patterns');
    assert.equal(query.searchParams.get('kind'), 'reply');
    assert.equal(query.searchParams.get('project'), 'owner/repo');
    assert.equal(JSON.parse(listed.stdout).total, 7);
    const denied = await run(['list', '--kind', 'denied'], url, tokenFile);
    assert.notEqual(denied.code, 0);
  } finally {
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
    await rm(dir, { recursive: true, force: true });
  }
});
