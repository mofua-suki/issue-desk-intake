import test from 'node:test';
import assert from 'node:assert/strict';
import vm from 'node:vm';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { applicationSource, compileSource } from '../scripts/source.ts';
import { sharedClientBuild } from './shared-client-build.ts';

const application = applicationSource();

function extractRange(startMarker: string, endMarker: string) {
  const start = application.source.indexOf(startMarker);
  const end = application.source.indexOf(endMarker, start);
  assert.ok(start >= 0 && end > start, `${startMarker} .. ${endMarker}`);
  return application.source.slice(start, end);
}

type Node = {
  tag: string;
  props: Record<string, unknown>;
  children: Node[];
};

function makeContext() {
  return vm.createContext({
    el: (
      tag: string,
      props: Record<string, unknown>,
      ...children: Node[]
    ): Node => ({ tag, props, children }),
    date: (iso: string) => iso.slice(0, 16).replace('T', ' '),
    shownProject: (p: string) => p,
    giteaNumber: (n: number) => `#${n}`,
    hint: (text: string): Node => ({ tag: 'p', props: { text }, children: [] }),
    deskRepositories: [],
    action: () => {},
    api: async () => ({}),
    $: () => null,
  });
}

const hostsSource = extractRange(
  '// 最後に読めた GET /api/hosts の応答',
  'async function hostsRefresh()',
);
const hostsRowClassStart = application.source.indexOf('const hostsRowClass =');
const hostsRowClassEnd = application.source.indexOf(
  '\nfunction hostsCell(',
  hostsRowClassStart,
);
assert.ok(hostsRowClassStart >= 0 && hostsRowClassEnd > hostsRowClassStart);
const hostsContext = makeContext();
vm.runInContext(
  compileSource(
    hostsSource +
      '\n' +
      application.source.slice(hostsRowClassStart, hostsRowClassEnd) +
      '\nObject.assign(globalThis, { hostsRowClass, setHostsState: (v: unknown) => { hostsState = v as HostsResponse | null; } });',
    'hosts-hold.ts',
  ),
  hostsContext,
);

const reviewSource = extractRange(
  'const usageReviewVerdictNames:',
  '// 要対応の「利用量の見直し',
);
const statsTableSource = extractRange(
  'const statsTable =',
  'function statsResult(',
);
const reviewContext = makeContext();
reviewContext.usageReviewSpeedResult = () => [];
vm.runInContext(
  compileSource(
    statsTableSource + '\n' + reviewSource,
    'usage-review-antigravity.ts',
  ),
  reviewContext,
);

test('各PCの停止表示は新鮮な v2 Worker の実行先別保留とホスト全体保留を区別する', () => {
  hostsContext.setHostsState({
    checkedAt: '2026-11-29T12:00:00Z',
    hosts: [],
  });
  const agyLimitHold = {
    reasons: [
      {
        kind: 'usage_limit',
        since: '2026-11-29T11:50:00Z',
        until: '2026-11-29T13:00:00Z',
        detail: 'Antigravity 5時間枠に到達',
        provider: 'antigravity',
        source: 'worker',
        limitKind: 'five_hour',
      },
    ],
  };

  const v2Host = {
    name: 'gt12',
    alive: true,
    updatedAt: '2026-11-29T11:59:00Z',
    intakeHoldVersion: 2,
    intakeHold: agyLimitHold,
  };
  const v2Text: string = hostsContext.hostsDrainText(v2Host);
  assert.match(v2Text, /^Antigravity 保留中（利用上限・解除見込み /);
  assert.equal(
    hostsContext.hostsRowClass(v2Host),
    'host-alive host-provider-held',
  );
  const v2Lines: string[] = hostsContext.hostsIntakeHoldLines(v2Host);
  assert.equal(v2Lines.length, 1);
  assert.match(v2Lines[0], /他実行先への配布は継続/);

  // 配布側と同じ6分未満（5分59秒）は実行先別保留、6分以上や未来時刻は alive=true でもホスト全体保留。
  const boundaryFreshHost = {
    ...v2Host,
    updatedAt: '2026-11-29T11:54:01Z',
  };
  assert.match(
    hostsContext.hostsDrainText(boundaryFreshHost),
    /^Antigravity 保留中（/,
  );
  for (const staleUpdatedAt of [
    '2026-11-29T11:54:00Z',
    '2026-11-29T11:50:00Z',
    '2026-11-29T12:01:00Z',
  ]) {
    const staleHost = { ...v2Host, alive: true, updatedAt: staleUpdatedAt };
    assert.match(
      hostsContext.hostsDrainText(staleHost),
      /^引き取り保留中（Antigravity: 利用上限/,
      staleUpdatedAt,
    );
    assert.equal(
      hostsContext.hostsRowClass(staleHost),
      'host-alive host-held',
      staleUpdatedAt,
    );
  }

  const authHoldHost = {
    name: 'gt12',
    alive: true,
    updatedAt: '2026-11-29T11:59:00Z',
    intakeHoldVersion: 2,
    intakeHold: {
      reasons: [
        {
          kind: 'auth_unavailable',
          since: '2026-11-29T11:55:00Z',
          detail: 'OAuth 再ログインが必要',
          provider: 'antigravity',
        },
      ],
    },
  };
  assert.equal(
    hostsContext.hostsDrainText(authHoldHost),
    'Antigravity 保留中（認証切れ）',
  );
  assert.equal(
    hostsContext.hostsRowClass(authHoldHost),
    'host-alive host-provider-held',
  );

  // 旧 Worker（intakeHoldVersion なし）とホスト全体保留は従来どおり PC 全体の保留として扱う。
  const olderHost = {
    name: 'old-pc',
    alive: true,
    updatedAt: '2026-11-29T11:59:00Z',
    intakeHold: agyLimitHold,
  };
  assert.match(hostsContext.hostsDrainText(olderHost), /^引き取り保留中（/);
  assert.equal(hostsContext.hostsRowClass(olderHost), 'host-alive host-held');

  const envHoldHost = {
    name: 'gt12',
    alive: true,
    updatedAt: '2026-11-29T11:59:00Z',
    intakeHoldVersion: 2,
    intakeHold: {
      reasons: [
        {
          kind: 'environment_hold',
          since: '2026-11-29T11:55:00Z',
          detail: '権限不足',
        },
        ...agyLimitHold.reasons,
      ],
    },
  };
  assert.match(
    hostsContext.hostsDrainText(envHoldHost),
    /引き取り保留中（実行環境の問題）.*Antigravity 保留中/,
  );
  assert.equal(hostsContext.hostsRowClass(envHoldHost), 'host-alive host-held');

  // environmentHold が既に出ているPCでは intakeHold の environment_hold を二重に出さない。
  const dedupEnvOnly = {
    name: 'gt12',
    alive: true,
    updatedAt: '2026-11-29T11:59:00Z',
    intakeHoldVersion: 2,
    environmentHold: { reason: '作業ツリー外の権限異常' },
    intakeHold: {
      reasons: [
        {
          kind: 'environment_hold',
          since: '2026-11-29T11:55:00Z',
          detail: '重複する詳細',
        },
      ],
    },
  };
  assert.equal(
    hostsContext.hostsDrainText(dedupEnvOnly),
    '実行環境の問題で停止中',
  );
  assert.deepEqual([...hostsContext.hostsIntakeHoldLines(dedupEnvOnly)], []);

  const dedupEnvWithAgy = {
    ...dedupEnvOnly,
    intakeHold: envHoldHost.intakeHold,
  };
  const dedupText: string = hostsContext.hostsDrainText(dedupEnvWithAgy);
  assert.doesNotMatch(dedupText, /引き取り保留中（実行環境の問題）/);
  assert.match(dedupText, /^実行環境の問題で停止中・Antigravity 保留中（/);
  const dedupLines: string[] =
    hostsContext.hostsIntakeHoldLines(dedupEnvWithAgy);
  assert.equal(dedupLines.length, 1);
  assert.match(dedupLines[0], /Antigravity 保留中/);
});

test('利用量の見直しと独立レビュー設定表示は antigravity を区別し旧応答互換を保つ', async () => {
  const flatten = (nodes: Node[]): Node[] =>
    nodes.flatMap((n) => [n, ...flatten(n.children)]);

  const baseRound = {
    round: 1,
    startDate: '2026-11-01',
    treatmentIssues: [],
    cost: {
      claude: { count: 1, unknown: 0, value: 1.5 },
      codex: { count: 1, unknown: 0, value: 100 },
    },
    verdict: {
      result: 'cost_only',
      reason: '費用だけ',
      providers: {},
    },
  };
  const twoProviderRows = flatten(
    reviewContext.usageReviewResult({ usageReview: { rounds: [baseRound] } }),
  ).filter((n) => n.tag === 'tr');
  assert.equal(twoProviderRows.length, 3); // header + claude + codex

  // 新サーバーが antigravity の項目を count=0 で返す回では antigravity の行を出さない。
  const zeroAgyRound = {
    ...baseRound,
    cost: {
      ...baseRound.cost,
      antigravity: { count: 0, unknown: 0, value: 0 },
    },
    comparison: {
      before: {
        from: '2026-10-25T00:00:00Z',
        to: '2026-11-01T00:00:00Z',
        days: 7,
      },
      after: {
        from: '2026-11-01T00:00:00Z',
        to: '2026-11-05T00:00:00Z',
        days: 4,
      },
      providers: {
        claude: {
          before: { perDay: 1, count: 1 },
          after: { perDay: 1, count: 1 },
          diffPerDay: 0,
          saved: 0,
        },
        codex: {
          before: { perDay: 10, count: 1 },
          after: { perDay: 10, count: 1 },
          diffPerDay: 0,
          saved: 0,
        },
        antigravity: {
          before: { perDay: 0, count: 0 },
          after: { perDay: 0, count: 0 },
          diffPerDay: 0,
          saved: 0,
        },
      },
    },
    verdict: {
      result: 'recouped',
      reason: '元が取れた',
      providers: {
        claude: { result: 'recouped', reason: 'ok' },
        codex: { result: 'recouped', reason: 'ok' },
        antigravity: { result: 'recouped', reason: 'ok' },
      },
    },
  };
  const zeroAgyRows = flatten(
    reviewContext.usageReviewResult({
      usageReview: { rounds: [zeroAgyRound] },
    }),
  ).filter((n) => n.tag === 'tr');
  assert.equal(zeroAgyRows.length, 3);

  // comparison の後だけ count > 0 のときは antigravity の行を出す。
  const afterOnlyAgy = {
    ...zeroAgyRound,
    comparison: {
      ...zeroAgyRound.comparison,
      providers: {
        ...zeroAgyRound.comparison.providers,
        antigravity: {
          before: { perDay: 0, count: 0 },
          after: { perDay: 10, count: 1 },
          diffPerDay: 10,
          saved: -40,
        },
      },
    },
  };
  const afterOnlyRows = flatten(
    reviewContext.usageReviewResult({
      usageReview: { rounds: [afterOnlyAgy] },
    }),
  ).filter((n) => n.tag === 'tr');
  assert.equal(afterOnlyRows.length, 4);

  const withAgy = {
    ...baseRound,
    cost: {
      ...baseRound.cost,
      antigravity: { count: 2, unknown: 0, value: 250 },
    },
    comparison: {
      before: {
        from: '2026-10-25T00:00:00Z',
        to: '2026-11-01T00:00:00Z',
        days: 7,
      },
      after: {
        from: '2026-11-01T00:00:00Z',
        to: '2026-11-05T00:00:00Z',
        days: 4,
      },
      providers: {
        claude: {
          before: { perDay: 1, count: 1 },
          after: { perDay: 1, count: 1 },
          diffPerDay: 0,
          saved: 0,
        },
        codex: {
          before: { perDay: 10, count: 1 },
          after: { perDay: 10, count: 1 },
          diffPerDay: 0,
          saved: 0,
        },
        antigravity: {
          before: { perDay: 50, count: 1 },
          after: { perDay: 40, count: 1 },
          diffPerDay: -10,
          saved: 40,
        },
      },
    },
  };
  const agyNodes = flatten(
    reviewContext.usageReviewResult({ usageReview: { rounds: [withAgy] } }),
  );
  const agyTrs = agyNodes.filter((n) => n.tag === 'tr');
  assert.equal(agyTrs.length, 4); // header + claude + codex + antigravity
  const agyCells = agyTrs[3].children.map((c) => String(c.props.text));
  assert.equal(agyCells[4], 'antigravity');
  assert.match(agyCells[5], /250（重み付き）/);
  assert.match(agyCells[7], /（重み付き）/);

  const defaults = {
    review: {
      mode: 'opposite',
      opposite: {
        claude: { provider: 'codex', model: 'gpt-main', effort: 'medium' },
        codex: { provider: 'claude', model: 'opus', effort: 'medium' },
        antigravity: { provider: 'codex', model: 'gpt-main', effort: 'medium' },
      },
      oppositeTiers: {
        light: {
          claude: { provider: 'codex', model: 'gpt-light', effort: 'low' },
          codex: { provider: 'claude', model: 'sonnet', effort: 'low' },
          antigravity: { provider: 'codex', model: 'gpt-light', effort: 'low' },
        },
      },
    },
  };
  const { destination, ui } = sharedClientBuild();
  const { overrideDefaultRows } = await import(
    pathToFileURL(join(destination, 'v', ui, 'request-list-outcomes.js')).href
  );
  const rows: [string, string][] = overrideDefaultRows('review', defaults);
  assert.ok(
    rows.some(
      ([k, v]) =>
        k === 'Antigravityで実装したIssue' && v.includes('Codex gpt-main'),
    ),
  );
  assert.ok(
    rows.some(
      ([k, v]) =>
        k === '低・Antigravityで実装' && v.includes('Codex gpt-light'),
    ),
  );
});

test('Antigravity が一時無効のときは新規依頼の選択肢を無効にし警告と既定値復元を抑える', () => {
  const inputsSource = extractRange(
    "const defaultsKey = 'issue-desk:new-request';",
    '// 利用者が選べる優先度。',
  );
  type MockEl = {
    tag: string;
    props: Record<string, unknown>;
    children: MockEl[];
    value: string;
    disabled: boolean;
    hidden: boolean;
    textContent: string;
    onchange?: () => void;
  };
  const makeEl = (
    tag: string,
    props: Record<string, unknown>,
    ...rawChildren: unknown[]
  ): MockEl => {
    const flat: MockEl[] = [];
    for (const child of rawChildren) {
      if (Array.isArray(child)) {
        for (const c of child) if (c) flat.push(c as MockEl);
      } else if (child) {
        flat.push(child as MockEl);
      }
    }
    const node: MockEl = {
      tag,
      props,
      children: flat,
      value: typeof props.value === 'string' ? props.value : '',
      disabled: props.disabled === true,
      hidden: props.hidden === true,
      textContent: typeof props.text === 'string' ? props.text : '',
    };
    if (tag === 'select') {
      const selected = flat.find((c) => c.props.selected === true) || flat[0];
      node.value = selected ? selected.value : '';
    }
    return node;
  };
  const storage = new Map<string, string>();
  const ctx = vm.createContext({
    el: makeEl,
    field: (_label: string, control: MockEl) => makeEl('div', {}, control),
    selectOption: (sel: MockEl, v: unknown) => {
      sel.value = String(v ?? '');
    },
    localStorage: {
      getItem: (k: string) => storage.get(k) ?? null,
      setItem: (k: string, v: string) => storage.set(k, v),
    },
    meta: {
      projects: [{ id: 'owner/repo', name: 'repo' }],
      providers: [
        { id: 'codex', name: 'Codex', ready: true },
        { id: 'claude', name: 'Claude', ready: true },
        {
          id: 'antigravity',
          name: 'Antigravity',
          ready: false,
          disabled: true,
          reason: 'Antigravityは一時無効です。',
          byProject: {
            'owner/repo': {
              ready: false,
              disabled: true,
              reason: 'Antigravityは一時無効です。',
            },
          },
        },
      ],
      consultationAntigravity: {
        id: 'antigravity',
        name: 'Antigravity',
        ready: false,
        disabled: true,
        reason: 'Antigravityは一時無効です。',
      },
    },
    providerDisableView: null as {
      disables: { provider: string; until: string }[];
    } | null,
  });
  vm.runInContext(
    compileSource(inputsSource, 'inputs-antigravity-disabled.ts'),
    ctx,
  );

  // 保存済みの前回選択が antigravity でも、一時無効なら codex へ戻す。
  storage.set(
    'issue-desk:new-request',
    JSON.stringify({
      project: 'owner/repo',
      provider: 'antigravity',
      consultationProvider: 'antigravity',
    }),
  );
  const restored = ctx.savedDefaults();
  assert.equal(restored.provider, 'codex');
  assert.equal(restored.consultationProvider, 'codex');

  // 新規依頼で codex 初期選択のとき、antigravity の option は「無効」表示かつ選択不可。
  const implNew = ctx.providerField(
    'codex',
    undefined,
    undefined,
    true,
    () => 'owner/repo',
  );
  const selectNode: MockEl = implNew.node.children[0].children[0];
  const agyOpt = selectNode.children.find((o) => o.value === 'antigravity');
  assert.ok(agyOpt);
  assert.equal(agyOpt.textContent, 'Antigravity（無効）');
  assert.equal(agyOpt.disabled, true);

  // 既存の保存値が antigravity の場合は無効の警告を出し、プロジェクト未選択でも未確認にしない。
  const implSaved = ctx.providerField(
    'antigravity',
    undefined,
    undefined,
    true,
    () => '',
  );
  const savedSelect: MockEl = implSaved.node.children[0].children[0];
  const savedAgyOpt = savedSelect.children.find(
    (o) => o.value === 'antigravity',
  );
  assert.ok(savedAgyOpt);
  assert.equal(savedAgyOpt.disabled, false);
  const savedWarning: MockEl = implSaved.node.children[1];
  assert.equal(savedWarning.hidden, false);
  assert.match(savedWarning.textContent, /無効/);
  assert.match(savedWarning.textContent, /配布されません/);

  // meta が ready=true でも live の providerDisableView に antigravity があれば無効扱いにする。
  ctx.meta.providers[2] = {
    id: 'antigravity',
    name: 'Antigravity',
    ready: true,
  };
  ctx.providerDisableView = {
    disables: [{ provider: 'antigravity', until: '2026-12-01T00:00:00Z' }],
  };
  const liveImpl = ctx.providerField(
    'codex',
    undefined,
    undefined,
    true,
    () => 'owner/repo',
  );
  const liveAgyOpt = liveImpl.node.children[0].children[0].children.find(
    (o: MockEl) => o.value === 'antigravity',
  );
  assert.equal(liveAgyOpt.textContent, 'Antigravity（無効）');
  assert.equal(liveAgyOpt.disabled, true);
});
