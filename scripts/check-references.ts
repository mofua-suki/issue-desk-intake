import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

// 製品・資料が、このリポジトリに無い資料やファイル（消えた docs/*.md、Goへ置き換えた旧Node実装の
// server/src/*.mjs など）を指していないかを確かめる。参照先の中身は読まず、パスの実在だけを見る。
// 他リポジトリ（Worker・精算アプリ・相談先のプロジェクト）を指す正当な参照は、理由付きで
// scripts/check-references-allow.json に置く。テスト・テストの入力・プロジェクトの雛形は対象外。

const toolRoot = fileURLToPath(new URL('../', import.meta.url));
const allowFile = 'scripts/check-references-allow.json';

type Allow = { file: string; path: string; reason: string };

function sourceFiles(root: string): string[] {
  // check-ts-quality.ts と同じく、Gitを読まずに作業ツリーを辿る。
  const caches = new Set(['node_modules', '.git', '.tmp', '.pnpm-store']);
  const outputs = new Set(['client/dist', 'server/bin']);
  const files: string[] = [];
  const walk = (directory: string) => {
    for (const entry of fs.readdirSync(path.join(root, directory), {
      withFileTypes: true,
    })) {
      const file = directory ? `${directory}/${entry.name}` : entry.name;
      if (caches.has(entry.name) || outputs.has(file)) continue;
      if (entry.isDirectory()) walk(file);
      else if (entry.isFile()) files.push(file);
    }
  };
  walk('');
  return files.sort();
}

const inspected = (file: string) =>
  /\.(?:md|[cm]?ts|[cm]?js|go|sh|ya?ml|json|service|timer|txt)$|(?:^|\/)(?:Dockerfile|Caddyfile)$|\.Dockerfile$/.test(
    file,
  ) &&
  !/(?:^|\/)(?:test|testdata)\//.test(file) &&
  !/(?:_test\.go|\.test\.[cm]?ts)$/.test(file) &&
  !file.startsWith('server/internal/projects/templates/') &&
  file !== allowFile;

// リポジトリの最上位の置き場から始まり、拡張子で終わるパス。
const reference =
  /(?<![\w./-])((?:\.\.?\/)*(?:api|client|deploy|docs|scripts|server|shared|skills|test)\/[\w./-]*[\w-]\.(?:mjs|cjs|mts|cts|json|yaml|yml|txt|md|ts|js|go|sh))(?![\w])(?!\.\w)/g;

function exists(root: string, candidate: string): boolean {
  if (path.posix.normalize(candidate).startsWith('../')) return false;
  const full = path.join(root, candidate);
  if (fs.existsSync(full)) return true;
  // TypeScript の import は .js で .ts・.mts を指す。
  return (
    full.endsWith('.js') &&
    ['.ts', '.mts'].some((ext) => fs.existsSync(full.replace(/\.js$/, ext)))
  );
}

function checkReferences(root: string): number {
  const allows: Allow[] = JSON.parse(
    fs.readFileSync(path.join(root, allowFile), 'utf8'),
  );
  let exitCode = 0;
  const allowed = new Map<string, Allow>();
  for (const allow of allows) {
    const key = `${allow.file}|${allow.path}`;
    if (
      typeof allow.reason !== 'string' ||
      allow.reason.trim().length < 8 ||
      allowed.has(key)
    ) {
      console.error(`許可一覧の項目に理由がないか重複しています: ${key}`);
      exitCode = 1;
    }
    allowed.set(key, allow);
  }
  const used = new Set<string>();
  for (const file of sourceFiles(root).filter(inspected)) {
    const lines = fs.readFileSync(path.join(root, file), 'utf8').split('\n');
    lines.forEach((line, index) => {
      for (const match of line.matchAll(reference)) {
        const target = match[1];
        // 導入した依存の中（node_modules）は作業ツリーごとに有無が変わるので見ない。
        if (target.includes('node_modules/')) continue;
        const relative = path.posix.normalize(
          path.posix.join(path.posix.dirname(file), target),
        );
        // コード中の相対パスは基準（作業ディレクトリ・生成先など）がさまざまなので、
        // 根からとそのファイルの場所からの両方を試す。
        const candidates = [target.replace(/^(?:\.\.?\/)+/, ''), relative];
        if (candidates.some((candidate) => exists(root, candidate))) continue;
        const key = `${file}|${target}`;
        if (allowed.has(key)) {
          used.add(key);
          continue;
        }
        console.error(
          `存在しない参照です: ${file}:${index + 1}: ${target}（現行の参照先へ直すか消す。他リポジトリなら理由を ${allowFile} に書く）`,
        );
        exitCode = 1;
      }
    });
  }
  for (const key of allowed.keys())
    if (!used.has(key)) {
      console.error(`検出されなくなった許可項目です。削除してください: ${key}`);
      exitCode = 1;
    }
  return exitCode;
}

// 配布先では skills/ に列挙されたディレクトリだけが並ぶ。
export function checkSkillDistribution(root: string): number {
  const targets: { kind: string; name: string }[] = JSON.parse(
    fs.readFileSync(path.join(root, 'chat-deploy.json'), 'utf8'),
  ).targets;
  const names = new Set(
    targets
      .filter((target) => target.kind === 'skill')
      .map((target) => target.name),
  );
  const skillsRoot = path.resolve(root, 'skills');
  let result = 0;
  const walk = (dir: string) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory()) walk(file);
      else if (entry.isFile() && entry.name.endsWith('.md')) {
        const lines = fs.readFileSync(file, 'utf8').split('\n');
        let fence: string | undefined;
        lines.forEach((line, index) => {
          if (fence) {
            const closing = line.match(/^ {0,3}(`+|~+)[ \t]*\r?$/);
            if (
              closing &&
              closing[1][0] === fence[0] &&
              closing[1].length >= fence.length
            )
              fence = undefined;
          } else {
            const opening = line.match(/^ {0,3}(`{3,}|~{3,})(.*)$/);
            if (opening && (opening[1][0] !== '`' || !opening[2].includes('`')))
              fence = opening[1];
          }
          const links = Array.from(
            line.matchAll(/!?\[[^\]]*\]\(\s*<?([^\s)>]+)>?(?:\s+[^)]*)?\)/g),
            (match) => match[1],
          );
          const definition =
            !fence && line.match(/^ {0,3}\[[^\]]+\]:\s*<?([^\s>]+)>?/);
          if (definition) links.push(definition[1]);
          for (const link of links) {
            if (/^(?:[a-z][a-z\d+.-]*:|\/|#)/i.test(link)) continue;
            let target: string;
            try {
              target = decodeURIComponent(link.split(/[?#]/, 1)[0]);
            } catch {
              target = link;
            }
            const resolved = path.resolve(path.dirname(file), target);
            const relative = path.relative(skillsRoot, resolved);
            const [skill] = relative.split(path.sep);
            let valid =
              !relative.startsWith('..' + path.sep) &&
              !path.isAbsolute(relative) &&
              names.has(skill);
            if (valid) {
              try {
                // 配布処理は各経路要素のシンボリックリンクをコピーしない。
                let component = path.dirname(file);
                for (const part of target.split('/')) {
                  component = path.resolve(component, part);
                  if (fs.lstatSync(component).isSymbolicLink()) {
                    valid = false;
                    break;
                  }
                }
                const realRoot = fs.realpathSync(path.join(skillsRoot, skill));
                const realTarget = fs.realpathSync(resolved);
                const realRelative = path.relative(realRoot, realTarget);
                valid =
                  valid &&
                  realRelative !== '..' &&
                  !realRelative.startsWith('..' + path.sep) &&
                  !path.isAbsolute(realRelative);
              } catch {
                valid = false;
              }
            }
            if (!valid) {
              console.error(
                `配布範囲で解決しないリンクです: ${path.relative(root, file)}:${index + 1}: ${link}`,
              );
              result = 1;
            }
          }
        });
      }
    }
  };
  for (const name of names) walk(path.join(skillsRoot, name));
  return result;
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  if (process.argv.length !== 2)
    throw Error('使い方: node scripts/check-references.ts');
  process.exitCode =
    checkReferences(toolRoot) | checkSkillDistribution(toolRoot);
}
