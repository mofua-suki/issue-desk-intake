#!/bin/sh
set -eu
if [ "$#" -eq 1 ] && [ "$1" = --help ]; then
  cat <<'HELP'
Usage: sh scripts/build-public-source.sh --target TARGET --repo REPOSITORY --ref REF --output DIRECTORY [--policy FILE]
       sh scripts/build-public-source.sh --target TARGET --registry FILE --output DIRECTORY
  --target TARGET     対象ID (従来形式では intake または worker)
  --repo REPOSITORY   入力 Git リポジトリ
  --ref REF           入力コミットの ref
  --output DIRECTORY  存在しない出力先
  --policy FILE       ローカル定義 (省略時 scripts/public-source-policy.json)
  --registry FILE     審査済み登録定義
HELP
  exit 0
fi
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
node - "$SCRIPT_DIR/public-source-policy.json" "$@" <<'NODE'
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');
const defaultPolicy = process.argv[2];
let temp;
let safeFailure;
let registered = process.argv.slice(3).includes('--registry');
try {
  const args = process.argv.slice(3), options = {};
  for (let i = 0; i < args.length; i += 2) {
    const key = args[i];
    if (!['--target', '--repo', '--ref', '--output', '--policy', '--registry'].includes(key) || !args[i + 1] || options[key]) throw Error('不正な引数: ' + key);
    options[key] = args[i + 1];
  }
  for (const key of ['--target', '--output']) if (!options[key]) throw Error('必須引数がありません: ' + key);
  registered = !!options['--registry'];
  let definition, ci, verifier, image, configId;
  if (registered) {
    if (options['--repo'] || options['--ref'] || options['--policy']) throw Error('登録方式の引数が不正です');
    const data = fs.readFileSync(options['--registry']);
    const registry = JSON.parse(data);
    const target = options['--target'];
    if (!/^[a-z0-9][a-z0-9-]*$/.test(target) || !registry || !Object.hasOwn(registry, target)) throw Error('未登録の対象です');
    definition = registry[target];
    const keys = ['repo', 'sha', 'reject', 'ci', 'verify', 'image'];
    const allowedKeys = [...keys, 'paths', 'replacements', 'terms', 'outputs', 'exclude'];
    if (!definition || typeof definition !== 'object' || Array.isArray(definition) || Object.keys(definition).some(k => !allowedKeys.includes(k)) || keys.some(k => !Object.hasOwn(definition, k))) throw Error('登録定義が不正です');
    if (typeof definition.repo !== 'string' || !path.isAbsolute(definition.repo) || typeof definition.sha !== 'string' || !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(definition.sha)) throw Error('入力定義が不正です');
    if (!['intake', 'worker'].includes(definition.ci) || !['intake', 'worker'].includes(definition.verify) || typeof definition.image !== 'string' || !/^(?:127\.0\.0\.1:5000\/)?[a-z0-9][a-z0-9._/-]*@sha256:[a-f0-9]{64}$/.test(definition.image)) throw Error('検査方式が不正です');
    options['--repo'] = definition.repo;
    options['--ref'] = definition.sha;
    ci = definition.ci;
    verifier = definition.verify;
    image = definition.image;
    configId = createHash('sha256').update(data).digest('hex');
  } else {
    for (const key of ['--repo', '--ref']) if (!options[key]) throw Error('必須引数がありません: ' + key);
    if (!['intake', 'worker'].includes(options['--target'])) throw Error('不正な対象');
    const policy = JSON.parse(fs.readFileSync(options['--policy'] || defaultPolicy, 'utf8'));
    definition = policy[options['--target']];
    ci = options['--target'];
  }
  const termsMode = registered && Object.hasOwn(definition, 'terms');
  if (termsMode) {
    if (!Array.isArray(definition.terms) || !Array.isArray(definition.paths ?? []) || !Array.isArray(definition.replacements ?? [])) throw Error('対応表が不正です');
    const froms = definition.terms.map(t => t && t.from);
    if (definition.terms.some(t => !t || typeof t !== 'object' || Array.isArray(t) || Object.keys(t).some(k => !['from', 'to'].includes(k)) || typeof t.from !== 'string' || !t.from || typeof t.to !== 'string') || new Set(froms).size !== froms.length || definition.terms.some(t => froms.some(f => t.to.includes(f)))) throw Error('対応表が不正です');
    definition.paths ??= [];
    definition.replacements ??= [];
  }
  if (!definition || !Array.isArray(definition.paths) || (!termsMode && !definition.paths.length) || !Array.isArray(definition.replacements) || !Array.isArray(definition.reject)) throw Error('対象定義が不正か収録パスが未承認です');
  const safePath = p => typeof p === 'string' && p.length > 0 && !p.startsWith('/') && !p.includes('\\') && p.split('/').every(s => s && s !== '.' && s !== '..' && s.toLowerCase() !== '.git');
  const blocked = p => /(^|\/)(\.env(?:\.|$)(?!example$)|\.ssh|\.aws|\.gnupg|node_modules|runtime|credentials?|secrets?)(\/|$)/i.test(p) || /(^|\/)(id_rsa|id_ed25519|.*\.(?:pem|key|p12|pfx))$/i.test(p);
  const workerRuntime = p => ci === 'worker' && (!registered || verifier === 'worker') &&
    /^internal\/runtime\/(?:[A-Za-z0-9_-]+\.go|testdata\/[A-Za-z0-9_-]+\.json)$/.test(p) &&
    !blocked(p.slice('internal/runtime/'.length)) && !/^(?:credentials?|secrets?)(?:[._-]|$)/i.test(path.posix.basename(p));
  const exclude = registered && definition.exclude !== undefined ? definition.exclude : [];
  if (!Array.isArray(exclude) || exclude.some(p => typeof p !== 'string' || !safePath(p.endsWith('/') ? p.slice(0, -1) : p))) throw Error('除外定義が不正です');
  const paths = definition.paths;
  if (new Set(paths).size !== paths.length || paths.some(p => !safePath(p) || (blocked(p) && !workerRuntime(p)))) throw Error('収録パスが不正または禁止されています');
  const aliases = definition.outputs === undefined ? {} : definition.outputs;
  if (!aliases || typeof aliases !== 'object' || Array.isArray(aliases) || Object.entries(aliases).some(([src, dest]) => !paths.includes(src) || !safePath(dest) || (blocked(dest) && !workerRuntime(dest)))) throw Error('出力対応が不正です');
  const outputName = name => Object.hasOwn(aliases, name) ? aliases[name] : name;
  for (const r of definition.replacements) if (!r || !safePath(r.path) || !paths.includes(r.path) || typeof r.from !== 'string' || !r.from || typeof r.to !== 'string' || (registered && Object.keys(r).some(k => !['path', 'from', 'to'].includes(k)))) throw Error('置換定義が不正です');
  if (definition.reject.some(x => typeof x !== 'string' || !x)) throw Error('検査定義が不正です');
  const repo = path.resolve(options['--repo']);
  const git = (...argv) => execFileSync('git', ['-C', repo, ...argv], {maxBuffer: 128 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe']});
  const commit = git('rev-parse', '--verify', '--end-of-options', options['--ref'] + '^{commit}').toString().trim();
  if (registered && commit !== options['--ref']) throw Error('固定SHAが一致しません');
  const entries = git('ls-tree', '-rz', '--full-tree', commit).toString('utf8').split('\0').filter(Boolean);
  const tree = new Map();
  for (const e of entries) { const m = /^(\d+) (\w+) ([0-9a-f]+)\t([\s\S]+)$/.exec(e); if (!m) throw Error('Git ツリーを解析できません'); tree.set(m[4], {mode: m[1], type: m[2], id: m[3]}); }
  const output = path.resolve(options['--output']);
  if (fs.existsSync(output) || fs.existsSync(output + '/.')) throw Error('出力先が既に存在します');
  let mvVersion;
  try { mvVersion = execFileSync('mv', ['--version'], {stdio: ['ignore', 'pipe', 'pipe']}).toString(); }
  catch { throw Error('出力の確定には GNU coreutils の mv が必要です'); }
  if (!/^mv \(GNU coreutils\) /m.test(mvVersion)) throw Error('出力の確定には GNU coreutils の mv が必要です');
  temp = fs.mkdtempSync(path.join(path.dirname(output), '.public-source-'));
  const workflow = '.github/workflows/verify.yml';
  const items = paths.filter(name => (!registered || tree.has(name)) && (!termsMode || !exclude.some(p => p.endsWith('/') ? name.startsWith(p) : name === p))).map(name => ({name, dest: outputName(name)}));
  if (!items.some(item => item.name === 'LICENSE' && item.dest === 'LICENSE')) items.push({name: 'LICENSE', dest: 'LICENSE', bundled: !(termsMode && tree.has('LICENSE') && !exclude.some(p => p === 'LICENSE'))});
  items.push({name: workflow, dest: workflow, bundled: true});
  let autoAddedCount = 0;
  if (registered) {
    const conflicts = (a, b) => a === b || a.startsWith(b + '/') || b.startsWith(a + '/');
    for (const [name, entry] of tree) {
      if (paths.includes(name) || name === 'LICENSE' || name === workflow || entry.type !== 'blob' || !['100644', '100755'].includes(entry.mode) || !safePath(name) || (blocked(name) && !workerRuntime(name)) || exclude.some(p => p.endsWith('/') ? name.startsWith(p) : name === p) || items.some(item => conflicts(name, item.dest))) continue;
      items.push({name, dest: name});
      autoAddedCount++;
    }
  }
  const outputPaths = items.map(item => item.dest);
  const seen = new Set();
  for (const p of outputPaths) {
    if (seen.has(p) || [...seen].some(other => p.startsWith(other + '/') || other.startsWith(p + '/'))) throw Error('出力先が衝突します');
    seen.add(p);
  }
  const failCheck = (check, outputPath, legacy) => {
    const confidential = [...definition.reject, ...definition.replacements.flatMap(r => [r.from, r.to]), ...(termsMode ? definition.terms.flatMap(t => [t.from, t.to]) : [])].filter(Boolean);
    if (!confidential.some(value => outputPath.includes(value)) && /^[A-Za-z0-9._/-]{1,200}$/.test(outputPath) && !outputPath.startsWith('/') && !outputPath.includes('..') && outputPath.split('/').every(part => part && part !== '.' && part.toLowerCase() !== '.git')) safeFailure = check + ': ' + outputPath;
    throw Error(legacy);
  };
  const formatFailure = (file, stderr) => {
    const lines = String(stderr || '').split(/\r\n|\r|\n/);
    const stages = lines.map(line => /^PUBLIC_SOURCE_STAGE:(install|format-write|collect|gofmt)$/.exec(line)).filter(Boolean);
    if (!stages.length) failCheck('整形に失敗', file, '整形に失敗');
    const confidential = [...definition.reject, ...definition.replacements.flatMap(r => [r.from, r.to]), ...(termsMode ? definition.terms.flatMap(t => [t.from, t.to]) : [])].flatMap(value => value.split(/\r\n|\r|\n/)).filter(Boolean);
    const paths = [os.tmpdir(), repo, path.dirname(repo), output, path.dirname(output), temp, path.dirname(defaultPolicy), options['--registry'] && path.dirname(path.resolve(options['--registry']))].filter(value => value && value !== path.parse(value).root);
    const secret = /(?:-----BEGIN (?:[A-Z ]*PRIVATE KEY|OPENSSH PRIVATE KEY)-----|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|glpat-[A-Za-z0-9_-]{20,})/;
    const sensitive = line => confidential.some(value => line.includes(value)) || paths.some(value => line.includes(value)) || secret.test(line);
    let tail = lines.filter(line => line.trim() && !line.startsWith('PUBLIC_SOURCE_STAGE:') && !line.startsWith('PUBLIC_SOURCE_FORMAT_FILE:')).slice(-3).map(line => {
      const cleaned = line.replace(/[\x00-\x1f\x7f-\x9f]/g, '');
      return sensitive(line) || sensitive(cleaned) ? '(非公開値を含むため省略)' : cleaned;
    }).join(' ').slice(0, 120) || '-';
    if (confidential.some(value => tail.includes(value)) || paths.some(value => tail.includes(value)) || secret.test(tail)) tail = '(非公開値を含むため省略)';
    const safeFile = typeof file === 'string' && /^[A-Za-z0-9._/-]{1,200}$/.test(file) && !file.startsWith('/') && !file.includes('..') && file.split('/').every(part => part && part !== '.' && part.toLowerCase() !== '.git') && !confidential.some(value => file.includes(value)) && !secret.test(file) && !paths.some(value => file.includes(value)) ? file : '-';
    safeFailure = '整形に失敗[' + stages.at(-1)[1] + ']: ' + safeFile + '｜' + tail;
    throw Error('整形に失敗');
  };
  const changed = [];
  for (const {name, dest: outputPath, bundled} of items) {
    const entry = tree.get(name);
    const useBundledLicense = bundled && name === 'LICENSE';
    const useBundledWorkflow = bundled && name === workflow;
    if (!useBundledLicense && !useBundledWorkflow && (!entry || entry.type !== 'blob' || !['100644', '100755'].includes(entry.mode))) failCheck('指定パスが通常ファイルではありません', outputPath, '指定パスが通常ファイルではありません: ' + name);
    const mode = !useBundledLicense && !useBundledWorkflow && entry.mode === '100755' ? 0o755 : 0o644;
    let data = useBundledLicense
      ? fs.readFileSync(path.join(path.dirname(defaultPolicy), '../deploy/public/LICENSE'))
      : useBundledWorkflow
        ? fs.readFileSync(path.join(path.dirname(defaultPolicy), '../deploy/public', ci + '-verify.yml'))
        : git('cat-file', 'blob', entry.id);
    const original = data;
    if (termsMode && [...definition.reject, ...definition.terms.map(t => t.from)].some(s => outputPath.includes(s))) failCheck('公開前検査に失敗', outputPath, '公開前検査に失敗');
    const replacements = bundled ? [] : definition.replacements.filter(r => r.path === name);
    if (termsMode && !replacements.length) {
      let content;
      try { content = new TextDecoder('utf-8', {fatal: true, ignoreBOM: true}).decode(data); } catch {
        if (definition.terms.some(t => data.includes(Buffer.from(t.from)))) failCheck('公開前検査に失敗', outputPath, '公開前検査に失敗');
      }
      if (content !== undefined && definition.terms.length) {
        const ordered = [...definition.terms].sort((a, b) => b.from.length - a.from.length);
        const pattern = new RegExp(ordered.map(t => t.from.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'g');
        const mapping = new Map(ordered.map(t => [t.from, t.to]));
        data = Buffer.from(content.replace(pattern, match => mapping.get(match)));
      }
    }
    if (replacements.length) {
      let content = new TextDecoder('utf-8', {fatal: true}).decode(data);
      for (const r of replacements) {
        if (content.includes(r.from)) { content = content.split(r.from).join(r.to); continue; }
        let mergeDir;
        try {
          mergeDir = fs.mkdtempSync(path.join(os.tmpdir(), 'public-source-merge-'));
          const files = ['ours', 'base', 'theirs'].map(file => path.join(mergeDir, file));
          for (const [index, value] of [r.to, r.from, content].entries()) fs.writeFileSync(files[index], value);
          content = execFileSync('git', ['merge-file', '-p', ...files], {cwd: mergeDir, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], maxBuffer: 128 * 1024 * 1024});
        } catch {
          failCheck('置換元と3方向マージが衝突', outputPath, '置換元と3方向マージが衝突: ' + name);
        } finally {
          if (mergeDir) fs.rmSync(mergeDir, {recursive: true, force: true});
        }
      }
      data = Buffer.from(content);
    }
    if (termsMode && !data.equals(original)) changed.push(outputPath);
    const content = data.toString('utf8');
    const knownSecrets = [
      /-----BEGIN (?:[A-Z ]*PRIVATE KEY|OPENSSH PRIVATE KEY)-----/,
      /\b(?:AKIA|ASIA)[A-Z0-9]{16}\b/,
      /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b/,
      /\bgithub_pat_[A-Za-z0-9_]{20,}\b/,
      /\bxox[baprs]-[A-Za-z0-9-]{10,}\b/,
    ];
    if (knownSecrets.some(pattern => pattern.test(content)) || [...definition.reject, ...(termsMode ? definition.terms.map(t => t.from) : [])].some(s => data.includes(Buffer.from(s)))) failCheck('公開前検査に失敗', outputPath, '公開前検査に失敗: ' + name);
    const dest = path.join(temp, outputPath);
    fs.mkdirSync(path.dirname(dest), {recursive: true});
    fs.writeFileSync(dest, data, {mode, flag: 'wx'});
    fs.chmodSync(dest, mode);
  }
  fs.chmodSync(temp, 0o755);
  const formatter = path.join(path.dirname(defaultPolicy), 'public-source-verifier.mts');
  const applyFormatted = (file, data) => {
    const content = data.toString('utf8');
    const knownSecrets = [/-----BEGIN (?:[A-Z ]*PRIVATE KEY|OPENSSH PRIVATE KEY)-----/, /\b(?:AKIA|ASIA)[A-Z0-9]{16}\b/, /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b/, /\bgithub_pat_[A-Za-z0-9_]{20,}\b/, /\bxox[baprs]-[A-Za-z0-9-]{10,}\b/];
    if (knownSecrets.some(pattern => pattern.test(content)) || [...definition.reject, ...definition.terms.map(t => t.from)].some(s => data.includes(Buffer.from(s)))) failCheck('公開前検査に失敗', file, '公開前検査に失敗');
    fs.writeFileSync(path.join(temp, file), data);
  };
  for (const file of changed.filter(file => /\.go$/i.test(file))) {
    let data;
    try { data = execFileSync(process.execPath, [formatter, temp, verifier, image, file], {stdio: ['ignore', 'pipe', 'pipe'], maxBuffer: 128 * 1024 * 1024}); }
    catch (error) { formatFailure(file, error.stderr); }
    applyFormatted(file, data);
  }
  if (verifier === 'intake' && changed.length) {
    let formatted;
    try {
      const result = JSON.parse(execFileSync(process.execPath, [formatter, temp, verifier, image, 'format-write'], {stdio: ['ignore', 'pipe', 'ignore'], maxBuffer: 128 * 1024 * 1024}));
      if (!result || typeof result !== 'object' || Array.isArray(result)) throw Error('invalid result');
      if (typeof result.errorFile === 'string' && typeof result.stderr === 'string') {
        formatFailure(items.some(item => item.dest === result.errorFile) ? result.errorFile : '', result.stderr);
      }
      if (Object.keys(result).length !== 1) throw Error('invalid result');
      formatted = result.files;
      if (!formatted || typeof formatted !== 'object' || Array.isArray(formatted)) throw Error('invalid result');
      for (const [file, value] of Object.entries(formatted)) {
        if (!items.some(item => item.dest === file) || typeof value !== 'string' || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(value)) throw Error('invalid result');
      }
    } catch { if (safeFailure) throw Error('整形に失敗'); failCheck('整形に失敗', '', '整形に失敗'); }
    for (const [file, value] of Object.entries(formatted)) applyFormatted(file, Buffer.from(value, 'base64'));
  }
  const operationFile = 'host-ssh.json';
  if (termsMode && items.some(item => item.name === operationFile)) {
    const hashes = new Map();
    for (const item of items) {
      if (item.bundled || item.name === operationFile) continue;
      const original = git('cat-file', 'blob', tree.get(item.name).id);
      const final = fs.readFileSync(path.join(temp, item.dest));
      if (original.equals(final)) continue;
      const before = createHash('sha256').update(original).digest('hex');
      const after = createHash('sha256').update(final).digest('hex');
      if (hashes.has(before) && hashes.get(before) !== after) failCheck('ハッシュの出力が一意ではありません', item.dest, 'ハッシュの出力が一意ではありません');
      hashes.set(before, after);
    }
    const operationPath = outputName(operationFile);
    const data = fs.readFileSync(path.join(temp, operationPath), 'utf8');
    const updated = data.replace(/(?<![0-9a-fA-F])[0-9a-fA-F]{64}(?![0-9a-fA-F])/g, hash => hashes.get(hash) ?? hash);
    applyFormatted(operationPath, Buffer.from(updated));
  }
  const runnerFile = 'deploy/nas-host/install-github-actions-runner.sh';
  const operationName = 'install-github-actions-runner';
  if (items.some(item => item.name === operationFile) && items.some(item => item.name === runnerFile)) {
    let operation;
    try { operation = JSON.parse(fs.readFileSync(path.join(temp, outputName(operationFile)), 'utf8')).operations?.[operationName]; }
    catch { /* Report the same actionable error for malformed definitions. */ }
    const operationText = fs.readFileSync(path.join(temp, outputName(operationFile)), 'utf8');
    const hashes = typeof operation === 'string' ? [...operation.matchAll(/(?<![0-9a-fA-F])[0-9a-fA-F]{64}(?![0-9a-fA-F])/g)].map(m => m[0]) : [];
    if (termsMode && typeof operation !== 'string') failCheck('runnerの固定SHA-256が一致しません', outputName(runnerFile), 'runnerの固定SHA-256が不正です');
    const actual = createHash('sha256').update(fs.readFileSync(path.join(temp, outputName(runnerFile)))).digest('hex');
    if (termsMode && hashes.length === 1) {
      const operationPath = path.join(temp, outputName(operationFile));
      const expected = JSON.parse(operationText);
      expected.operations[operationName] = operation.replace(hashes[0], actual);
      let updated;
      for (const match of operationText.matchAll(/"(?:\\.|[^"\\])*"/g)) {
        if (JSON.parse(match[0]) !== operation) continue;
        const chars = [...match[0].slice(1, -1).matchAll(/\\u[0-9a-fA-F]{4}|\\.|[^\\]/g)];
        const start = operation.indexOf(hashes[0]);
        const from = match.index + 1 + chars[start].index;
        const to = match.index + 1 + (chars[start + 64]?.index ?? match[0].length - 2);
        const candidate = operationText.slice(0, from) + actual + operationText.slice(to);
        if (JSON.stringify(JSON.parse(candidate)) === JSON.stringify(expected)) { updated = candidate; break; }
      }
      if (updated === undefined) failCheck('runnerの固定SHA-256が一致しません', outputName(runnerFile), 'runnerの固定SHA-256が不正です');
      if ([...definition.reject, ...definition.terms.map(t => t.from)].some(s => updated.includes(s))) failCheck('公開前検査に失敗', outputName(operationFile), '公開前検査に失敗');
      fs.writeFileSync(operationPath, updated);
    }
    if (hashes.length !== 1 || (termsMode ? !operation.includes(hashes[0]) : hashes[0] !== actual)) failCheck('runnerの固定SHA-256が一致しません', outputName(runnerFile), operationName + ': ' + operationFile + ' と ' + runnerFile + ' の固定 SHA-256 が一意でないか一致しません');
  }
  fs.chmodSync(temp, 0o755);
  let treeHash;
  if (registered) {
    const verifierScript = path.join(path.dirname(defaultPolicy), 'public-source-verifier.mts');
    treeHash = execFileSync(process.execPath, [verifierScript, temp, verifier, image], {encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore']}).trim();
  }
  // GNU mv -T -n avoids replacing an existing destination, including an empty directory.
  execFileSync('mv', ['-T', '-n', '--', temp, output], {stdio: 'pipe'});
  if (fs.existsSync(temp)) throw Error('出力先が既に存在します');
  temp = undefined;
  if (registered) {
    console.log('auto-added: ' + autoAddedCount);
    console.log('input-sha: ' + commit);
    console.log('config-sha256: ' + configId);
    console.log('tree-sha256: ' + treeHash);
    console.log('公開前検査: 成功');
  } else {
    for (const name of outputPaths) console.log(name);
    console.log('公開前検査: 成功 (' + outputPaths.length + ' files, ' + commit + ')');
  }
} catch (error) {
  console.error('公開ソース生成失敗: ' + (registered ? (safeFailure || '登録・生成・検査を完了できません') : error.message));
  process.exitCode = 1;
} finally {
  if (temp) fs.rmSync(temp, {recursive: true, force: true});
}
NODE
