import type { RequestRow } from './list-types.js';

export function applyStoppedWork(
  rows: RequestRow[],
  records: RequestRow[] | null | undefined,
): void {
  const byIssue = new Map<string, RequestRow>();
  for (const record of Array.isArray(records) ? records : []) {
    if (
      record &&
      typeof record === 'object' &&
      record.kind === 'stopped_work_record'
    )
      byIssue.set(`${record.project}#${record.number}`, record);
  }
  for (const row of rows) {
    if (row.kind !== 'issue' || row.work?.state !== 'stopped') continue;
    const record = byIssue.get(`${row.project}#${row.number}`);
    if (
      !record ||
      !(
        record.status === row.status ||
        (record.status === 'untracked' && row.status === 'pending') ||
        (record.status === 'queued' && row.status === 'dependency_waiting') ||
        (record.status === 'running' &&
          ['publishing', 'releasing', 'deploying'].includes(row.status)) ||
        (record.status === 'held' &&
          [
            'review_held',
            'waiting',
            'scope_waiting',
            'prerequisite_waiting',
            'deploying',
          ].includes(row.status))
      ) ||
      (record.generation ?? null) !== (row.generation ?? null) ||
      !record.nextActor ||
      !record.nextAction ||
      !record.recheckAt
    )
      continue;
    row.work.nextActor = record.nextActor!;
    row.work.nextAction = record.nextAction!;
    row.work.recheckAt = record.recheckAt;
    const guidance = (row.guidance || '').split('\n');
    const notice = guidance.findIndex((line) => line.startsWith('関連通知:'));
    const owner = guidance.findIndex(
      (line, i) => (notice < 0 || i < notice) && line.startsWith('次の担当:'),
    );
    const details = `次の担当: ${record.nextActor} · 次の行動: ${record.nextAction} · 再確認期限: ${record.recheckAt}`;
    if (owner < 0) guidance.push(details);
    else guidance[owner] = details;
    row.guidance = guidance.join('\n');
  }
}
