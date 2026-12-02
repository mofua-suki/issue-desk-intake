import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  renameSync,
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
  const real = wrapper + '.real';
  renameSync(wrapper, real);
  writeFileSync(
    wrapper,
    `#!/bin/sh\nprintf '%s\\n' "$@" > '${dir}/args'\nexec sh '${real}' "$@"\n`,
  );
  const unit = readFileSync(
    path.resolve('deploy/nas/issue-desk-public-source.service'),
    'utf8',
  );
  const command = unit
    .split('\n')
    .find(
      (line) =>
        line.startsWith('ExecStart=') &&
        line.includes('run-public-source-preparation.sh'),
    )!
    .slice('ExecStart='.length)
    .replaceAll('__DIR__', dir);
  const run = () =>
    spawnSync('sh', ['-c', command], {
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

test('定時サービスの準備用ExecStart', () => {
  const f = fixture();
  try {
    const result = f.run();
    assert.equal(result.status, 0, result.stderr);
    assert.equal(readFileSync(path.join(f.dir, 'args'), 'utf8'), '--all\n');
    assert.equal(
      readFileSync(f.calls, 'utf8'),
      'mirror:one,two\nprepare:one,two\nscan:one,two\n',
    );
    const run = readFileSync(
      path.join(f.runs, '.latest-prepared'),
      'utf8',
    ).trim();
    for (const id of ['one', 'two'])
      assert.equal(existsSync(path.join(f.runs, run, id + '.json')), true);
  } finally {
    rmSync(f.dir, { recursive: true, force: true });
  }
});
