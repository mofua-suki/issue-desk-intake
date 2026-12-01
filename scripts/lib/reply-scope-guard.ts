import { namedRequestFiles } from '../../shared/src/intake-request-size.ts';

const limit = 8;

function counted(path: string) {
  const lower = path.toLowerCase();
  if (lower === '*' || lower.endsWith('/')) return false;
  const parts = lower.split('/');
  const name = parts.pop() || '';
  return !(
    parts.some((part) =>
      ['test', 'tests', 'testdata', '__tests__'].includes(part),
    ) ||
    name.endsWith('_test.go') ||
    name.includes('.test.') ||
    name.includes('.spec.') ||
    (name.startsWith('test_') && name.endsWith('.py')) ||
    name.endsWith('_test.py')
  );
}

// 範囲はAPIの表示用データなので、不完全な場合は推測せず警告する。
export function checkReplyScope(
  text: string,
  record: any,
  log: (line: string) => void,
) {
  const mentions = namedRequestFiles(
    text
      .replace(/https?:\/\/[^\s`<>「」]+/gi, ' ')
      .replace(/[A-Za-z0-9_@.+/-]+(?:\/|\*)+(?=$|[^A-Za-z0-9_@.+/\-*])/g, ' '),
  );
  if (!mentions.length) return;
  if (
    !record ||
    !Array.isArray(record.scope) ||
    record.scopeCount !== undefined ||
    record.scope.some(
      (path) =>
        typeof path !== 'string' ||
        !path ||
        path.length >= 200 ||
        path.includes('[REDACTED]'),
    )
  ) {
    log('警告: 現在の変更範囲を判定できません。返信の対象を確認してください。');
    return;
  }
  const scope = record.scope.map((path: string) =>
    path
      .normalize('NFC')
      .replace(/\\/g, '/')
      .replace(/^\.\//, '')
      .toUpperCase(),
  );
  const covered = (path: string) =>
    scope.some(
      (entry: string) =>
        entry === '*' ||
        entry === path ||
        (entry.endsWith('/') && path.startsWith(entry)),
    );
  const outside = mentions
    .filter(counted)
    .map((path) => path.normalize('NFC').toUpperCase())
    .filter((path) => !covered(path));
  const total = new Set([...scope.filter(counted), ...outside]).size;
  if (outside.length && total > limit)
    throw Error(
      `変更範囲が${total}件となり上限${limit}件を超えます。Issueを閉じて分けて起票してください。`,
    );
}
