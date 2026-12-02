/* global require, process, console */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const { randomBytes } = require('node:crypto');
const { Buffer } = require('node:buffer');

try {
  const args = process.argv.slice(2);
  if (
    args.length < 1 ||
    args.length > 2 ||
    (args.length === 2 && args[1] !== '--prepare-only')
  )
    throw Error('arguments');
  const target = args[0];
  const content = target + '\n' + (args[1] ? 'prepare-only\n' : '');
  if (
    !/^[a-z0-9][a-z0-9-]{0,63}$/.test(target) ||
    Buffer.byteLength(content) > 64
  )
    throw Error('target');
  const registry = process.env.JOBS_REGISTRY;
  const dir = process.env.PUBLIC_SOURCE_REQUESTS_DIR;
  if (
    !registry ||
    !path.isAbsolute(registry) ||
    fs.realpathSync(registry) !== registry
  )
    throw Error('registry');
  const regStat = fs.lstatSync(registry);
  if (
    !regStat.isFile() ||
    regStat.uid !== process.getuid() ||
    regStat.mode & 0o077 ||
    regStat.nlink !== 1
  )
    throw Error('registry');
  const jobs = JSON.parse(fs.readFileSync(registry, 'utf8'));
  if (
    !jobs ||
    typeof jobs !== 'object' ||
    Array.isArray(jobs) ||
    !Object.keys(jobs).length ||
    Object.keys(jobs).some(
      (x) => !/^[a-z0-9][a-z0-9-]{0,63}$/.test(x) || x === 'all',
    ) ||
    (target !== 'all' && !Object.hasOwn(jobs, target))
  )
    throw Error('target');
  if (!dir || !path.isAbsolute(dir) || fs.realpathSync(dir) !== dir)
    throw Error('directory');
  const stat = fs.lstatSync(dir);
  if (
    !stat.isDirectory() ||
    stat.uid !== process.getuid() ||
    (stat.mode & 0o7777) !== 0o700
  )
    throw Error('directory');
  const id = randomBytes(16).toString('hex');
  const tmp = path.join(dir, '.' + id);
  try {
    const fd = fs.openSync(tmp, 'wx', 0o600);
    try {
      fs.fchmodSync(fd, 0o600);
      fs.writeFileSync(fd, content);
    } finally {
      fs.closeSync(fd);
    }
    fs.renameSync(tmp, path.join(dir, id + '.request'));
  } finally {
    fs.rmSync(tmp, { force: true });
  }
} catch {
  console.error('公開要求を作成できません');
  process.exitCode = 1;
}
