/* global require, process, Buffer */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const { createHash, randomBytes } = require('node:crypto');
const { isBlockingFinding } = require('./review-public-source-candidates.cjs');

function safe(file, directory = false) {
  if (!path.isAbsolute(file) || fs.realpathSync(file) !== path.normalize(file))
    throw Error('path');
  const st = fs.lstatSync(file);
  if (
    st.uid !== process.getuid() ||
    st.mode & 0o077 ||
    (directory ? !st.isDirectory() : !st.isFile() || st.nlink !== 1)
  )
    throw Error('unsafe');
}
function read(file) {
  safe(file);
  const bytes = fs.readFileSync(file);
  return [bytes, JSON.parse(bytes.toString('utf8'))];
}
function update(target, job, dir) {
  if (!job || typeof job.policy !== 'string') return;
  const [, record] = read(path.join(dir, target + '.registry-update.json'));
  const [candidate, evidence] = read(path.join(dir, target + '.json'));
  const [, review] = read(path.join(dir, target + '.ai-review.json'));
  const [original, policy] = read(job.policy);
  const sha = (s) => typeof s === 'string' && /^[a-f0-9]{64}$/.test(s);
  if (
    record.target !== target ||
    !Array.isArray(record.changed) ||
    !record.changed.length ||
    record.changed.some(
      (s) => !['source.replacements', 'source.paths'].includes(s),
    ) ||
    !sha(record.beforeConfigSha256) ||
    !sha(record.afterConfigSha256) ||
    policy.target !== target ||
    policy.configSha256 !== record.beforeConfigSha256 ||
    evidence.target !== target ||
    evidence.status !== 'prepared' ||
    evidence.configSha256 !== record.afterConfigSha256 ||
    typeof evidence.commit !== 'string' ||
    !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(evidence.commit) ||
    review.target !== target ||
    review.status !== 'clean' ||
    !Array.isArray(review.findings) ||
    review.findings.some(isBlockingFinding) ||
    review.commit !== evidence.commit ||
    review.candidateSha256 !==
      createHash('sha256').update(candidate).digest('hex')
  )
    return;
  // Replace only the literal top-level value, preserving all other bytes.
  const text = original.toString('utf8');
  if (!Buffer.from(text, 'utf8').equals(original)) return;
  const matches = [...text.matchAll(/"configSha256"\s*:\s*"([a-f0-9]{64})"/g)];
  if (matches.length !== 1 || matches[0][1] !== policy.configSha256) return;
  const match = matches[0];
  const offset = match.index + match[0].lastIndexOf(match[1]);
  const updated =
    text.slice(0, offset) + evidence.configSha256 + text.slice(offset + 64);
  const parsed = JSON.parse(updated);
  if (parsed.configSha256 !== evidence.configSha256) return;
  const suffix = randomBytes(12).toString('hex');
  const backup = job.policy + '.backup-' + suffix;
  const tmp = job.policy + '.tmp-' + suffix;
  try {
    fs.writeFileSync(backup, original, { flag: 'wx', mode: 0o600 });
    fs.writeFileSync(tmp, updated, { flag: 'wx', mode: 0o600 });
    safe(job.policy);
    if (!fs.readFileSync(job.policy).equals(original)) throw Error('changed');
    fs.renameSync(tmp, job.policy);
  } finally {
    fs.rmSync(tmp, { force: true });
  }
}
function run(args) {
  if (
    args.length !== 4 ||
    args[0] !== '--registry' ||
    args[2] !== '--prepared-dir'
  )
    return 1;
  try {
    safe(args[3], true);
    const [, jobs] = read(args[1]);
    if (!jobs || typeof jobs !== 'object' || Array.isArray(jobs)) return 1;
    for (const [target, job] of Object.entries(jobs)) {
      if (!/^[a-z0-9][a-z0-9-]{0,63}$/.test(target)) continue;
      try {
        update(target, job, args[3]);
      } catch {
        /* Existing sending checks decide. */
      }
    }
    return 0;
  } catch {
    return 1;
  }
}
process.exitCode = run(process.argv.slice(2));
