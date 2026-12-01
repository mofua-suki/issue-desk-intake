import { lstatSync, readdirSync, realpathSync, rmSync } from 'node:fs';
import { homedir } from 'node:os';
import path from 'node:path';

const inside = (base: string, target: string) =>
  target.startsWith(base + path.sep);
const exists = (p: string) => {
  try {
    lstatSync(p);
    return true;
  } catch (e: any) {
    if (e.code === 'ENOENT') return false;
    throw e;
  }
};
function repositoryRoot(): string | undefined {
  let dir = realpathSync(process.cwd());
  for (;;) {
    if (exists(path.join(dir, '.git'))) return dir;
    const parent = path.dirname(dir);
    if (parent === dir) return undefined;
    dir = parent;
  }
}
function checkTree(p: string, base: string, deployment: string): void {
  const resolved = realpathSync(p);
  if (
    !inside(base, resolved) ||
    resolved === deployment ||
    inside(deployment, resolved)
  )
    throw Error('許可範囲外へのリンクまたは配置先です');
  if (
    p.split(path.sep).includes('.git') ||
    resolved.split(path.sep).includes('.git')
  )
    throw Error('版管理用フォルダーは削除できません');
  const stat = lstatSync(p);
  if (stat.isDirectory())
    for (const child of readdirSync(p))
      checkTree(path.join(p, child), base, deployment);
}
const root = repositoryRoot();
const bases = [`/tmp/claude-${process.getuid!()}`];
if (root) bases.push(path.join(root, '.tmp'));
const deploymentPath = path.join(homedir(), 'Workspace', 'issue-desk-intake');
const deployment = exists(deploymentPath)
  ? realpathSync(deploymentPath)
  : deploymentPath;
const cwd = realpathSync(process.cwd());
const home = exists(homedir()) ? realpathSync(homedir()) : undefined;
if (home && inside(home, cwd) && cwd !== deployment && !inside(deployment, cwd))
  bases.push(path.join(cwd, '.tmp'));
let failed = false;
if (process.argv.length < 3) {
  console.error('使い方: clean-tmp.ts <パス>...');
  process.exitCode = 1;
}
for (const input of process.argv.slice(2)) {
  try {
    if (input.split('/').includes('..'))
      throw Error('.. を含むパスは指定できません');
    const target = path.resolve(input);
    const base = bases.find((b) => inside(b, target));
    if (!base || target.split(path.sep).includes('.git'))
      throw Error('許可された基準ディレクトリの下ではありません');
    if (
      exists(base) &&
      (realpathSync(base) !== base ||
        base === deployment ||
        inside(deployment, base))
    )
      throw Error('基準ディレクトリが安全ではありません');
    if (!exists(target)) {
      // 存在する祖先も確認し、存在しないパス経由のリンク越えを拒否する。
      let ancestor = path.dirname(target);
      while (!exists(ancestor)) ancestor = path.dirname(ancestor);
      const resolvedAncestor = realpathSync(ancestor);
      if (resolvedAncestor.split(path.sep).includes('.git'))
        throw Error('版管理用フォルダーは削除できません');
      if (
        ancestor === base
          ? resolvedAncestor !== base
          : inside(base, ancestor)
            ? !inside(base, resolvedAncestor)
            : resolvedAncestor !== ancestor
      )
        throw Error('許可範囲外です');
      if (base === deployment || inside(deployment, base))
        throw Error('配置先は削除できません');
      continue;
    }
    const realBase = realpathSync(base);
    if (realBase !== base || base === deployment || inside(deployment, base))
      throw Error('基準ディレクトリが安全ではありません');
    checkTree(target, base, deployment);
    rmSync(target, { recursive: true });
  } catch (e: any) {
    failed = true;
    console.error(`${input}: ${e.message}`);
  }
}
if (failed) process.exitCode = 1;
