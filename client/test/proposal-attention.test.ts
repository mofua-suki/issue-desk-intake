import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import { compileSource } from '../scripts/source.ts';
import { uiError } from '../src/ui/models.ts';
import { attentionRows } from '../src/ui/request-classification.ts';

const source = ['app-api.ts', 'app-attention-alerts.ts']
  .map((file) =>
    fs.readFileSync(new URL('../src/ui/' + file, import.meta.url), 'utf8'),
  )
  .join('\n');
const run = new vm.Script(
  compileSource(source + '\nattentionRouteView;', 'attention.ts'),
);

const alert = {
  key: 'unfiled-proposal:owner/repo#1:10',
  kind: 'unfiled_proposal',
  state: 'waiting',
  project: 'owner/repo',
  number: 1,
  proposalId: null,
  commentId: 10,
  proposalStatus: 'rejected',
  stateLabel: '1時間超・採用拒否',
  reason: '案の形式が不正です（当時の詳細未保存）。',
};
const otherAlert = {
  ...alert,
  key: 'unfiled-proposal:owner/repo#2:20',
  number: 2,
  commentId: 20,
  reason: '別の依頼にある提案です。',
};
const candidate = {
  recordedReason: alert.reason,
  parseError: '案のJSONを読めません。',
  body: '<!-- issue-desk-proposal {bad} -->',
  fingerprint: 'abc',
};

function proposalAttention() {
  let children: any[] = [];
  const calls: string[] = [];
  const notice = { hidden: true, textContent: '' };
  const location = { hash: '' };
  const response = Promise.withResolvers<typeof candidate>();
  const alerts = [alert, otherAlert];
  let alertsResponse = Promise.resolve(alerts);
  const openRoute = run.runInNewContext({
    URLSearchParams,
    attentionRows,
    shownProject: (x: string) => x,
    el: (tag: string, attrs: any, ...children: any[]) => ({
      tag,
      disabled: false,
      ...attrs,
      children: children.flat(),
    }),
    head: (...args: string[]) => ({ tag: 'head', text: args.join(' ') }),
    $: (selector: string) =>
      selector === '#notice'
        ? notice
        : {
            replaceChildren: (...items: any[]) => {
              children = items;
            },
          },
    activeComposer: null,
    cancelTimer() {},
    providerDisableRoute() {},
    routeId: 0,
    routeHash: '',
    location,
    operations: 0,
    timer: null,
    polling: null,
    pollResume: false,
    liveProjects: null,
    liveEarly: null,
    listEntryTimer: null,
    holdReason: null,
    current: null,
    crypto: { randomUUID: () => 'id' },
    session: null,
    listNeutral: [],
    takeBootRead: () => null,
    uiError,
    requestJson: async (url: string) => {
      calls.push(url);
      return {
        response: { ok: true },
        value: url.startsWith('/api/proposals/dismissal?')
          ? await response.promise
          : await alertsResponse,
      };
    },
  });
  function nodes(items = children): any[] {
    return items.flatMap((node) => [node, ...nodes(node.children ?? [])]);
  }
  return {
    calls,
    notice,
    nodes,
    response,
    holdAlerts() {
      const pending = Promise.withResolvers<typeof alerts>();
      alertsResponse = pending.promise;
      return () => pending.resolve(alerts);
    },
    async open(row = alert) {
      location.hash = '#/attention/' + encodeURIComponent(row.key);
      await openRoute(row.key);
    },
    get dismissal() {
      const button = nodes().find((x) => x.text === '対応不要として整理');
      assert.ok(button);
      return button;
    },
  };
}

test('malformed proposal alert opens inspection with recorded and current reasons', async () => {
  const page = proposalAttention();
  await page.open();
  assert.ok(page.nodes().some((x) => x.text === `理由: ${alert.reason}`));
  const pending = page.dismissal.onClick();
  page.response.resolve(candidate);
  await pending;
  assert.equal(page.calls[0], '/api/attention/alerts');
  const query = new URLSearchParams(page.calls[1].split('?')[1]);
  assert.equal(query.get('proposalId'), '');
  assert.equal(query.get('commentId'), '10');
  assert.ok(
    page
      .nodes()
      .some((x) => x.text === `保存時の理由: ${candidate.recordedReason}`),
  );
  assert.ok(
    page
      .nodes()
      .some((x) => x.text === `現在の解析結果: ${candidate.parseError}`),
  );
  assert.ok(
    page.nodes().some((x) => x.tag === 'pre' && x.text === candidate.body),
  );
});

test('a late dismissal candidate leaves the other request open', async () => {
  const page = proposalAttention();
  await page.open();
  const pending = page.dismissal.onClick();
  await page.open(otherAlert);
  page.response.resolve(candidate);
  await pending;
  assert.ok(page.nodes().some((x) => x.text === `理由: ${otherAlert.reason}`));
  assert.ok(!page.nodes().some((x) => x.id === 'proposal-dismissal-reason'));
});

test('the previous request’s dismissal button does nothing during navigation', async () => {
  const page = proposalAttention();
  await page.open();
  const previousDismissal = page.dismissal;
  const releaseAlerts = page.holdAlerts();
  const navigation = page.open(otherAlert);
  assert.equal(page.dismissal, previousDismissal);

  const pending = previousDismissal.onClick();
  page.response.resolve(candidate);
  await pending;
  assert.deepEqual(page.calls, [
    '/api/attention/alerts',
    '/api/attention/alerts',
  ]);
  assert.equal(page.dismissal, previousDismissal);

  releaseAlerts();
  await navigation;
  assert.ok(page.nodes().some((x) => x.text === `理由: ${otherAlert.reason}`));
});

test('dismissal candidate failure shows the notice and re-enables the button', async () => {
  const page = proposalAttention();
  await page.open();
  const button = page.dismissal;
  const pending = button.onClick();
  const disabledWhileLoading = button.disabled;
  page.response.reject(new Error('候補の取得に失敗しました。'));
  await pending;
  assert.equal(disabledWhileLoading, true);
  assert.equal(page.notice.hidden, false);
  assert.equal(page.notice.textContent, '候補の取得に失敗しました。');
  assert.equal(page.dismissal, button);
  assert.equal(button.disabled, false);
});

test('a late dismissal candidate failure leaves the other request untouched', async () => {
  const page = proposalAttention();
  await page.open();
  const pending = page.dismissal.onClick();
  await page.open(otherAlert);
  page.response.reject(new Error('候補の取得に失敗しました。'));
  await pending;
  assert.ok(page.nodes().some((x) => x.text === `理由: ${otherAlert.reason}`));
  assert.equal(page.notice.hidden, true);
});
