import test from 'node:test';
import assert from 'node:assert/strict';
import { requestPayload } from '../shared/src/request-rules.ts';

test('pr_close は省略された issue と正の安全整数を扱う', () => {
  assert.deepEqual(requestPayload('pr_close', 'o/r', { number: 1 }), {
    payload: { number: 1 },
  });
  assert.deepEqual(requestPayload('pr_close', 'o/r', { number: 2, issue: 3 }), {
    payload: { number: 2, issue: 3 },
  });
  for (const value of [
    null,
    undefined,
    0,
    -1,
    1.5,
    Number.MAX_SAFE_INTEGER + 1,
    '1',
  ]) {
    assert.ok(requestPayload('pr_close', 'o/r', { number: value }).problem);
    assert.ok(
      requestPayload('pr_close', 'o/r', { number: 1, issue: value }).problem,
    );
  }
  assert.ok(requestPayload('pr_close', 'o/r', {}).problem);
});
