import test from 'node:test';
import assert from 'node:assert/strict';
import { requestPayload } from '../shared/src/request-rules.ts';

test('full_test は正しい形式のリポジトリ名と空の payload だけを受け付ける', () => {
  assert.deepEqual(
    requestPayload('full_test', 'mofua-suki/issue-desk-intake', {}),
    { payload: {} },
  );
  assert.ok(requestPayload('full_test', 'o/r', { extra: true }).problem);
  assert.ok(requestPayload('full_test', 'not-a-repo', {}).problem);
});
