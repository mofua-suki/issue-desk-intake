import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { randomUUID } from 'node:crypto';
import { setTimeout, clearTimeout } from 'node:timers';
import { AntigravityApprovals } from './approval.mjs';

class ACP {
  constructor(command, cwd, onUpdate = () => {}, timeout = 300000) {
    this.child = spawn(command, ['acp'], {
      cwd,
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    this.pending = new Map();
    this.next = 0;
    this.failed = false;
    this.onUpdate = onUpdate;
    this.onPermission = (message) =>
      this.respond(message.id, 'cancel').catch(() => {});
    this.onEnd = () => {};
    this.lines = createInterface({ input: this.child.stdout });
    this.timer = setTimeout(() => this.fail(), timeout);
    this.timer.unref();
    this.child.on('error', () => this.fail());
    this.child.on('exit', () => this.fail());
    this.child.stdin.on('error', () => this.fail());
    this.lines.on('line', (line) => {
      let message;
      try {
        message = JSON.parse(line);
      } catch {
        return this.fail();
      }
      if (!message || typeof message !== 'object' || message.jsonrpc !== '2.0')
        return this.fail();
      if (typeof message.method === 'string') {
        if (Object.hasOwn(message, 'id')) {
          if (message.method !== 'session/request_permission')
            return this.fail();
          this.onPermission(message);
        } else if (message.method === 'session/update')
          this.onUpdate(message.params);
        return;
      }
      const pending = this.pending.get(message.id);
      if (!pending) return this.fail();
      this.pending.delete(message.id);
      if (pending.method === 'session/prompt') this.onEnd();
      if (
        message.error ||
        !Object.hasOwn(message, 'result') ||
        !message.result ||
        typeof message.result !== 'object' ||
        Array.isArray(message.result)
      )
        pending.reject(new Error('ACP request failed'));
      else pending.resolve(message.result);
    });
  }
  fail() {
    if (this.failed) return;
    this.failed = true;
    this.onEnd();
    for (const pending of this.pending.values())
      pending.reject(new Error('ACP unavailable'));
    this.pending.clear();
    this.close();
  }
  write(message) {
    if (this.failed || !this.child.stdin.writable) return this.fail();
    this.child.stdin.write(JSON.stringify(message) + '\n', (error) => {
      if (error) this.fail();
    });
  }
  respond(id, decision, request) {
    const optionId =
      decision === 'accept'
        ? request?.allow
        : decision === 'decline'
          ? request?.reject
          : undefined;
    const outcome = optionId
      ? { outcome: 'selected', optionId }
      : { outcome: 'cancelled' };
    return new Promise((resolve, reject) => {
      if (this.failed || !this.child.stdin.writable)
        return reject(new Error('ACP unavailable'));
      this.child.stdin.write(
        JSON.stringify({ jsonrpc: '2.0', id, result: { outcome } }) + '\n',
        (error) => {
          if (error) {
            this.fail();
            reject(error);
          } else resolve();
        },
      );
    });
  }
  request(method, params) {
    if (this.failed) return Promise.reject(new Error('ACP unavailable'));
    const id = ++this.next;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject, method });
      this.write({ jsonrpc: '2.0', id, method, params });
    });
  }
  async init() {
    const result = await this.request('initialize', {
      protocolVersion: 1,
      clientCapabilities: {},
      clientInfo: { name: 'issue-desk-remote-chat', version: '1.0.0' },
    });
    const capabilities = result.agentCapabilities;
    if (
      result.protocolVersion !== 1 ||
      !capabilities ||
      !capabilities.sessionCapabilities?.resume ||
      !capabilities.loadSession
    )
      throw new Error('Unsupported ACP');
    this.canClose = Boolean(capabilities.sessionCapabilities.close);
  }
  close() {
    clearTimeout(this.timer);
    this.lines.close();
    this.child.kill();
  }
}

function modelOptions(result) {
  if (!Array.isArray(result.configOptions))
    throw new Error('Missing configuration');
  const config = result.configOptions.find(
    (option) => option?.category === 'model' && option.type === 'select',
  );
  if (
    !config ||
    typeof config.id !== 'string' ||
    !config.id ||
    !Array.isArray(config.options)
  )
    throw new Error('Invalid model configuration');
  const options = [];
  for (const entry of config.options) {
    const entries = Array.isArray(entry?.options) ? entry.options : [entry];
    for (const item of entries) {
      if (
        typeof item?.value !== 'string' ||
        !item.value ||
        typeof item.name !== 'string' ||
        !item.name
      )
        throw new Error('Invalid model option');
      options.push({ id: item.value, label: item.name });
    }
  }
  return { id: config.id, options };
}
function sessionId(result) {
  if (typeof result.sessionId !== 'string' || !result.sessionId)
    throw new Error('Invalid session');
  return result.sessionId;
}

export async function antigravityCatalog(command, cwd) {
  const client = new ACP(command, cwd, undefined, 5000);
  try {
    await client.init();
    const result = await client.request('session/new', { cwd, mcpServers: [] });
    const id = sessionId(result);
    try {
      return modelOptions(result).options;
    } finally {
      if (client.canClose)
        await client.request('session/close', { sessionId: id });
    }
  } finally {
    client.close();
  }
}

async function antigravityTurn(
  command,
  { cwd, model, resume, configId, text, onSession, onStart, onEvent, approval },
) {
  let accepting = false;
  let started = false;
  let currentSession = resume;
  let chain = Promise.resolve();
  let eventError;
  const client = new ACP(command, cwd, (params) => {
    approval.update(params, currentSession);
    if (!accepting || params?.sessionId !== currentSession) return;
    const update = params.update;
    if (
      update?.sessionUpdate !== 'agent_message_chunk' ||
      update.content?.type !== 'text'
    )
      return;
    if (typeof update.content.text !== 'string') {
      eventError = new Error('Invalid ACP text');
      client.fail();
      return;
    }
    chain = chain.then(() =>
      started ? onEvent(update.content.text) : undefined,
    );
    chain.catch((error) => {
      eventError = error;
      client.fail();
    });
  });
  approval.client = client;
  client.onPermission = (message) => approval.request(message, currentSession);
  client.onEnd = () => approval.close();
  try {
    await client.init();
    let selectedConfig;
    if (resume) {
      const result = await client.request('session/resume', {
        sessionId: resume,
        cwd,
        mcpServers: [],
      });
      if (result.sessionId !== undefined && result.sessionId !== resume)
        throw new Error('Session mismatch');
      if (result.configOptions !== undefined) {
        const found = modelOptions(result);
        if (!found.options.some((option) => option.id === model))
          throw new Error('Model unavailable');
        selectedConfig = found.id;
      } else selectedConfig = configId;
      if (typeof selectedConfig !== 'string' || !selectedConfig)
        throw new Error('Missing saved config');
    } else {
      const result = await client.request('session/new', {
        cwd,
        mcpServers: [],
      });
      currentSession = sessionId(result);
      const found = modelOptions(result);
      if (!found.options.some((option) => option.id === model))
        throw new Error('Model unavailable');
      selectedConfig = found.id;
    }
    const configured = await client.request('session/set_config_option', {
      sessionId: currentSession,
      configId: selectedConfig,
      value: model,
    });
    const config = configured.configOptions?.find(
      (entry) => entry?.id === selectedConfig,
    );
    if (config?.currentValue !== model)
      throw new Error('Model selection failed');
    await onSession(currentSession, selectedConfig);
    accepting = true;
    let releaseEvents;
    chain = new Promise((resolve) => {
      releaseEvents = resolve;
    });
    const prompt = client.request('session/prompt', {
      sessionId: currentSession,
      prompt: [{ type: 'text', text }],
    });
    prompt.catch(() => {});
    try {
      await onStart();
      started = true;
      if (!approval.closed) approval.active = true;
    } finally {
      releaseEvents();
    }
    const result = await prompt;
    if (
      ![
        'end_turn',
        'max_tokens',
        'max_turn_requests',
        'refusal',
        'cancelled',
      ].includes(result.stopReason)
    )
      throw new Error('Invalid prompt result');
    accepting = false;
    await chain;
    if (eventError) throw eventError;
    return { sessionId: currentSession };
  } finally {
    accepting = false;
    approval.close();
    await chain.catch(() => {});
    client.close();
  }
}

export async function sendAntigravity(
  manager,
  record,
  sendId,
  text,
  cwd,
  notifyStart,
) {
  const turnId = randomUUID();
  const item = { id: randomUUID(), type: 'agentMessage', text: '' };
  const approval = new AntigravityApprovals(cwd, turnId);
  const approvals = manager.approvals.get(record.id) || new Set();
  approvals.add(approval);
  manager.approvals.set(record.id, approvals);
  let entry;
  try {
    if (!manager.antigravityCommand) throw new Error('Antigravity unavailable');
    await antigravityTurn(manager.antigravityCommand, {
      cwd,
      model: record.modelId,
      resume: record.threadId,
      configId: record.configId,
      text,
      approval,
      onSession: async (id, configId) => {
        record.threadId = id;
        record.configId = configId;
        await manager.store.write(record);
      },
      onStart: async () => {
        record.sends[sendId].turnId = turnId;
        try {
          await manager.store.write(record);
        } catch (error) {
          record.sends[sendId].turnId = null;
          throw error;
        }
        notifyStart({
          status: 200,
          body: { threadId: record.threadId, turnId },
        });
      },
      onEvent: async (delta) => {
        if (!entry) {
          entry = { turnId, item };
          (record.items ||= []).push(entry);
        }
        item.text += delta;
        await manager.store.write(record);
      },
    });
    if (entry) entry.completed = true;
    record.sends[sendId].turnId = turnId;
    await manager.store.write(record);
    return { status: 200, body: { threadId: record.threadId, turnId } };
  } catch {
    if (record.sends[sendId].turnId) {
      if (!entry) {
        entry = { turnId, item };
        (record.items ||= []).push(entry);
      }
      entry.item.text += `${entry.item.text ? '\n\n' : ''}応答の取得に失敗しました。`;
      entry.completed = true;
      entry.failed = true;
      try {
        await manager.store.write(record);
      } catch (error) {
        manager.eventErrors.set(record.id, error);
      }
    }
    return { status: 500 };
  } finally {
    approval.close();
    approvals.delete(approval);
    if (!approvals.size) manager.approvals.delete(record.id);
  }
}
