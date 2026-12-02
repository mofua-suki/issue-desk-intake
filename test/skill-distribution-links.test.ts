import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { checkSkillDistribution } from '../scripts/check-references.ts';

test('配布対象内のリンクを許し、配布されない参照を拒否する', (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'skill-links-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  fs.mkdirSync(path.join(root, 'skills', 'first', 'refs'), { recursive: true });
  fs.mkdirSync(path.join(root, 'skills', 'second'), { recursive: true });
  fs.mkdirSync(path.join(root, 'skills', 'unshipped'), { recursive: true });
  fs.writeFileSync(
    path.join(root, 'chat-deploy.json'),
    JSON.stringify({
      targets: [
        { kind: 'skill', name: 'first' },
        { kind: 'skill', name: 'second' },
      ],
    }),
  );
  fs.writeFileSync(path.join(root, 'skills', 'second', 'SKILL.md'), '# second');
  fs.writeFileSync(
    path.join(root, 'skills', 'unshipped', 'SKILL.md'),
    '# unshipped',
  );
  fs.writeFileSync(path.join(root, 'outside.md'), '# outside');
  const doc = path.join(root, 'skills', 'first', 'refs', 'guide.md');
  fs.writeFileSync(doc, '[有効](../../second/SKILL.md#section)');
  assert.equal(checkSkillDistribution(root), 0);
  fs.writeFileSync(
    doc,
    '[未配布](../../unshipped/SKILL.md)\n[範囲外](../../../outside.md)',
  );
  assert.equal(checkSkillDistribution(root), 1);
  fs.writeFileSync(doc, '[資料][ref]\n\n[ref]: ../../second/SKILL.md');
  assert.equal(checkSkillDistribution(root), 0);
  fs.writeFileSync(doc, '[資料][ref]\n\n[ref]: ../../../outside.md');
  assert.equal(checkSkillDistribution(root), 1);
  fs.writeFileSync(path.join(root, 'skills', 'first', 'actual.md'), '# actual');
  fs.symlinkSync(
    '../actual.md',
    path.join(root, 'skills', 'first', 'refs', 'alias.md'),
  );
  fs.writeFileSync(doc, '[資料](alias.md)');
  assert.equal(checkSkillDistribution(root), 1);
  fs.symlinkSync(
    '../refs',
    path.join(root, 'skills', 'first', 'refs', 'alias-dir'),
  );
  fs.writeFileSync(doc, '[資料][ref]\n\n[ref]: alias-dir/guide.md');
  assert.equal(checkSkillDistribution(root), 1);
});

test('フェンス内の参照定義を無視し、外の参照定義を検査する', (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'skill-fence-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const skill = path.join(root, 'skills', 'first');
  fs.mkdirSync(skill, { recursive: true });
  fs.writeFileSync(
    path.join(root, 'chat-deploy.json'),
    JSON.stringify({ targets: [{ kind: 'skill', name: 'first' }] }),
  );
  const doc = path.join(skill, 'SKILL.md');
  for (const fenced of [
    '```md\n[ref]: missing.md\n```',
    '~~~~\n[ref]: missing.md\n~~~\n[ref]: missing.md\n~~~~',
  ]) {
    fs.writeFileSync(doc, fenced);
    assert.equal(checkSkillDistribution(root), 0);
    fs.writeFileSync(doc, `${fenced}\n[ref]: missing.md`);
    assert.equal(checkSkillDistribution(root), 1);
  }
});
