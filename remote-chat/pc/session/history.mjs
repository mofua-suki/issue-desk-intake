const key = (turnId, itemId) => JSON.stringify([turnId, itemId]);

function validItem(item) {
  return item && typeof item.id === 'string' && typeof item.type === 'string';
}

export function applyEvent(record, message, owned, active, known) {
  const p = message.params;
  if (!p || p.threadId !== record.threadId || typeof p.turnId !== 'string')
    return false;
  const itemId =
    message.method === 'item/agentMessage/delta' ? p.itemId : p.item?.id;
  if (typeof itemId !== 'string') return false;
  const items = (record.items ||= []);
  const itemKey = key(p.turnId, itemId);
  let entry = items.find((item) => key(item.turnId, item.item.id) === itemKey);
  if (message.method === 'item/started') {
    if (!validItem(p.item)) return false;
    if (!known.has(itemKey) && !active.has(itemKey) && !entry?.completed) {
      if (entry) entry.item = p.item;
      else items.push({ turnId: p.turnId, item: p.item });
      owned.add(itemKey);
      active.add(itemKey);
      return true;
    }
    return false;
  }
  if (message.method === 'item/agentMessage/delta') {
    if (
      !entry ||
      !owned.has(itemKey) ||
      entry.item.type !== 'agentMessage' ||
      typeof p.delta !== 'string'
    )
      return false;
    entry.item.text = (entry.item.text || '') + p.delta;
    return true;
  }
  if (!validItem(p.item)) return false;
  if (entry) {
    entry.item = p.item;
    entry.completed = true;
  } else items.push({ turnId: p.turnId, item: p.item, completed: true });
  owned.delete(itemKey);
  active.delete(itemKey);
  return true;
}

export function mergeHistory(record, thread, owned = new Set()) {
  const existing = record.items || [];
  const byKey = new Map(
    existing.map((entry) => [key(entry.turnId, entry.item.id), entry]),
  );
  const ordered = [];
  const seen = new Set();
  const seenTurns = new Set();
  for (const turn of thread.turns) {
    if (typeof turn?.id !== 'string' || !Array.isArray(turn.items))
      throw new Error('Invalid history turn');
    if (seenTurns.has(turn.id)) throw new Error('Duplicate history turn');
    seenTurns.add(turn.id);
    const localTurn = existing.filter((entry) => entry.turnId === turn.id);
    const historyKeys = new Set(
      turn.items.map((item) => key(turn.id, item?.id)),
    );
    let localIndex = 0;
    for (const item of turn.items) {
      if (!validItem(item)) throw new Error('Invalid history item');
      const itemKey = key(turn.id, item.id);
      if (seen.has(itemKey)) throw new Error('Duplicate history item');
      seen.add(itemKey);
      const anchor = localTurn.findIndex(
        (entry, index) =>
          index >= localIndex && key(turn.id, entry.item.id) === itemKey,
      );
      if (anchor !== -1) {
        while (localIndex < anchor) {
          const entry = localTurn[localIndex++];
          const localKey = key(turn.id, entry.item.id);
          if (!historyKeys.has(localKey)) {
            seen.add(localKey);
            ordered.push(entry);
          }
        }
        localIndex = anchor + 1;
      }
      const local = byKey.get(itemKey);
      ordered.push(
        local && (owned.has(itemKey) || local.completed)
          ? local
          : { turnId: turn.id, item },
      );
    }
    for (const entry of localTurn) {
      if (
        entry.turnId === turn.id &&
        !seen.has(key(entry.turnId, entry.item.id))
      ) {
        seen.add(key(entry.turnId, entry.item.id));
        ordered.push(entry);
      }
    }
  }
  for (const entry of existing) {
    if (!seen.has(key(entry.turnId, entry.item.id))) ordered.push(entry);
  }
  record.items = ordered;
}
