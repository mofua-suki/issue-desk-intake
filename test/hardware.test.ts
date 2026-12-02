import { strict as assert } from 'node:assert';
import { spawnSync } from 'node:child_process';
import {
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const operation = 'hardware';
const policy = JSON.parse(
  readFileSync(new URL('../host-ssh.json', import.meta.url), 'utf8'),
);

// 接続先の道具を偽物に置き換え、決まった行だけを読み、上限で切ることを確かめる。
// PATH は一時ディレクトリだけにし、渡していない道具（lspci・nvidia-smi など）が無い状態を作る。
const shared = ['grep', 'cat', 'head', 'nproc', 'yes'];
function which(name: string) {
  const found = spawnSync('/bin/sh', ['-c', `command -v ${name}`], {
    encoding: 'utf8',
  }).stdout.trim();
  assert.ok(found, name);
  return found;
}
function fixture(os: string, tools: Record<string, string>) {
  const dir = mkdtempSync(join(tmpdir(), 'hardware-'));
  for (const name of shared) symlinkSync(which(name), join(dir, name));
  const all: Record<string, string> = {
    hostname: "printf 'pc-name\\n'",
    uname: `printf '${os}\\n'`,
    ...tools,
  };
  for (const [name, body] of Object.entries(all)) {
    writeFileSync(join(dir, name), '#!/bin/sh\n' + body + '\n', {
      mode: 0o700,
    });
  }
  const result = spawnSync('/bin/sh', ['-c', policy.operations[operation]], {
    encoding: 'utf8',
    env: { PATH: dir },
  });
  rmSync(dir, { recursive: true, force: true });
  return result;
}

test('機器構成の固定操作は6台に限った読み取り専用の操作にする', () => {
  assert.deepEqual(policy.operationHosts[operation], [
    'gt12-pro',
    'a9-max',
    'x1-pro1',
    'x1-pro2',
    'nab-9s',
    'macbook-pro',
  ]);
  assert.ok(policy.readOnlyOperations.includes(operation));
  for (const host of policy.operationHosts[operation]) {
    assert.ok(policy.hosts[host], host);
  }
});

test('機器構成の固定操作は書き込み・リダイレクト・個体識別の値を含まない', () => {
  const command: string = policy.operations[operation];
  assert.doesNotMatch(command.replaceAll('2>&1', ''), />/);
  assert.doesNotMatch(command, /serial|uuid/i);
  assert.match(command, /timeout 20s nvidia-smi/);
  assert.match(command, /head -c 16384$/);
});

test('macOSでは決まった行だけを返す', () => {
  const result = fixture('Darwin', {
    sw_vers: "printf 'ProductVersion: 27.2\\n'",
    sysctl: "printf 'Mac16,1\\nApple M4 Pro\\n14\\n51539607552\\n'",
    system_profiler:
      "printf '      Chipset Model: Apple M4 Pro\\n      Total Number of Cores: 20\\n      Serial Number (system): ABC123\\n'",
    diskutil:
      "printf '   Device / Media Name:      APPLE SSD\\n   Disk Size:                1.0 TB\\n   Disk / Partition UUID:    0000\\n'",
  });
  assert.equal(result.status, 0, result.stderr);
  for (const part of [
    'host: pc-name',
    'Apple M4 Pro',
    'Total Number of Cores: 20',
    'Disk Size',
    'Device / Media Name',
    'ProductVersion: 27.2',
  ]) {
    assert.ok(result.stdout.includes(part), part);
  }
  assert.ok(!result.stdout.includes('ABC123'));
  assert.ok(!result.stdout.includes('UUID'));
});

test('Linuxでは決まった行だけを返し、仮想ディスクを除く', () => {
  const result = fixture('Linux', {
    lspci:
      "printf '00:02.0 VGA compatible controller: Intel GPU\\n00:1f.0 ISA bridge: Intel\\n01:00.0 3D controller: NVIDIA GPU\\n'",
    'nvidia-smi': "printf 'NVIDIA GeForce RTX 4090, 24564 MiB\\n'",
    timeout: 'shift; "$@"',
    lsblk: "printf 'nvme0n1 1T SSD\\nloop0 1M\\nzram0 4G\\nram0 1M\\n'",
  });
  assert.equal(result.status, 0, result.stderr);
  for (const part of [
    'VGA compatible controller',
    '3D controller',
    'RTX 4090, 24564 MiB',
    'nvme0n1 1T SSD',
  ]) {
    assert.ok(result.stdout.includes(part), part);
  }
  for (const part of ['ISA bridge', 'loop0', 'zram0', 'ram0']) {
    assert.ok(!result.stdout.includes(part), part);
  }
});

test('Linuxでは道具が無くても止まらず、出力は16KiBで切る', () => {
  const result = fixture('Linux', {
    lsblk: "yes 'nvme0n1 1T SSD' | head -c 40000",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.ok(result.stdout.startsWith('host: pc-name\n'));
  assert.ok(result.stdout.includes('nvme0n1 1T SSD'));
  assert.ok(!result.stdout.includes('controller'));
  assert.ok(!/not found|No such file/i.test(result.stdout), result.stdout);
  assert.equal(Buffer.byteLength(result.stdout), 16384);
});
