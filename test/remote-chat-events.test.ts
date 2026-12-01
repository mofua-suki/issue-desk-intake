import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  readFile,
  writeFile,
  appendFile,
  rm,
  cp,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import https from 'node:https';
import { createService } from '../remote-chat/pc/service/server.mjs';
import { Approvals } from '../remote-chat/pc/session/approval.mjs';

test('ターン終了後の後着確認は復活しない', () => {
  const state = new Approvals();
  const params = { threadId: 'thread', turnId: 'turn', itemId: 'item' };
  const start = {
    method: 'item/started',
    params: {
      ...params,
      item: {
        id: 'item',
        type: 'commandExecution',
        command: 'pwd',
        cwd: '/tmp',
      },
    },
  };
  const request = {
    method: 'item/commandExecution/requestApproval',
    id: 0,
    params,
  };
  state.event(start);
  state.event(request);
  assert.equal(state.list('thread').length, 1);
  state.event({
    method: 'turn/completed',
    params: { threadId: 'thread', turn: { id: 'turn' } },
  });
  state.event(start);
  state.event(request);
  assert.deepEqual(state.list('thread'), []);
});

test('応答の逐次表示と履歴の復元は項目と会話の境界を保つ', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'chat-events-'));
  let server: any;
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
      '/CN=ca',
      '-days',
      '1',
    );
    for (const name of ['server', 'client']) {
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
    }
    await mkdir(path.join(dir, 'root'));
    await mkdir(path.join(dir, 'root/one'));
    await mkdir(path.join(dir, 'root/two'));
    const cli = path.join(dir, 'codex');
    await writeFile(
      cli,
      `#!/usr/bin/env node
const fs = require('node:fs'), readline = require('node:readline'), path = require('node:path');
const dir = ${JSON.stringify(dir)};
if (process.argv[2] === '--version') { console.log('codex-cli 0.172.0'); process.exit(); }
let thread, offset = 0;
const emit = value => console.log(JSON.stringify(value));
const timer = setInterval(() => {
 if (!fs.existsSync(dir)) process.exit();
 if (!thread) return;
 const file = path.join(dir, 'events-' + thread);
 if (!fs.existsSync(file)) return;
 const lines = fs.readFileSync(file, 'utf8').trim().split('\\n').filter(Boolean);
 while (offset < lines.length) { const m = JSON.parse(lines[offset++]); if (m.method === 'close-input') { fs.closeSync(0); emit(m.marker); continue; } if (m.method === 'stop') { fs.writeFileSync(path.join(dir, 'stopped-' + thread), ''); clearInterval(timer); process.exit(); } emit(m); }
}, 10);
readline.createInterface({input:process.stdin}).on('line', line => {
 const m = JSON.parse(line), p = m.params;
 if (!m.method) { fs.appendFileSync(path.join(dir, 'answers-' + thread), JSON.stringify(m) + '\\n'); return; }
 if (m.method === 'initialized') return;
 let result = {};
 if (m.method === 'thread/start') { const f = path.join(dir, 'counter'); const n = fs.existsSync(f) ? Number(fs.readFileSync(f)) + 1 : 1; fs.writeFileSync(f, String(n)); thread = 'thread-' + n; result = {thread:{id:thread}}; }
 if (m.method === 'thread/resume') { thread = p.threadId; result = {thread:{id:thread}}; }
 if (m.method === 'thread/read') { if (fs.existsSync(path.join(dir, 'unavailable'))) { emit({id:m.id,error:{code:-32601}}); return; } const f = path.join(dir, 'history-' + p.threadId); result = {thread:{id:p.threadId,turns:fs.existsSync(f) ? JSON.parse(fs.readFileSync(f)) : []}}; }
 if (m.method === 'turn/start') { if (p.input[0].text === 'collision') emit({method:'item/commandExecution/requestApproval',id:m.id,params:{threadId:thread,turnId:'turn-collision',itemId:'unknown'}}); result = {turn:{id:'turn-' + p.input[0].text}}; }
 emit({id:m.id,result});
});
`,
      { mode: 0o700 },
    );
    const read = (name: string) => readFile(path.join(dir, name));
    const tls = {
      key: await read('server.key'),
      cert: await read('server.crt'),
      ca: await read('ca.crt'),
    };
    const clientKey = await read('client.key'),
      clientCert = await read('client.crt');
    const projectId = 'issue-desk-intake',
      token = 'a'.repeat(32);
    const options = {
      tls,
      token,
      command: cli,
      allowedAddresses: ['127.0.0.1'],
      stateDir: path.join(dir, 'state'),
      projects: {
        'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'one' },
        'demo-image-generator': {
          root: path.join(dir, 'root'),
          folder: 'two',
        },
      },
    };
    let port: number;
    const start = async (opts = options) => {
      server = await createService(opts);
      await new Promise<void>((resolve) =>
        server.listen(0, '127.0.0.1', resolve),
      );
      port = server.address().port;
    };
    const stop = async () => {
      await new Promise<void>((resolve) => server.close(resolve));
      server = undefined;
    };
    const routes = JSON.parse(
      await readFile(
        new URL(
          '../remote-chat/ios-client/assets/session_requests.json',
          import.meta.url,
        ),
        'utf8',
      ),
    );
    const request = (route: string, body: object) =>
      new Promise<any>((resolve, reject) => {
        const req = https.request(
          {
            host: '127.0.0.1',
            port,
            path:
              route === 'open'
                ? routes.open
                : route === 'approval/respond'
                  ? routes.approval
                  : '/v1/sessions/' + route,
            method: 'POST',
            ca: tls.ca,
            servername: 'server',
            key: clientKey,
            cert: clientCert,
            headers: { authorization: `Bearer ${token}` },
          },
          (res) => {
            let data = '';
            res.on('data', (chunk) => {
              data += chunk;
            });
            res.on('end', () =>
              resolve({ status: res.statusCode, body: JSON.parse(data) }),
            );
          },
        );
        req.on('error', reject);
        req.end(JSON.stringify(body));
      });
    const history = (thread: string, items: any[]) =>
      writeFile(
        path.join(dir, 'history-' + thread),
        JSON.stringify([{ id: 'turn-first', status: 'inProgress', items }]),
      );
    const event = (thread: string, method: string, params: object) =>
      appendFile(
        path.join(dir, 'events-' + thread),
        JSON.stringify({
          method,
          params: { threadId: thread, turnId: 'turn-first', ...params },
        }) + '\n',
      );
    const agent = (id: string, text: string) => ({
      id,
      type: 'agentMessage',
      text,
    });
    const stopped = async (thread: string) => {
      for (let i = 0; i < 3000; i++) {
        try {
          await readFile(path.join(dir, 'stopped-' + thread));
          return;
        } catch (error: any) {
          if (error.code !== 'ENOENT') throw error;
        }
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      assert.fail('CLIが停止しなかった');
    };
    const waitFor = async (
      conversationId: string,
      predicate: (items: any[]) => boolean,
    ) => {
      for (let i = 0; i < 3000; i++) {
        const response = await request('open', {
          projectId,
          conversationId,
          includeHistory: true,
        });
        assert.equal(response.status, 200);
        if (predicate(response.body.items)) return response.body.items;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      assert.fail('応答が反映されなかった');
    };
    await start();
    const conversationId = (await request('create', { projectId })).body
      .conversationId;
    assert.equal(
      (
        await request('open', {
          projectId,
          conversationId,
          includeHistory: 'yes',
        })
      ).status,
      400,
    );
    assert.deepEqual(
      (
        await request('open', {
          projectId,
          conversationId,
          includeHistory: true,
        })
      ).body.items,
      [],
    );
    await writeFile(path.join(dir, 'unavailable'), '');
    const sent = await request('send', {
      projectId,
      conversationId,
      sendId: 'one',
      text: 'first',
    });
    assert.equal(sent.status, 200);
    const thread = sent.body.threadId;
    const user = {
      id: 'user',
      type: 'userMessage',
      content: [{ type: 'text', text: 'hello' }],
    };
    await history(thread, [user]);
    await event(thread, 'item/started', {
      item: agent('new', ''),
      startedAtMs: 1,
    });
    await event(thread, 'item/agentMessage/delta', {
      itemId: 'new',
      delta: 'a',
    });
    let items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'new' && x.item.text === 'a'),
    );
    assert.equal(
      (
        await request('open', {
          projectId,
          conversationId,
          includeHistory: true,
        })
      ).body.historyUnavailable,
      true,
    );
    await rm(path.join(dir, 'unavailable'));
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'user'),
    );
    assert.deepEqual(
      items.map((x: any) => x.item.id),
      ['user', 'new'],
    );
    const laterUser = { id: 'later-user', type: 'userMessage', content: [] };
    await writeFile(
      path.join(dir, 'history-' + thread),
      JSON.stringify([
        { id: 'turn-first', status: 'inProgress', items: [user] },
        { id: 'turn-later', status: 'inProgress', items: [laterUser] },
      ]),
    );
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'later-user'),
    );
    assert.deepEqual(
      items.map((x: any) => x.item.id),
      ['user', 'new', 'later-user'],
    );
    await history(thread, [user, agent('new', 'a')]);
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'new'),
    );
    assert.equal(items[1].item.text, 'a');
    await event(thread, 'item/agentMessage/delta', {
      itemId: 'new',
      delta: 'ab',
    });
    await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'new' && x.item.text === 'aab'),
    );
    await event(thread, 'item/completed', {
      item: agent('new', 'aab'),
      completedAtMs: 2,
    });
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'new' && x.completed),
    );
    assert.equal(items[1].item.text, 'aab');
    await history(thread, [user, agent('new', 'aab'), agent('ahead', '')]);
    await waitFor(conversationId, (v) => v.some((x) => x.item.id === 'ahead'));
    await event(thread, 'item/started', {
      item: agent('ahead', ''),
      startedAtMs: 2,
    });
    await event(thread, 'item/agentMessage/delta', {
      itemId: 'ahead',
      delta: 'y',
    });
    await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'ahead' && x.item.text === 'y'),
    );
    const other = (await request('create', { projectId })).body.conversationId;
    const otherSent = await request('send', {
      projectId,
      conversationId: other,
      sendId: 'two',
      text: 'first',
    });
    assert.notEqual(otherSent.body.threadId, thread);
    assert.deepEqual(
      (
        await request('open', {
          projectId,
          conversationId: other,
          includeHistory: true,
        })
      ).body.items,
      [],
    );
    await event(thread, 'item/started', {
      item: agent('old', ''),
      startedAtMs: 3,
    });
    await waitFor(conversationId, (v) => v.some((x) => x.item.id === 'old'));
    await event(thread, 'stop', {});
    await stopped(thread);
    await stop();
    await rm(path.join(dir, 'stopped-' + thread));
    await writeFile(path.join(dir, 'events-' + thread), '');
    await start();
    await history(thread, [
      user,
      agent('new', 'aab'),
      agent('ahead', 'y'),
      agent('old', 'x'),
    ]);
    const resumed = await request('send', {
      projectId,
      conversationId,
      sendId: 'resume',
      text: 'second',
    });
    assert.equal(resumed.status, 200);
    await event(thread, 'item/started', {
      item: agent('old', ''),
      startedAtMs: 3,
    });
    await event(thread, 'item/agentMessage/delta', {
      itemId: 'old',
      delta: 'x',
    });
    await event(thread, 'item/started', {
      item: agent('marker', ''),
      startedAtMs: 4,
    });
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'marker'),
    );
    assert.equal(items.find((x: any) => x.item.id === 'old').item.text, 'x');
    await event(thread, 'item/completed', {
      item: agent('old', 'x'),
      completedAtMs: 4,
    });
    items = await waitFor(conversationId, (v) =>
      v.some((x) => x.item.id === 'old' && x.completed),
    );
    assert.equal(items.find((x: any) => x.item.id === 'old').item.text, 'x');
    assert.deepEqual(
      items.map((x: any) => x.item.id),
      ['user', 'new', 'ahead', 'old', 'marker', 'later-user'],
    );
    const collisionConversation = (await request('create', { projectId })).body
      .conversationId;
    const collision = await request('send', {
      projectId,
      conversationId: collisionConversation,
      sendId: 'collision',
      text: 'collision',
    });
    assert.equal(collision.status, 200);
    assert.equal(collision.body.turnId, 'turn-collision');
    await event(collision.body.threadId, 'stop', {});
    await stopped(collision.body.threadId);
    const orderedConversation = (await request('create', { projectId })).body
      .conversationId;
    const orderedThread = (
      await request('send', {
        projectId,
        conversationId: orderedConversation,
        sendId: 'order',
        text: 'first',
      })
    ).body.threadId;
    await history(orderedThread, [user]);
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'user'),
    );
    await event(orderedThread, 'item/started', {
      item: agent('partial', ''),
      startedAtMs: 1,
    });
    await event(orderedThread, 'item/agentMessage/delta', {
      itemId: 'partial',
      delta: 'working',
    });
    await event(orderedThread, 'item/completed', {
      item: agent('following', 'done'),
      completedAtMs: 2,
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'following'),
    );
    await history(orderedThread, [user, agent('following', 'done')]);
    items = (
      await request('open', {
        projectId,
        conversationId: orderedConversation,
        includeHistory: true,
      })
    ).body.items;
    assert.deepEqual(
      items.map((x: any) => x.item.id),
      ['user', 'partial', 'following'],
    );
    assert.equal(items[1].item.text, 'working');
    const change = {
      id: 'change',
      type: 'fileChange',
      changes: [
        {
          path: 'file.txt',
          kind: { type: 'update' },
          diff: '@@ -1 +1 @@\n-old\n+new',
        },
      ],
    };
    await history(orderedThread, [user, agent('following', 'done'), change]);
    const changeItems = await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'change'),
    );
    assert.deepEqual(
      changeItems.find((x: any) => x.item.id === 'change').item,
      change,
    );
    const approvalItem = {
      id: 'approval-item',
      type: 'commandExecution',
      command: 'printf approval-fixture',
      cwd: '/tmp/approval-fixture',
      pluginId: null,
      scriptPath: null,
      processId: null,
      source: 'agent',
      status: 'inProgress',
      commandActions: [{ type: 'unknown', command: 'printf approval-fixture' }],
      aggregatedOutput: null,
      exitCode: null,
      durationMs: null,
      startedAtMs: Date.now(),
      completedAtMs: null,
    };
    await event(orderedThread, 'item/started', { item: approvalItem });
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 0,
        params: {
          threadId: orderedThread,
          turnId: 'turn-first',
          itemId: approvalItem.id,
          startedAtMs: Date.now(),
          kind: 'command',
          environmentId: 'local',
          command: approvalItem.command,
          cwd: approvalItem.cwd,
          commandActions: approvalItem.commandActions,
          proposedExecpolicyAmendment: ['printf'],
          availableDecisions: [
            'accept',
            {
              acceptWithExecpolicyAmendment: {
                execpolicy_amendment: ['printf'],
              },
            },
            'cancel',
          ],
        },
      }) + '\n',
    );
    for (const [id, extra] of [
      ['0', {}],
      [3, { environmentId: 'remote' }],
      [4, { itemId: 'unknown' }],
      [5, { availableDecisions: ['cancel'] }],
      [6, { threadId: 'other-thread' }],
      [9, { kind: 'other' }],
      [10, { cwd: '' }],
    ] as const) {
      await appendFile(
        path.join(dir, 'events-' + orderedThread),
        JSON.stringify({
          method: 'item/commandExecution/requestApproval',
          id,
          params: {
            threadId: orderedThread,
            turnId: 'turn-first',
            itemId: approvalItem.id,
            startedAtMs: Date.now(),
            ...extra,
          },
        }) + '\n',
      );
    }
    await event(orderedThread, 'item/started', {
      item: agent('approval-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'approval-marker'),
    );
    let approvalResponse = await request('open', {
      projectId,
      conversationId: orderedConversation,
      includeHistory: true,
    });
    assert.equal(approvalResponse.body.approvals.length, 2);
    assert.notEqual(
      approvalResponse.body.approvals[0].approvalId,
      approvalResponse.body.approvals[1].approvalId,
    );
    assert.equal(approvalResponse.body.approvals[0].itemId, approvalItem.id);
    const respond = (
      conversation: string,
      approvalId: string,
      decision: string,
    ) =>
      request('approval/respond', {
        projectId,
        conversationId: conversation,
        approvalId,
        decision,
      });
    const firstId = approvalResponse.body.approvals[0].approvalId;
    const secondId = approvalResponse.body.approvals[1].approvalId;
    assert.equal((await respond(other, firstId, 'accept')).status, 409);
    assert.equal(
      (
        await request('approval/respond', {
          projectId: 'demo-image-generator',
          conversationId: orderedConversation,
          approvalId: firstId,
          decision: 'accept',
        })
      ).status,
      404,
    );
    assert.equal(
      (await respond(orderedConversation, firstId, 'acceptForSession')).status,
      400,
    );
    const race = await Promise.all([
      respond(orderedConversation, firstId, 'accept'),
      respond(orderedConversation, firstId, 'accept'),
    ]);
    assert.deepEqual(race.map((r) => r.status).sort(), [200, 409]);
    assert.deepEqual(race.find((r) => r.status === 200).body, {
      status: 'answered',
    });
    assert.equal(
      (await respond(orderedConversation, secondId, 'decline')).status,
      200,
    );
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 'cancel-id',
        params: {
          threadId: orderedThread,
          turnId: 'turn-first',
          itemId: approvalItem.id,
        },
      }) + '\n',
    );
    await event(orderedThread, 'item/started', {
      item: agent('answer-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'answer-marker'),
    );
    const cancelId = (
      await request('open', {
        projectId,
        conversationId: orderedConversation,
        includeHistory: true,
      })
    ).body.approvals[0].approvalId;
    assert.equal(
      (await respond(orderedConversation, cancelId, 'cancel')).status,
      200,
    );
    let answers: any[] = [];
    for (let i = 0; i < 3000; i++) {
      try {
        answers = (
          await readFile(path.join(dir, 'answers-' + orderedThread), 'utf8')
        )
          .trim()
          .split('\n')
          .map((line: string) => JSON.parse(line));
      } catch (error: any) {
        if (error.code !== 'ENOENT') throw error;
      }
      if (answers.length === 3) break;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    assert.deepEqual(answers, [
      { id: 0, result: { decision: 'accept' } },
      { id: '0', result: { decision: 'decline' } },
      { id: 'cancel-id', result: { decision: 'cancel' } },
    ]);
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 11,
        params: {
          threadId: orderedThread,
          turnId: 'turn-first',
          itemId: approvalItem.id,
        },
      }) + '\n',
    );
    await event(orderedThread, 'item/started', {
      item: agent('pending-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'pending-marker'),
    );
    const resolvedId = (
      await request('open', {
        projectId,
        conversationId: orderedConversation,
        includeHistory: true,
      })
    ).body.approvals[0].approvalId;
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'serverRequest/resolved',
        params: { threadId: orderedThread, requestId: 11 },
      }) + '\n',
    );
    await event(orderedThread, 'item/started', {
      item: agent('resolved-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'resolved-marker'),
    );
    approvalResponse = await request('open', {
      projectId,
      conversationId: orderedConversation,
      includeHistory: true,
    });
    assert.equal(approvalResponse.body.approvals.length, 0);
    assert.equal(
      (await respond(orderedConversation, resolvedId, 'accept')).status,
      409,
    );
    await event(orderedThread, 'item/completed', { item: approvalItem });
    await event(orderedThread, 'item/started', {
      item: agent('completed-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'completed-marker'),
    );
    approvalResponse = await request('open', {
      projectId,
      conversationId: orderedConversation,
      includeHistory: true,
    });
    assert.deepEqual(approvalResponse.body.approvals, []);
    await event(orderedThread, 'item/started', {
      item: { ...approvalItem, id: 'before-exit' },
    });
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 7,
        params: {
          threadId: orderedThread,
          turnId: 'turn-first',
          itemId: 'before-exit',
        },
      }) + '\n',
    );
    await event(orderedThread, 'item/started', {
      item: agent('exit-marker', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'exit-marker'),
    );
    assert.equal(
      (
        await request('open', {
          projectId,
          conversationId: orderedConversation,
          includeHistory: true,
        })
      ).body.approvals.length,
      1,
    );
    const expiredId = (
      await request('open', {
        projectId,
        conversationId: orderedConversation,
        includeHistory: true,
      })
    ).body.approvals[0].approvalId;
    const later = Date.now() + 300001;
    const clock = t.mock.method(Date, 'now', () => later);
    assert.equal(
      (await respond(orderedConversation, expiredId, 'accept')).status,
      409,
    );
    assert.deepEqual(
      (
        await request('open', {
          projectId,
          conversationId: orderedConversation,
          includeHistory: true,
        })
      ).body.approvals,
      [],
    );
    clock.mock.restore();
    await appendFile(
      path.join(dir, 'events-' + orderedThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 8,
        params: {
          threadId: orderedThread,
          turnId: 'turn-first',
          itemId: 'before-exit',
        },
      }) + '\n',
    );
    await event(orderedThread, 'item/started', {
      item: agent('exit-marker-2', ''),
    });
    await waitFor(orderedConversation, (v) =>
      v.some((x) => x.item.id === 'exit-marker-2'),
    );
    assert.equal(
      (
        await request('open', {
          projectId,
          conversationId: orderedConversation,
          includeHistory: true,
        })
      ).body.approvals.length,
      1,
    );
    const exitId = (
      await request('open', {
        projectId,
        conversationId: orderedConversation,
        includeHistory: true,
      })
    ).body.approvals[0].approvalId;
    await event(orderedThread, 'stop', {});
    await stopped(orderedThread);
    let remainingApprovals = 1;
    for (let i = 0; i < 3000 && remainingApprovals; i++) {
      remainingApprovals = (
        await request('open', {
          projectId,
          conversationId: orderedConversation,
          includeHistory: true,
        })
      ).body.approvals.length;
      if (remainingApprovals)
        await new Promise((resolve) => setTimeout(resolve, 10));
    }
    assert.equal(remainingApprovals, 0);
    assert.equal(
      (await respond(orderedConversation, exitId, 'accept')).status,
      409,
    );
    await writeFile(path.join(dir, 'events-' + orderedThread), '');
    await rm(path.join(dir, 'stopped-' + orderedThread));
    assert.equal(
      (
        await request('send', {
          projectId,
          conversationId: orderedConversation,
          sendId: 'reconnect',
          text: 'again',
        })
      ).status,
      200,
    );
    assert.equal(
      (await respond(orderedConversation, exitId, 'accept')).status,
      409,
    );
    await event(orderedThread, 'stop', {});
    assert.deepEqual(
      (
        await request('open', {
          projectId,
          conversationId: orderedConversation,
          includeHistory: true,
        })
      ).body.approvals,
      [],
    );
    const uncertainConversation = (await request('create', { projectId })).body
      .conversationId;
    const uncertainThread = (
      await request('send', {
        projectId,
        conversationId: uncertainConversation,
        sendId: 'uncertain',
        text: 'first',
      })
    ).body.threadId;
    await event(uncertainThread, 'item/started', {
      item: { ...approvalItem, id: 'uncertain-item' },
    });
    await appendFile(
      path.join(dir, 'events-' + uncertainThread),
      JSON.stringify({
        method: 'item/commandExecution/requestApproval',
        id: 'uncertain',
        params: {
          threadId: uncertainThread,
          turnId: 'turn-first',
          itemId: 'uncertain-item',
        },
      }) + '\n',
    );
    await event(uncertainThread, 'item/started', {
      item: agent('uncertain-ready', ''),
    });
    await waitFor(uncertainConversation, (v) =>
      v.some((x) => x.item.id === 'uncertain-ready'),
    );
    const uncertainId = (
      await request('open', {
        projectId,
        conversationId: uncertainConversation,
        includeHistory: true,
      })
    ).body.approvals[0].approvalId;
    await appendFile(
      path.join(dir, 'events-' + uncertainThread),
      JSON.stringify({
        method: 'close-input',
        marker: {
          method: 'item/started',
          params: {
            threadId: uncertainThread,
            turnId: 'turn-first',
            item: agent('input-closed', ''),
          },
        },
      }) + '\n',
    );
    await waitFor(uncertainConversation, (v) =>
      v.some((x) => x.item.id === 'input-closed'),
    );
    assert.equal(
      (await respond(uncertainConversation, uncertainId, 'accept')).status,
      500,
    );
    assert.equal(
      (await respond(uncertainConversation, uncertainId, 'accept')).status,
      409,
    );
    await event(uncertainThread, 'stop', {});
    await stopped(uncertainThread);
    await assert.rejects(
      readFile(path.join(dir, 'answers-' + uncertainThread)),
      { code: 'ENOENT' },
    );
    await event(thread, 'stop', {});
    await event(otherSent.body.threadId, 'stop', {});
    await Promise.all([
      stopped(thread),
      stopped(otherSent.body.threadId),
      stopped(orderedThread),
    ]);
    await stop();
    const restored = path.join(dir, 'restored');
    await cp(path.join(dir, 'state'), restored, { recursive: true });
    await writeFile(path.join(restored, `${conversationId}.lock`), '');
    await start({ ...options, stateDir: restored });
    const locked = await request('open', {
      projectId,
      conversationId,
      includeHistory: true,
    });
    assert.equal(locked.status, 200);
    assert.equal(
      locked.body.items.find((x: any) => x.item.id === 'old').item.text,
      'x',
    );
    assert.equal(
      (
        await request('send', {
          projectId,
          conversationId,
          sendId: 'after-restore',
          text: 'later',
        })
      ).status,
      409,
    );
  } finally {
    if (server?.listening)
      await new Promise<void>((resolve) => server.close(resolve));
    await rm(dir, { recursive: true, force: true });
  }
});
