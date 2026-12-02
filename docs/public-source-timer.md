# 定時の公開候補準備と送信

23:00 Asia/Tokyo に候補を準備した後、送信を設定している場合は承認済み対象を一巡する。[一巡送信の手順](public-source-schedule.md#承認済み対象の一巡)に従い、対象ごとに手動確認値または運用担当が審査した自動判定方針を用意する。初回候補を方針に登録する場合は、候補の差分全体を審査する。対象は所有者限定のジョブ登録で追加する。

準備設定は `~/.config/issue-desk/public-source-preparation.env` に `JOBS_REGISTRY`、`PREPARATION_ROOT`、必要に応じて `PREVIOUS_DIR` の絶対パスを指定する。送信する場合は所有者だけが読める `~/.config/issue-desk/public-source-sending.env` に次の絶対パスを指定する。

```ini
SEND_PREPARED_DIR=/private/approved-run
SEND_CONFIRMATIONS_DIR=/private/confirmations
SEND_ISSUER_REGISTRY=/private/app-registry.json
```

定時準備の最新成功結果を使う場合は `SEND_PREPARED_DIR` の代わりに `SEND_PREPARATION_ROOT` に準備側と同じ `PREPARATION_ROOT` の絶対パスを指定する。両方は指定できない。ルートはリンクを含まない所有者専用の実ディレクトリ（0700）にする。準備開始時に前回の記録を無効にし、全対象の準備成功後に相対名を記録する。送信時は準備と排他し、記録が24時間を超える場合や参照が安全でない場合は失敗する。失敗時は原因を確認し、準備から再実行する。送信には審査と、適用される個別承認が必要。

定時準備で固定ルールの機密検査を使う場合、準備環境ファイルの `PUBLIC_SOURCE_SCAN_CONFIG` に所有者専用の通常ファイル（他ユーザーへの権限なし、ハードリンクなし）の絶対パスを指定する。省略すると検査しない。実行前にGitleaks 8.30.1の固定イメージ `ghcr.io/gitleaks/gitleaks@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f` を配置担当が用意する。検査はネットワークなしで実行する。

設定は次の形式で、例外がない場合は `exceptions` を空配列にする。例外は対象ID、候補内の正規相対パス、規則ID、検出行の実バイトのSHA-256をすべて照合する。行範囲の間の改行は含め、最後の行終端のLFは含めない（CRLFのCRは含む）。値を設定に書かず、例外ごとに公開済みのテスト値・生成値であることを運用担当が審査する。

```json
{
  "exceptions": [
    {
      "target": "intake",
      "path": "example.txt",
      "rule": "github-pat",
      "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    }
  ]
}
```

未知の検出、設定・検査報告の不正、検査の失敗または準備証拠と候補の不一致があれば最新記録を作らない。検出値は出力しないため、運用担当が安全な環境で候補を確認し、原因を解消して準備から再実行する。`no-diff` は候補を検査し、候補のない `skipped` は検査を見送る。どちらも送信されない。全対象の検査が通ると、`prepared` と `no-diff` ごとに所有者限定の `<対象>.scan.json` を作る。記録には検査イメージ、候補木と準備証拠のSHA-256を保存し、候補と検査結果の対応を示す。既存の記録は上書きしない。記録の欠落や破損は準備から再実行して解消する。

未知の検出は標準エラーに `対象: 機密検査の未知の検出 規則ID 相対パス:開始行-終了行` と表示される。最大50件を表示し、残りは件数を示す。検査結果の値は照合のため処理内で扱い、出力や記録には残さない。表示に検出値や検出行のハッシュが含まれる場合、または値が伏せられるなど安全な表示を確認できない場合は、位置を表示せず汎用エラーで停止する。例外登録が妥当と審査した場合、安全な環境で候補内の該当ファイルと表示された行範囲を指定し、次の手順でSHA-256を求める。出力されたハッシュも安全に扱う。

```sh
python3 - /path/to/candidate/item.txt 10 12 <<'PY'
import hashlib, pathlib, sys
data = pathlib.Path(sys.argv[1]).read_bytes().split(b'\n')
start, end = map(int, sys.argv[2:])
if data[-1] == b'':
    data.pop()
if not 1 <= start <= end <= len(data):
    raise SystemExit('行範囲が不正です')
print(hashlib.sha256(b'\n'.join(data[start-1:end])).hexdigest())
PY
```

送信前に準備済み候補の差分をAIで検査する。NASの実行ユーザーでCodexまたはClaudeのCLIにログインし、運用の代行を許した `~/.issue-desk/desk-pc` のトークンを用意する。実行先は受付の無効設定に従い、両方使えない場合は送信しない。対象ごとの `*.ai-review.json` は所有者限定で保存され、候補のコミットとハッシュが一致する `clean` だけを発行・送信する。`flagged` は表示されたパスと種類を安全な環境で確認し修正する。`failed` や検査未完了はログイン、無効設定、トークンと候補を確認し、検査から再実行する。検査結果は個別承認に代わらない。

手動で一巡送信する場合は、同じ準備ディレクトリに先に `node scripts/review-public-source-candidates.cjs --registry "$JOBS_REGISTRY" --prepared-dir "$SEND_PREPARED_DIR"` を実行する。手動の単独送信 `run-public-source-jobs.sh --send` はAI検査の対象外で、管理者のプレビュー確認と個別承認が必要。

待ち対象を同じ候補で再確認するには、送信環境ファイルに `SEND_WAIT_SECONDS` を1〜3600の整数秒で指定する。全対象の初回処理後、待ち対象だけを約1秒ごとに再確認し、上限で待ち状態を残す。候補、登録、確認値や方針、プレビューが変化した対象は失敗として停止する。省略すると一巡のみ。

送信入口は `--all` または `--target <対象>`（複数指定可）を必須とする。準備対象の記録と照合し、指定対象が準備されていない場合、または `--all` で登録と準備対象が一致しない場合は送信しない。記録のない準備先では `<対象>.json` を対象一覧として使う。NASに手置きした `/etc/systemd/system/issue-desk-public-source-send.service` では送信の `ExecStart` に `--all` を追加し、`systemctl daemon-reload` で反映する。

送信設定がなければ準備だけを行う。一部だけの設定や不正なパスは失敗する。登録、候補、確認値、発行登録の所有権とアクセス制限は一巡送信の手順に従う。資格情報の値を環境ファイルに書かない。

送信結果は対象ごとの `published`、`merged`、`waiting`、`failed` で確認する。待ちや結果不明の場合は公開先を確認し、同じ候補で再実行する。手動確認する対象は同じ確認値を使う。準備に失敗した場合は送信しない。

定期準備の前に入力参照を更新する場合は、準備環境ファイルに `MIRROR_REFRESH_REGISTRY` として所有者のみが読める実ファイルの絶対パスを指定する。省略時は取得しない。登録は対象IDをキーとし、準備登録の `source.repo` と `ref` に一致するベアミラーとブランチ参照、ミラーに設定済みの上流名を指定する。ミラーは実行ユーザー所有で他ユーザーがアクセスできない実ディレクトリとし、登録と上流設定は運用担当が審査する。

```json
{
  "intake": {
    "repo": "/private/intake.git",
    "remote": "origin",
    "ref": "refs/heads/main",
    "public": {
      "repo": "/private/public.git",
      "remote": "origin",
      "ref": "refs/heads/main"
    }
  }
}
```

任意の `public` は準備登録の `publicRepo` と `publicRef` に一致させ、同じ所有者限定のベアミラーと登録済みremoteを指定する。公開側の上流は資格情報を使わないHTTPSまたはローカルの絶対パスに限る。公開ミラーのローカルGit設定にHTTP設定、資格情報ヘルパー、URL書換え、設定のinclude、remoteのproxy・uploadpack・vcsを指定しない。省略した対象は公開側を更新しない。

指定された参照だけを非対話で取得し、全件がコミットを指すことを確認してから準備する。いずれかが失敗すれば準備と送信を停止し、原因を直して次回再実行する。非公開側のSSHは既存の読み取り専用鍵やエージェントを利用できる。非公開側のHTTP資格情報ヘルパーと追加ヘッダーは既定で無効であり、必要な対象だけ `"httpAuth": true` を指定して既存のGit設定を利用する。資格情報を登録に記載せず、上流URLに埋め込まない。手動準備と送信では更新しない。

## 対象を選んだ即時実行

要求処理は定時実行と同じ準備・送信と承認条件を使い、準備ルートのロックが取得できなければ `busy` を記録する。対象はジョブ登録のキーまたは全対象を示す `all`。準備だけの場合は `--prepare-only` を付ける。実行ユーザーのシェルで準備環境の `JOBS_REGISTRY` を設定し、次のように要求する。

```sh
export JOBS_REGISTRY=/private/jobs.json
export PUBLIC_SOURCE_REQUESTS_DIR=/var/lib/issue-desk-public-source/state/requests
node scripts/request-public-source.cjs intake
node scripts/request-public-source.cjs worker --prepare-only
```

要求が受理されると処理役がファイルを消す。結果は `/var/lib/issue-desk-public-source/state/results/<対象>.json` に最後の状態と終了時刻が残る。不正な要求の理由は同ディレクトリの `_request-error.json`、処理の詳細は `journalctl -u issue-desk-public-source-request.service` で確認する。要求作成の成功は処理や送信の成功を意味しない。失敗や `busy` の場合は原因を確認して再要求する。

### NASへの導入

rootで、定時公開と同じ実行ユーザーとチェックアウトを指定して導入する。パスには空白やsystemdの特殊文字を含めない。準備・送信の環境ファイルと、送信に必要な資格情報は実行ユーザーから既存の定時実行と同じ方法で利用できるようにする。

```sh
RUN_USER=user
CHECKOUT=/home/user/Workspace/issue-desk-intake
RUN_HOME=$(getent passwd "$RUN_USER" | cut -d: -f6)
install -d -m 0700 -o "$RUN_USER" -g "$(id -gn "$RUN_USER")" /var/lib/issue-desk-public-source/state/requests /var/lib/issue-desk-public-source/state/results
sed -e "s|__USER__|$RUN_USER|g" -e "s|__HOME__|$RUN_HOME|g" -e "s|__DIR__|$CHECKOUT|g" "$CHECKOUT/deploy/nas/issue-desk-public-source-request.service" > /etc/systemd/system/issue-desk-public-source-request.service
install -m 0644 "$CHECKOUT/deploy/nas/issue-desk-public-source-request.path" /etc/systemd/system/issue-desk-public-source-request.path
systemctl daemon-reload
systemctl enable --now issue-desk-public-source-request.path
```

要求・結果ディレクトリは実行ユーザー所有の0700とし、準備環境ファイルの `PREPARATION_ROOT` も同じユーザーが使える既存のルートを指定する。systemdサービスの環境ファイルで `PUBLIC_SOURCE_REQUESTS_DIR` や `PUBLIC_SOURCE_RESULTS_DIR` を別の場所に上書きしない。監視を止めるには `systemctl disable --now issue-desk-public-source-request.path` を使う。
