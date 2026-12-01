import { ClaudeApprovals } from '../claude/approval.mjs';
import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { randomUUID } from 'node:crypto';
import { setTimeout, clearTimeout } from 'node:timers';
import { Store } from './store.mjs';
import { applyEvent, mergeHistory } from './history.mjs';
import { Approvals } from './approval.mjs';
import { claudeCatalog, claudeTurn } from '../claude/session.mjs';
import {
  antigravityCatalog,
  sendAntigravity,
} from '../antigravity/session.mjs';

class Client {
  constructor(command, onEvent = () => {}, onClose = () => {}) {
    this.child = spawn(command, ['app-server'], {
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    this.pending = new Map();
    this.next = 0;
    this.failed = false;
    this.started = false;
    this.completed = false;
    const fail = () => {
      this.failed = true;
      for (const p of this.pending.values())
        p.reject(new Error('CLI unavailable'));
      this.pending.clear();
    };
    this.child.on('error', fail);
    this.child.on('close', fail);
    this.child.on('close', onClose);
    this.child.stdin.on('error', fail);
    this.lines = createInterface({ input: this.child.stdout });
    this.lines.on('line', (line) => {
      let message;
      try {
        message = JSON.parse(line);
      } catch {
        return;
      }
      if (message.method) {
        onEvent(message);
        if (message.method === 'turn/completed') {
          this.completed = true;
          if (this.started) this.close();
        }
        return;
      }
      const p = this.pending.get(message.id);
      if (!p) return;
      this.pending.delete(message.id);
      if (message.error) {
        const error = new Error('CLI request failed');
        error.code = message.error.code;
        p.reject(error);
      } else p.resolve(message.result);
    });
    this.timer = setTimeout(() => {
      fail();
      this.close();
    }, 30000);
    this.timer.unref();
  }
  send(method, params) {
    if (this.failed) return Promise.reject(new Error('CLI unavailable'));
    const id = ++this.next;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.child.stdin.write(
        JSON.stringify({ id, method, params }) + '\n',
        (error) => {
          if (error) {
            this.pending.delete(id);
            reject(error);
          }
        },
      );
    });
  }
  respond(id, decision) {
    return new Promise((resolve, reject) => {
      if (this.failed || !this.child.stdin.writable)
        return reject(new Error('CLI unavailable'));
      this.child.stdin.write(
        JSON.stringify({ id, result: { decision } }) + '\n',
        (error) => {
          if (error) reject(error);
          else resolve();
        },
      );
    });
  }
  async init() {
    await this.send('initialize', {
      clientInfo: { name: 'issue-desk-remote-chat', version: '1.0.0' },
    });
    this.child.stdin.write(JSON.stringify({ method: 'initialized' }) + '\n');
  }
  finish() {
    this.started = true;
    clearTimeout(this.timer);
    if (this.completed) this.close();
  }
  close() {
    clearTimeout(this.timer);
    this.lines.close();
    this.child.kill();
  }
}

export class Manager {
  constructor(directory, command, claudeCommand, antigravityCommand) {
    this.store = new Store(directory);
    this.historyRequests = new Store(directory);
    this.command = command;
    this.claudeCommand = claudeCommand;
    this.antigravityCommand = antigravityCommand;
    this.live = new Map();
    this.eventErrors = new Map();
    this.approvals = new Map();
    this.claudeActive = new Map();
  }
  async catalog() {
    const client = new Client(this.command);
    const models = [];
    const cursors = new Set();
    let cursor = null;
    try {
      await client.init();
      do {
        const result = await client.send('model/list', {
          cursor,
          includeHidden: false,
        });
        if (
          !result ||
          !Array.isArray(result.data) ||
          !(result.nextCursor === null || typeof result.nextCursor === 'string')
        )
          throw new Error('Invalid model list');
        for (const entry of result.data) {
          if (
            !entry ||
            typeof entry.id !== 'string' ||
            !entry.id ||
            typeof entry.model !== 'string' ||
            !entry.model ||
            typeof entry.displayName !== 'string' ||
            !entry.displayName ||
            typeof entry.hidden !== 'boolean' ||
            typeof entry.isDefault !== 'boolean'
          )
            throw new Error('Invalid model');
          if (!entry.hidden)
            models.push({ id: entry.model, label: entry.displayName });
        }
        cursor = result.nextCursor;
        if (cursor !== null) {
          if (cursors.has(cursor)) throw new Error('Repeated cursor');
          cursors.add(cursor);
        }
      } while (cursor !== null);
      return models;
    } finally {
      client.close();
    }
  }
  async providers(cwds = []) {
    const providers = [{ id: 'codex', models: await this.catalog() }];
    if (typeof this.claudeCommand === 'string' && this.claudeCommand) {
      try {
        const models = await claudeCatalog(this.claudeCommand);
        if (models.length) providers.push({ id: 'claude', models });
      } catch {
        // An unavailable optional provider does not disable Codex.
      }
    }
    if (
      typeof this.antigravityCommand === 'string' &&
      this.antigravityCommand
    ) {
      const models = new Map();
      const catalogs = await Promise.all(
        cwds.map(async (cwd) => {
          try {
            return await antigravityCatalog(this.antigravityCommand, cwd);
          } catch {
            return [];
          }
        }),
      );
      for (const entries of catalogs)
        for (const model of entries) models.set(model.id, model);
      if (models.size)
        providers.push({ id: 'antigravity', models: [...models.values()] });
    }
    return providers;
  }
  async create(projectId, cwd, providerId, modelId) {
    if (providerId !== undefined || modelId !== undefined) {
      if (
        !['codex', 'claude', 'antigravity'].includes(providerId) ||
        typeof modelId !== 'string' ||
        !modelId
      )
        return null;
      const providers = await this.providers(
        providerId === 'antigravity' ? [cwd] : [],
      );
      const models =
        providers.find((provider) => provider.id === providerId)?.models || [];
      if (!models.some((model) => model.id === modelId)) return null;
    }
    const record = {
      id: randomUUID(),
      projectId,
      cwd,
      threadId: null,
      modelId: modelId ?? null,
      providerId: providerId ?? 'codex',
      sends: {},
    };
    await this.store.write(record);
    return { conversationId: record.id, threadId: null };
  }
  async open(projectId, cwd, id, includeHistory = false) {
    const record = await this.store.read(id);
    if (!record || record.projectId !== projectId || record.cwd !== cwd)
      return null;
    const result = { conversationId: record.id, threadId: record.threadId };
    if (!includeHistory) return result;
    if (this.eventErrors.has(id))
      throw new Error('Unable to save conversation events');
    if (
      record.threadId &&
      !['claude', 'antigravity'].includes(record.providerId)
    ) {
      await this.historyRequests.run(id, async () => {
        const client = new Client(this.command);
        let thread;
        try {
          await client.init();
          try {
            thread = (
              await client.send('thread/read', {
                threadId: record.threadId,
                includeTurns: true,
              })
            )?.thread;
          } catch (error) {
            if (error.code !== -32601) throw error;
            result.historyUnavailable = true;
            return;
          }
          if (thread?.id !== record.threadId || !Array.isArray(thread.turns))
            throw new Error('Invalid history');
        } finally {
          client.close();
        }
        await this.store
          .run(id, () =>
            this.store.lock(id, async () => {
              const current = await this.store.read(id);
              if (!current || current.threadId !== record.threadId)
                throw new Error('Thread changed');
              mergeHistory(current, thread, this.live.get(id));
              await this.store.write(current);
            }),
          )
          .then(async (value) => {
            if (value?.status === 409) {
              const current = await this.store.read(id);
              if (!current || current.threadId !== record.threadId)
                throw new Error('Thread changed');
              mergeHistory(current, thread, this.live.get(id));
              result.items = current.items;
            }
          });
      });
    }
    const current = await this.store.read(id);
    if (this.eventErrors.has(id))
      throw new Error('Unable to save conversation events');
    result.items ||= current.items || [];
    result.approvals = [...(this.approvals.get(id) || [])].flatMap((state) =>
      state.list(current.threadId),
    );
    return result;
  }
  async respond(projectId, cwd, id, approvalId, decision) {
    const record = await this.store.read(id);
    if (!record || record.projectId !== projectId || record.cwd !== cwd)
      return { status: 404 };
    for (const state of this.approvals.get(id) || []) {
      const request = state.consume(record.threadId, approvalId, decision);
      if (request) {
        try {
          await state.client.respond(request.id, decision, request);
          return { status: 200, body: { status: 'answered' } };
        } catch {
          return { status: 500 };
        }
      }
    }
    return { status: 409 };
  }
  async send(projectId, cwd, id, sendId, text) {
    const activeClaude = this.claudeActive.get(id);
    if (activeClaude) {
      if (activeClaude.projectId !== projectId || activeClaude.cwd !== cwd)
        return { status: 404 };
      if (activeClaude.sendId !== sendId || activeClaude.text !== text)
        return { status: 409 };
      return activeClaude.started;
    }
    let notifyStart;
    const started = new Promise((resolve) => {
      notifyStart = resolve;
    });
    const operation = this.store.run(id, () =>
      this.store.lock(id, async () => {
        const record = await this.store.read(id);
        if (!record || record.projectId !== projectId || record.cwd !== cwd)
          return { status: 404 };
        const previous = Object.hasOwn(record.sends, sendId)
          ? record.sends[sendId]
          : null;
        if (previous) {
          if (previous.text !== text) return { status: 409 };
          return previous.turnId
            ? {
                status: 200,
                body: { threadId: record.threadId, turnId: previous.turnId },
              }
            : { status: 409 };
        }
        if (!record.threadId && Object.keys(record.sends).length)
          return { status: 409 };
        // Persist intent before any CLI operation; an interrupted request is never retried.
        record.sends[sendId] = { text, turnId: null };
        await this.store.write(record);
        if (['claude', 'antigravity'].includes(record.providerId)) {
          const active = { projectId, cwd, sendId, text, started };
          this.claudeActive.set(id, active);
          try {
            if (record.providerId === 'antigravity') {
              const result = await sendAntigravity(
                this,
                record,
                sendId,
                text,
                cwd,
                notifyStart,
              );
              this.claudeActive.delete(id);
              notifyStart(result);
              return result;
            }
            return await this.sendClaude(
              record,
              sendId,
              text,
              cwd,
              notifyStart,
            );
          } finally {
            this.claudeActive.delete(id);
          }
        }
        const active = this.live.get(id) || new Set();
        const owned = new Set();
        const known = new Set(
          (record.items || []).map((entry) =>
            JSON.stringify([entry.turnId, entry.item.id]),
          ),
        );
        this.live.set(id, active);
        const approval = new Approvals();
        const approvals = this.approvals.get(id) || new Set();
        approvals.add(approval);
        this.approvals.set(id, approvals);
        const client = new Client(
          this.command,
          (message) => {
            approval.event(message);
            if (
              ![
                'item/started',
                'item/agentMessage/delta',
                'item/completed',
              ].includes(message.method)
            )
              return;
            this.store
              .run(id, () =>
                this.store.lock(id, async () => {
                  const current = await this.store.read(id);
                  if (
                    current &&
                    applyEvent(current, message, owned, active, known)
                  )
                    await this.store.write(current);
                }),
              )
              .then((value) => {
                if (value?.status === 409)
                  throw new Error('Conversation locked');
              })
              .catch((error) => this.eventErrors.set(id, error));
          },
          () => {
            approval.close();
            approvals.delete(approval);
            if (!approvals.size) this.approvals.delete(id);
            this.store
              .run(id, async () => {
                for (const itemKey of owned) active.delete(itemKey);
                owned.clear();
              })
              .catch((error) => this.eventErrors.set(id, error));
          },
        );
        approval.client = client;
        try {
          await client.init();
          if (record.threadId) {
            const resumed = await client.send('thread/resume', {
              threadId: record.threadId,
              cwd,
              model: record.modelId ?? null,
            });
            if (resumed?.thread?.id !== record.threadId)
              throw new Error('Thread mismatch');
          } else {
            const thread = await client.send('thread/start', {
              cwd,
              model: record.modelId ?? null,
            });
            if (typeof thread?.thread?.id !== 'string' || !thread.thread.id)
              throw new Error('Invalid thread');
            record.threadId = thread.thread.id;
            await this.store.write(record);
          }
          const turn = await client.send('turn/start', {
            threadId: record.threadId,
            input: [{ type: 'text', text }],
          });
          if (typeof turn?.turn?.id !== 'string' || !turn.turn.id)
            throw new Error('Invalid turn');
          record.sends[sendId].turnId = turn.turn.id;
          await this.store.write(record);
          client.finish();
          return {
            status: 200,
            body: { threadId: record.threadId, turnId: turn.turn.id },
          };
        } catch {
          client.close();
          return { status: 500 };
        }
      }),
    );
    return Promise.race([operation, started]);
  }
  async sendClaude(record, sendId, text, cwd, notifyStart) {
    const turnId = randomUUID();
    const item = { id: randomUUID(), type: 'agentMessage', text: '' };
    let entry;
    const approval = new ClaudeApprovals(cwd, turnId, () => {});
    const approvals = this.approvals.get(record.id) || new Set();
    approvals.add(approval);
    this.approvals.set(record.id, approvals);
    try {
      if (!this.claudeCommand) throw new Error('Claude unavailable');
      const result = await claudeTurn(this.claudeCommand, {
        cwd,
        model: record.modelId,
        resume: record.threadId,
        text,
        approval,
        onSession: async (sessionId) => {
          record.threadId = sessionId;
          record.sends[sendId].turnId = turnId;
          await this.store.write(record);
          notifyStart({ status: 200, body: { threadId: sessionId, turnId } });
        },
        onEvent: async (sessionId, delta) => {
          if (!record.threadId) record.threadId = sessionId;
          if (!entry) {
            entry = { turnId, item };
            (record.items ||= []).push(entry);
          }
          item.text += delta;
          await this.store.write(record);
        },
      });
      record.threadId = result.sessionId;
      if (entry) entry.completed = true;
      record.sends[sendId].turnId = turnId;
      await this.store.write(record);
      return { status: 200, body: { threadId: record.threadId, turnId } };
    } catch {
      if (record.sends[sendId].turnId) {
        if (!entry) {
          entry = { turnId, item };
          (record.items ||= []).push(entry);
        }
        item.text += `${item.text ? '\n\n' : ''}応答の取得に失敗しました。`;
        entry.completed = true;
        entry.failed = true;
        try {
          await this.store.write(record);
        } catch (error) {
          this.eventErrors.set(record.id, error);
        }
      }
      notifyStart({ status: 500 });
      return { status: 500 };
    } finally {
      approval.close();
      approvals.delete(approval);
      if (!approvals.size) this.approvals.delete(record.id);
    }
  }
}
