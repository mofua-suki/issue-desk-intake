import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';

const root = path.resolve(import.meta.dirname, '..');
const modulePath = path.join(root, 'deploy/nas-host/host-ssh-connect.sh');

function run(t, mode, input, code = 0, certificate = null, host = 'gt12-pro') {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'host-ssh-connect-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const bin = path.join(dir, 'bin');
  const work = path.join(dir, 'work');
  const publicWork = path.join(dir, 'public');
  fs.mkdirSync(bin);
  fs.mkdirSync(work);
  fs.mkdirSync(publicWork);
  if (certificate !== null)
    fs.writeFileSync(path.join(work, 'key-cert.pub'), certificate);
  fs.symlinkSync(process.execPath, path.join(bin, 'node'));
  fs.writeFileSync(
    path.join(bin, 'timeout'),
    `#!/bin/sh\nif [ "$MODE" = timeout ]; then shift 3; exec /usr/bin/timeout -k 1 0.2 "$@"; fi\nexec /usr/bin/timeout "$@"\n`,
    { mode: 0o755 },
  );
  fs.writeFileSync(
    path.join(bin, 'ssh'),
    `#!/bin/sh\nfor arg do last=$arg; done\nprintf '%s' "$last" > "$COMMAND_FILE"\ncase "$MODE" in\n shell) for arg do last=$arg; done; exec /bin/sh -c "$last" ;;\n forced) cat > "$RECEIVED"; exit "$FORCED_CODE" ;;\n secret) echo 'token confidential'; exit 7 ;;\n output) echo 'operation failed'; exit 7 ;;\n failure) exit 255 ;;\n failure-output) printf '%s\\n' 'Connection closed by authenticating user' 'private key confidential' 'token confidential' >&2; exit 255 ;;\n timeout) exec sleep 10 ;;\nesac\n`,
    { mode: 0o755 },
  );
  const inputFile = path.join(dir, 'input');
  fs.writeFileSync(inputFile, input);
  const reportFile = path.join(dir, 'report');
  const received = path.join(dir, 'received');
  const script = `set -eu
. "$MODULE"
work=$WORK public_work=$PUBLIC_WORK report=1 connection=failed exit_code=null summary=initial ticket=test
api_call() { cp "$work/result" "$REPORT_FILE"; }
trap cleanup EXIT
ssh_timeout=5600 destination=test known_dir=$WORK input=$INPUT repo=$ROOT ts_node=$NODE host=$HOST
run_connection
`;
  const result = spawnSync('sh', ['-c', script], {
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: `${bin}:/usr/bin:/bin`,
      MODE: mode,
      FORCED_CODE: String(code),
      RECEIVED: received,
      COMMAND_FILE: path.join(dir, 'command'),
      HOST: host,
      MODULE: modulePath,
      WORK: work,
      PUBLIC_WORK: publicWork,
      REPORT_FILE: reportFile,
      INPUT: inputFile,
      ROOT: root,
      NODE: process.execPath,
    },
  });
  assert.ok(fs.existsSync(reportFile), result.stderr);
  const report = JSON.parse(fs.readFileSync(reportFile, 'utf8'));
  assert.ok(!fs.existsSync(work));
  assert.ok(!fs.existsSync(publicWork));
  assert.match(result.stdout, /結果を報告しました/);
  return { result, report, received, dir, command: path.join(dir, 'command') };
}

test('固定操作がない通常シェルは入力を実行せず非0を報告して片付ける', (t) => {
  const marker = path.join(os.tmpdir(), `host-ssh-marker-${process.pid}`);
  t.after(() => fs.rmSync(marker, { force: true }));
  const { result, report } = run(t, 'shell', `touch '${marker}'\n`);
  assert.notEqual(result.status, 0);
  assert.equal(report.exitCode, result.status);
  assert.equal(report.connectionResult, 'connected');
  assert.match(report.summary, /出力なしで非0終了.*可能性/);
  assert.ok(!fs.existsSync(marker));
});

test('出力がある失敗は秘匿後に空になっても無出力と区別する', (t) => {
  for (const mode of ['secret', 'output']) {
    const { result, report } = run(t, mode, 'input\n');
    assert.equal(result.status, 7);
    assert.equal(report.exitCode, 7);
    assert.equal(report.connectionResult, 'connected');
    assert.doesNotMatch(report.summary, /出力なし/);
    assert.doesNotMatch(
      result.stdout + result.stderr + report.summary,
      /token confidential/,
    );
    if (mode === 'output') assert.match(report.summary, /operation failed/);
  }
});

test('強制操作は入力を受け取り成功と失敗の終了結果を保つ', (t) => {
  for (const code of [0, 7]) {
    const input = 'helper-base64\nrunner-base64\narchive payload\n';
    const { result, report, received } = run(t, 'forced', input, code);
    assert.equal(fs.readFileSync(received, 'utf8'), input);
    assert.equal(result.status, code);
    assert.equal(report.exitCode, code);
    assert.equal(report.connectionResult, 'connected');
  }
});

test('接続失敗と時間切れは失敗を報告して一時ファイルを片付ける', (t) => {
  for (const [mode, code] of [
    ['failure', 255],
    ['timeout', 124],
  ]) {
    const { result, report } = run(t, mode, 'input\n');
    assert.equal(result.status, code);
    assert.equal(report.exitCode, code);
    assert.equal(report.connectionResult, 'failed');
    assert.match(report.summary, /接続に失敗または時間切れ/);
  }
});

test('接続失敗時はsshの理由を秘密を除いて呼び出し側へ表示する', (t) => {
  const { result, report } = run(t, 'failure-output', 'input\n');
  const output = result.stdout + result.stderr;
  assert.equal(result.status, 255);
  assert.match(output, /Connection closed by authenticating user/);
  assert.match(result.stderr, /Connection closed by authenticating user/);
  assert.doesNotMatch(output, /private key|token/i);
  assert.match(report.summary, /Connection closed by authenticating user/);
  assert.doesNotMatch(report.summary, /private key|token/i);
});

test('Tailscale SSHは発券されたforce-commandだけを送り異常な証明書では接続しない', (t) => {
  const fixtureDir = path.join(root, 'test/fixtures/host-ssh');
  const cert = fs.readFileSync(path.join(fixtureDir, 'with-force-cert.pub'));
  const command = "/bin/sh -c 'hostname; uname -sr'";
  for (const code of [0, 7]) {
    const {
      result,
      report,
      command: sent,
    } = run(t, 'forced', 'payload', code, cert, 'x1-pro1');
    assert.equal(fs.readFileSync(sent, 'utf8'), command);
    assert.equal(result.status, code);
    assert.equal(report.exitCode, code);
    assert.equal(report.connectionResult, 'connected');
  }
  const noCommand = fs.readFileSync(path.join(fixtureDir, 'no-force-cert.pub'));
  const broken = cert.toString('utf8').replace('AAAAIH', 'BAAAIH');
  for (const invalid of [noCommand, broken]) {
    const {
      result,
      report,
      command: sent,
    } = run(t, 'forced', 'payload', 0, invalid, 'x1-pro2');
    assert.notEqual(result.status, 0);
    assert.equal(report.connectionResult, 'failed');
    assert.equal(report.exitCode, 1);
    assert.equal(fs.existsSync(sent), false);
  }
});

test('有効期間外の証明書では接続しない', (t) => {
  const fixture = fs.readFileSync(
    path.join(root, 'test/fixtures/host-ssh/with-force-cert.pub'),
    'utf8',
  );
  const fields = fixture.trim().split(/\s+/);
  const data = Buffer.from(fields[1], 'base64');
  const dates = Buffer.alloc(16);
  dates.writeBigUInt64BE(1767193200n, 0);
  dates.writeBigUInt64BE(2082726000n, 8);
  const index = data.indexOf(dates);
  assert.notEqual(index, -1);
  for (const [after, before] of [
    [1n, 2n],
    [4102444800n, 4102444801n],
  ]) {
    const altered = Buffer.from(data);
    altered.writeBigUInt64BE(after, index);
    altered.writeBigUInt64BE(before, index + 8);
    const certificate = `${fields[0]} ${altered.toString('base64')} synthetic-user`;
    const { result, report, command } = run(
      t,
      'forced',
      'payload',
      0,
      certificate,
      'x1-pro1',
    );
    assert.notEqual(result.status, 0);
    assert.equal(report.connectionResult, 'failed');
    assert.equal(report.exitCode, 1);
    assert.equal(fs.existsSync(command), false);
  }
});

test('証明書が無いか読めない場合は接続せず失敗を報告する', (t) => {
  for (const invalid of [null, 'not a certificate']) {
    const { result, report, command } = run(
      t,
      'forced',
      'payload',
      0,
      invalid,
      'x1-pro2',
    );
    assert.notEqual(result.status, 0);
    assert.equal(report.connectionResult, 'failed');
    assert.equal(report.exitCode, 1);
    assert.equal(fs.existsSync(command), false);
  }
});

test('方式未指定PCには証明書の命令ではなく既定の命令を送る', (t) => {
  const { result, report, command } = run(t, 'forced', 'payload', 7);
  assert.equal(fs.readFileSync(command, 'utf8'), '/bin/false');
  assert.equal(result.status, 7);
  assert.equal(report.exitCode, 7);
  assert.equal(report.connectionResult, 'connected');
});
