import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  readFile,
  writeFile,
  rm,
  symlink,
  cp,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { createInterface } from 'node:readline';
import https from 'node:https';
import { createService } from '../remote-chat/pc/service/server.mjs';

test('保存した会話の再開と送信の重複防止', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'chat-session-'));
  let server;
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
    for (const name of ['root', 'root/one', 'root/two', 'outside'])
      await mkdir(path.join(dir, name));
    await symlink(path.join(dir, 'outside'), path.join(dir, 'root/link'));
    const executable = path.join(dir, 'codex');
    const log = path.join(dir, 'calls');
    await writeFile(
      executable,
      `#!/usr/bin/env node
const fs = require('node:fs');
const readline = require('node:readline');
if (process.argv[2] === '--version') { console.log('codex-cli 0.172.0'); process.exit(); }
let initialized = false;
readline.createInterface({input:process.stdin}).on('line', line => {
 const m = JSON.parse(line), p = m.params;
 if (m.method === 'initialized') { initialized = true; return; }
 fs.appendFileSync(${JSON.stringify(log)}, JSON.stringify(m)+'\\n');
 let ok = true, result = {};
 if (m.method === 'initialize') ok = typeof p.clientInfo?.name === 'string' && typeof p.clientInfo?.version === 'string';
 else if (m.method === 'model/list') {
   const mode = fs.existsSync(${JSON.stringify(path.join(dir, 'mode'))}) ? fs.readFileSync(${JSON.stringify(path.join(dir, 'mode'))}, 'utf8') : 'ok';
   ok = initialized && p.includeHidden === false && (p.cursor === null || typeof p.cursor === 'string');
   if (p.cursor === 'next' && mode === 'failure') { console.log(JSON.stringify({id:m.id,error:{code:-1}})); return; }
   const item = (model, hidden = false) => ({id:'internal-'+model,model,displayName:'Label '+model,hidden,isDefault:false});
   result = p.cursor === null ? {data:[item('alpha'),item('secret',true)],nextCursor:'next'} : {data:[item('beta')],nextCursor:mode === 'repeat' ? 'next' : null};
   if (mode === 'invalid' && p.cursor === 'next') result.data = [{}];
   if (mode === 'bad-data' && p.cursor === 'next') result.data = null;
   if (mode === 'bad-cursor' && p.cursor === 'next') delete result.nextCursor;
 }
 else if (m.method === 'thread/start') { ok = initialized && typeof p.cwd === 'string' && (p.model === null || typeof p.model === 'string'); result = {thread:{id:'thread-1',turns:[]}}; }
 else if (m.method === 'thread/resume') { ok = initialized && p.threadId === 'thread-1' && typeof p.cwd === 'string'; result = {thread:{id:p.threadId,turns:[]}}; }
 else if (m.method === 'thread/read') { console.log(JSON.stringify({id:m.id,error:{code:-32601}})); return; }
 else if (m.method === 'turn/start') { ok = p.threadId === 'thread-1' && Array.isArray(p.input) && p.input.length === 1 && p.input[0].type === 'text' && typeof p.input[0].text === 'string'; result = {turn:{id:'turn-'+p.input[0].text}}; if (p.input[0].text === 'unknown') { process.exit(); return; } }
 else ok = false;
 if (m.method === 'thread/start' && p.cwd.endsWith('/two') && fs.existsSync(${JSON.stringify(path.join(dir, 'hold'))})) {
   fs.writeFileSync(${JSON.stringify(path.join(dir, 'waiting'))}, '');
   const timer = setInterval(() => { if (!fs.existsSync(${JSON.stringify(path.join(dir, 'hold'))})) { clearInterval(timer); console.log(JSON.stringify({id:m.id,result})); } }, 10);
   return;
 }
 console.log(JSON.stringify(ok ? {id:m.id,result} : {id:m.id,error:{code:-32602}}));
 if (m.method === 'turn/start' && ok) console.log(JSON.stringify({method:'turn/completed'}));
});
`,
      { mode: 0o700 },
    );
    const claude = path.join(dir, 'claude');
    const claudeLog = path.join(dir, 'claude-calls');
    await writeFile(
      claude,
      `#!/usr/bin/env node
const fs = require('node:fs');
const readline = require('node:readline');
const args = process.argv.slice(2);
const log = ${JSON.stringify(claudeLog)};
let session = args.includes('--resume') ? args[args.indexOf('--resume') + 1] : 'claude-' + require('node:path').basename(process.cwd());
readline.createInterface({input:process.stdin}).on('line', line => {
 const m = JSON.parse(line);
 if (m.type === 'control_request') {
   const invalid = fs.existsSync(${JSON.stringify(path.join(dir, 'claude-invalid'))});
   const removed = fs.existsSync(${JSON.stringify(path.join(dir, 'claude-removed'))});
   console.log(JSON.stringify({type:'control_response',response:{subtype:'success',request_id:m.request_id,response:{models:invalid ? [{}] : removed ? [{value:'other',displayName:'Other'}] : [{value:'model-a',displayName:'Model A'},{value:'model-b',displayName:'Model B'}]}}}));
 } else if (m.type === 'user') {
   fs.appendFileSync(log, JSON.stringify({args,cwd:process.cwd(),message:m})+'\\n');
   if (fs.existsSync(${JSON.stringify(path.join(dir, 'claude-mismatch'))})) session = 'wrong-session';
   console.log(JSON.stringify({type:'system',subtype:'init',session_id:session}));
   if (fs.existsSync(${JSON.stringify(path.join(dir, 'claude-stubborn'))})) {
     process.on('SIGTERM', () => fs.writeFileSync(${JSON.stringify(path.join(dir, 'claude-signalled'))}, ''));
     console.log('invalid json');
     return;
   }
   console.log(JSON.stringify({type:'stream_event',session_id:session,event:{type:'content_block_delta',delta:{type:'text_delta',text:'途中'}}}));
   const pending = fs.existsSync(${JSON.stringify(path.join(dir, 'claude-approval'))});
   console.log(JSON.stringify({type:'control_request',request_id:'tool-1',request:pending ? {subtype:'can_use_tool',tool_name:'Bash',input:{command:'pwd',cwd:process.cwd()},tool_use_id:'tool'} : {subtype:'can_use_tool',tool_name:'shell',input:{},tool_use_id:'tool'}}));
 } else if (m.type === 'control_response') {
   if (fs.existsSync(${JSON.stringify(path.join(dir, 'claude-fail'))})) { console.log('invalid json'); return; }
   fs.appendFileSync(log, JSON.stringify({reply:m})+'\\n');
   const finish = () => {
   console.log(JSON.stringify({type:'stream_event',session_id:session,event:{type:'content_block_delta',delta:{type:'text_delta',text:'確定'}}}));
   console.log(JSON.stringify({type:'assistant',session_id:session,message:{content:[{type:'text',text:'途中確定'}]}}));
   console.log(JSON.stringify({type:'result',subtype:'success',session_id:session,result:'途中確定'}));
   };
   if (fs.existsSync(${JSON.stringify(path.join(dir, 'claude-hold'))})) {
     fs.writeFileSync(${JSON.stringify(path.join(dir, 'claude-waiting'))}, '');
     const timer = setInterval(() => { if (!fs.existsSync(${JSON.stringify(path.join(dir, 'claude-hold'))})) { clearInterval(timer); finish(); } }, 10);
   } else finish();
 }
});
`,
      { mode: 0o700 },
    );
    const agy = path.join(dir, 'agy');
    const agyLog = path.join(dir, 'agy-calls');
    await writeFile(
      agy,
      `#!/usr/bin/env node
const fs = require('node:fs');
const path = require('node:path');
const readline = require('node:readline');
const dir = ${JSON.stringify(dir)};
const log = ${JSON.stringify(agyLog)};
const cwd = process.cwd();
const session = 'agy-' + path.basename(cwd);
const opts = [{id:'model',category:'model',type:'select',currentValue:'a',options:[{value:'a',name:'Alpha'},{name:'Group',options:[{value:'b',name:'Beta'}]}]}];
const send = v => console.log(JSON.stringify(v));
const update = (id, text) => send({jsonrpc:'2.0',method:'session/update',params:{sessionId:id,update:{sessionUpdate:'agent_message_chunk',content:{type:'text',text}}}});
readline.createInterface({input:process.stdin}).on('line', line => {
 const m = JSON.parse(line); fs.appendFileSync(log, JSON.stringify({cwd,m})+'\\n');
 if (!m.method) {
   const approval = fs.existsSync(path.join(dir,'agy-approval'));
   if (m.id !== (approval ? 'permission-approved' : 'permission') || (approval ? m.result?.outcome?.optionId !== 'allow-once' || m.result?.outcome?.outcome !== 'selected' : m.result?.outcome?.outcome !== 'cancelled')) process.exit(3);
   if (fs.existsSync(path.join(dir,'agy-fail'))) return process.exit(4);
   const finish = () => { update(session, '確定'); send({jsonrpc:'2.0',id:promptId,result:{stopReason:'end_turn'}}); };
   if (fs.existsSync(path.join(dir,'agy-hold'))) {
     const timer = setInterval(() => { if (!fs.existsSync(path.join(dir,'agy-hold'))) { clearInterval(timer); finish(); } }, 10);
   } else finish();
   return;
 }
 let result = {};
 if (m.method === 'initialize') result = {protocolVersion:fs.existsSync(path.join(dir,'agy-bad-init')) ? 2 : 1,agentCapabilities:{loadSession:true,sessionCapabilities:{resume:{},...(fs.existsSync(path.join(dir,'agy-no-close')) ? {} : {close:{}})}}};
 else if (m.method === 'session/new') {
   if (m.params.cwd !== cwd || m.params.mcpServers.length) return process.exit(5);
   result = {sessionId:session,configOptions:opts};
 } else if (m.method === 'session/resume') {
   if (m.params.sessionId !== session || m.params.cwd !== cwd || m.params.mcpServers.length) return process.exit(6);
   if (fs.existsSync(path.join(dir,'agy-bad-resume'))) return send({jsonrpc:'2.0',id:m.id,error:{code:-32000,message:'Unknown session'}});
   update(session, '履歴再生');
 } else if (m.method === 'session/set_config_option') {
   if (m.params.sessionId !== session || m.params.configId !== 'model' || !['a','b'].includes(m.params.value)) return process.exit(7);
   result = {configOptions:[{...opts[0],currentValue:fs.existsSync(path.join(dir,'agy-bad-model')) ? 'wrong' : m.params.value}]};
 } else if (m.method === 'session/close') {
   if (m.params.sessionId !== session) return process.exit(8);
 } else if (m.method === 'session/prompt') {
   if (m.params.sessionId !== session || m.params.prompt.length !== 1 || m.params.prompt[0].type !== 'text') return process.exit(9);
   if (fs.existsSync(path.join(dir,'agy-unknown'))) return process.exit(10);
   promptId = m.id;
   update('other-session', '混入'); update(session, '途中');
   const params = fs.existsSync(path.join(dir,'agy-approval')) ? {sessionId:session,toolCall:{toolCallId:'tool-1',kind:'execute',rawInput:{command:'pwd',cwd}},options:[{kind:'allow_once',optionId:'allow-once'}]} : {sessionId:session};
   const request = () => send({jsonrpc:'2.0',id:fs.existsSync(path.join(dir,'agy-approval')) ? 'permission-approved' : 'permission',method:'session/request_permission',params});
   if (fs.existsSync(path.join(dir,'agy-approval'))) {
     const timer = setInterval(() => { if (fs.existsSync(path.join(dir,'agy-approval-ready'))) { clearInterval(timer); request(); } }, 10);
   } else request();
   return;
 } else return process.exit(11);
 send({jsonrpc:'2.0',id:m.id,result});
});
let promptId;
`,
      { mode: 0o700 },
    );
    const file = (name: string) => readFile(path.join(dir, name));
    const tls = {
      key: await file('server.key'),
      cert: await file('server.crt'),
      ca: await file('ca.crt'),
    };
    const clientKey = await file('client.key'),
      clientCert = await file('client.crt');
    const token = 'a'.repeat(32);
    const projects = {
      'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'one' },
      'demo-image-generator': {
        root: path.join(dir, 'root'),
        folder: 'two',
      },
    };
    const options = {
      tls,
      token,
      projects,
      command: executable,
      claudeCommand: undefined as string | undefined,
      antigravityCommand: undefined as string | undefined,
      allowedAddresses: ['127.0.0.1'],
      stateDir: undefined as string | undefined,
    };
    let port = 0;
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
    const send = (
      route: string,
      body: object,
      auth = `Bearer ${token}`,
      signal?: AbortSignal,
    ) =>
      new Promise<{ status: number; body: any }>((resolve, reject) => {
        const req = https.request(
          {
            host: '127.0.0.1',
            port,
            path: route.startsWith('/') ? route : `/v1/sessions/${route}`,
            method: 'POST',
            ca: tls.ca,
            servername: 'server',
            key: clientKey,
            cert: clientCert,
            signal,
            headers: { authorization: auth },
          },
          (res) => {
            let data = '';
            res.on('data', (chunk) => {
              data += chunk;
            });
            res.on('end', () =>
              resolve({ status: res.statusCode!, body: JSON.parse(data) }),
            );
          },
        );
        req.on('error', reject);
        req.end(JSON.stringify(body));
      });
    const sessionRoutes = JSON.parse(
      await readFile(
        new URL(
          '../remote-chat/ios-client/assets/session_requests.json',
          import.meta.url,
        ),
        'utf8',
      ),
    );
    await start();
    for (const project of ['issue-desk-intake', 'demo-image-generator']) {
      const createdSession = await send(sessionRoutes.create, {
        projectId: project,
        providerId: 'codex',
        modelId: 'beta',
      });
      assert.equal(createdSession.status, 200);
      const message = {
        projectId: project,
        conversationId: createdSession.body.conversationId,
        sendId: 'asset-first',
        text: '画像を作成',
      };
      const firstSend = await send(sessionRoutes.send, message);
      const retry = await send(sessionRoutes.send, message);
      const secondSend = await send(sessionRoutes.send, {
        ...message,
        sendId: 'asset-second',
        text: '続き',
      });
      assert.equal(firstSend.status, 200);
      assert.equal(retry.status, 200);
      assert.deepEqual(retry.body, firstSend.body);
      assert.equal(secondSend.status, 200);
    }
    const assetCalls = (await file('calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    const starts = assetCalls.filter((call) => call.method === 'thread/start');
    assert.deepEqual(
      starts.map((call) => [path.basename(call.params.cwd), call.params.model]),
      [
        ['one', 'beta'],
        ['two', 'beta'],
      ],
    );
    const turns = assetCalls.filter((call) => call.method === 'turn/start');
    assert.deepEqual(
      turns.map((call) => call.params.input[0].text),
      ['画像を作成', '続き', '画像を作成', '続き'],
    );
    await writeFile(log, '');
    await stop();
    const projectId = 'issue-desk-intake';
    const catalogRequest = JSON.parse(
      await readFile(
        new URL(
          '../remote-chat/ios-client/assets/catalog_request.json',
          import.meta.url,
        ),
        'utf8',
      ),
    );
    const catalogCall = (auth?: string) =>
      send(catalogRequest.path, catalogRequest.body, auth);
    await start();
    assert.equal((await catalogCall('Bearer wrong')).status, 403);
    const catalog = await catalogCall();
    assert.deepEqual(catalog.body, {
      projects: [
        { id: 'issue-desk-intake' },
        { id: 'demo-image-generator' },
      ],
      providers: [
        {
          id: 'codex',
          models: [
            { id: 'alpha', label: 'Label alpha' },
            { id: 'beta', label: 'Label beta' },
          ],
        },
      ],
    });
    assert.equal(catalog.status, 200);
    assert.equal((await send(catalogRequest.path, { projectId })).status, 400);
    for (const mode of [
      'repeat',
      'invalid',
      'bad-data',
      'bad-cursor',
      'failure',
    ]) {
      await writeFile(path.join(dir, 'mode'), mode);
      assert.equal((await catalogCall()).status, 500);
      assert.equal(
        (
          await send('create', {
            projectId,
            providerId: 'codex',
            modelId: 'alpha',
          })
        ).status,
        500,
      );
    }
    await rm(path.join(dir, 'mode'));
    for (const selection of [
      { providerId: 'codex' },
      { modelId: 'alpha' },
      { providerId: 'other', modelId: 'alpha' },
      { providerId: 'codex', modelId: 'secret' },
      { providerId: 'codex', modelId: 'missing' },
    ])
      assert.equal(
        (await send('create', { projectId, ...selection })).status,
        400,
      );
    const selected = await send('create', {
      projectId,
      providerId: 'codex',
      modelId: 'beta',
    });
    assert.equal(selected.status, 200);
    const chosen = { projectId, conversationId: selected.body.conversationId };
    assert.equal(
      (await send('send', { ...chosen, sendId: 'one', text: 'chosen' })).status,
      200,
    );
    await stop();
    await start();
    assert.equal(
      (await send('send', { ...chosen, sendId: 'two', text: 'again' })).status,
      200,
    );
    const selectionCalls = (await file('calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.equal(
      selectionCalls.find((call) => call.method === 'thread/start').params
        .model,
      'beta',
    );
    assert.equal(
      selectionCalls.find((call) => call.method === 'thread/resume').params
        .model,
      'beta',
    );
    await writeFile(log, '');
    const created = await send('create', { projectId });
    assert.equal(created.status, 200);
    const conversationId = created.body.conversationId;
    await stop();
    const script = path.join(dir, 'service.mjs');
    await writeFile(
      script,
      `
import { readFile } from 'node:fs/promises';
import { createService } from ${JSON.stringify(new URL('../remote-chat/pc/service/server.mjs', import.meta.url).href)};
const dir = ${JSON.stringify(dir)};
const tls = Object.fromEntries(await Promise.all(['key','cert','ca'].map(async key => [key, await readFile(dir + '/' + (key === 'ca' ? 'ca.crt' : 'server.' + (key === 'key' ? 'key' : 'crt')))])));
const server = await createService({tls, token:${JSON.stringify(token)}, projects:${JSON.stringify(projects)}, command:${JSON.stringify(executable)}, allowedAddresses:['127.0.0.1']});
server.listen(0, '127.0.0.1', () => console.log(server.address().port));
`,
    );
    const child = spawn(process.execPath, [script], {
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const lines = createInterface({ input: child.stdout });
    try {
      const [value] = await once(lines, 'line');
      port = Number(value);
      assert.deepEqual(
        (await send('open', { projectId, conversationId })).body,
        { conversationId, threadId: null },
      );
    } finally {
      lines.close();
      child.kill();
      await once(child, 'exit');
    }
    await start();
    assert.deepEqual((await send('open', { projectId, conversationId })).body, {
      conversationId,
      threadId: null,
    });
    assert.equal((await send('create', { projectId: 'unknown' })).status, 400);
    assert.equal(
      (
        await send('open', {
          projectId: 'demo-image-generator',
          conversationId,
        })
      ).status,
      404,
    );
    assert.equal(
      (await send('open', { projectId, conversationId }, 'Bearer wrong'))
        .status,
      403,
    );
    // Simulate a record saved before model selection was introduced.
    const legacyPath = path.join(
      dir,
      'root',
      '.remote-chat-sessions',
      `${conversationId}.json`,
    );
    const legacy = JSON.parse((await readFile(legacyPath)).toString());
    delete legacy.modelId;
    delete legacy.providerId;
    await writeFile(legacyPath, JSON.stringify(legacy));
    const backup = path.join(dir, 'backup');
    await cp(path.join(dir, 'root', '.remote-chat-sessions'), backup, {
      recursive: true,
    });
    const first = { projectId, conversationId, sendId: 's1', text: 'first' };
    const duplicate = await Promise.all([
      send('send', first),
      send('send', first),
    ]);
    assert.deepEqual(
      duplicate.map((response) => response.body.turnId),
      ['turn-first', 'turn-first'],
    );
    assert.equal(duplicate[0].body.threadId, 'thread-1');
    assert.equal(
      (await send('send', { ...first, text: 'different' })).status,
      409,
    );
    await stop();
    const resumedChild = spawn(process.execPath, [script], {
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const resumedLines = createInterface({ input: resumedChild.stdout });
    try {
      const [value] = await once(resumedLines, 'line');
      port = Number(value);
      assert.equal(
        (await send('open', { projectId, conversationId })).body.threadId,
        'thread-1',
      );
      assert.equal(
        (await send('send', { ...first, sendId: 's2', text: 'second' })).body
          .threadId,
        'thread-1',
      );
    } finally {
      resumedLines.close();
      resumedChild.kill();
      await once(resumedChild, 'exit');
    }
    await start();
    assert.equal(
      (await send('open', { projectId, conversationId })).body.threadId,
      'thread-1',
    );
    const unknown = { ...first, sendId: 's3', text: 'unknown' };
    assert.equal((await send('send', unknown)).status, 500);
    await stop();
    await start();
    assert.equal((await send('send', unknown)).status, 409);
    const calls = (await file('calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.equal(
      calls.find((call) => call.method === 'thread/start').params.model,
      null,
    );
    assert.equal(
      calls.find((call) => call.method === 'thread/resume').params.model,
      null,
    );
    assert.equal(
      calls.filter((call) => call.method === 'turn/start').length,
      3,
    );
    assert.equal(
      calls.filter((call) => call.method === 'thread/start').length,
      1,
    );
    assert.equal(
      calls.filter((call) => call.method === 'thread/resume').length,
      2,
    );
    assert.equal(
      calls.filter((call) => call.method === 'thread/read').length,
      0,
    );
    const otherProject = 'demo-image-generator';
    const other = await send('create', { projectId: otherProject });
    await writeFile(path.join(dir, 'hold'), '');
    const blocked = send(
      'send',
      {
        projectId: otherProject,
        conversationId: other.body.conversationId,
        sendId: 'blocked',
        text: 'blocked',
      },
      `Bearer ${token}`,
      AbortSignal.timeout(10000),
    );
    // Observe an early rejection while the independent request is in progress.
    blocked.catch(() => {});
    try {
      const deadline = Date.now() + 5000;
      for (;;) {
        try {
          await readFile(path.join(dir, 'waiting'));
          break;
        } catch (error: any) {
          if (error.code !== 'ENOENT') throw error;
          if (Date.now() >= deadline)
            throw new Error('CLI did not enter waiting state');
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
      }
      assert.equal(
        (
          await send(
            'send',
            {
              ...first,
              sendId: 'independent',
              text: 'independent',
            },
            `Bearer ${token}`,
            AbortSignal.timeout(5000),
          )
        ).status,
        200,
      );
    } finally {
      await rm(path.join(dir, 'hold'), { force: true });
      assert.equal((await blocked).status, 200);
    }
    const callsBeforeRestore = (await file('calls')).toString();
    await stop();
    const restored = path.join(dir, 'restored');
    await cp(backup, restored, {
      recursive: true,
    });
    // Apply the documented restore procedure before opening the service.
    execFileSync(
      'sh',
      [
        '-c',
        'for file in "$STATE_DIR"/*.json; do [ -f "$file" ] || continue; touch "${file%.json}.lock"; done',
      ],
      { env: { ...process.env, STATE_DIR: restored } },
    );
    await start({ ...options, stateDir: restored });
    assert.equal(
      (await send('open', { projectId, conversationId })).body.threadId,
      null,
    );
    assert.equal((await send('send', first)).status, 409);
    assert.equal((await file('calls')).toString(), callsBeforeRestore);
    await stop();
    await start({
      ...options,
      projects: {
        ...projects,
        'issue-desk-intake': { root: path.join(dir, 'root'), folder: 'link' },
      },
    });
    assert.equal(
      (await send('open', { projectId, conversationId })).status,
      400,
    );
    await stop();
    await start({ ...options, claudeCommand: claude });
    const claudeCatalog = await catalogCall();
    assert.deepEqual(claudeCatalog.body.providers[1], {
      id: 'claude',
      models: [
        { id: 'model-a', label: 'Model A' },
        { id: 'model-b', label: 'Model B' },
      ],
    });
    assert.equal((await catalogCall('Bearer wrong')).status, 403);
    assert.equal(
      (
        await send('create', {
          projectId,
          providerId: 'claude',
          modelId: 'missing',
        })
      ).status,
      400,
    );
    await writeFile(path.join(dir, 'claude-approval'), '');
    const c = await send('create', {
      projectId,
      providerId: 'claude',
      modelId: 'model-a',
    });
    const selectedClaude = { projectId, conversationId: c.body.conversationId };
    const startedClaude = await send('send', {
      ...selectedClaude,
      sendId: 'approval',
      text: '確認',
    });
    assert.equal(startedClaude.status, 200);
    let pendingClaude: any;
    for (const deadline = Date.now() + 15000; ; ) {
      pendingClaude = (
        await send('open', { ...selectedClaude, includeHistory: true })
      ).body.approvals[0];
      if (pendingClaude) break;
      if (Date.now() >= deadline)
        throw new Error('Claude approval not visible');
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    assert.deepEqual(pendingClaude.decisions, ['decline', 'cancel']);
    assert.equal(pendingClaude.command, 'pwd');
    assert.equal(
      (
        await send('approval/respond', {
          ...selectedClaude,
          approvalId: pendingClaude.approvalId,
          decision: 'accept',
        })
      ).status,
      409,
    );
    assert.equal(
      (
        await send('approval/respond', {
          ...selectedClaude,
          approvalId: pendingClaude.approvalId,
          decision: 'decline',
        })
      ).status,
      200,
    );
    assert.equal(
      (
        await send('approval/respond', {
          ...selectedClaude,
          approvalId: pendingClaude.approvalId,
          decision: 'decline',
        })
      ).status,
      409,
    );
    await rm(path.join(dir, 'claude-approval'));
    for (const [project, model] of [
      ['issue-desk-intake', 'model-a'],
      ['demo-image-generator', 'model-b'],
    ]) {
      const created = await send('create', {
        projectId: project,
        providerId: 'claude',
        modelId: model,
      });
      assert.equal(created.status, 200);
      const selected = {
        projectId: project,
        conversationId: created.body.conversationId,
      };
      assert.equal(
        (
          await send('open', {
            ...selected,
            projectId:
              project === 'issue-desk-intake'
                ? 'demo-image-generator'
                : 'issue-desk-intake',
          })
        ).status,
        404,
      );
      const firstMessage = {
        ...selected,
        sendId: 'one',
        text: '原文 "一"\n改行',
      };
      await writeFile(path.join(dir, 'claude-hold'), '');
      const pending = send(
        'send',
        firstMessage,
        `Bearer ${token}`,
        AbortSignal.timeout(10000),
      );
      const started = await pending;
      assert.equal(started.status, 200);
      try {
        const deadline = Date.now() + 5000;
        for (;;) {
          const progress = await send('open', {
            ...selected,
            includeHistory: true,
          });
          if (progress.body.items?.[0]?.item.text === '途中') break;
          if (Date.now() >= deadline)
            throw new Error('Claude progress not visible');
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
        if (project === 'issue-desk-intake')
          await new Promise((resolve) => setTimeout(resolve, 10500));
      } finally {
        await rm(path.join(dir, 'claude-hold'), { force: true });
      }
      const firstResult = await pending;
      assert.equal(firstResult.status, 200);
      assert.deepEqual(
        (await send('send', firstMessage)).body,
        firstResult.body,
      );
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for session state');
        const history = await send('open', {
          ...selected,
          includeHistory: true,
        });
        if (history.body.items?.[0]?.completed) break;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      await stop();
      await start({ ...options, claudeCommand: claude });
      const secondResult = await send('send', {
        ...selected,
        sendId: 'two',
        text: '原文 二',
      });
      assert.equal(secondResult.status, 200);
      assert.equal(secondResult.body.threadId, firstResult.body.threadId);
      let opened;
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for session state');
        opened = await send('open', { ...selected, includeHistory: true });
        if (opened.body.items?.[1]?.completed) break;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      assert.deepEqual(
        opened.body.items.map((entry: any) => entry.item.text),
        ['途中確定', '途中確定'],
      );
      assert.ok(opened.body.items.every((entry: any) => entry.completed));
      const sendWhenAvailable = async (sendId: string, text: string) => {
        for (const deadline = Date.now() + 15000; ; ) {
          if (Date.now() >= deadline)
            throw new Error('Timed out waiting for session state');
          const result = await send('send', { ...selected, sendId, text });
          if (result.status !== 409) return result;
          await new Promise((resolve) => setTimeout(resolve, 20));
        }
      };
      await writeFile(path.join(dir, 'claude-stubborn'), '');
      assert.equal(
        (await sendWhenAvailable('stubborn', 'hold process')).status,
        200,
      );
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for session state');
        try {
          await file('claude-signalled');
          break;
        } catch (error: any) {
          if (error.code !== 'ENOENT') throw error;
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
      }
      assert.equal(
        (
          await send('send', {
            ...selected,
            sendId: 'overlap',
            text: 'must wait',
          })
        ).status,
        409,
      );
      await rm(path.join(dir, 'claude-stubborn'));
      await rm(path.join(dir, 'claude-signalled'));
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for session state');
        const retry = await send('send', {
          ...selected,
          sendId: 'overlap',
          text: 'must wait',
        });
        if (retry.status === 200) break;
        assert.equal(retry.status, 409);
        await new Promise((resolve) => setTimeout(resolve, 20));
      }
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for session state');
        const history = await send('open', {
          ...selected,
          includeHistory: true,
        });
        if (
          history.body.items?.some(
            (entry: any) =>
              entry.completed &&
              entry.turnId !== firstResult.body.turnId &&
              entry.turnId !== secondResult.body.turnId,
          )
        )
          break;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      await writeFile(path.join(dir, 'claude-fail'), '');
      const failedMessage = {
        ...selected,
        sendId: 'failed',
        text: '失敗する原文',
      };
      const failedStart = await sendWhenAvailable('failed', failedMessage.text);
      assert.equal(failedStart.status, 200);
      for (const deadline = Date.now() + 15000; ; ) {
        if (Date.now() >= deadline)
          throw new Error('Timed out waiting for failure');
        const history = await send('open', {
          ...selected,
          includeHistory: true,
        });
        const failed = history.body.items?.find(
          (entry: any) => entry.turnId === failedStart.body.turnId,
        );
        if (failed?.failed) {
          assert.equal(failed.completed, true);
          assert.equal(failed.item.text, '途中\n\n応答の取得に失敗しました。');
          break;
        }
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      const beforeRetry = (await file('claude-calls')).toString();
      assert.deepEqual(
        (await send('send', failedMessage)).body,
        failedStart.body,
      );
      assert.equal((await file('claude-calls')).toString(), beforeRetry);
      await rm(path.join(dir, 'claude-fail'));
      await writeFile(path.join(dir, 'claude-removed'), '');
      const beforeRemoved = (await file('claude-calls')).toString();
      assert.equal(
        (await sendWhenAvailable('removed', 'not delivered')).status,
        500,
      );
      assert.equal((await file('claude-calls')).toString(), beforeRemoved);
      await rm(path.join(dir, 'claude-removed'));
      await writeFile(path.join(dir, 'claude-mismatch'), '');
      const mismatch = { ...selected, sendId: 'mismatch', text: '不一致' };
      assert.equal((await send('send', mismatch)).status, 500);
      assert.equal((await send('send', mismatch)).status, 409);
      await rm(path.join(dir, 'claude-mismatch'));
      assert.equal(
        (await send('open', selected)).body.threadId,
        firstResult.body.threadId,
      );
    }
    const claudeCalls = (await file('claude-calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    const inputs = claudeCalls.filter((call) => call.message);
    assert.equal(inputs.length, 13);
    const successfulInputs = inputs.filter((call) =>
      ['原文 "一"\n改行', '原文 二'].includes(
        call.message.message.content[0].text,
      ),
    );
    assert.deepEqual(
      successfulInputs.map((call) => call.message.message.content[0].text),
      ['原文 "一"\n改行', '原文 二', '原文 "一"\n改行', '原文 二'],
    );
    assert.deepEqual(
      successfulInputs.map(
        (call) => call.args[call.args.indexOf('--model') + 1],
      ),
      ['model-a', 'model-a', 'model-b', 'model-b'],
    );
    assert.deepEqual(
      successfulInputs.map((call) => call.args.includes('--resume')),
      [false, true, false, true],
    );
    assert.ok(
      claudeCalls
        .filter((call) => call.reply)
        .every(
          (call) =>
            call.reply.response.request_id === 'tool-1' &&
            call.reply.response.response.behavior === 'deny',
        ),
    );
    await writeFile(path.join(dir, 'claude-invalid'), '');
    assert.deepEqual(
      (await catalogCall()).body.providers.map((provider: any) => provider.id),
      ['codex'],
    );
    await rm(path.join(dir, 'claude-invalid'));
    await stop();
    await start({
      ...options,
      claudeCommand: path.join(dir, 'missing-claude'),
    });
    assert.deepEqual(
      (await catalogCall()).body.providers.map((provider: any) => provider.id),
      ['codex'],
    );
    await stop();
    await start({ ...options, antigravityCommand: agy });
    await writeFile(path.join(dir, 'agy-approval'), '');
    const approvalCreated = await send('create', {
      projectId,
      providerId: 'antigravity',
      modelId: 'a',
    });
    assert.equal(approvalCreated.status, 200);
    const approvalConversation = {
      projectId,
      conversationId: approvalCreated.body.conversationId,
    };
    const approvalTurn = await send('send', {
      ...approvalConversation,
      sendId: 'approval-flow',
      text: '確認',
    });
    assert.equal(approvalTurn.status, 200);
    await writeFile(path.join(dir, 'agy-approval-ready'), '');
    let pendingApproval: any;
    for (const deadline = Date.now() + 15000; ; ) {
      const opened = await send('open', {
        ...approvalConversation,
        includeHistory: true,
      });
      pendingApproval = opened.body.approvals[0];
      if (pendingApproval) break;
      if (Date.now() >= deadline) throw new Error('ACP approval not visible');
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    assert.equal(pendingApproval.command, 'pwd');
    assert.equal(pendingApproval.cwd, path.join(dir, 'root/one'));
    assert.equal(pendingApproval.threadId, approvalTurn.body.threadId);
    assert.equal(pendingApproval.turnId, approvalTurn.body.turnId);
    assert.equal(pendingApproval.itemId, 'tool-1');
    assert.equal(
      (
        await send(
          'approval/respond',
          {
            ...approvalConversation,
            approvalId: pendingApproval.approvalId,
            decision: 'accept',
          },
          'Bearer wrong',
        )
      ).status,
      403,
    );
    assert.equal(
      (
        await send('approval/respond', {
          ...approvalConversation,
          projectId: 'demo-image-generator',
          approvalId: pendingApproval.approvalId,
          decision: 'accept',
        })
      ).status,
      404,
    );
    assert.equal(
      (
        await send('approval/respond', {
          ...approvalConversation,
          approvalId: pendingApproval.approvalId,
          decision: 'accept',
        })
      ).status,
      200,
    );
    assert.equal(
      (
        await send('approval/respond', {
          ...approvalConversation,
          approvalId: pendingApproval.approvalId,
          decision: 'accept',
        })
      ).status,
      409,
    );
    for (const deadline = Date.now() + 15000; ; ) {
      const opened = await send('open', {
        ...approvalConversation,
        includeHistory: true,
      });
      if (
        opened.body.items?.some(
          (item: any) =>
            item.turnId === approvalTurn.body.turnId && item.completed,
        )
      )
        break;
      if (Date.now() >= deadline)
        throw new Error('ACP approval turn not completed');
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    await rm(path.join(dir, 'agy-approval'));
    await rm(path.join(dir, 'agy-approval-ready'));
    assert.equal((await catalogCall('Bearer wrong')).status, 403);
    const agyCatalog = await catalogCall();
    assert.deepEqual(
      agyCatalog.body.providers.find((p: any) => p.id === 'antigravity'),
      {
        id: 'antigravity',
        models: [
          { id: 'a', label: 'Alpha' },
          { id: 'b', label: 'Beta' },
        ],
      },
    );
    assert.equal(
      (
        await send('create', {
          projectId: 'unknown',
          providerId: 'antigravity',
          modelId: 'a',
        })
      ).status,
      400,
    );
    assert.equal(
      (
        await send('create', {
          projectId,
          providerId: 'antigravity',
          modelId: 'missing',
        })
      ).status,
      400,
    );
    assert.equal(
      (
        await send('open', {
          projectId,
          conversationId: '00000000-0000-0000-0000-000000000000',
        })
      ).status,
      404,
    );
    for (const [project, model] of [
      ['issue-desk-intake', 'a'],
      ['demo-image-generator', 'b'],
    ]) {
      const created = await send('create', {
        projectId: project,
        providerId: 'antigravity',
        modelId: model,
      });
      assert.equal(created.status, 200);
      const selected = {
        projectId: project,
        conversationId: created.body.conversationId,
      };
      const waitTurn = async (turnId: string) => {
        for (const deadline = Date.now() + 15000; ; ) {
          const history = await send('open', {
            ...selected,
            includeHistory: true,
          });
          const entry = history.body.items?.find(
            (item: any) => item.turnId === turnId,
          );
          if (entry?.completed) return entry;
          if (Date.now() >= deadline)
            throw new Error('ACP completion not visible');
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
      };
      const sendAvailable = async (message: object) => {
        for (const deadline = Date.now() + 15000; ; ) {
          const result = await send('send', message);
          if (result.status !== 409) return result;
          if (Date.now() >= deadline)
            throw new Error('ACP session remains busy');
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
      };
      const first = { ...selected, sendId: 'first', text: '原文 "一"\n改行' };
      await writeFile(path.join(dir, 'agy-hold'), '');
      const pending = send('send', first);
      const initial = await pending;
      assert.equal(initial.status, 200);
      try {
        for (const deadline = Date.now() + 15000; ; ) {
          const opened = await send('open', {
            ...selected,
            includeHistory: true,
          });
          if (opened.body.items?.[0]?.item.text === '途中') {
            assert.equal(
              (await send('send', { ...first, sendId: 'overlap' })).status,
              409,
            );
            break;
          }
          if (Date.now() >= deadline)
            throw new Error('ACP progress not visible');
          await new Promise((resolve) => setTimeout(resolve, 10));
        }
      } finally {
        await rm(path.join(dir, 'agy-hold'), { force: true });
      }
      await waitTurn(initial.body.turnId);
      assert.deepEqual((await send('send', first)).body, initial.body);
      const second = await sendAvailable({
        ...selected,
        sendId: 'second',
        text: '続き',
      });
      assert.equal(second.status, 200);
      assert.equal(second.body.threadId, initial.body.threadId);
      await waitTurn(second.body.turnId);
      await stop();
      await start({ ...options, antigravityCommand: agy });
      const third = await sendAvailable({
        ...selected,
        sendId: 'third',
        text: '再開',
      });
      assert.equal(third.status, 200);
      assert.equal(third.body.threadId, initial.body.threadId);
      await waitTurn(third.body.turnId);
      const history = await send('open', { ...selected, includeHistory: true });
      assert.deepEqual(
        history.body.items.map((e: any) => e.item.text),
        ['途中確定', '途中確定', '途中確定'],
      );
      assert.ok(history.body.items.every((e: any) => e.completed));
      assert.deepEqual(history.body.approvals, []);
      await writeFile(path.join(dir, 'agy-bad-resume'), '');
      const badResume = { ...selected, sendId: 'bad-resume', text: '再開不能' };
      assert.equal((await sendAvailable(badResume)).status, 500);
      assert.equal((await send('send', badResume)).status, 409);
      await rm(path.join(dir, 'agy-bad-resume'));
      await writeFile(path.join(dir, 'agy-bad-model'), '');
      assert.equal(
        (
          await sendAvailable({
            ...selected,
            sendId: 'bad-model',
            text: 'モデル不一致',
          })
        ).status,
        500,
      );
      await rm(path.join(dir, 'agy-bad-model'));
      await writeFile(path.join(dir, 'agy-fail'), '');
      const failed = { ...selected, sendId: 'failed', text: '異常終了' };
      const failedStart = await sendAvailable(failed);
      assert.equal(failedStart.status, 200);
      await waitTurn(failedStart.body.turnId);
      assert.deepEqual((await send('send', failed)).body, failedStart.body);
      const failedHistory = await send('open', {
        ...selected,
        includeHistory: true,
      });
      assert.equal(failedHistory.body.items.at(-1).failed, true);
      assert.match(failedHistory.body.items.at(-1).item.text, /途中/);
      await rm(path.join(dir, 'agy-fail'));
      await writeFile(path.join(dir, 'agy-unknown'), '');
      const unknown = { ...selected, sendId: 'unknown', text: '送達不明' };
      const unknownStart = await sendAvailable(unknown);
      assert.equal(unknownStart.status, 200);
      assert.equal((await waitTurn(unknownStart.body.turnId)).failed, true);
      assert.deepEqual((await send('send', unknown)).body, unknownStart.body);
      await rm(path.join(dir, 'agy-unknown'));
    }
    const agyCalls = (await file('agy-calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.deepEqual(
      agyCalls
        .filter((call: any) => call.m.id === 'permission-approved')
        .map((call: any) => call.m.result),
      [{ outcome: { outcome: 'selected', optionId: 'allow-once' } }],
    );
    const prompts = agyCalls.filter(
      (call: any) => call.m.method === 'session/prompt',
    );
    assert.deepEqual(
      prompts
        .filter((call: any) =>
          ['原文 "一"\n改行', '続き', '再開'].includes(
            call.m.params.prompt[0].text,
          ),
        )
        .map((call: any) => call.m.params.prompt[0].text),
      ['原文 "一"\n改行', '続き', '再開', '原文 "一"\n改行', '続き', '再開'],
    );
    assert.equal(
      prompts.filter((call: any) => call.m.params.prompt[0].text === '送達不明')
        .length,
      2,
    );
    assert.ok(agyCalls.some((call: any) => call.m.method === 'session/close'));
    assert.ok(
      agyCalls
        .filter((call: any) => call.m.method === 'session/close')
        .every(
          (call: any) =>
            call.m.params.sessionId === 'agy-' + path.basename(call.cwd),
        ),
    );
    assert.ok(
      agyCalls
        .filter((call: any) => call.m.id === 'permission')
        .every((call: any) => call.m.result?.outcome?.outcome === 'cancelled'),
    );
    assert.equal(
      prompts.some((call: any) =>
        ['再開不能', 'モデル不一致'].includes(call.m.params.prompt[0].text),
      ),
      false,
    );
    const closesBefore = agyCalls.filter(
      (call: any) => call.m.method === 'session/close',
    ).length;
    await writeFile(path.join(dir, 'agy-no-close'), '');
    assert.ok(
      (await catalogCall()).body.providers.some(
        (p: any) => p.id === 'antigravity',
      ),
    );
    const noCloseCalls = (await file('agy-calls'))
      .toString()
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.equal(
      noCloseCalls.filter((call: any) => call.m.method === 'session/close')
        .length,
      closesBefore,
    );
    await rm(path.join(dir, 'agy-no-close'));
    await writeFile(path.join(dir, 'agy-bad-init'), '');
    assert.deepEqual(
      (await catalogCall()).body.providers.map((p: any) => p.id),
      ['codex'],
    );
    await rm(path.join(dir, 'agy-bad-init'));
    await stop();
    await start({
      ...options,
      antigravityCommand: path.join(dir, 'missing-agy'),
    });
    assert.deepEqual(
      (await catalogCall()).body.providers.map((p: any) => p.id),
      ['codex'],
    );
  } finally {
    if (server?.listening)
      await new Promise<void>((resolve) => server.close(resolve));
    await rm(dir, { recursive: true, force: true });
  }
});
