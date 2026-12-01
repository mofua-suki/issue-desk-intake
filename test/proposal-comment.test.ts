import test from 'node:test';
import assert from 'node:assert/strict';
import {
  formatProposal,
  proposalFingerprint,
} from '../shared/src/proposal-comment.ts';

test('後続案の共通形式は antigravity を版1〜版3で受け付け、既存の codex・claude 互換を保つ', () => {
  const v1Codex = {
    version: 1,
    kind: 'followup',
    id: 'followup-1',
    source: 'owner/repo#1',
    title: '後続の案',
    purpose: '説明<&>😀',
    acceptance: ['動く'],
    dependsOn: [],
    provider: 'codex',
  };
  assert.equal(
    proposalFingerprint(v1Codex),
    '33cd241b04e8822a47964faed6ac1f36e6e1ad9a86ec07cf71ea71216db9c825',
  );

  const v3Codex = {
    version: 3,
    kind: 'followup',
    id: 'followup-1',
    source: 'owner/repo#1',
    title: '後続の案',
    pr: 'https://git.example/owner/repo/pulls/2',
    items: [{ problem: '不具合', expected: '正常', test: '検証' }],
    dependsOn: [],
    provider: 'codex',
    changeScope: null,
  };
  assert.equal(
    proposalFingerprint(v3Codex),
    'c2b6b2112c04e77840e57f8c7a8fd7714f6888a0011ca1a2a0965f7494f610b2',
  );

  const v1Agy = { ...v1Codex, provider: 'antigravity' };
  const v2Agy = {
    ...v1Agy,
    version: 2,
    kind: 'split',
    changeScope: { paths: ['server/internal/jobs/transfer_history.go'] },
  };
  const v3Agy = { ...v3Codex, provider: 'antigravity' };

  for (const proposal of [v1Agy, v2Agy, v3Agy]) {
    const hash = proposalFingerprint(proposal);
    assert.match(hash, /^[0-9a-f]{64}$/);
    const comment = formatProposal(proposal);
    assert.ok(comment.includes('実行先: Antigravity'));
    assert.ok(comment.includes('"provider":"antigravity"'));
  }

  assert.throws(
    () => proposalFingerprint({ ...v3Codex, provider: 'unknown' }),
    /provider は codex・claude・antigravity のどれかです/,
  );
});
