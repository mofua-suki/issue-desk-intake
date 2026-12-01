import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';

const repo = path.resolve(import.meta.dirname, '..');
const script = path.join(repo, 'deploy/clients/x1-ssh-accept.sh');
const hosts = JSON.parse(
  fs.readFileSync(path.join(repo, 'host-ssh.json'), 'utf8'),
).hosts;

function machine(t, name = 'x1-pro1') {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'x1-ssh-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const bin = path.join(dir, 'bin');
  const base = path.join(dir, 'root');
  const ssh = path.join(base, 'etc/ssh');
  fs.mkdirSync(bin);
  fs.mkdirSync(path.join(ssh, 'sshd_config.d'), { recursive: true });
  fs.writeFileSync(
    path.join(ssh, 'sshd_config'),
    'Include /etc/ssh/sshd_config.d/*.conf\n',
  );
  fs.writeFileSync(
    path.join(ssh, 'ssh_host_ed25519_key.pub'),
    'local public host key\n',
  );
  function command(name, body) {
    fs.writeFileSync(path.join(bin, name), `#!/bin/sh\n${body}\n`, {
      mode: 0o755,
    });
  }
  command('id', 'echo 0');
  command('uname', 'echo Linux');
  command('hostname', `echo ${name}`);
  command('getent', 'exit 0');
  command(
    'tailscale',
    `case "$*" in
    'debug prefs') echo "{\\"RunSSH\\":$RUN_SSH}" ;;
    'status --json') echo '{"Self":{"DNSName":"${name}.example."}}' ;;
    'ip -4') echo 100.64.0.2 ;;
  esac`,
  );
  command('ssh-keyscan', '[ "$ROUTE" = good ] || exit 1; echo scanned');
  command('ssh-keygen', 'echo "256 SHA256:hostkey host (ED25519)"');
  command(
    'sshd',
    `if [ "$1" = -t ]; then [ "$VALID" = yes ] || exit 1; exit 0; fi
    echo 'pubkeyauthentication yes'
    echo 'authenticationmethods any'
    echo 'forcecommand none'
    echo 'authorizedprincipalscommand none'
    if [ "$CONFLICT" = yes ]; then echo 'trustedusercakeys /other/ca'; else
      if [ -f "$ISSUE_DESK_SSH_ACCEPT_ROOT/etc/ssh/sshd_config.d/00-issue-desk-x1.conf" ]; then echo 'trustedusercakeys /etc/ssh/issue-desk-repair-ca.pub'; else echo 'trustedusercakeys none'; fi
    fi
    if [ -f "$ISSUE_DESK_SSH_ACCEPT_ROOT/etc/ssh/sshd_config.d/00-issue-desk-x1.conf" ]; then echo 'authorizedprincipalsfile /etc/ssh/issue-desk-principals/%u'; else echo 'authorizedprincipalsfile none'; fi`,
  );
  command('systemctl', '[ "$RELOAD" = yes ]');
  const run = (options = {}) =>
    spawnSync('sh', [script, '100.64.0.1', 'nas.example'], {
      encoding: 'utf8',
      env: {
        ...process.env,
        PATH: `${bin}:/usr/local/bin:/usr/bin:/bin`,
        ISSUE_DESK_SSH_ACCEPT_ROOT: base,
        SUDO_USER: 'user',
        RUN_SSH: 'false',
        ROUTE: 'good',
        VALID: 'yes',
        CONFLICT: 'no',
        RELOAD: 'yes',
        ...options,
      },
    });
  return { ssh, run };
}

test('両X1の登録に対応し繰り返しても受け入れ設定が変わらない', (t) => {
  for (const name of ['x1-pro1', 'x1-pro2']) {
    const pc = machine(t, name);
    const files = [
      'issue-desk-repair-ca.pub',
      'issue-desk-principals/user',
      'sshd_config.d/00-issue-desk-x1.conf',
    ];
    const first = pc.run();
    assert.equal(first.status, 0, first.stderr);
    const snapshot = files.map((f) =>
      fs.readFileSync(path.join(pc.ssh, f), 'utf8'),
    );
    assert.equal(snapshot[1], `${hosts[name].principal}\n`);
    const second = pc.run();
    assert.equal(second.status, 0, second.stderr);
    assert.deepEqual(
      files.map((f) => fs.readFileSync(path.join(pc.ssh, f), 'utf8')),
      snapshot,
    );
  }
});

test('経路と利用者の前提を満たさなければ理由を表示し変更しない', (t) => {
  const pc = machine(t);
  for (const [options, reason] of [
    [{ RUN_SSH: 'true' }, /Tailscale SSH/],
    [{ ROUTE: 'bad' }, /ホスト鍵/],
    [{ SUDO_USER: 'other' }, /user/],
    [{ VALID: 'no' }, /sshd設定/],
  ] as const) {
    const result = pc.run(options);
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, reason);
    assert.equal(
      fs.existsSync(path.join(pc.ssh, 'sshd_config.d/00-issue-desk-x1.conf')),
      false,
    );
  }
});

test('既存設定やファイルの競合は上書きせず止まり、再読込失敗時は書き込みを戻す', (t) => {
  const pc = machine(t);
  let result = pc.run({ CONFLICT: 'yes' });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /競合/);
  const ca = path.join(pc.ssh, 'issue-desk-repair-ca.pub');
  fs.writeFileSync(ca, 'existing CA\n');
  result = pc.run();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /競合/);
  assert.equal(fs.readFileSync(ca, 'utf8'), 'existing CA\n');
  fs.unlinkSync(ca);
  result = pc.run({ RELOAD: 'no' });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /元に戻しました/);
  assert.equal(fs.existsSync(ca), false);
  assert.equal(
    fs.existsSync(path.join(pc.ssh, 'issue-desk-principals/user')),
    false,
  );
  assert.equal(
    fs.existsSync(path.join(pc.ssh, 'sshd_config.d/00-issue-desk-x1.conf')),
    false,
  );
  result = pc.run();
  assert.equal(result.status, 0, result.stderr);
});

test('別利用者のprincipalや書き換え可能な設定ディレクトリがあれば拒否する', (t) => {
  const pc = machine(t);
  const principals = path.join(pc.ssh, 'issue-desk-principals');
  fs.mkdirSync(principals);
  fs.writeFileSync(path.join(principals, 'other'), 'other-principal\n');
  let result = pc.run();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /他の利用者/);
  assert.equal(
    fs.readFileSync(path.join(principals, 'other'), 'utf8'),
    'other-principal\n',
  );
  fs.unlinkSync(path.join(principals, 'other'));
  fs.chmodSync(principals, 0o777);
  result = pc.run();
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /権限が安全ではありません/);
  assert.equal(
    fs.existsSync(path.join(pc.ssh, 'sshd_config.d/00-issue-desk-x1.conf')),
    false,
  );
});
