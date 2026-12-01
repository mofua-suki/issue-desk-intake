// 送信を止めない参考情報として、権限のある接続で失敗パターンを読む。
export async function showFailurePatternHints(
  call,
  project,
  kinds,
  log = console.error,
  remote = false,
) {
  if (!remote) {
    log('失敗パターンを読めなかったため、確認せず送信を続けます。');
    return;
  }
  const controller = new AbortController();
  let timer;
  try {
    const timeout = new Promise((_, reject) => {
      timer = setTimeout(() => {
        controller.abort();
        reject(Error('timeout'));
      }, 5000);
    });
    const read = async () => {
      const items = [];
      for (let page = 1; page <= 3; page++) {
        const query = new URLSearchParams({ limit: '200', page: String(page) });
        const route = `/api/failure-patterns?${query}`;
        const result = await call('GET', route, undefined, controller.signal);
        if (
          !Array.isArray(result?.items) ||
          typeof result.hasMore !== 'boolean' ||
          result.items.some(
            (item) =>
              !item ||
              typeof item.project !== 'string' ||
              typeof item.kind !== 'string' ||
              typeof item.next !== 'string' ||
              typeof item.at !== 'string' ||
              !Number.isFinite(Date.parse(item.at)),
          )
        )
          throw Error('invalid response');
        items.push(...result.items);
        if (!result.hasMore) break;
      }
      return items;
    };
    const items = (await Promise.race([read(), timeout])) as any[];
    for (const item of items
      .filter(
        (item) =>
          (!item.project || item.project === project) &&
          kinds.includes(item.kind),
      )
      .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
      .slice(0, 5))
      log(`失敗パターンの次の対応: ${item.next}`);
  } catch {
    log('失敗パターンを読めなかったため、確認せず送信を続けます。');
  } finally {
    clearTimeout(timer);
  }
}
