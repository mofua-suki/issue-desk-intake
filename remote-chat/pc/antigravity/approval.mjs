import { randomUUID } from 'node:crypto';
import { setTimeout, clearTimeout } from 'node:timers';

// Arbitrary command arguments can contain secrets; only fixed strings can be
// displayed in full without guessing which parts are sensitive.
const displayableCommands = new Set([
  'pwd',
  'git status',
  'git diff --stat',
  'ls',
]);

// A state is tied to one ACP connection and one prompt; it is never stored.
export class AntigravityApprovals {
  constructor(cwd, turnId) {
    this.cwd = cwd;
    this.turnId = turnId;
    this.requests = new Map();
    this.seen = new Set();
    this.finished = new Set();
    this.active = false;
    this.closed = false;
  }
  request(message, sessionId) {
    const id = message.id;
    if (
      !(
        typeof id === 'string' ||
        (typeof id === 'number' && Number.isSafeInteger(id))
      )
    ) {
      this.client.fail();
      return;
    }
    const key = JSON.stringify([typeof id, id]);
    if (this.seen.has(key)) {
      // Responding to a repeated id could answer an earlier outstanding request.
      this.client.fail();
      return;
    }
    this.seen.add(key);
    const p = message.params;
    const tool = p?.toolCall;
    const raw = tool?.rawInput;
    const options = p?.options;
    const validOptions =
      Array.isArray(options) &&
      options.every(
        (o) =>
          o &&
          typeof o.optionId === 'string' &&
          o.optionId &&
          typeof o.kind === 'string',
      ) &&
      new Set(options.map((o) => o.optionId)).size === options.length;
    const allow =
      validOptions && options.filter((o) => o.kind === 'allow_once');
    const reject =
      validOptions && options.filter((o) => o.kind === 'reject_once');
    const duplicateItem =
      typeof tool?.toolCallId === 'string' &&
      [...this.requests.values()].some(
        (entry) => entry.itemId === tool.toolCallId,
      );
    if (duplicateItem) {
      this.finished.add(tool.toolCallId);
      for (const [pendingKey, entry] of this.requests)
        if (entry.itemId === tool.toolCallId) this.cancel(pendingKey);
    }
    if (
      this.closed ||
      !this.active ||
      p?.sessionId !== sessionId ||
      typeof tool?.toolCallId !== 'string' ||
      !tool.toolCallId ||
      this.finished.has(tool.toolCallId) ||
      (tool.status != null &&
        !['pending', 'in_progress'].includes(tool.status)) ||
      tool.kind !== 'execute' ||
      !raw ||
      typeof raw !== 'object' ||
      Array.isArray(raw) ||
      Object.keys(raw).some((key) => !['command', 'cwd'].includes(key)) ||
      typeof raw.command !== 'string' ||
      !displayableCommands.has(raw.command) ||
      raw.cwd !== this.cwd ||
      !validOptions ||
      allow.length !== 1 ||
      reject.length > 1 ||
      duplicateItem
    ) {
      this.client.respond(id, 'cancel').catch(() => {});
      return;
    }
    const entry = {
      id,
      itemId: tool.toolCallId,
      allow: allow[0].optionId,
      reject: reject[0]?.optionId,
      expires: Date.now() + 300000,
      value: {
        approvalId: randomUUID(),
        type: 'commandExecution',
        state: 'pending',
        command: raw.command,
        cwd: raw.cwd,
        threadId: sessionId,
        turnId: this.turnId,
        itemId: tool.toolCallId,
      },
    };
    entry.timer = setTimeout(() => this.cancel(key), 300000);
    entry.timer.unref();
    this.requests.set(key, entry);
  }
  cancel(key) {
    const entry = this.requests.get(key);
    if (!entry) return;
    this.requests.delete(key);
    clearTimeout(entry.timer);
    this.finished.add(entry.itemId);
    this.client.respond(entry.id, 'cancel').catch(() => {});
  }
  update(params, sessionId) {
    const update = params?.update;
    if (
      params?.sessionId !== sessionId ||
      !['tool_call', 'tool_call_update'].includes(update?.sessionUpdate) ||
      !['completed', 'failed'].includes(update.status) ||
      typeof update.toolCallId !== 'string'
    )
      return;
    this.finished.add(update.toolCallId);
    for (const [key, entry] of this.requests)
      if (entry.itemId === update.toolCallId) this.cancel(key);
  }
  list(threadId) {
    for (const [key, entry] of this.requests)
      if (entry.expires <= Date.now()) this.cancel(key);
    return [...this.requests.values()]
      .filter((entry) => entry.value.threadId === threadId)
      .map((entry) => entry.value);
  }
  consume(threadId, approvalId) {
    for (const [key, entry] of this.requests) {
      if (
        entry.value.threadId !== threadId ||
        entry.value.approvalId !== approvalId
      )
        continue;
      if (entry.expires <= Date.now()) {
        this.cancel(key);
        return;
      }
      this.requests.delete(key);
      clearTimeout(entry.timer);
      this.finished.add(entry.itemId);
      return { id: entry.id, allow: entry.allow, reject: entry.reject };
    }
  }
  close() {
    this.active = false;
    this.closed = true;
    for (const [key] of this.requests) this.cancel(key);
  }
}
