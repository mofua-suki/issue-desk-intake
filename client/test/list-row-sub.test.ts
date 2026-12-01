import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import { compileSource } from '../scripts/source.ts';
import { shownProject } from '../src/ui/repository-display.ts';

const context = vm.createContext({
  repositoryDisplay: shownProject,
  meta: { projects: [{ id: 'owner/repo' }] },
});
for (const file of ['app-parts.ts', 'app-list-rows.ts']) {
  const source = fs.readFileSync(
    new URL(`../src/ui/${file}`, import.meta.url),
    'utf8',
  );
  vm.runInContext(compileSource(source, file), context);
}

test('プロジェクトのない運用の見張りは欠測値や区切りを表示しない', () => {
  for (const project of [null, undefined, '']) {
    context.row = { kind: 'attention', caseKind: 'ops_watch', project };
    const result = vm.runInContext('listRowSub(row)', context);
    assert.equal(result, '');
    assert.doesNotMatch(result, /null|undefined|^ · | · $/);
  }
});

test('Issueとクローズの番号表示はプロジェクト名に続く', () => {
  context.row = { kind: 'issue', project: 'owner/repo', desk: 123, number: 7 };
  assert.equal(vm.runInContext('listRowSub(row)', context), 'repo · #123');
  context.row = {
    kind: 'close',
    project: 'owner/repo',
    desk: 123,
    number: 7,
    pc: 'pc1',
  };
  assert.equal(
    vm.runInContext('listRowSub(row)', context),
    'repo · #123 · Gitea番号 7 · 依頼元PC pc1',
  );
});
