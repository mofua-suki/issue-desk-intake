import { connection, connectionArgs, openDesk } from './desk-client.ts';
import { invokedAs } from './lib/invoked.ts';

const usage = `使い方:
  node scripts/failure-patterns.ts add --id <ID> --kind <種類> --what <内容> --cause <原因> --next <次の対応> --evidence <根拠> [--project <owner/repo>]
  node scripts/failure-patterns.ts list [--kind <種類>] [--project <owner/repo>] [--limit <件数>] [--page <ページ>]
運用代行を許可されたPC別トークンが必要です。--url と --token-file、または
ISSUE_DESK_URL と ISSUE_DESK_TOKEN_FILE を指定するか、PC接続設定を使ってください。`;

async function main(argv: string[]) {
  if (argv.length === 1 && argv[0] === '--help') {
    console.log(usage);
    return;
  }
  const parsed = connectionArgs(argv, usage);
  const [command, ...rest] = parsed.argv;
  const allowed =
    command === 'add'
      ? ['id', 'kind', 'project', 'what', 'cause', 'next', 'evidence']
      : command === 'list'
        ? ['kind', 'project', 'limit', 'page']
        : [];
  if (!allowed.length) throw Error(usage);
  const flags: Record<string, string> = {};
  for (let i = 0; i < rest.length; i += 2) {
    const key = rest[i].startsWith('--') ? rest[i].slice(2) : '';
    const value = rest[i + 1];
    if (
      !allowed.includes(key) ||
      Object.hasOwn(flags, key) ||
      !value ||
      value.startsWith('--')
    )
      throw Error(`引数を確認してください。\n${usage}`);
    flags[key] = value;
  }
  if (
    command === 'add' &&
    ['id', 'kind', 'what', 'cause', 'next', 'evidence'].some(
      (key) => !flags[key],
    )
  )
    throw Error(`必須項目を指定してください。\n${usage}`);
  const desk = await openDesk(connection(parsed));
  try {
    if (command === 'add') {
      console.log(
        JSON.stringify(
          await desk.call('POST', '/api/failure-patterns', flags),
          null,
          2,
        ),
      );
    } else {
      const query = new URLSearchParams(flags).toString();
      const result = await desk.call(
        'GET',
        `/api/failure-patterns${query ? `?${query}` : ''}`,
      );
      console.log(JSON.stringify(result, null, 2));
    }
  } finally {
    await desk.close();
  }
}

if (invokedAs(import.meta.url, process.argv[1], { ignoreCase: true }))
  main(process.argv.slice(2)).catch((error) => {
    console.error(error.message);
    process.exitCode = 1;
  });
