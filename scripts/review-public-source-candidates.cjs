/* global require, module, process, console */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { createHash, randomBytes } = require('node:crypto');
const { spawnSync } = require('node:child_process');
const { Buffer } = require('node:buffer');
const limit = 256 * 1024;
const reviewCriteria = {
  flag: 'Flag credentials, tokens, private keys, real internal endpoints (actual tailnet names, LAN addresses and internal service URLs), private repository names, real personal names and personally identifying information.',
  ignore:
    'Do not flag example names such as example.com, example.invalid, *.example.ts.net and example-nas; RFC 5737, RFC 6598 and loopback addresses; SSH or GPG public keys and test certificates; the publicly known owner mofua-suki and their repository names; or development PC names such as gt12-pro, a9-max, x1-pro1, x1-pro2, nab-9s and macbook-pro.',
};
const noteKinds = ['internal-endpoint', 'private-repository'];
const isBlockingFinding = (finding) => !noteKinds.includes(finding.kind);
const kinds = [
  'credential',
  'internal-endpoint',
  'private-repository',
  'personal-name',
  'personal-info',
  'other',
];
const schema = {
  type: 'object',
  additionalProperties: false,
  required: ['verdict', 'findings'],
  properties: {
    verdict: { enum: ['clean', 'flagged'] },
    findings: {
      type: 'array',
      items: {
        type: 'object',
        additionalProperties: false,
        required: ['path', 'kind'],
        properties: { path: { type: 'string' }, kind: { enum: kinds } },
      },
    },
  },
};
const oid = (s) =>
  typeof s === 'string' && /^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(s);
function safe(file, directory = false) {
  if (!path.isAbsolute(file) || fs.realpathSync(file) !== path.normalize(file))
    throw Error();
  const st = fs.lstatSync(file);
  if (
    st.isSymbolicLink() ||
    st.uid !== process.getuid() ||
    st.mode & 0o077 ||
    (directory ? !st.isDirectory() : !st.isFile() || st.nlink !== 1)
  )
    throw Error();
}
function provider() {
  const r = spawnSync(
    'sh',
    [
      path.join(process.env.HOME || '', '.issue-desk/desk-pc'),
      'get',
      '--path',
      '/api/provider-disables',
    ],
    { cwd: process.env.HOME, encoding: 'utf8', maxBuffer: 1024 * 1024 },
  );
  if (r.status !== 0 || r.error) return { reason: 'unavailable' };
  try {
    const v = JSON.parse(r.stdout);
    if (
      v.status !== 200 ||
      v.bodyType !== 'json' ||
      v.redacted !== false ||
      !v.body ||
      !Array.isArray(v.body.disables) ||
      !Array.isArray(v.body.providers)
    )
      throw Error();
    if (
      v.body.disables.some((d) => !d || typeof d.provider !== 'string') ||
      v.body.providers.some(
        (p) => !p || typeof p.id !== 'string' || typeof p.ready !== 'boolean',
      )
    )
      throw Error();
    const providers = ['codex', 'claude'];
    if (
      providers.some(
        (p) => v.body.providers.filter((x) => x.id === p).length !== 1,
      )
    )
      throw Error();
    const enabled = providers.filter(
      (p) => !v.body.disables.some((d) => d.provider === p),
    );
    if (!enabled.length) return { reason: 'disabled' };
    const selected = enabled.find(
      (p) => v.body.providers.find((x) => x.id === p).ready,
    );
    return selected ? { selected } : { reason: 'unavailable' };
  } catch {
    return { reason: 'unavailable' };
  }
}
function git(repo, args) {
  const env = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: '1',
    GIT_CONFIG_GLOBAL: '/dev/null',
    GIT_TERMINAL_PROMPT: '0',
    GIT_NO_LAZY_FETCH: '1',
    GIT_EXTERNAL_DIFF: '',
    GIT_DIFF_OPTS: '',
  };
  const r = spawnSync('git', ['-C', repo, ...args], {
    env,
    maxBuffer: 128 * 1024 * 1024,
  });
  if (r.status !== 0 || r.error) throw Error('git');
  return r.stdout;
}
function chunks(diff) {
  if (!diff.length) return [''];
  const text = diff.toString('utf8');
  if (!Buffer.from(text).equals(diff) || !text.startsWith('diff --git '))
    throw Error('error');
  const parts = text
    .split(/(?=^diff --git )/m)
    .filter(Boolean)
    .map((part) => {
      let inHunk = false;
      return part
        .split(/(?<=\n)/)
        .filter((line) => {
          if (line.startsWith('@@ ')) inHunk = true;
          return !inHunk || !line.startsWith('-');
        })
        .join('');
    });
  const result = [];
  let current = '';
  for (const part of parts) {
    if (Buffer.byteLength(part) > limit) throw Error('too-large');
    if (Buffer.byteLength(current) + Buffer.byteLength(part) > limit) {
      result.push(current);
      current = '';
    }
    current += part;
  }
  if (current) result.push(current);
  return result;
}
function answer(value) {
  if (
    !value ||
    !['clean', 'flagged'].includes(value.verdict) ||
    !Array.isArray(value.findings) ||
    Object.keys(value).sort().join(',') !== 'findings,verdict'
  )
    throw Error('invalid-answer');
  for (const f of value.findings) {
    if (
      !f ||
      Object.keys(f).sort().join(',') !== 'kind,path' ||
      !kinds.includes(f.kind) ||
      typeof f.path !== 'string' ||
      !f.path ||
      f.path.startsWith('/') ||
      f.path.includes('\\') ||
      [...f.path].some(
        (c) => c.charCodeAt(0) < 32 || c.charCodeAt(0) === 127,
      ) ||
      path.posix.normalize(f.path) !== f.path ||
      f.path.split('/').some((s) => !s || s === '.' || s === '..')
    )
      throw Error('invalid-answer');
  }
  if (
    (value.verdict === 'clean' && value.findings.some(isBlockingFinding)) ||
    (value.verdict === 'flagged' && value.findings.length === 0)
  )
    throw Error('invalid-answer');
  return value;
}
function inspect(selected, diff, timeout, publicTerms) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'public-review-'));
  try {
    const work = path.join(root, 'work');
    fs.mkdirSync(work, { mode: 0o700 });
    const schemaFile = path.join(root, 'schema.json'),
      output = path.join(root, 'answer.json');
    fs.writeFileSync(schemaFile, JSON.stringify(schema), { mode: 0o600 });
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
            schemaFile,
            '-o',
            output,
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
            JSON.stringify(schema),
          ];
    const env = {};
    for (const key of ['PATH', 'HOME', 'LANG'])
      if (process.env[key] !== undefined) env[key] = process.env[key];
    const r = spawnSync(selected, args, {
      cwd: work,
      env,
      input:
        `Inspect only added or changed (+) lines in this public diff. ${reviewCriteria.flag} ${reviewCriteria.ignore} Do not flag these public replacement terms: ${JSON.stringify(publicTerms)}. Return only the specified JSON with paths and kinds, never detected values.\n\n` +
        diff,
      encoding: 'utf8',
      timeout,
      killSignal: 'SIGKILL',
      maxBuffer: 4 * 1024 * 1024,
    });
    if (r.error && r.error.code === 'ETIMEDOUT') throw Error('timeout');
    if (r.error || r.status !== 0) throw Error('error');
    try {
      const parsed = JSON.parse(
        selected === 'codex' ? fs.readFileSync(output, 'utf8') : r.stdout,
      );
      return answer(
        selected === 'claude' && parsed.structured_output
          ? parsed.structured_output
          : parsed,
      );
    } catch {
      throw Error('invalid-answer');
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}
function writeRecord(dir, target, record) {
  const tmp = path.join(
    dir,
    `.${target}.${randomBytes(12).toString('hex')}.tmp`,
  );
  try {
    fs.writeFileSync(tmp, JSON.stringify(record) + '\n', {
      flag: 'wx',
      mode: 0o600,
    });
    fs.renameSync(tmp, path.join(dir, target + '.ai-review.json'));
  } finally {
    fs.rmSync(tmp, { force: true });
  }
}
function run(args, timeout = 900000) {
  if (
    args.length !== 4 ||
    args[0] !== '--registry' ||
    args[2] !== '--prepared-dir'
  )
    return 1;
  const [, registry, , dir] = args;
  let jobs;
  try {
    safe(registry);
    safe(dir, true);
    jobs = JSON.parse(fs.readFileSync(registry, 'utf8'));
    if (
      !jobs ||
      Array.isArray(jobs) ||
      typeof jobs !== 'object' ||
      !Object.keys(jobs).length ||
      Object.keys(jobs).some((t) => !/^[a-z0-9][a-z0-9-]{0,63}$/.test(t))
    )
      throw Error();
  } catch {
    return 1;
  }
  let failed = false;
  for (const [target, job] of Object.entries(jobs)) {
    let bytes, e;
    try {
      const file = path.join(dir, target + '.json');
      safe(file);
      bytes = fs.readFileSync(file);
      e = JSON.parse(bytes);
      if (
        e.target !== target ||
        !['prepared', 'no-diff', 'skipped'].includes(e.status)
      )
        throw Error();
      if (e.status !== 'prepared') continue;
    } catch {
      failed = true;
      try {
        writeRecord(dir, target, {
          target,
          status: 'failed',
          provider: null,
          commit: null,
          candidateSha256: bytes
            ? createHash('sha256').update(bytes).digest('hex')
            : null,
          findings: [],
          reason: 'error',
        });
      } catch {
        /* Cannot safely publish a result. */
      }
      console.log(`${target}: failed`);
      continue;
    }
    const record = {
      target,
      status: 'failed',
      provider: null,
      commit: oid(e.commit) ? e.commit : null,
      candidateSha256: createHash('sha256').update(bytes).digest('hex'),
      findings: [],
      reason: 'error',
    };
    try {
      if (!job || typeof job.registry !== 'string') throw Error('error');
      safe(job.registry);
      const registry = JSON.parse(fs.readFileSync(job.registry, 'utf8'));
      const publicRepo = registry?.[target]?.publicRepo;
      const terms = registry?.[target]?.source?.terms;
      if (
        terms !== undefined &&
        (!Array.isArray(terms) ||
          terms.some(
            (term) =>
              !term ||
              typeof term !== 'object' ||
              Array.isArray(term) ||
              typeof term.from !== 'string' ||
              !term.from ||
              typeof term.to !== 'string' ||
              Object.keys(term).some((key) => !['from', 'to'].includes(key)),
          ))
      )
        throw Error('error');
      if (
        terms &&
        (new Set(terms.map((term) => term.from)).size !== terms.length ||
          terms.some((term) =>
            terms.some((other) => term.to.includes(other.from)),
          ))
      )
        throw Error('error');
      const publicTerms = [
        ...new Set((terms || []).map((term) => term.to)),
      ].sort();
      if (
        typeof publicRepo !== 'string' ||
        !path.isAbsolute(publicRepo) ||
        !oid(e.commit) ||
        !oid(e.publicBase) ||
        !oid(e.generatedTree)
      )
        throw Error('error');
      const info = git(publicRepo, ['show', '-s', '--format=%T %P', e.commit])
        .toString('utf8')
        .trim()
        .split(' ');
      if (
        info.length !== 2 ||
        info[0] !== e.generatedTree ||
        info[1] !== e.publicBase
      )
        throw Error('error');
      const parts = chunks(
        git(publicRepo, [
          'diff',
          '--no-ext-diff',
          '--no-textconv',
          '--no-color',
          '--no-renames',
          e.publicBase,
          e.commit,
        ]),
      );
      const names = new Set(
        git(publicRepo, [
          'diff',
          '--no-ext-diff',
          '--no-textconv',
          '--no-color',
          '--no-renames',
          '--name-only',
          '-z',
          e.publicBase,
          e.commit,
        ])
          .toString('utf8')
          .split('\0')
          .filter(Boolean),
      );
      const choice = provider();
      if (!choice.selected) throw Error(choice.reason);
      record.provider = choice.selected;
      for (const part of parts) {
        const a = inspect(choice.selected, part, timeout, publicTerms);
        if (a.findings.some((finding) => !names.has(finding.path)))
          throw Error('invalid-answer');
        record.findings.push(...a.findings);
      }
      record.status = record.findings.some(isBlockingFinding)
        ? 'flagged'
        : 'clean';
      record.reason = null;
    } catch (err) {
      record.status = 'failed';
      record.findings = [];
      record.reason = [
        'disabled',
        'unavailable',
        'timeout',
        'invalid-answer',
        'too-large',
      ].includes(err.message)
        ? err.message
        : 'error';
    }
    try {
      writeRecord(dir, target, record);
    } catch {
      record.status = 'failed';
    }
    console.log(`${target}: ${record.status}`);
    if (record.status !== 'clean') failed = true;
  }
  return failed ? 1 : 0;
}
module.exports = { run, reviewCriteria, isBlockingFinding };
if (require.main === module) process.exitCode = run(process.argv.slice(2));
