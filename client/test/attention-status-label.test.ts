import test from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { sharedClientBuild } from './shared-client-build.ts';
import {
  attentionRows,
  rowGroup,
  waitingAttentionKinds,
} from '../../shared/src/desk-attention.mts';

const { destination, ui } = sharedClientBuild();
const { statusLabel } = await import(
  pathToFileURL(join(destination, 'v', ui, 'request-list.js')).href
);

test('全種別の要対応に表示名がある', () => {
  const rows = attentionRows(
    waitingAttentionKinds.map((kind) => ({ kind, status: '' })),
  );
  assert.equal(rows.length, waitingAttentionKinds.length);
  for (const row of rows) {
    const label = statusLabel(row);
    assert.equal(typeof label, 'string', row.caseKind);
    assert.notEqual(label.trim(), '', row.caseKind);
    assert.notEqual(label, '実装の回答待ち', row.caseKind);
  }
});

test('Issueのwaitingは表示名を上書きしない', () => {
  assert.equal(statusLabel({ kind: 'issue', status: 'waiting' }), null);
});

test('状態維持: 表示名の取得で状態と分類は変わらない', () => {
  const rows = attentionRows(
    waitingAttentionKinds.map((kind) => ({ kind, status: '' })),
  );
  for (const row of rows) {
    const group = rowGroup(row);
    statusLabel(row);
    assert.equal(row.status, 'waiting', row.caseKind);
    assert.equal(rowGroup(row), group, row.caseKind);
  }
});
