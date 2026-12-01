import { randomUUID } from 'node:crypto';

// State belongs to one CLI connection and is never persisted across restarts.
export class Approvals {
  constructor() {
    this.items = new Map();
    this.requests = new Map();
    this.finishedTurns = new Set();
    this.finishedItems = new Set();
    this.resolved = new Set();
    this.closed = false;
  }
  event(message) {
    const p = message.params;
    if (this.closed || !p || typeof p.threadId !== 'string') return;
    const turn = JSON.stringify([p.threadId, p.turnId ?? p.turn?.id]);
    const item = JSON.stringify([p.threadId, p.turnId, p.item?.id ?? p.itemId]);
    if (message.method === 'turn/completed') {
      this.finishedTurns.add(turn);
      for (const [id, entry] of this.requests)
        if (entry.turn === turn) this.requests.delete(id);
    } else if (message.method === 'item/completed') {
      this.finishedItems.add(item);
      this.items.delete(item);
      for (const [id, entry] of this.requests)
        if (entry.item === item) this.requests.delete(id);
    } else if (message.method === 'item/started') {
      if (
        typeof p.turnId === 'string' &&
        typeof p.item?.id === 'string' &&
        p.item.type === 'commandExecution' &&
        !this.finishedTurns.has(turn) &&
        !this.finishedItems.has(item)
      )
        this.items.set(item, p.item);
    } else if (message.method === 'serverRequest/resolved') {
      const id = JSON.stringify([p.threadId, typeof p.requestId, p.requestId]);
      this.requests.delete(id);
      this.resolved.add(id);
    } else if (message.method === 'item/commandExecution/requestApproval') {
      if (
        !(
          typeof message.id === 'string' ||
          (typeof message.id === 'number' && Number.isSafeInteger(message.id))
        ) ||
        typeof p.turnId !== 'string' ||
        typeof p.itemId !== 'string' ||
        this.finishedTurns.has(turn) ||
        this.finishedItems.has(item)
      )
        return;
      const started = this.items.get(item);
      if (
        !started ||
        (p.kind != null && p.kind !== 'command') ||
        (p.environmentId != null && p.environmentId !== 'local') ||
        (p.availableDecisions != null &&
          (!Array.isArray(p.availableDecisions) ||
            !p.availableDecisions.includes('accept')))
      )
        return;
      const command = p.command ?? started.command,
        cwd = p.cwd ?? started.cwd;
      if (
        typeof command !== 'string' ||
        !command ||
        typeof cwd !== 'string' ||
        !cwd
      )
        return;
      const id = JSON.stringify([p.threadId, typeof message.id, message.id]);
      if (!this.resolved.has(id) && !this.requests.has(id))
        this.requests.set(id, {
          turn,
          item,
          requestId: message.id,
          expires: Date.now() + 300000,
          value: {
            approvalId: randomUUID(),
            type: 'commandExecution',
            state: 'pending',
            command,
            cwd,
            threadId: p.threadId,
            turnId: p.turnId,
            itemId: p.itemId,
          },
        });
    }
  }
  list(threadId) {
    const values = [];
    for (const [id, entry] of this.requests) {
      if (entry.expires <= Date.now()) {
        this.requests.delete(id);
        this.resolved.add(id);
      } else if (entry.value.threadId === threadId) values.push(entry.value);
    }
    return values;
  }
  consume(threadId, approvalId) {
    if (this.closed) return undefined;
    for (const [id, entry] of this.requests) {
      if (
        entry.value.threadId !== threadId ||
        entry.value.approvalId !== approvalId
      )
        continue;
      this.requests.delete(id);
      this.resolved.add(id);
      if (entry.expires <= Date.now()) return undefined;
      return { id: entry.requestId };
    }
    return undefined;
  }
  close() {
    this.closed = true;
    this.items.clear();
    this.requests.clear();
  }
}
