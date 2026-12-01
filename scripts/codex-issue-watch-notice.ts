import crypto from 'node:crypto';
import { spawn } from 'node:child_process';
import path from 'node:path';

export type Notice = {
  kind: 'ops-watch';
  id: string;
  text: string;
  reason: string;
  issues: { repo: string; number: number }[];
  cause?: string;
};

const failures: Record<string, { text: string; reason: string }> = {
  unsupported: {
    text: 'Codexの追跡通知に必要な応答が対応していません。',
    reason: 'Codexの版と対応するRPCを確認してください。',
  },
  closed: {
    text: 'Codexの起票元の会話が閉じています。',
    reason:
      'この会話への通知は不要です。必要なら受付で対象を確認してください。',
  },
  offline: {
    text: 'Codexの配信先が見つかりません。',
    reason:
      'Codexが停止している可能性があります。必要なら起動状態を確認してください。',
  },
  unknown: {
    text: 'Codexの追跡通知を配信できたか確認できません。',
    reason:
      '受付で対象とCodexの接続状態を確認してください。同じ通知IDで照合します。',
  },
};

export function fallbackNotice(
  identity: { notificationId: string; targetId: string },
  issue: { project: string; number: number } | undefined,
  result: string,
): Notice {
  const category = result in failures ? result : 'unknown';
  const unanswered = result === 'unanswered';
  const suffix = unanswered ? 'unanswered' : category;
  const id = crypto
    .createHash('sha256')
    .update(identity.notificationId + ':' + suffix)
    .digest('hex')
    .slice(0, 32)
    .replace(/^(........)(....)(....)(....)(............)$/, '$1-$2-$3-$4-$5');
  const message = unanswered
    ? {
        text: 'Codexの元会話で対処を確認できません。',
        reason: '受付で原因と必要な対処を確認してください。',
      }
    : failures[category];
  return {
    kind: 'ops-watch',
    id,
    text: message.text + ' 対象 ' + identity.targetId,
    reason: message.reason,
    issues: issue ? [{ repo: issue.project, number: issue.number }] : [],
    ...(!unanswered && { cause: 'codex-watch-delivery:' + category }),
  };
}

export async function sendNotice(base: string, notice: Notice) {
  const child = spawn(
    'sh',
    [
      path.join(base, 'desk-pc'),
      'operation',
      '--method',
      'POST',
      '--path',
      '/api/v1/notices',
      '--body-file',
      '-',
    ],
    { stdio: ['pipe', 'pipe', 'ignore'], timeout: 12000 },
  );
  const response = new Promise<any>((resolve, reject) => {
    let output = '';
    child.stdout.setEncoding('utf8').on('data', (chunk) => {
      output += chunk;
      if (output.length > 65536) child.kill();
    });
    child.once('error', reject);
    child.once('close', (code) => {
      if (code !== 0) reject(Error('notice failed'));
      else {
        try {
          resolve(JSON.parse(output));
        } catch (error) {
          reject(error);
        }
      }
    });
  });
  child.stdin.on('error', () => child.kill());
  child.stdin.end(JSON.stringify(notice));
  const result = await response;
  if (
    ![200, 201].includes(result?.status) ||
    typeof result.body?.id !== 'string' ||
    !/^[a-f0-9-]{36}$/.test(result.body.id)
  )
    throw Error('notice not accepted');
}
