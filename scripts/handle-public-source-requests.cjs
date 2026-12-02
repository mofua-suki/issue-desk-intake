/* global require, process, __dirname, __filename, console */
/* eslint-disable @typescript-eslint/no-require-imports */
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { Buffer } = require('node:buffer');
const env = process.env;
const root = env.PREPARATION_ROOT;
const requests = env.PUBLIC_SOURCE_REQUESTS_DIR;
const results = env.PUBLIC_SOURCE_RESULTS_DIR;
const validTarget = (s) => /^[a-z0-9][a-z0-9-]{0,63}$/.test(s);
function privateDir(p) {
  if (!p || !path.isAbsolute(p) || fs.realpathSync(p) !== p)
    throw Error('directory');
  const s = fs.lstatSync(p);
  if (
    !s.isDirectory() ||
    s.uid !== process.getuid() ||
    (s.mode & 0o7777) !== 0o700
  )
    throw Error('directory');
}
function readPrivate(p) {
  if (!path.isAbsolute(p) || fs.realpathSync(p) !== p)
    throw Error('configuration');
  const s = fs.lstatSync(p);
  if (
    !s.isFile() ||
    s.uid !== process.getuid() ||
    s.mode & 0o077 ||
    s.nlink !== 1
  )
    throw Error('configuration');
  return JSON.parse(fs.readFileSync(p, 'utf8'));
}
function writeResult(name, data) {
  const tmp = path.join(results, '.' + randomBytes(16).toString('hex'));
  try {
    fs.writeFileSync(tmp, JSON.stringify(data) + '\n', {
      mode: 0o600,
      flag: 'wx',
    });
    fs.renameSync(tmp, path.join(results, name + '.json'));
  } finally {
    fs.rmSync(tmp, { force: true });
  }
}
function run(target, mode, jobs) {
  let work, config;
  let disposable = false;
  const selected = target === 'all' ? Object.keys(jobs) : [target];
  const filtered = (object) =>
    Object.fromEntries(
      Object.entries(object).filter(([key]) => selected.includes(key)),
    );
  const save = (name, data) => {
    const file = path.join(config, name);
    fs.writeFileSync(file, JSON.stringify(data), { mode: 0o600 });
    return file;
  };
  try {
    work = fs.mkdtempSync(path.join(root, '.request-'));
    config = fs.mkdtempSync(path.join(root, '.request-config-'));
    const selectedJobs = filtered(jobs);
    for (const [id, job] of Object.entries(selectedJobs)) {
      if (!job || typeof job !== 'object' || Array.isArray(job))
        throw Error('configuration');
      selectedJobs[id] = { ...job };
      for (const key of ['registry', 'policy']) {
        if (job[key] !== undefined) {
          const data = readPrivate(job[key]);
          if (
            key === 'policy' &&
            data &&
            typeof data === 'object' &&
            !Array.isArray(data) &&
            Object.hasOwn(data, 'preparedRoot')
          )
            data.preparedRoot = work;
          selectedJobs[id][key] = save(id + '-' + key + '.json', data);
        }
      }
    }
    const childEnv = {
      ...env,
      JOBS_REGISTRY: save('jobs.json', selectedJobs),
      PREPARATION_ROOT: work,
    };
    if (env.MIRROR_REFRESH_REGISTRY) {
      const mirrors = filtered(readPrivate(env.MIRROR_REFRESH_REGISTRY));
      if (Object.keys(mirrors).length)
        childEnv.MIRROR_REFRESH_REGISTRY = save('mirrors.json', mirrors);
      else delete childEnv.MIRROR_REFRESH_REGISTRY;
    }
    if (env.PUBLIC_SOURCE_SCAN_CONFIG) {
      const scan = readPrivate(env.PUBLIC_SOURCE_SCAN_CONFIG);
      if (!Array.isArray(scan.exceptions)) throw Error('configuration');
      childEnv.PUBLIC_SOURCE_SCAN_CONFIG = save('scan.json', {
        ...scan,
        exceptions: scan.exceptions.filter((x) => selected.includes(x.target)),
      });
    }
    const childStdio = [
      'ignore',
      'pipe',
      'pipe',
      'ignore',
      'ignore',
      'ignore',
      'ignore',
      'ignore',
      'ignore',
      'ignore',
      9,
    ];
    const prep = spawnSync(
      'sh',
      [
        path.join(__dirname, '../deploy/nas/run-public-source-preparation.sh'),
        ...selected.flatMap((id) => ['--target', id]),
      ],
      {
        env: childEnv,
        encoding: 'utf8',
        stdio: childStdio,
        maxBuffer: 4 * 1024 * 1024,
      },
    );
    if (prep.stdout) process.stdout.write(prep.stdout);
    if (prep.stderr) process.stderr.write(prep.stderr);
    if (prep.error || prep.status !== 0) throw Error('preparation');
    const sendConfigured = [
      'SEND_PREPARED_DIR',
      'SEND_PREPARATION_ROOT',
      'SEND_CONFIRMATIONS_DIR',
      'SEND_ISSUER_REGISTRY',
    ].some((key) => env[key]);
    let output = '',
      sendFailed = false;
    if (mode !== 'prepare-only' && sendConfigured) {
      if (env.SEND_PREPARED_DIR && env.SEND_PREPARATION_ROOT)
        throw Error('sending configuration');
      delete childEnv.SEND_PREPARED_DIR;
      childEnv.SEND_PREPARATION_ROOT = work;
      const send = spawnSync(
        'sh',
        [
          path.join(__dirname, '../deploy/nas/run-public-source-sending.sh'),
          ...(target === 'all' ? ['--all'] : ['--target', target]),
        ],
        {
          env: childEnv,
          encoding: 'utf8',
          stdio: childStdio,
          maxBuffer: 4 * 1024 * 1024,
        },
      );
      output = send.stdout || '';
      if (output) process.stdout.write(output);
      if (send.stderr) process.stderr.write(send.stderr);
      sendFailed = Boolean(send.error || send.status !== 0);
    }
    const statuses = [];
    for (const id of selected) {
      const matches = [
        ...output.matchAll(
          /^([a-z0-9][a-z0-9-]{0,63}): (published|merged|waiting|failed|skipped|no-diff)(?:（[^\n]*）)?[ \t]*$/gm,
        ),
      ].filter((m) => m[1] === id);
      let status = matches.length
        ? matches.at(-1)[2]
        : sendFailed
          ? 'failed'
          : 'unknown';
      if (mode === 'prepare-only' || !sendConfigured) {
        const name = fs
          .readFileSync(path.join(work, '.latest-prepared'), 'utf8')
          .trim();
        if (!/^run-[0-9]+-[0-9]+$/.test(name))
          throw Error('preparation result');
        const evidence = readPrivate(path.join(work, name, id + '.json'));
        status = ['prepared', 'skipped', 'no-diff'].includes(evidence.status)
          ? evidence.status
          : 'failed';
      }
      writeResult(id, {
        target: id,
        status,
        finishedAt: new Date().toISOString(),
        mode,
      });
      statuses.push(status);
    }
    disposable =
      mode !== 'prepare-only' &&
      sendConfigured &&
      !sendFailed &&
      statuses.every((status) =>
        ['published', 'merged', 'skipped', 'no-diff'].includes(status),
      );
    if (sendFailed) process.exitCode = 1;
  } catch (e) {
    for (const id of selected)
      writeResult(id, {
        target: id,
        status: 'failed',
        finishedAt: new Date().toISOString(),
        mode,
      });
    throw e;
  } finally {
    if (config) fs.rmSync(config, { recursive: true, force: true });
    if (work && disposable) fs.rmSync(work, { recursive: true, force: true });
  }
}
function main() {
  privateDir(root);
  privateDir(requests);
  privateDir(results);
  const jobs = readPrivate(env.JOBS_REGISTRY);
  if (
    !jobs ||
    Array.isArray(jobs) ||
    typeof jobs !== 'object' ||
    !Object.keys(jobs).length ||
    Object.keys(jobs).some((x) => !validTarget(x) || x === 'all')
  )
    throw Error('configuration');
  for (const name of fs
    .readdirSync(requests)
    .filter((x) => x.endsWith('.request'))
    .sort()) {
    const file = path.join(requests, name);
    let fd,
      target,
      mode = 'send',
      reason,
      cleanupError,
      removed = false;
    try {
      const st = fs.lstatSync(file);
      if (
        !st.isFile() ||
        st.nlink !== 1 ||
        st.uid !== process.getuid() ||
        st.mode & 0o7177 ||
        st.size > 64
      )
        throw Error('invalid-file');
      fd = fs.openSync(
        file,
        fs.constants.O_RDONLY |
          fs.constants.O_NOFOLLOW |
          fs.constants.O_NONBLOCK,
      );
      const opened = fs.fstatSync(fd);
      if (opened.dev !== st.dev || opened.ino !== st.ino || opened.size > 64)
        throw Error('invalid-file');
      fs.unlinkSync(file);
      removed = true;
      const bytes = Buffer.alloc(65);
      const count = fs.readSync(fd, bytes, 0, bytes.length, 0);
      if (count > 64) throw Error('invalid-file');
      const lines = bytes.subarray(0, count).toString('utf8').split('\n');
      if (lines.at(-1) === '') lines.pop();
      target = lines[0];
      if (
        !validTarget(target || '') ||
        (target !== 'all' && !Object.hasOwn(jobs, target)) ||
        lines.length > 2 ||
        (lines.length === 2 && lines[1] !== 'prepare-only')
      )
        throw Error('invalid-request');
      if (lines.length === 2) mode = 'prepare-only';
    } catch (e) {
      reason =
        e.message === 'invalid-request' ? 'invalid-request' : 'invalid-file';
    } finally {
      if (fd !== undefined) fs.closeSync(fd);
      if (!removed)
        try {
          fs.unlinkSync(file);
        } catch (e) {
          if (e.code !== 'ENOENT') cleanupError = e;
        }
    }
    if (cleanupError) throw cleanupError;
    if (reason) {
      writeResult('_request-error', {
        reason,
        finishedAt: new Date().toISOString(),
      });
      continue;
    }
    const command =
      'exec 9<"$1"; flock -n -E 75 9 || exit $?; exec "$2" "$3" --locked "$4" "$5"';
    const locked = spawnSync(
      'sh',
      [
        '-c',
        command,
        'request-lock',
        root,
        process.execPath,
        __filename,
        target,
        mode,
      ],
      { env, stdio: 'inherit' },
    );
    if (locked.status === 75) {
      for (const id of target === 'all' ? Object.keys(jobs) : [target])
        writeResult(id, {
          target: id,
          status: 'busy',
          finishedAt: new Date().toISOString(),
          mode,
        });
    } else if (locked.error || locked.status !== 0) process.exitCode = 1;
  }
}
try {
  if (process.argv.length === 2) main();
  else if (process.argv.length === 5 && process.argv[2] === '--locked') {
    privateDir(root);
    privateDir(results);
    const dir = fs.statSync(root),
      fd = fs.fstatSync(9);
    if (!fd.isDirectory() || dir.dev !== fd.dev || dir.ino !== fd.ino)
      throw Error('lock');
    const lock = spawnSync('flock', ['-n', '-E', '75', '9'], {
      stdio: [
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        'ignore',
        9,
      ],
    });
    if (lock.error || lock.status !== 0) throw Error('lock');
    const target = process.argv[3],
      mode = process.argv[4],
      jobs = readPrivate(env.JOBS_REGISTRY);
    if (
      !validTarget(target) ||
      (target !== 'all' && !Object.hasOwn(jobs, target)) ||
      !['send', 'prepare-only'].includes(mode)
    )
      throw Error('request');
    run(target, mode, jobs);
  } else throw Error('arguments');
} catch {
  console.error('公開要求の処理に失敗しました');
  process.exitCode = 1;
}
