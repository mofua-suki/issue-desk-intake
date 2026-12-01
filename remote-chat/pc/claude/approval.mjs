import { randomUUID } from 'node:crypto';
import { setTimeout, clearTimeout } from 'node:timers';

const commands = new Set(['pwd', 'git status', 'git diff --stat', 'ls']);

// One instance is bound to one process and one turn; raw input is never stored.
export class ClaudeApprovals {
  constructor(cwd, turnId, respond) {
    this.cwd = cwd;
    this.turnId = turnId;
    this.respond = respond;
    this.requests = new Map();
    this.seen = new Set();
    this.items = new Set();
    this.closed = false;
    this.client = {
      respond: async (id, decision) => this.respond(id, decision),
    };
  }
  request(message, sessionId, active) {
    if (this.closed) return;
    const id = message.request_id;
    if (typeof id !== 'string' || !id) throw new Error('Invalid tool request');
    if (this.seen.has(id)) return;
    this.seen.add(id);
    const request = message.request;
    const input = request?.input;
    const itemId = request?.tool_use_id;
    if (this.items.has(itemId)) {
      for (const [key, entry] of this.requests)
        if (entry.value.itemId === itemId) this.cancel(key);
      this.respond(id, 'cancel');
      return;
    }
    if (typeof itemId === 'string' && itemId) this.items.add(itemId);
    if (
      !active ||
      !sessionId ||
      request?.tool_name !== 'Bash' ||
      !input ||
      typeof input !== 'object' ||
      Array.isArray(input) ||
      Object.keys(input).some((key) => !['command', 'cwd'].includes(key)) ||
      !commands.has(input.command) ||
      input.cwd !== this.cwd ||
      typeof itemId !== 'string' ||
      !itemId
    ) {
      this.respond(id, 'cancel');
      return;
    }
    const entry = {
      id,
      expires: Date.now() + 300000,
      value: {
        approvalId: randomUUID(),
        type: 'commandExecution',
        state: 'pending',
        command: input.command,
        cwd: this.cwd,
        threadId: sessionId,
        turnId: this.turnId,
        itemId,
        decisions: ['decline', 'cancel'],
      },
    };
    entry.timer = setTimeout(() => this.cancel(id), 300000);
    entry.timer.unref();
    this.requests.set(id, entry);
  }
  cancel(id) {
    const entry = this.requests.get(id);
    if (!entry) return;
    this.requests.delete(id);
    clearTimeout(entry.timer);
    if (!this.closed) {
      try {
        this.respond(id, 'cancel');
      } catch {
        /* Connection has ended. */
      }
    }
  }
  list(threadId) {
    for (const [id, entry] of this.requests)
      if (entry.expires <= Date.now()) this.cancel(id);
    return [...this.requests.values()]
      .filter((entry) => entry.value.threadId === threadId)
      .map((entry) => entry.value);
  }
  consume(threadId, approvalId, decision) {
    if (!['decline', 'cancel'].includes(decision)) return;
    for (const [id, entry] of this.requests) {
      if (
        entry.value.threadId !== threadId ||
        entry.value.approvalId !== approvalId
      )
        continue;
      if (entry.expires <= Date.now()) {
        this.cancel(id);
        return;
      }
      this.requests.delete(id);
      clearTimeout(entry.timer);
      return { id };
    }
  }
  close() {
    this.closed = true;
    for (const [id] of this.requests) this.cancel(id);
  }
}
