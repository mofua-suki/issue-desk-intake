import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { randomUUID } from 'node:crypto';
import { Manager } from '../remote-chat/pc/session/manager.mjs';
import { claudeTurn } from '../remote-chat/pc/claude/session.mjs';
import { ClaudeApprovals } from '../remote-chat/pc/claude/approval.mjs';

test('Claude の保留要求は同じ会話で拒否または中断だけを一度返す', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'claude-approval-'));
  const log = path.join(dir, 'log');
  const cli = path.join(dir, 'cli');
  await writeFile(
    cli,
    `#!/usr/bin/env node
const fs=require('node:fs');
const rl=require('node:readline').createInterface({input:process.stdin});
const out=m=>console.log(JSON.stringify(m));
rl.on('line',line=>{const m=JSON.parse(line); fs.appendFileSync(${JSON.stringify(log)},line+'\\n');
if(m.type==='control_request') { out({type:'control_request',request_id:'early',request:{subtype:'can_use_tool'}}); out({type:'control_response',response:{subtype:'success',request_id:m.request_id,response:{models:[{value:'m',displayName:'M'}]}}}); }
if(m.type==='user') { out({type:'system',session_id:'session'}); out({type:'control_request',request_id:'unknown',request:{subtype:'can_use_tool',tool_name:'Bash',input:{command:'secret',cwd:process.cwd()},tool_use_id:'bad'}}); const request={type:'control_request',request_id:'original',request:{subtype:'can_use_tool',tool_name:'Bash',input:{command:'pwd',cwd:process.cwd()},tool_use_id:'item'}}; out(request); out(request); }
if(m.type==='control_response' && m.response.request_id==='original') { out({type:'assistant',session_id:'session',message:{content:[{type:'text',text:'done'}]}}); out({type:'result',session_id:'session',subtype:'success'}); }
});

`,
    { mode: 0o700 },
  );
  try {
    const manager = new Manager(path.join(dir, 'state'), '', cli);
    const ids = [];
    for (const decision of ['decline', 'cancel', 'expire']) {
      const id = randomUUID();
      ids.push(id);
      await manager.store.write({
        id,
        projectId: 'project',
        cwd: dir,
        threadId: null,
        modelId: 'm',
        providerId: 'claude',
        sends: {},
      });
      const started = await manager.send('project', dir, id, 'send', 'hello');
      assert.equal(started.status, 200);
      let approval;
      for (let i = 0; i < 500; i++) {
        approval = (await manager.open('project', dir, id, true)).approvals[0];
        if (approval) break;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      assert.ok(approval);
      assert.equal(approval.command, 'pwd');
      assert.equal(approval.cwd, dir);
      assert.equal(approval.threadId, started.body.threadId);
      assert.equal(approval.turnId, started.body.turnId);
      assert.deepEqual(approval.decisions, ['decline', 'cancel']);
      assert.equal(
        (await manager.respond('other', dir, id, approval.approvalId, decision))
          .status,
        404,
      );
      const other = randomUUID();
      await manager.store.write({
        id: other,
        projectId: 'project',
        cwd: dir,
        threadId: 'session',
        modelId: 'm',
        providerId: 'claude',
        sends: {},
      });
      assert.equal(
        (
          await manager.respond(
            'project',
            dir,
            other,
            approval.approvalId,
            decision,
          )
        ).status,
        409,
      );
      assert.equal(
        (
          await manager.respond(
            'project',
            path.join(dir, 'other'),
            id,
            approval.approvalId,
            decision,
          )
        ).status,
        404,
      );
      assert.equal(
        (
          await manager.respond(
            'project',
            dir,
            id,
            approval.approvalId,
            'accept',
          )
        ).status,
        409,
      );
      if (decision === 'expire') {
        const now = Date.now();
        const clock = t.mock.method(Date, 'now', () => now + 300001);
        assert.deepEqual(
          (await manager.open('project', dir, id, true)).approvals,
          [],
        );
        assert.equal(
          (
            await manager.respond(
              'project',
              dir,
              id,
              approval.approvalId,
              'decline',
            )
          ).status,
          409,
        );
        clock.mock.restore();
        continue;
      }
      assert.equal(
        (
          await manager.respond(
            'project',
            dir,
            id,
            approval.approvalId,
            decision,
          )
        ).status,
        200,
      );
      assert.equal(
        (
          await manager.respond(
            'project',
            dir,
            id,
            approval.approvalId,
            decision,
          )
        ).status,
        409,
      );
    }
    let replies;
    for (let i = 0; i < 500; i++) {
      replies = (await readFile(log, 'utf8'))
        .trim()
        .split('\n')
        .map((line) => JSON.parse(line))
        .filter((m) => m.type === 'control_response');
      if (replies.length === 9) break;
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
    for (const id of ['early', 'unknown', 'original']) {
      const matching = replies.filter((m) => m.response.request_id === id);
      assert.equal(matching.length, 3);
      assert.ok(matching.every((m) => m.response.response.behavior === 'deny'));
    }
    for (const id of ids) {
      let record;
      for (let i = 0; i < 500; i++) {
        record = await manager.store.read(id);
        if (record.items?.[0]?.completed) break;
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      assert.equal(record.items[0].item.text, 'done');
      assert.equal(record.items[0].failed, undefined);
      assert.equal(record.items[0].completed, true);
    }
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('Claude のターン完了後の要求には応答しない', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'claude-completed-'));
  const log = path.join(dir, 'log');
  const cli = path.join(dir, 'cli');
  await writeFile(
    cli,
    `#!/usr/bin/env node
const fs=require('node:fs');
const rl=require('node:readline').createInterface({input:process.stdin});
const out=m=>console.log(JSON.stringify(m));
rl.on('line',line=>{const m=JSON.parse(line); fs.appendFileSync(${JSON.stringify(log)},line+'\\n');
if(m.type==='control_request') out({type:'control_response',response:{subtype:'success',request_id:m.request_id,response:{models:[{value:'m',displayName:'M'}]}}});
if(m.type==='user') { out({type:'stream_event',session_id:'session',event:{type:'content_block_delta',delta:{type:'text_delta',text:'hello'}}}); out({type:'result',session_id:'session',subtype:'success'}); out({type:'control_request',request_id:'late',request:{subtype:'can_use_tool',tool_name:'Bash',input:{command:'pwd',cwd:process.cwd()},tool_use_id:'item'}}); }
});
`,
    { mode: 0o700 },
  );
  try {
    const approval = new ClaudeApprovals(dir, 'turn', () => {});
    const result = await claudeTurn(cli, {
      cwd: dir,
      model: 'm',
      text: 'hello',
      approval,
      onEvent: () => new Promise((resolve) => setTimeout(resolve, 200)),
    });
    assert.equal(result.sessionId, 'session');
    const messages = (await readFile(log, 'utf8'))
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.equal(
      messages.filter((m) => m.type === 'control_response').length,
      0,
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
