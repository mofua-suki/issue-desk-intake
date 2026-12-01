#!/usr/bin/env node
/* global require, process, __dirname, console */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync, execFileSync } = require('node:child_process');

// Only accept differences that can be reproduced exactly by whole-token substitutions.
function infer(from, to) {
  const tokenize = (s) =>
    s.match(/[\p{L}\p{N}_./:@-]+|[^\p{L}\p{N}_./:@-]+/gu) || [];
  const a = tokenize(from),
    b = tokenize(to),
    result = [];
  if (a.length !== b.length) return null;
  for (let i = 0; i < a.length; i++) {
    if (a[i] === b[i]) continue;
    if (
      !/^[\p{L}\p{N}_./:@-]+$/u.test(a[i]) ||
      !/^[\p{L}\p{N}_./:@-]+$/u.test(b[i])
    )
      return null;
    result.push({ from: a[i], to: b[i] });
  }
  return result;
}
function apply(s, terms) {
  if (!terms.length) return s;
  const ordered = [...terms].sort((a, b) => b.from.length - a.from.length);
  const pattern = new RegExp(
    ordered.map((t) => t.from.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'),
    'g',
  );
  const map = new Map(ordered.map((t) => [t.from, t.to]));
  return s.replace(pattern, (m) => map.get(m));
}
function files(dir, prefix = '') {
  const out = new Map();
  for (const e of fs.readdirSync(path.join(dir, prefix), {
    withFileTypes: true,
  })) {
    const name = prefix ? prefix + '/' + e.name : e.name;
    if (e.isDirectory()) for (const [k, v] of files(dir, name)) out.set(k, v);
    else if (e.isFile()) out.set(name, fs.readFileSync(path.join(dir, name)));
    else throw Error('unexpected file');
  }
  return out;
}
let temp;
try {
  const args = process.argv.slice(2),
    opts = {};
  for (let i = 0; i < args.length; i += 2) {
    if (
      !['--registry', '--target', '--sha', '--output'].includes(args[i]) ||
      !args[i + 1] ||
      opts[args[i]]
    )
      throw Error('arguments');
    opts[args[i]] = args[i + 1];
  }
  if (
    ['--registry', '--target', '--sha', '--output'].some((k) => !opts[k]) ||
    !/^[a-z0-9][a-z0-9-]*$/.test(opts['--target']) ||
    !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(opts['--sha'])
  )
    throw Error('arguments');
  const registry = JSON.parse(fs.readFileSync(opts['--registry'], 'utf8'));
  const target = opts['--target'],
    entry = registry[target];
  if (
    !Object.hasOwn(registry, target) ||
    !entry ||
    !entry.source ||
    !Array.isArray(entry.source.replacements) ||
    Object.hasOwn(entry.source, 'terms')
  )
    throw Error('registry');
  const source = entry.source,
    candidates = new Map(),
    rejected = new Set();
  const perFile = new Map();
  for (const r of source.replacements) {
    if (
      !r ||
      typeof r.path !== 'string' ||
      typeof r.from !== 'string' ||
      !r.from ||
      typeof r.to !== 'string'
    )
      throw Error('replacement');
    const terms = infer(r.from, r.to);
    if (!terms) {
      rejected.add(r.path);
      continue;
    }
    perFile.set(r.path, [...(perFile.get(r.path) || []), ...terms]);
    for (const t of terms) {
      if (candidates.has(t.from) && candidates.get(t.from) !== t.to)
        candidates.set(t.from, null);
      else if (!candidates.has(t.from)) candidates.set(t.from, t.to);
    }
  }
  let terms = [...candidates]
    .filter(([, to]) => to !== null)
    .map(([from, to]) => ({ from, to }));
  terms = terms.filter(
    (t) => !terms.some((other) => t.to.includes(other.from)),
  );
  for (const r of source.replacements) {
    const fileTerms = perFile.get(r.path) || [];
    if (
      fileTerms.some(
        (t) => !terms.some((x) => x.from === t.from && x.to === t.to),
      ) ||
      apply(r.from, terms) !== r.to
    )
      rejected.add(r.path);
  }
  const migrated = {
    ...registry,
    [target]: {
      ...entry,
      source: {
        ...source,
        terms,
        exclude: [...new Set([...(source.exclude || []), ...rejected])],
      },
    },
  };
  delete migrated[target].source.replacements;
  temp = fs.mkdtempSync(path.join(os.tmpdir(), 'public-migration-'));
  const build = (definition, label) => {
    const reg = path.join(temp, label + '.json'),
      output = path.join(temp, label);
    fs.writeFileSync(
      reg,
      JSON.stringify({ [target]: { ...definition, sha: opts['--sha'] } }),
      { mode: 0o600 },
    );
    execFileSync(
      'sh',
      [
        path.join(__dirname, 'build-public-source.sh'),
        '--target',
        target,
        '--registry',
        reg,
        '--output',
        output,
      ],
      { stdio: 'ignore' },
    );
    return output;
  };
  const oldDir = build(source, 'old'),
    newDir = build(migrated[target].source, 'new');
  const oldFiles = files(oldDir),
    newFiles = files(newDir);
  const confidential = [...(source.reject || []), ...candidates.keys()].filter(
    Boolean,
  );
  const lines = [];
  for (const name of [
    ...new Set([...oldFiles.keys(), ...newFiles.keys()]),
  ].sort()) {
    const a = oldFiles.get(name),
      b = newFiles.get(name);
    if (
      a &&
      b &&
      a.equals(b) &&
      (fs.statSync(path.join(oldDir, name)).mode & 0o111) ===
        (fs.statSync(path.join(newDir, name)).mode & 0o111)
    )
      continue;
    const safeName =
      /^[A-Za-z0-9._/-]+$/.test(name) &&
      !confidential.some((s) => name.includes(s))
        ? name
        : '[非表示]';
    let added = 0,
      removed = 0;
    if (!a || !b) {
      const data = a || b;
      const count = data.length
        ? data.toString('utf8').split('\n').length -
          (data[data.length - 1] === 10 ? 1 : 0)
        : 0;
      if (a) removed = count;
      else added = count;
    } else if (!a.equals(b)) {
      const diff = spawnSync(
        'git',
        [
          'diff',
          '--no-index',
          '--numstat',
          '--',
          path.join(oldDir, name),
          path.join(newDir, name),
        ],
        { encoding: 'utf8' },
      );
      if (diff.status !== 0 && diff.status !== 1) throw Error('diff');
      const m = /^(\d+|-)\s+(\d+|-)\s/.exec(diff.stdout);
      if (!m) throw Error('diff');
      added = m[1] === '-' ? 'binary' : Number(m[1]);
      removed = m[2] === '-' ? 'binary' : Number(m[2]);
    }
    lines.push(
      JSON.stringify({
        path: safeName,
        type: !a ? 'added' : !b ? 'deleted' : 'changed',
        added,
        removed,
      }),
    );
  }
  const fd = fs.openSync(opts['--output'], 'wx', 0o600);
  try {
    fs.fchmodSync(fd, 0o600);
    fs.writeFileSync(fd, JSON.stringify(migrated, null, 2) + '\n');
  } catch (error) {
    fs.closeSync(fd);
    fs.unlinkSync(opts['--output']);
    throw error;
  }
  fs.closeSync(fd);
  process.stdout.write(lines.join('\n') + (lines.length ? '\n' : ''));
} catch {
  console.error(
    '移行に失敗しました。入力、生成環境、出力先を確認してください。',
  );
  process.exitCode = 1;
} finally {
  if (temp) fs.rmSync(temp, { recursive: true, force: true });
}
