import { spawn, execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { createInterface } from 'node:readline';
import { setTimeout, clearTimeout } from 'node:timers';

const run = promisify(execFile);
export async function checkVersion(command) {
  const { stdout } = await run(command, ['--version'], {
    timeout: 10000,
    maxBuffer: 4096,
  });
  if (stdout.trim() !== 'codex-cli 0.172.0')
    throw new Error('Unsupported Codex version');
}

export async function startTurn(command, cwd, text) {
  const child = spawn(command, ['app-server'], {
    stdio: ['pipe', 'pipe', 'ignore'],
  });
  const pending = new Map();
  let next = 0;
  let failure;
  let started = false;
  let completed = false;
  const fail = () => {
    failure = new Error('Codex app-server unavailable');
    for (const { reject } of pending.values()) reject(failure);
    pending.clear();
  };
  child.on('error', fail);
  child.on('close', fail);
  child.stdin.on('error', fail);
  const lines = createInterface({ input: child.stdout });
  lines.on('line', (line) => {
    let message;
    try {
      message = JSON.parse(line);
    } catch {
      return;
    }
    if (message.method === 'turn/completed') {
      completed = true;
      if (started) child.kill();
    }
    const request = pending.get(message.id);
    if (!request) return;
    pending.delete(message.id);
    if (message.error) request.reject(new Error('Codex request failed'));
    else request.resolve(message.result);
  });
  function send(method, params) {
    if (failure) return Promise.reject(failure);
    const id = ++next;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      child.stdin.write(
        JSON.stringify({ id, method, params }) + '\n',
        (error) => {
          if (error) fail();
        },
      );
    });
  }
  const timer = setTimeout(() => {
    fail();
    child.kill();
  }, 30000);
  timer.unref();
  child.once('close', () => clearTimeout(timer));
  try {
    await send('initialize', {
      clientInfo: { name: 'issue-desk-remote-chat', version: '1.0.0' },
    });
    child.stdin.write(JSON.stringify({ method: 'initialized' }) + '\n');
    const thread = await send('thread/start', { cwd, model: null });
    if (typeof thread?.thread?.id !== 'string')
      throw new Error('Invalid Codex response');
    const turn = await send('turn/start', {
      threadId: thread.thread.id,
      input: [{ type: 'text', text }],
    });
    if (typeof turn?.turn?.id !== 'string')
      throw new Error('Invalid Codex response');
    started = true;
    clearTimeout(timer);
    if (completed) child.kill();
    return { threadId: thread.thread.id, turnId: turn.turn.id };
  } finally {
    if (!started) {
      clearTimeout(timer);
      lines.close();
      child.kill();
    }
  }
}
