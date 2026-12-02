import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';

test('チャット用配布はServerとClientを展開せず、HTTPとSkillを更新する', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-chat-distribution-'),
  );
  try {
    const origin = path.join(root, 'origin');
    const checkout = path.join(root, 'checkout');
    fs.mkdirSync(origin);
    const git = (args, cwd = origin) =>
      execFileSync('git', args, { cwd, stdio: 'pipe' });
    git(['init', '--initial-branch=trunk']);
    const files = [
      'deploy/versions.json',
      'server/main.go',
      'client/src/main.ts',
      'README.md',
      'scripts/verify.sh',
      'scripts/desk-client.ts',
      'shared/src/desk.mjs',
      'skills/task-completion/SKILL.md',
      'skills/usage-per-issue/SKILL.md',
      'chat-deploy.json',
      'chat-instructions.md',
      'deploy/nas/intake.sh',
      'deploy/nas/update-skills.sh',
      'deploy/nas/update-skills-record.sh',
      'deploy/nas/update-skills-instructions.sh',
      'deploy/clients/remote-control/rc-update.sh',
    ];
    for (const file of files) {
      const target = path.join(origin, file);
      fs.mkdirSync(path.dirname(target), { recursive: true });
      fs.writeFileSync(target, 'fixture');
    }
    for (const file of [
      'skills/usage-per-issue/SKILL.md',
      'chat-deploy.json',
    ]) {
      fs.copyFileSync(
        path.resolve(import.meta.dirname, '..', file),
        path.join(origin, file),
      );
    }
    git(['add', '.']);
    git([
      '-c',
      'user.name=Fixture',
      '-c',
      'user.email=fixture@example.invalid',
      'commit',
      '-m',
      '配布資産',
    ]);
    git(['clone', '--no-checkout', origin, checkout]);
    const source = path.resolve(
      import.meta.dirname,
      '../deploy/clients/remote-control/chat-source.sh',
    );
    execFileSync('sh', [
      '-c',
      '. "$1"; chat_sources "$2"',
      'sh',
      source,
      checkout,
    ]);
    for (const file of [
      'server/main.go',
      'client/src/main.ts',
      'README.md',
      'scripts/verify.sh',
      'deploy/nas/intake.sh',
      'chat-instructions.md',
    ])
      assert.equal(fs.existsSync(path.join(checkout, file)), false, file);
    for (const file of [
      'deploy/versions.json',
      'scripts/desk-client.ts',
      'shared/src/desk.mjs',
      'skills/task-completion/SKILL.md',
      'skills/usage-per-issue/SKILL.md',
      'chat-deploy.json',
      'deploy/nas/update-skills-instructions.sh',
      'deploy/nas/update-skills-record.sh',
      'deploy/clients/remote-control/rc-update.sh',
    ])
      assert.equal(fs.existsSync(path.join(checkout, file)), true, file);
    assert.ok(
      JSON.parse(
        fs.readFileSync(path.join(checkout, 'chat-deploy.json'), 'utf8'),
      ).targets.some(
        (target) =>
          target.kind === 'skill' && target.name === 'usage-per-issue',
      ),
    );
    assert.equal(
      fs.readFileSync(
        path.join(checkout, 'skills/usage-per-issue/SKILL.md'),
        'utf8',
      ),
      fs.readFileSync(
        path.resolve(import.meta.dirname, '../skills/usage-per-issue/SKILL.md'),
        'utf8',
      ),
    );
    fs.writeFileSync(path.join(origin, 'scripts/desk-client.ts'), 'updated');
    git(['add', '.']);
    git([
      '-c',
      'user.name=Fixture',
      '-c',
      'user.email=fixture@example.invalid',
      'commit',
      '-m',
      '窓口の更新',
    ]);
    git(['fetch', 'origin', 'trunk'], checkout);
    git(['merge', '--ff-only', 'origin/trunk'], checkout);
    assert.equal(
      fs.readFileSync(path.join(checkout, 'scripts/desk-client.ts'), 'utf8'),
      'updated',
    );
    assert.equal(fs.existsSync(path.join(checkout, 'server/main.go')), false);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('更新はdry-runと非sparseで配布選択を変更しない', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-update-selection-'));
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    const calls = path.join(root, 'git-calls');
    fs.writeFileSync(
      path.join(bin, 'git'),
      `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
case "$*" in *'config --bool core.sparseCheckout'*) printf '%s\n' "$SPARSE";; esac
exit 0
`,
      { mode: 0o755 },
    );
    fs.writeFileSync(path.join(bin, 'systemctl'), '#!/bin/sh\nexit 0\n', {
      mode: 0o755,
    });
    const script = path.resolve(
      import.meta.dirname,
      '../deploy/clients/remote-control/rc-update.sh',
    );
    for (const [sparse, args] of [
      ['true', ['--dry-run']],
      ['false', []],
    ] as const) {
      const home = path.join(root, `home-${sparse}`);
      fs.mkdirSync(home);
      fs.writeFileSync(calls, '');
      const output = execFileSync('/bin/sh', [script, ...args], {
        env: {
          ...process.env,
          HOME: home,
          PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
          CALLS: calls,
          SPARSE: sparse,
          ISSUE_DESK_RC_EXISTING_ONLY: '1',
        },
        encoding: 'utf8',
      });
      assert.match(output, /受付へ配布の報告/);
      assert.doesNotMatch(
        fs.readFileSync(calls, 'utf8'),
        /sparse-checkout|checkout/,
      );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('旧sparse選択の更新はversionsを展開してから配布を報告する', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-update-old-sparse-'),
  );
  try {
    const origin = path.join(root, 'origin');
    const checkout = path.join(root, 'checkout');
    const home = path.join(root, 'home');
    const bin = path.join(root, 'bin');
    fs.mkdirSync(origin);
    fs.mkdirSync(bin);
    const source = path.resolve(import.meta.dirname, '..');
    for (const entry of [
      'chat-deploy.json',
      'deploy/versions.json',
      'deploy/nas',
      'deploy/clients/remote-control',
      'scripts',
      'shared/src',
      'skills',
    ]) {
      const target = path.join(origin, entry);
      fs.mkdirSync(path.dirname(target), { recursive: true });
      fs.cpSync(path.join(source, entry), target, { recursive: true });
    }
    const git = (args, cwd = origin) =>
      execFileSync('git', args, { cwd, stdio: 'pipe' });
    git(['init', '--initial-branch=trunk']);
    git(['add', '.']);
    git([
      '-c',
      'user.name=Fixture',
      '-c',
      'user.email=fixture@example.invalid',
      'commit',
      '-m',
      '配布資産',
    ]);
    git(['clone', '--no-checkout', origin, checkout]);
    git(['sparse-checkout', 'init', '--no-cone'], checkout);
    git(
      [
        'sparse-checkout',
        'set',
        '--no-cone',
        '/deploy/clients/remote-control/',
      ],
      checkout,
    );
    git(['checkout', '--quiet'], checkout);
    const versions = path.join(checkout, 'deploy/versions.json');
    assert.equal(fs.existsSync(versions), false);

    fs.mkdirSync(path.join(home, '.issue-desk'), { recursive: true });
    const report = path.join(root, 'report');
    const desk = path.join(root, 'desk');
    fs.writeFileSync(
      desk,
      '#!/bin/sh\n[ "$1 $2 $3" = "desk-ops.ts notice rc-update" ] || exit 1\n[ -f "$VERSIONS" ] && printf present > "$REPORT"\n',
      { mode: 0o755 },
    );
    fs.symlinkSync(desk, path.join(home, '.issue-desk/desk'));
    fs.writeFileSync(path.join(bin, 'systemctl'), '#!/bin/sh\nexit 0\n', {
      mode: 0o755,
    });
    execFileSync(
      '/bin/sh',
      [path.join(checkout, 'deploy/clients/remote-control/rc-update.sh')],
      {
        env: {
          ...process.env,
          HOME: home,
          PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
          ISSUE_DESK_RC_EXISTING_ONLY: '1',
          VERSIONS: versions,
          REPORT: report,
        },
        stdio: 'pipe',
      },
    );
    assert.equal(fs.existsSync(versions), true);
    assert.equal(fs.readFileSync(report, 'utf8'), 'present');
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
