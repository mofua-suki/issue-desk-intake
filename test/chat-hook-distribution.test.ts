import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';

test('NASとUbuntuの更新は両共通設定の常設指示の目印の範囲だけを消しほかの部分を残す', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-instructions-distribution-'),
  );
  const repo = path.resolve(import.meta.dirname, '..');
  const begin = '<!-- issue-desk:chat-instructions:begin -->';
  const end = '<!-- issue-desk:chat-instructions:end -->';
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      const claudeFile = path.join(home, '.claude/CLAUDE.md');
      const codexFile = path.join(home, '.codex/AGENTS.md');
      fs.mkdirSync(path.dirname(claudeFile), { recursive: true });
      fs.mkdirSync(path.dirname(codexFile), { recursive: true });
      fs.writeFileSync(
        claudeFile,
        `前の利用者設定\n${begin}\n古い管理内容\n${end}\n後の利用者設定\n`,
      );
      // BOM と CRLF を含むファイルでも目印の範囲だけを消し、元の形式を保つ。
      fs.writeFileSync(
        codexFile,
        `\uFEFF前の利用者設定\r\n${begin}\r\n古い管理内容\r\n${end}\r\n後の利用者設定\r\n`,
      );
      const env = {
        ...process.env,
        HOME: home,
        PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
        REPO: repo,
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { printf "%s\\n" "$*"; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      const firstOutput = execFileSync('/bin/sh', args, {
        env,
        encoding: 'utf8',
      });
      assert.equal(
        fs.readFileSync(claudeFile, 'utf8'),
        '前の利用者設定\n後の利用者設定\n',
        `${kind}: CLAUDE.md`,
      );
      assert.equal(
        fs.readFileSync(codexFile, 'utf8'),
        '\uFEFF前の利用者設定\r\n後の利用者設定\r\n',
        `${kind}: AGENTS.md`,
      );
      const removedLines = firstOutput
        .split('\n')
        .filter((line) => line.includes('常設の指示の目印の範囲を消しました'));
      assert.equal(removedLines.length, 2, `${kind}: ${firstOutput}`);
      assert.ok(
        removedLines.some((line) => line.includes(claudeFile)),
        firstOutput,
      );
      assert.ok(
        removedLines.some((line) => line.includes(codexFile)),
        firstOutput,
      );

      // 目印が無くなった2回目は何も書き換えず、削除の記録も出さない。
      const secondOutput = execFileSync('/bin/sh', args, {
        env,
        encoding: 'utf8',
      });
      assert.equal(
        fs.readFileSync(claudeFile, 'utf8'),
        '前の利用者設定\n後の利用者設定\n',
        `${kind}: second CLAUDE.md`,
      );
      assert.equal(
        fs.readFileSync(codexFile, 'utf8'),
        '\uFEFF前の利用者設定\r\n後の利用者設定\r\n',
        `${kind}: second AGENTS.md`,
      );
      assert.doesNotMatch(secondOutput, /常設の指示/, `${kind}: second`);
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('目印の無い共通設定や未作成の共通設定には何もしない、不正な目印は書き換えない', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-instructions-noop-'),
  );
  const repo = path.resolve(import.meta.dirname, '..');
  const begin = '<!-- issue-desk:chat-instructions:begin -->';
  try {
    const run = (home: string) =>
      execFileSync(
        '/bin/sh',
        [
          '-c',
          'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { printf "%s\\n" "$*"; }; plan() { :; }; . "$DIR/deploy/nas/update-skills-instructions.sh"; skills_instructions',
        ],
        {
          env: { ...process.env, HOME: home, REPO: repo },
          encoding: 'utf8',
        },
      );

    // 未作成のときはファイルを作らず何も出さない。
    const emptyHome = path.join(root, 'empty');
    fs.mkdirSync(emptyHome);
    assert.equal(run(emptyHome), '');
    assert.equal(
      fs.existsSync(path.join(emptyHome, '.claude/CLAUDE.md')),
      false,
    );
    assert.equal(
      fs.existsSync(path.join(emptyHome, '.codex/AGENTS.md')),
      false,
    );

    // 目印が無い既存ファイルは変更せず何も出さない。
    const plainHome = path.join(root, 'plain');
    const plainClaude = path.join(plainHome, '.claude/CLAUDE.md');
    fs.mkdirSync(path.dirname(plainClaude), { recursive: true });
    fs.writeFileSync(plainClaude, '利用者だけの設定\n');
    assert.equal(run(plainHome), '');
    assert.equal(fs.readFileSync(plainClaude, 'utf8'), '利用者だけの設定\n');

    // 開始の目印だけの不正なファイルは書き換えず失敗を1行出す。
    const brokenHome = path.join(root, 'broken');
    const brokenClaude = path.join(brokenHome, '.claude/CLAUDE.md');
    const brokenContent = `前の設定\n${begin}\n途中まで\n`;
    fs.mkdirSync(path.dirname(brokenClaude), { recursive: true });
    fs.writeFileSync(brokenClaude, brokenContent);
    const brokenOutput = run(brokenHome);
    assert.match(
      brokenOutput,
      /\[update:skills-failed\].*常設の指示を消しません/,
    );
    assert.equal(fs.readFileSync(brokenClaude, 'utf8'), brokenContent);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

// 実際の配布入口を使い、parser のコピー先だけ書込み失敗させる。
test('parser 配布失敗時は NAS と PC の既存フック部品を維持する', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-hook-failure-'));
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(
      path.join(bin, 'cp'),
      '#!/bin/sh\ncase "$2" in */.claude/hooks/chat-shell-parser.ts.*.tmp) exit 1;; esac\nexec /bin/cp "$@"\n',
      { mode: 0o755 },
    );
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      const hooks = path.join(home, '.claude/hooks');
      fs.mkdirSync(hooks, { recursive: true });
      for (const file of ['chat-turn-checks.ts', 'chat-stop-hook.ts'])
        fs.writeFileSync(path.join(hooks, file), `old ${file}\n`);
      const env = {
        ...process.env,
        HOME: home,
        PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
        REPO: repo,
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { printf "%s\\n" "$*"; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      const output = execFileSync('/bin/sh', args, { env, encoding: 'utf8' });
      assert.match(output, /chat-shell-parser\.ts を書けません/, kind);
      for (const file of ['chat-turn-checks.ts', 'chat-stop-hook.ts'])
        assert.equal(
          fs.readFileSync(path.join(hooks, file), 'utf8'),
          `old ${file}\n`,
          `${kind}: ${file}`,
        );
      assert.equal(
        fs.existsSync(path.join(hooks, 'chat-shell-parser.ts')),
        false,
      );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('控え部品の配布失敗は各更新経路の既存タグとパスで知らせる', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-hook-record-failure-'),
  );
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(
      path.join(bin, 'cp'),
      '#!/bin/sh\ncase "$2" in */.claude/hooks/stop-check-record.ts.*.tmp) exit 1;; esac\nexec /bin/cp "$@"\n',
      { mode: 0o755 },
    );
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      fs.mkdirSync(home);
      const env = {
        ...process.env,
        HOME: home,
        PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
        REPO: repo,
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { printf "%s\\n" "$*"; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      const output = execFileSync('/bin/sh', args, { env, encoding: 'utf8' });
      assert.ok(
        output.includes(
          `${kind === 'nas' ? '[update:skills-failed]' : '[rc-update-failed]'} ${home}/.claude/hooks/stop-check-record.ts を書けません`,
        ),
        output,
      );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('両更新ユニットの経路は遅い送信の完了を待って控えを消す', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-periodic-send-'));
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    for (const kind of ['nas', 'pc']) {
      const unit = fs.readFileSync(
        path.join(
          repo,
          kind === 'nas'
            ? 'deploy/nas/issue-desk-intake-update.service'
            : 'deploy/clients/remote-control/issue-desk-rc-update.service',
        ),
        'utf8',
      );
      assert.match(unit, /Type=oneshot/);
      assert.match(
        unit,
        kind === 'nas'
          ? /^TimeoutStartSec=infinity$/m
          : /^TimeoutStartSec=600$/m,
      );
      const home = path.join(root, kind);
      const deskDir = path.join(home, '.issue-desk');
      fs.mkdirSync(deskDir, { recursive: true });
      fs.writeFileSync(
        path.join(deskDir, 'stop-check-fires.jsonl'),
        '{"id":"existing"}\n',
      );
      fs.writeFileSync(
        path.join(deskDir, 'desk'),
        '#!/bin/sh\nsleep 0.2\n[ "$1" = stop-check-send.ts ] || exit 1\n: > "$HOME/.issue-desk/stop-check-fires.jsonl"\n',
        { mode: 0o755 },
      );
      const bin = path.join(root, 'bin');
      fs.mkdirSync(bin, { recursive: true });
      fs.writeFileSync(path.join(bin, 'systemctl'), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
      const env = {
        ...process.env,
        HOME: home,
        REPO: repo,
        PATH: `${bin}:${process.env.PATH}`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { :; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      execFileSync('/bin/sh', args, { env });
      assert.equal(
        fs.readFileSync(path.join(deskDir, 'stop-check-fires.jsonl'), 'utf8'),
        '',
      );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('実際の配布登録から優先度SkillをNASとPCへ配置する', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-priority-distribution-'),
  );
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    const source = fs.readFileSync(
      path.join(repo, 'skills/priority-issue/SKILL.md'),
      'utf8',
    );
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      fs.mkdirSync(home);
      const env = {
        ...process.env,
        HOME: home,
        PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
        REPO: repo,
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { :; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      execFileSync('/bin/sh', args, { env });
      for (const target of ['.claude', '.codex'])
        assert.equal(
          fs.readFileSync(
            path.join(home, target, 'skills/priority-issue/SKILL.md'),
            'utf8',
          ),
          source,
          `${kind}: ${target}`,
        );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('実際の配布登録から相談確定SkillをNASとPCへ配置する', () => {
  const root = fs.mkdtempSync(
    path.join(os.tmpdir(), 'desk-finalization-distribution-'),
  );
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    const source = fs.readFileSync(
      path.join(repo, 'skills/issue-desk-finalization/SKILL.md'),
      'utf8',
    );
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      fs.mkdirSync(home);
      const env = {
        ...process.env,
        HOME: home,
        PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
        ISSUE_DESK_RC_EXISTING_ONLY: '1',
        REPO: repo,
      };
      const args =
        kind === 'nas'
          ? [
              '-c',
              'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { :; }; plan() { :; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
            ]
          : [path.join(repo, 'deploy/clients/remote-control/rc-update.sh')];
      execFileSync('/bin/sh', args, { env });
      for (const target of ['.claude', '.codex'])
        assert.equal(
          fs.readFileSync(
            path.join(home, target, 'skills/issue-desk-finalization/SKILL.md'),
            'utf8',
          ),
          source,
          `${kind}: ${target}`,
        );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('NASとUbuntuの配布は記録済みだけを回収し管理外を報告する', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-skill-record-'));
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const fixture = path.join(root, 'repo');
    for (const dir of ['deploy', 'scripts'])
      fs.cpSync(path.join(repo, dir), path.join(fixture, dir), {
        recursive: true,
      });
    for (const name of ['alpha', 'beta']) {
      const dir = path.join(fixture, 'skills', name);
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(path.join(dir, 'SKILL.md'), name);
    }
    const list = (names: string[]) =>
      fs.writeFileSync(
        path.join(fixture, 'chat-deploy.json'),
        JSON.stringify({
          targets: names.map((name) => ({ kind: 'skill', name })),
        }),
      );
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    for (const name of ['systemctl', 'timeout'])
      fs.writeFileSync(path.join(bin, name), '#!/bin/sh\nexit 0\n', {
        mode: 0o755,
      });
    for (const kind of ['nas', 'pc']) {
      const home = path.join(root, kind);
      fs.mkdirSync(home);
      const run = (dry = false) =>
        execFileSync(
          '/bin/sh',
          kind === 'nas'
            ? [
                '-c',
                `DIR=$REPO; DRY_RUN=${dry ? 1 : 0}; NL="\n"; say() { printf '%s\\n' "$*"; }; plan() { say "$*"; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed`,
              ]
            : [
                path.join(
                  fixture,
                  'deploy/clients/remote-control/rc-update.sh',
                ),
                ...(dry ? ['--dry-run'] : []),
              ],
          {
            env: {
              ...process.env,
              HOME: home,
              REPO: fixture,
              PATH: `${bin}:${path.dirname(process.execPath)}:/usr/bin:/bin`,
              ISSUE_DESK_RC_EXISTING_ONLY: '1',
            },
            encoding: 'utf8',
          },
        );
      const targets = ['.claude', '.codex'].map((x) =>
        path.join(home, x, 'skills'),
      );
      for (const target of targets)
        fs.mkdirSync(path.join(target, 'unmanaged'), { recursive: true });
      list(['alpha', 'beta']);
      assert.match(run(), /正本の無い Skill.*unmanaged/);
      for (const target of targets)
        assert.equal(
          fs.readFileSync(path.join(target, '.issue-desk-deployed'), 'utf8'),
          'alpha\nbeta\n',
        );
      const records = targets.map((target) =>
        fs.statSync(path.join(target, '.issue-desk-deployed'), {
          bigint: true,
        }),
      );
      assert.match(run(), /正本の無い Skill.*unmanaged/);
      for (const [index, target] of targets.entries()) {
        const after = fs.statSync(path.join(target, '.issue-desk-deployed'), {
          bigint: true,
        });
        assert.equal(after.ino, records[index].ino);
        assert.equal(after.mtimeNs, records[index].mtimeNs);
      }
      list(['alpha']);
      const preview = run(true);
      assert.match(preview, /回収予定: .*beta/);
      assert.match(preview, /正本の無い Skill.*unmanaged/);
      for (const target of targets)
        assert.ok(fs.existsSync(path.join(target, 'beta')));
      const output = run();
      assert.match(output, /正本の無い Skill.*unmanaged/);
      for (const target of targets) {
        assert.ok(!fs.existsSync(path.join(target, 'beta')));
        assert.ok(fs.existsSync(path.join(target, 'unmanaged')));
        assert.equal(
          fs.readFileSync(path.join(target, '.issue-desk-deployed'), 'utf8'),
          'alpha\n',
        );
      }
      for (const target of targets) {
        fs.rmSync(path.join(target, 'alpha'), { recursive: true });
        fs.writeFileSync(path.join(target, 'alpha'), 'user file');
      }
      list([]);
      const failure = run();
      for (const target of targets) {
        assert.ok(
          failure.includes(
            `${target}/alpha はディレクトリではないため回収できません`,
          ),
        );
        assert.equal(
          fs.readFileSync(path.join(target, 'alpha'), 'utf8'),
          'user file',
        );
        assert.equal(
          fs.readFileSync(path.join(target, '.issue-desk-deployed'), 'utf8'),
          'alpha\n',
        );
      }
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('不正記録やリンクと配布失敗は安全でない回収を止める', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-skill-safety-'));
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const fixture = path.join(root, 'repo');
    for (const dir of ['deploy', 'scripts'])
      fs.cpSync(path.join(repo, dir), path.join(fixture, dir), {
        recursive: true,
      });
    fs.mkdirSync(path.join(fixture, 'skills/alpha'), { recursive: true });
    fs.writeFileSync(path.join(fixture, 'skills/alpha/SKILL.md'), 'alpha');
    fs.writeFileSync(
      path.join(fixture, 'chat-deploy.json'),
      JSON.stringify({ targets: [{ kind: 'skill', name: 'alpha' }] }),
    );
    for (const scenario of [
      'invalid',
      'incomplete',
      'invalid-list',
      'link',
      'write',
    ]) {
      const home = path.join(root, scenario);
      const target = path.join(home, '.claude/skills');
      fs.mkdirSync(path.join(target, 'old'), { recursive: true });
      fs.writeFileSync(
        path.join(target, '.issue-desk-deployed'),
        scenario === 'invalid'
          ? '../outside\nold\n'
          : scenario === 'incomplete'
            ? 'old'
            : 'old\n',
      );
      const outside = path.join(root, `outside-${scenario}`);
      fs.mkdirSync(outside);
      fs.writeFileSync(path.join(outside, 'sentinel'), 'safe');
      if (scenario === 'link')
        fs.symlinkSync(outside, path.join(target, 'alpha'));
      if (scenario === 'write')
        fs.writeFileSync(path.join(target, 'alpha'), 'blocks directory');
      if (scenario === 'invalid-list')
        fs.writeFileSync(
          path.join(fixture, 'chat-deploy.json'),
          '{"targets": [],}',
        );
      else
        fs.writeFileSync(
          path.join(fixture, 'chat-deploy.json'),
          JSON.stringify({ targets: [{ kind: 'skill', name: 'alpha' }] }),
        );
      const output = execFileSync(
        '/bin/sh',
        [
          '-c',
          'DIR=$REPO; DRY_RUN=0; NL="\n"; say() { printf "%s\\n" "$*"; }; plan() { say "$*"; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed',
        ],
        {
          env: { ...process.env, HOME: home, REPO: fixture },
          encoding: 'utf8',
        },
      );
      assert.match(output, /\[update:skills-failed\]/);
      assert.ok(fs.existsSync(path.join(target, 'old')));
      assert.equal(
        fs.readFileSync(path.join(outside, 'sentinel'), 'utf8'),
        'safe',
      );
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('配布先の一覧取得に失敗すると回収せず記録を保持する', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'desk-skill-read-'));
  const repo = path.resolve(import.meta.dirname, '..');
  try {
    const fixture = path.join(root, 'repo');
    for (const dir of ['deploy', 'scripts'])
      fs.cpSync(path.join(repo, dir), path.join(fixture, dir), {
        recursive: true,
      });
    fs.writeFileSync(path.join(fixture, 'chat-deploy.json'), '{"targets":[]}');
    const bin = path.join(root, 'bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(path.join(bin, 'ls'), '#!/bin/sh\nexit 1\n', {
      mode: 0o755,
    });
    const home = path.join(root, 'home');
    const targets = ['.claude', '.codex'].map((name) =>
      path.join(home, name, 'skills'),
    );
    for (const target of targets) {
      fs.mkdirSync(path.join(target, 'old'), { recursive: true });
      fs.mkdirSync(path.join(target, 'unmanaged'));
      fs.writeFileSync(path.join(target, '.issue-desk-deployed'), 'old\n');
    }
    for (const dry of [0, 1]) {
      const output = execFileSync(
        '/bin/sh',
        [
          '-c',
          `DIR=$REPO; DRY_RUN=${dry}; NL="\n"; say() { printf '%s\\n' "$*"; }; plan() { say "$*"; }; . "$DIR/deploy/nas/update-skills.sh"; skills_listed`,
        ],
        {
          env: {
            ...process.env,
            HOME: home,
            REPO: fixture,
            PATH: `${bin}:${process.env.PATH}`,
          },
          encoding: 'utf8',
        },
      );
      for (const target of targets) {
        assert.ok(output.includes(`${target} の一覧を読めません`));
        assert.ok(fs.existsSync(path.join(target, 'old')));
        assert.ok(fs.existsSync(path.join(target, 'unmanaged')));
        assert.equal(
          fs.readFileSync(path.join(target, '.issue-desk-deployed'), 'utf8'),
          'old\n',
        );
      }
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
