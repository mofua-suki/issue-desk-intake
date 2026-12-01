import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  readFile,
  writeFile,
  symlink,
  rm,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { createInterface } from 'node:readline';
import https from 'node:https';
import { createService } from '../remote-chat/pc/service/server.mjs';

test('認証された接続だけを登録済み作業先へ振り分ける', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'remote-chat-'));
  let server;
  const errors: string[] = [];
  const originalError = console.error;
  console.error = (...args) => {
    errors.push(args.join(' '));
  };
  try {
    const openssl = (...args: string[]) =>
      execFileSync('openssl', args, { cwd: dir, stdio: 'ignore' });
    openssl(
      'req',
      '-x509',
      '-newkey',
      'rsa:2048',
      '-nodes',
      '-keyout',
      'ca.key',
      '-out',
      'ca.crt',
      '-subj',
      '/CN=test-ca',
      '-days',
      '1',
    );
    for (const name of ['server', 'client', 'other']) {
      openssl(
        'req',
        '-newkey',
        'rsa:2048',
        '-nodes',
        '-keyout',
        `${name}.key`,
        '-out',
        `${name}.csr`,
        '-subj',
        `/CN=${name}`,
      );
      if (name !== 'other')
        openssl(
          'x509',
          '-req',
          '-in',
          `${name}.csr`,
          '-CA',
          'ca.crt',
          '-CAkey',
          'ca.key',
          '-CAcreateserial',
          '-out',
          `${name}.crt`,
          '-days',
          '1',
        );
      else
        openssl(
          'req',
          '-x509',
          '-key',
          'other.key',
          '-in',
          'other.csr',
          '-out',
          'other.crt',
          '-days',
          '1',
        );
    }
    const file = (name: string) => readFile(path.join(dir, name));
    await mkdir(path.join(dir, 'root'));
    await mkdir(path.join(dir, 'root', 'one'));
    await mkdir(path.join(dir, 'root', 'two'));
    await mkdir(path.join(dir, 'outside'));
    await symlink(path.join(dir, 'outside'), path.join(dir, 'root', 'link'));
    const record = path.join(dir, 'record');
    const executable = path.join(dir, 'codex');
    await writeFile(
      executable,
      `#!/usr/bin/env node
const fs = require('node:fs');
const readline = require('node:readline');
if (process.argv[2] === '--version') { console.log('codex-cli 0.172.0'); process.exit(); }
fs.appendFileSync(${JSON.stringify(record)}, 'start\\n');
console.error('synthetic-cli-secret');
readline.createInterface({ input: process.stdin }).on('line', line => {
 const msg = JSON.parse(line);
 if (!msg.id) return;
 if (msg.method === 'initialize' && fs.existsSync(${JSON.stringify(path.join(dir, 'close-input'))})) {
   fs.unlinkSync(${JSON.stringify(path.join(dir, 'close-input'))});
   fs.closeSync(0);
   setTimeout(() => console.log(JSON.stringify({id:msg.id,result:{}})), 100);
   return;
 }
 fs.appendFileSync(${JSON.stringify(record)}, JSON.stringify(msg) + '\\n');
 const result = msg.method === 'thread/start' ? {thread:{id:'thread'}} : msg.method === 'turn/start' ? {turn:{id:'turn'}} : {};
 console.log(JSON.stringify({id:msg.id,result}));
 if (msg.method === 'turn/start') console.log(JSON.stringify({method:'turn/completed'}));
});
`,
      { mode: 0o700 },
    );
    const token = 'a'.repeat(32);
    const projects = {
      'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'one' },
      'demo-image-generator': {
        root: path.join(dir, 'root'),
        folder: 'two',
      },
    };
    const tls = {
      key: await file('server.key'),
      cert: await file('server.crt'),
      ca: await file('ca.crt'),
    };
    const options = {
      tls,
      token,
      projects,
      command: executable,
      allowedAddresses: ['127.0.0.1'],
    };
    server = await createService(options);
    await new Promise<void>((resolve) =>
      server.listen(0, '127.0.0.1', resolve),
    );
    const port = (server.address() as { port: number }).port;
    const request = (
      body: object,
      authorization = `Bearer ${token}`,
      identity = 'client',
    ) =>
      new Promise<{ status: number; body: string }>((resolve, reject) => {
        const req = https.request(
          {
            host: '127.0.0.1',
            port,
            path: '/v1/conversations',
            method: 'POST',
            ca: tls.ca,
            servername: 'server',
            key: identity === 'none' ? undefined : undefined,
            rejectUnauthorized: false,
            headers: { authorization },
          },
          (res) => {
            let result = '';
            res.on('data', (chunk) => {
              result += chunk;
            });
            res.on('end', () =>
              resolve({ status: res.statusCode!, body: result }),
            );
          },
        );
        // Client credentials are installed before the TLS handshake.
        req.on('error', reject);
        req.end(JSON.stringify(body));
      });
    // Supply certificate credentials per connection while keeping the request helper concise.
    const send = async (
      body: object,
      authorization = `Bearer ${token}`,
      identity = 'client',
    ) => {
      const key = await file(`${identity}.key`);
      const cert = await file(`${identity}.crt`);
      return new Promise<{ status: number; body: string }>(
        (resolve, reject) => {
          const req = https.request(
            {
              host: '127.0.0.1',
              port,
              path: '/v1/conversations',
              method: 'POST',
              ca: tls.ca,
              servername: 'server',
              key,
              cert,
              rejectUnauthorized: true,
              headers: { authorization },
            },
            (res) => {
              let result = '';
              res.on('data', (chunk) => {
                result += chunk;
              });
              res.on('end', () =>
                resolve({ status: res.statusCode!, body: result }),
              );
            },
          );
          req.on('error', reject);
          req.end(JSON.stringify(body));
        },
      );
    };
    const text = 'hello; $(touch forbidden) & |';
    for (const projectId of Object.keys(projects)) {
      const response = await send({ projectId, text });
      assert.equal(response.status, 200);
      assert.ok(!response.body.includes('synthetic-cli-secret'));
    }
    const before = await file('record');
    assert.equal((await send({ projectId: 'unknown', text })).status, 400);
    assert.equal(
      (await send({ projectId: 'issue-desk-intake', text, cwd: '/tmp' }))
        .status,
      400,
    );
    assert.equal(
      (await send({ projectId: 'issue-desk-intake', text }, 'Bearer wrong'))
        .status,
      403,
    );
    await assert.rejects(
      send(
        { projectId: 'issue-desk-intake', text },
        `Bearer ${token}`,
        'other',
      ),
    );
    await assert.rejects(request({ projectId: 'issue-desk-intake', text }));
    assert.deepEqual(await file('record'), before);
    const calls = before
      .toString()
      .split('\n')
      .filter((line) => line.startsWith('{'))
      .map((line) => JSON.parse(line));
    assert.deepEqual(
      calls
        .filter((call) => call.method === 'thread/start')
        .map((call) => call.params.cwd),
      [path.join(dir, 'root', 'one'), path.join(dir, 'root', 'two')],
    );
    assert.deepEqual(
      calls
        .filter((call) => call.method === 'turn/start')
        .map((call) => call.params.input[0].text),
      [text, text],
    );
    await new Promise<void>((resolve) => server.close(() => resolve()));
    server = await createService({
      ...options,
      projects: {
        ...projects,
        'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'link' },
      },
      allowedAddresses: ['192.0.2.1'],
    });
    await new Promise<void>((resolve) =>
      server.listen(port, '127.0.0.1', resolve),
    );
    assert.equal(
      (await send({ projectId: 'issue-desk-intake', text })).status,
      403,
    );
    await new Promise<void>((resolve) => server.close(() => resolve()));
    server = await createService({
      ...options,
      projects: {
        ...projects,
        'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'link' },
      },
    });
    await new Promise<void>((resolve) =>
      server.listen(port, '127.0.0.1', resolve),
    );
    assert.equal(
      (await send({ projectId: 'issue-desk-intake', text })).status,
      400,
    );
    assert.deepEqual(await file('record'), before);
    assert.ok(!errors.join('\n').includes('synthetic-cli-secret'));
    assert.ok(!errors.join('\n').includes(token));
    await new Promise<void>((resolve) => server.close(() => resolve()));
    server = undefined;
    await writeFile(path.join(dir, 'close-input'), '');
    const serviceScript = path.join(dir, 'service.mjs');
    await writeFile(
      serviceScript,
      `
import { readFile } from 'node:fs/promises';
import { createService } from ${JSON.stringify(new URL('../remote-chat/pc/service/server.mjs', import.meta.url).href)};
const config = JSON.parse(await readFile(process.argv[2], 'utf8'));
config.tls = Object.fromEntries(await Promise.all(Object.entries(config.tls).map(async ([key, value]) => [key, await readFile(value)])));
const server = await createService(config);
server.listen(${port}, '127.0.0.1', () => console.log('ready'));
`,
    );
    const configPath = path.join(dir, 'config.json');
    await writeFile(
      configPath,
      JSON.stringify({
        ...options,
        tls: {
          key: path.join(dir, 'server.key'),
          cert: path.join(dir, 'server.crt'),
          ca: path.join(dir, 'ca.crt'),
        },
      }),
    );
    const service = spawn(process.execPath, [serviceScript, configPath], {
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const exited = new Promise<{
      code: number | null;
      signal: string | null;
      error?: Error;
    }>((resolve) => {
      service.once('exit', (code, signal) => resolve({ code, signal }));
      service.once('error', (error) =>
        resolve({ code: null, signal: null, error }),
      );
    });
    const output = createInterface({ input: service.stdout });
    try {
      await Promise.race([
        (async () => {
          const [ready] = await once(output, 'line');
          assert.equal(ready, 'ready');
          for (const status of [500, 200]) {
            const response = await send({
              projectId: 'issue-desk-intake',
              text,
            }).catch((cause) => {
              throw new Error('子サービスへの要求が失敗しました', { cause });
            });
            assert.equal(response.status, status);
          }
        })(),
        exited.then(({ code, signal, error }) => {
          throw new Error(
            `子サービスが終了しました (code=${code}, signal=${signal})`,
            { cause: error },
          );
        }),
      ]);
    } finally {
      output.close();
      service.kill();
      await exited;
      service.stdout.destroy();
      service.stderr.destroy();
    }
  } finally {
    console.error = originalError;
    if (server?.listening)
      await new Promise<void>((resolve) => server.close(() => resolve()));
    await rm(dir, { recursive: true, force: true });
  }
});
