/* global require, module, process, console */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { spawnSync, execFileSync } = require('node:child_process');
const { Buffer } = require('node:buffer');
const { TextDecoder } = require('node:util');
const { createHash, randomBytes } = require('node:crypto');
const hash = (data) => createHash('sha256').update(data).digest('hex');
const configHash = (target, entry) =>
  hash(
    JSON.stringify({
      target,
      ...entry,
      source: { ...entry.source, sha: undefined },
    }),
  );
const gitEnv = () => ({
  PATH: process.env.PATH || '/usr/bin:/bin',
  HOME: '/nonexistent',
  GIT_CONFIG_NOSYSTEM: '1',
  GIT_CONFIG_GLOBAL: '/dev/null',
  GIT_TERMINAL_PROMPT: '0',
  GIT_NO_LAZY_FETCH: '1',
});
function git(repo, args) {
  return execFileSync('git', ['-C', repo, ...args], {
    env: gitEnv(),
    maxBuffer: 128 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'pipe'],
  }).toString('utf8');
}
function provider() {
  const home = process.env.HOME;
  if (!home) return null;
  const r = spawnSync(
    'sh',
    [
      path.join(home, '.issue-desk/desk-pc'),
      'get',
      '--path',
      '/api/provider-disables',
    ],
    { cwd: home, encoding: 'utf8', maxBuffer: 1024 * 1024 },
  );
  if (r.error || r.status !== 0) return null;
  try {
    const v = JSON.parse(r.stdout),
      b = v.body;
    if (
      v.status !== 200 ||
      v.bodyType !== 'json' ||
      v.redacted !== false ||
      !b ||
      !Array.isArray(b.disables) ||
      !Array.isArray(b.providers) ||
      b.disables.some((d) => !d || typeof d.provider !== 'string') ||
      b.providers.some(
        (p) => !p || typeof p.id !== 'string' || typeof p.ready !== 'boolean',
      )
    )
      return null;
    const names = ['codex', 'claude'];
    if (names.some((n) => b.providers.filter((p) => p.id === n).length !== 1))
      return null;
    return (
      names.find(
        (n) =>
          !b.disables.some((d) => d.provider === n) &&
          b.providers.find((p) => p.id === n).ready,
      ) || null
    );
  } catch {
    return null;
  }
}
const secrets = [
  /-----BEGIN (?:[A-Z ]*PRIVATE KEY|OPENSSH PRIVATE KEY)-----[\s\S]*?(?:-----END (?:[A-Z ]*PRIVATE KEY|OPENSSH PRIVATE KEY)-----|$)/g,
  /\b(?:AKIA|ASIA)[A-Z0-9]{16}\b/g,
  /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b/g,
  /\bgithub_pat_[A-Za-z0-9_]{20,}\b/g,
  /\bxox[baprs]-[A-Za-z0-9-]{10,}\b/g,
];
function redact(text, entry) {
  const values = [
    ...entry.source.reject,
    ...(entry.source.replacements || []).map((r) => r.from),
    ...(entry.source.terms || []).map((r) => r.from),
    entry.source.repo,
  ]
    .filter(Boolean)
    .sort((a, b) => b.length - a.length);
  for (const [i, value] of values.entries())
    text = text.split(value).join(`<<禁止語${i + 1}>>`);
  for (const pattern of secrets) text = text.replace(pattern, '<<秘密>>');
  return text;
}
function inspect(selected, current, previous, entry) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'public-fix-'));
  try {
    const work = path.join(dir, 'work'),
      answer = path.join(dir, 'answer.json'),
      schema = path.join(dir, 'schema.json');
    fs.mkdirSync(work, { mode: 0o700 });
    const shape = {
      type: 'object',
      additionalProperties: false,
      required: ['content'],
      properties: { content: { type: 'string' } },
    };
    fs.writeFileSync(schema, JSON.stringify(shape), { mode: 0o600 });
    const args =
      selected === 'codex'
        ? [
            'exec',
            '--ignore-user-config',
            '--ignore-rules',
            '--skip-git-repo-check',
            '--ephemeral',
            '--sandbox',
            'read-only',
            '--output-schema',
            schema,
            '-o',
            answer,
            '-C',
            work,
            '-',
          ]
        : [
            '-p',
            '--tools',
            '',
            '--permission-mode',
            'dontAsk',
            '--setting-sources',
            '',
            '--strict-mcp-config',
            '--disable-slash-commands',
            '--no-session-persistence',
            '--output-format',
            'json',
            '--json-schema',
            JSON.stringify(shape),
          ];
    const forbidden = [
      ...entry.source.reject,
      ...(entry.source.replacements || []).map((r) => r.from),
      ...(entry.source.terms || []).map((r) => r.from),
      entry.source.repo,
    ].filter(Boolean);
    if (
      forbidden.some((value) => args.some((arg) => arg.includes(value))) ||
      secrets.some((pattern) =>
        args.some((arg) => {
          pattern.lastIndex = 0;
          return pattern.test(arg);
        }),
      )
    )
      throw Error('unsafe arguments');
    const env = {};
    for (const key of ['PATH', 'HOME', 'LANG'])
      if (process.env[key] !== undefined) env[key] = process.env[key];
    const locations = [];
    for (const [i, line] of current.split('\n').entries()) {
      if (entry.source.reject.some((value) => line.includes(value)))
        locations.push(`${i + 1}: prohibited`);
      if (
        secrets.some((pattern) => {
          pattern.lastIndex = 0;
          return pattern.test(line);
        })
      )
        locations.push(`${i + 1}: secret`);
    }
    const input =
      'Create the complete public version as JSON content. Replace internal names, endpoints and personal names with public names. Keep previously removed portions removed. Remove all markers.\nDetected lines and kinds:\n' +
      locations.join('\n') +
      '\nCurrent source:\n' +
      redact(current, entry) +
      '\nPrevious public version:\n' +
      redact(previous, entry);
    if (
      forbidden.some((value) => input.includes(value)) ||
      secrets.some((pattern) => {
        pattern.lastIndex = 0;
        return pattern.test(input);
      })
    )
      throw Error('unsafe input');
    const r = spawnSync(selected, args, {
      cwd: work,
      env,
      input,
      encoding: 'utf8',
      timeout: 900000,
      killSignal: 'SIGKILL',
      maxBuffer: 4 * 1024 * 1024,
    });
    if (r.error || r.status !== 0) throw Error('AI failed');
    const parsed = JSON.parse(
      selected === 'codex' ? fs.readFileSync(answer, 'utf8') : r.stdout,
    );
    const value =
      selected === 'claude' && parsed.structured_output
        ? parsed.structured_output
        : parsed;
    if (
      !value ||
      Object.keys(value).join(',') !== 'content' ||
      typeof value.content !== 'string' ||
      /<<(?:禁止語\d+|秘密)>>/.test(value.content)
    )
      throw Error('AI answer');
    return value.content;
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}
function fix(target, job, output, reason, expectedSha, prepare) {
  const bytes = fs.readFileSync(job.registry),
    registry = JSON.parse(bytes),
    entry = registry[target],
    source = entry.source;
  source.paths ??= [];
  source.replacements ??= [];
  const selected = provider();
  if (!selected) return null;
  const sha = git(source.repo, [
    'rev-parse',
    '--verify',
    '--end-of-options',
    entry.ref + '^{commit}',
  ]).trim();
  if (!/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(sha) || sha !== expectedSha)
    throw Error('sha');
  const original = JSON.parse(bytes),
    names = new Set();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'public-fix-registry-'));
  try {
    const temp = path.join(dir, 'registry.json');
    for (;;) {
      const match =
        /^(?:公開前検査に失敗|置換元と3方向マージが衝突): (.+)$/.exec(
          reason || '',
        );
      if (!match) throw Error('reason');
      const reverse = Object.entries(source.outputs || {}).filter(
        ([, dest]) => dest === match[1],
      );
      if (reverse.length > 1) throw Error('ambiguous');
      const name = reverse.length ? reverse[0][0] : match[1];
      if (names.has(name)) throw Error('repeated failure');
      names.add(name);
      const info = git(source.repo, ['ls-tree', '-z', sha, '--', name]);
      const m = /^(100644|100755) blob ([a-f0-9]+)\t([^\0]+)\0$/.exec(info);
      if (!m || m[3] !== name) throw Error('file');
      const blob = execFileSync(
        'git',
        ['-C', source.repo, 'cat-file', 'blob', m[2]],
        {
          env: gitEnv(),
          maxBuffer: 128 * 1024 * 1024,
          stdio: ['ignore', 'pipe', 'pipe'],
        },
      );
      const current = new TextDecoder('utf-8', {
        fatal: true,
        ignoreBOM: true,
      }).decode(blob);
      if (!Buffer.from(current).equals(blob)) throw Error('encoding');
      const old = (original[target].source.replacements || []).filter(
        (r) => r.path === name,
      );
      const answer = inspect(
        selected,
        current,
        old.map((r) => r.to).join(''),
        original[target],
      );
      source.paths = [...new Set([...source.paths, name])];
      source.replacements = [
        ...source.replacements.filter((r) => r.path !== name),
        { path: name, from: current, to: answer },
      ];
      const desired = JSON.parse(JSON.stringify(registry));
      registry[target].ref = sha;
      fs.writeFileSync(temp, JSON.stringify(registry), { mode: 0o600 });
      let result;
      try {
        result = prepare({ ...job, registry: temp });
      } catch (err) {
        registry[target].ref = desired[target].ref;
        reason = err.safeReason;
        continue;
      }
      if (
        !['prepared', 'no-diff'].includes(result.status) ||
        result.evidence.inputSha !== sha
      )
        throw Error('retry');
      result.evidence.configSha256 = configHash(target, desired[target]);
      fs.writeFileSync(
        path.join(output, target + '.json'),
        JSON.stringify(result.evidence) + '\n',
        { flag: 'wx', mode: 0o600 },
      );
      fs.writeFileSync(
        path.join(output, target + '.registry-pending.json'),
        JSON.stringify({
          target,
          registry: job.registry,
          original: bytes.toString('base64'),
          entry: desired[target],
          files: [...names],
          before: configHash(target, original[target]),
          after: result.evidence.configSha256,
        }) + '\n',
        { flag: 'wx', mode: 0o600 },
      );
      return result.status;
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

module.exports = { fix };

function treeHash(root) {
  const digest = createHash('sha256');
  function visit(dir, prefix) {
    for (const name of fs.readdirSync(dir).sort()) {
      const rel = prefix ? prefix + '/' + name : name;
      const file = path.join(dir, name),
        st = fs.lstatSync(file);
      if (!st.isDirectory() && !st.isFile()) throw Error('tree');
      const data = st.isFile() ? fs.readFileSync(file) : Buffer.alloc(0);
      digest.update(
        JSON.stringify([
          rel,
          st.mode & 0o777,
          st.isDirectory() ? 'd' : 'f',
          data.length,
        ]),
      );
      digest.update('\0');
      digest.update(data);
      if (st.isDirectory()) visit(file, rel);
    }
  }
  visit(root, '');
  return digest.digest('hex');
}
function apply(jobsFile, output) {
  const jobs = JSON.parse(fs.readFileSync(jobsFile));
  const groups = new Map();
  for (const target of Object.keys(jobs)) {
    if (!/^[a-z0-9][a-z0-9-]{0,63}$/.test(target)) throw Error('target');
    const pending = path.join(output, target + '.registry-pending.json');
    if (!fs.existsSync(pending)) continue;
    const p = JSON.parse(fs.readFileSync(pending));
    if (
      p.target !== target ||
      p.registry !== jobs[target].registry ||
      !Array.isArray(p.files)
    )
      throw Error('pending');
    const record = fs.readFileSync(path.join(output, target + '.json'));
    const evidence = JSON.parse(record);
    const scan = JSON.parse(
      fs.readFileSync(path.join(output, target + '.scan.json')),
    );
    if (
      scan.status !== 'clean' ||
      scan.target !== target ||
      scan.candidateSha256 !== hash(record) ||
      scan.treeSha256 !== evidence.treeSha256 ||
      treeHash(path.join(output, target + '.tree')) !== evidence.treeSha256 ||
      evidence.configSha256 !== p.after ||
      p.after !== configHash(target, p.entry)
    )
      throw Error('scan');
    const original = Buffer.from(p.original, 'base64');
    const old = JSON.parse(original);
    if (!old[target] || p.before !== configHash(target, old[target]))
      throw Error('original');
    const oldEntry = JSON.parse(JSON.stringify(old[target])),
      newEntry = JSON.parse(JSON.stringify(p.entry));
    delete oldEntry.source.paths;
    delete oldEntry.source.replacements;
    delete newEntry.source.paths;
    delete newEntry.source.replacements;
    if (JSON.stringify(oldEntry) !== JSON.stringify(newEntry))
      throw Error('unauthorized change');
    const group = groups.get(p.registry) || { original, items: [] };
    if (!group.original.equals(original)) throw Error('concurrent');
    group.items.push(p);
    groups.set(p.registry, group);
  }
  for (const [file, group] of groups) {
    if (!path.isAbsolute(file) || fs.realpathSync(file) !== file)
      throw Error('registry');
    const st = fs.lstatSync(file);
    if (
      !st.isFile() ||
      st.isSymbolicLink() ||
      st.uid !== process.getuid() ||
      st.nlink !== 1 ||
      st.mode & 0o077
    )
      throw Error('registry');
    if (!fs.readFileSync(file).equals(group.original)) throw Error('changed');
    const registry = JSON.parse(group.original);
    for (const item of group.items) registry[item.target] = item.entry;
    const suffix = randomBytes(12).toString('hex');
    const backup = file + '.backup-' + suffix,
      tmp = file + '.tmp-' + suffix;
    const created = [],
      temporaryRecords = [];
    let committed = false;
    const updatedBytes = Buffer.from(JSON.stringify(registry) + '\n');
    try {
      fs.writeFileSync(backup, group.original, { flag: 'wx', mode: 0o600 });
      fs.writeFileSync(tmp, updatedBytes, {
        flag: 'wx',
        mode: 0o600,
      });
      if (!fs.readFileSync(file).equals(group.original)) throw Error('changed');
      for (const item of group.items) {
        const record = path.join(output, item.target + '.registry-update.json');
        const recordTmp = path.join(
          output,
          '.' + item.target + '.registry-update-' + suffix,
        );
        if (fs.existsSync(record)) throw Error('record exists');
        const prior = JSON.parse(group.original)[item.target].source;
        const changed = ['replacements', 'paths']
          .filter(
            (key) =>
              JSON.stringify(prior[key]) !==
              JSON.stringify(item.entry.source[key]),
          )
          .map((key) => 'source.' + key);
        fs.writeFileSync(
          recordTmp,
          JSON.stringify({
            target: item.target,
            files: item.files,
            changed,
            beforeConfigSha256: item.before,
            afterConfigSha256: item.after,
            backup: path.basename(backup),
          }) + '\n',
          { flag: 'wx', mode: 0o600 },
        );
        temporaryRecords.push([recordTmp, record]);
      }
      fs.renameSync(tmp, file);
      committed = true;
      for (const [recordTmp, record] of temporaryRecords) {
        fs.linkSync(recordTmp, record);
        created.push(record);
        fs.unlinkSync(recordTmp);
      }
      for (const item of group.items)
        fs.rmSync(path.join(output, item.target + '.registry-pending.json'), {
          force: true,
        });
    } catch (err) {
      if (committed && fs.readFileSync(file).equals(updatedBytes)) {
        const restore = file + '.restore-' + suffix;
        fs.writeFileSync(restore, group.original, { flag: 'wx', mode: 0o600 });
        fs.renameSync(restore, file);
        committed = false;
      }
      if (!committed) for (const f of created) fs.rmSync(f, { force: true });
      for (const [recordTmp] of temporaryRecords)
        fs.rmSync(recordTmp, { force: true });
      fs.rmSync(tmp, { force: true });
      throw err;
    }
  }
}
if (require.main === module) {
  try {
    if (process.argv.length !== 5 || process.argv[2] !== '--apply')
      throw Error('arguments');
    apply(process.argv[3], process.argv[4]);
  } catch {
    console.error('公開登録を更新できません');
    process.exitCode = 1;
  }
}
