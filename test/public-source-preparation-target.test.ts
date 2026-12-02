import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  copyFileSync,
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';

function fixture() {
  const dir = mkdtempSync(path.join(tmpdir(), 'preparation-target-'));
  const nas = path.join(dir, 'deploy/nas'),
    scripts = path.join(dir, 'scripts'),
    runs = path.join(dir, 'runs');
  for (const p of [nas, scripts, runs])
    mkdirSync(p, { recursive: true, mode: 0o700 });
  const wrapper = path.join(nas, 'run-public-source-preparation.sh');
  copyFileSync(
    path.resolve('deploy/nas/run-public-source-preparation.sh'),
    wrapper,
  );
  const jobs = path.join(dir, 'jobs.json'),
    mirrors = path.join(dir, 'mirrors.json'),
    scan = path.join(dir, 'scan.json');
  const save = (p: string, value: unknown) =>
    writeFileSync(p, JSON.stringify(value), { mode: 0o600 });
  save(jobs, { one: {}, two: {} });
  save(mirrors, { one: {}, two: {} });
  save(scan, { exceptions: [{ target: 'one' }, { target: 'two' }] });
  const calls = path.join(dir, 'calls');
  writeFileSync(
    path.join(scripts, 'refresh-public-source-mirrors.cjs'),
    `const fs=require('fs'); const ids=Object.keys(JSON.parse(fs.readFileSync(process.argv[2]))); for(const id of ids) fs.writeFileSync(${JSON.stringify(dir)}+'/mirror-'+id,'updated'); fs.appendFileSync(${JSON.stringify(calls)},'mirror:'+ids+'\\n');`,
  );
  writeFileSync(
    path.join(scripts, 'run-public-source-jobs.sh'),
    `#!/bin/sh\nnode - "$@" <<'NODE'\nconst fs=require('fs'); const a=process.argv; const jobs=JSON.parse(fs.readFileSync(a[a.indexOf('--registry')+1])); const out=a[a.indexOf('--output')+1]; fs.mkdirSync(out); for(const id of Object.keys(jobs)) fs.writeFileSync(out+'/'+id+'.json','{}'); fs.appendFileSync(${JSON.stringify(calls)},'prepare:'+Object.keys(jobs)+'\\n');\nNODE\n`,
  );
  writeFileSync(
    path.join(scripts, 'scan-public-source-candidates.cjs'),
    `const fs=require('fs'); const scan=JSON.parse(fs.readFileSync(process.argv[2])); fs.appendFileSync(${JSON.stringify(calls)},'scan:'+scan.exceptions.map(x=>x.target)+'\\n');`,
  );
  const run = (...args: string[]) =>
    spawnSync('sh', [wrapper, ...args], {
      encoding: 'utf8',
      env: {
        ...process.env,
        JOBS_REGISTRY: jobs,
        PREPARATION_ROOT: runs,
        MIRROR_REFRESH_REGISTRY: mirrors,
        PUBLIC_SOURCE_SCAN_CONFIG: scan,
      },
    });
  return { dir, runs, calls, jobs, run };
}

test('安全でないジョブ登録は対象選択前に拒否する', () => {
  for (const invalid of ['permissions', 'symlink']) {
    const f = fixture();
    try {
      if (invalid === 'permissions') chmodSync(f.jobs, 0o660);
      else {
        renameSync(f.jobs, f.jobs + '.real');
        symlinkSync(f.jobs + '.real', f.jobs);
      }
      const result = f.run('--target', 'one');
      assert.equal(result.status, 1, invalid);
      assert.equal(existsSync(f.calls), false);
      assert.deepEqual(readdirSync(f.runs), []);
    } finally {
      rmSync(f.dir, { recursive: true, force: true });
    }
  }
});

test('引数なし', () => {
  const f = fixture();
  try {
    const result = f.run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /--target.*--all/);
    assert.equal(existsSync(f.calls), false);
    assert.deepEqual(readdirSync(f.runs), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('--targetと--all併用', () => {
  const f = fixture();
  try {
    const result = f.run('--target', 'one', '--all');
    assert.equal(result.status, 1);
    assert.match(result.stderr, /併用/);
    assert.equal(existsSync(f.calls), false);
    assert.deepEqual(readdirSync(f.runs), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('--target で指定した対象だけ準備', () => {
  const f = fixture();
  try {
    const result = f.run('--target', 'one');
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      readFileSync(f.calls, 'utf8'),
      'mirror:one\nprepare:one\nscan:one\n',
    );
    const run = readFileSync(
      path.join(f.runs, '.latest-prepared'),
      'utf8',
    ).trim();
    assert.deepEqual(
      JSON.parse(
        readFileSync(path.join(f.runs, run + '.targets.json'), 'utf8'),
      ),
      ['one'],
    );
    assert.deepEqual(readdirSync(path.join(f.runs, run)), ['one.json']);
    assert.equal(existsSync(path.join(f.dir, 'mirror-one')), true);
    assert.equal(existsSync(path.join(f.dir, 'mirror-two')), false);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('未登録の対象名', () => {
  const f = fixture();
  try {
    const result = f.run('--target', 'missing');
    assert.equal(result.status, 1);
    assert.equal(existsSync(f.calls), false);
    assert.deepEqual(readdirSync(f.runs), []);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});

test('複数の --target と --all は選んだ全対象を準備する', () => {
  for (const args of [['--target', 'one', '--target', 'two'], ['--all']]) {
    const f = fixture();
    try {
      const result = f.run(...args);
      assert.equal(result.status, 0, result.stderr);
      assert.equal(
        readFileSync(f.calls, 'utf8'),
        'mirror:one,two\nprepare:one,two\nscan:one,two\n',
      );
      const run = readFileSync(
        path.join(f.runs, '.latest-prepared'),
        'utf8',
      ).trim();
      assert.deepEqual(
        JSON.parse(
          readFileSync(path.join(f.runs, run + '.targets.json'), 'utf8'),
        ),
        ['one', 'two'],
      );
    } finally {
      rmSync(f.dir, { recursive: true, force: true });
    }
  }
});
