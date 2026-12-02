# PC 会話開始サービス

Node.js 24 と `codex-cli 0.172.0` を使う。PC の Codex ログインと CLI の権限確認は既存の設定に従う。起動時に `codex --version` を照合し、不一致なら待受を開始しない。

運用開始前に対象 PC、端末、認証付き私設ネットワーク、接続経路と二つの作業フォルダについて個別承認を得る。サービス専用のクライアント証明書と 32 バイト以上のランダムなトークンを用意し、秘密鍵と設定ファイルをサービス実行ユーザーだけが読める場所に保存する。CA は接続を許すクライアント証明書専用とし、共有プロキシを経由せずクライアントから直接接続する。許可する送信元 IP は OS が報告するアドレスを正確に指定する。待受は私設ネットワークのアドレスに限定し、ファイアウォールでも接続元を制限する。

設定ファイルの形式（値は設置先に合わせて変更）:

```json
{
  "host": "192.0.2.10",
  "port": 8443,
  "tls": {
    "key": "/private/server.key",
    "cert": "/private/server.crt",
    "ca": "/private/client-ca.crt"
  },
  "token": "replace-with-a-long-random-secret",
  "allowedAddresses": ["192.0.2.11"],
  "claudeCommand": "/usr/local/bin/claude",
  "antigravityCommand": "/usr/local/bin/agy",
  "projects": {
    "issue-desk-intake": { "root": "/work", "folder": "issue-desk-intake" },
    "demo-image-generator": {
      "root": "/work",
      "folder": "demo-image-generator"
    }
  }
}
```

`root` は絶対パス、`folder` はその配下の相対パス。シンボリックリンクを解決した結果が root の外に出る設定は拒否する。ルートとその親は信頼できる PC 利用者だけが変更できるようにする。クライアントは CA に署名された証明書と `Authorization: Bearer <token>` を使い、`POST /v1/conversations` に `{"projectId":"issue-desk-intake","text":"指示"}` を送る。成功時は `threadId` と `turnId` を返す。この入口は会話開始のみを扱い、応答表示、再開、承認回答を提供しない。承認要求には自動回答しない。

`node remote-chat/pc/service/main.mjs /private/config.json` で起動し、停止はプロセスへ SIGTERM を送る。障害時は接続を止め、証明書・許可 IP・設定・Codex 版を確認して再起動する。開始結果を受け取れなかった要求は実行された可能性があるため、確認せず再送しない。資格情報や会話内容をログへ出さない。

同じ相互 TLS・送信元 IP・Bearer 認証で `POST /v1/catalog` に `{}` を送ると、`projects` に `issue-desk-intake` と `demo-image-generator` の ID、`providers` に `codex` と選択可能なモデルの `id`・`label` を返す。Codex のモデル一覧を取得できない場合はエラーを返す。Claude Code 2.1.332 を利用する場合は `claudeCommand` に実行ファイルのパスを指定する。省略時は無効。初期化できない場合は Claude を一覧から除く。Claude のモデルは初期化結果から取得する。Antigravity 1.5.19 を利用する場合は `antigravityCommand` に実行ファイルを指定する。省略時は無効。ACP v1 の初期化・再開能力または認証を確認できない場合は Antigravity を一覧から除く。モデルは検証済み登録作業先で照会し、会話開始時に選択先でも確認する。照会用セッションには指示を送らず、対応時は閉じる。

### CLIの版と接続確認

実行するPCで `codex --version`、`claude --version`、`agy --version` を確認する。対象版はそれぞれ 0.172.0、2.1.332、1.5.19。Codexは一時ディレクトリを用意し `codex app-server generate-json-schema --out <一時ディレクトリ>` でスキーマを生成できる。会話再開の確認では隔離したループバック環境で同じ会話に2回送信し、再開後の同一threadId、同じsendIdでの実行が1回であること、途中と確定の応答を確認する。ローカル合成モデル応答を使った実Codexの照合ではこれらを確認している。

Claudeはstream-jsonの `control_request`（subtype `initialize`）で初期化し、応答の要求IDとモデル候補を確認する。資格情報なしの隔離環境では初期化成功、要求ID一致、5候補を確認している。実アカウントのモデル応答は未確認。

Antigravityは `agy acp --help` でACPのstdio案内を確認する。1.5.19では標準出力は空、案内は標準エラー、終了コードは0。ACP 1の `initialize` では `loadSession: true` と `sessionCapabilities` の `resume`・`load`・`close` を確認できる。認証なしの `session/new` は `-32000 Authentication required` を返し、この状態ではカタログからAntigravityが除外される。実ログイン済みの応答は未確認。

Linux x64の公式配布物は [Antigravity CLI 1.5.19](https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.19-4821414830800896/linux-x64/cli_linux_x64.tar.gz)。取得したファイルを `shasum -a 512 <配布物>` で照合すると、確認済みのSHA-512は `8160da6ceef2b7b62bb4a630b54b3fb4ee5283377509230736880c4ba4815e848a25cf346954a98134b647eb2f5d34e0364e77fbf74367ffd7dc29c525ddd82d`。

### 会話と復旧

継続する会話には同じ認証を使い、`POST /v1/sessions/create` に `projectId` を渡す。例えば `{"projectId":"demo-image-generator","providerId":"codex","modelId":"モデルID"}` のようにカタログのモデルを選択できる。`providerId` と `modelId` は両方指定し、指定を省略した場合と既存の会話は Codex の既定モデルを使う。選択は保存され、開始と再開に使われる。返された `conversationId` と `projectId` を `POST /v1/sessions/open` に渡すと、保存済みの `threadId`（初回送信前は null）を取得できる。`POST /v1/sessions/send` には `projectId`、`conversationId`、送信ごとに一意の `sendId`、`text` を渡す。`sendId` は英数字、アンダースコア、ハイフンの1〜128文字で、`constructor`、`prototype`、`__proto__` は使用できない。Antigravity は同じ作業先・モデルと提供元セッションを保存し、再開する。送信開始後に結果を返し、途中・完了・失敗は `open` で確認できる。未確認の操作要求は拒否し、結果不明の送信は再実行しない。Claude では会話 ID の確認と送信開始の保存後に `threadId` と `turnId` を返し、応答の完了は待たない。実行中は別の送信を409で拒否する。成功時は `threadId` と `turnId` を返す。同じ送信IDと本文の再要求には保存済み結果を返し、本文の違いまたは結果不明の場合は409を返す。結果不明の送信を自動で再実行しない。

`open` に `includeHistory: true` を指定すると、`items` に履歴と受信済み応答を順に返す。各要素は `turnId` と応答項目を表す `item` を持ち、項目には `id` と `type` がある。同時に `approvals` に未処理のコマンド確認を返す。要素は `approvalId`、`type: "commandExecution"`、`state: "pending"`、`command`、`cwd`、`threadId`、`turnId`、`itemId` を持つ。Claude の開始後に応答取得が失敗した場合は、途中テキストと失敗の表示を同じ項目に保存し、`completed: true` と `failed: true` を返す。同じ送信IDを再実行しない。Claude は `Bash` の `input` が `command` と登録作業先に等しい `cwd` のみを持ち、コマンドが `pwd`、`ls`、`git status`、`git diff --stat` の場合に表示する。表示には `decisions: ["decline", "cancel"]` を付け、拒否と中断のみ可能で、許可はできない。入力全体は返さず、他の要求は拒否する。表示IDは接続中の要求ごとに一意。Codex は開始済みの同じ項目に対応し、一回の許可が可能でコマンドと作業ディレクトリを特定できるローカル要求だけを表示する。対象不明や別環境の要求は表示しない。要求の解決、項目・ターンの完了、CLI終了または5分の期限で一覧から消える。応答の途中経過を表示する場合は再度 `open` を呼ぶ。履歴のRPCが未対応の場合は `historyUnavailable: true` と保存済み項目を返す。それ以外の履歴取得失敗はエラーを返す。指定を省略した `open` と通常の送信では履歴を取得しない。

Antigravity の操作確認は、ACP の `execute` 要求で `rawInput` が全コマンドと登録作業先と同じ `cwd` の2項目だけを含み、単発許可の選択肢がある場合に一覧へ表示する。機密を含む任意の引数を表示しないため、コマンドは `pwd`、`ls`、`git status`、`git diff --stat` の完全一致に限る。例えば `rawInput: {"command":"pwd","cwd":"/work/issue-desk-intake"}` の場合、表示される `command` と `cwd` を確認する。それ以外のコマンド、表題だけの要求、対象や作業先が不明な要求、その他の操作や恒久許可だけの要求は取り消す。未確認の実CLI出力形式は対応を保証しない。表示には対象に必要な情報だけを使い、`rawInput` 全体は返さない。

確認への明示的な回答は `POST /v1/sessions/approval/respond` に `projectId`、`conversationId`、`approvalId`、`decision` を送る。`decision` は一回の許可 `accept`、拒否 `decline`、中断 `cancel` のいずれか。成功は200と `{"status":"answered"}`、会話または登録先の不一致は404、失効・解決・切断・別会話・回答済みなど有効でない表示IDは409を返す。Claude の `accept` は無効であり、`decline` と `cancel` は元の要求への deny として返す。送達が不明でも回答は消費され、再送されない。

例えば Codex または Antigravity で対象を確認した利用者の一回の許可は `{"projectId":"issue-desk-intake","conversationId":"会話ID","approvalId":"表示ID","decision":"accept"}` を送る。Antigravity には元の単発許可の選択IDを返す。拒否は単発拒否の選択IDを返し、単発拒否がなければ中断する。中断は選択肢を使わず取り消す。回答がないまま期限や接続が終わっても許可しない。

会話、送信本文と応答は設定の `stateDir` に保存する。省略時は最初の登録先の `root` 内の `.remote-chat-sessions` を使う。保存先はサービス実行ユーザーだけがアクセスできる場所に置き、バックアップはディレクトリ全体を扱う。送信中にプロセスが強制終了すると会話IDに対応する `.lock` が残り、その会話の送信は409となる。バックアップを復元していない場合は、サービスがすべて停止していることを確認し、保存済みの送信結果を確認した上で該当するロックファイルだけを取り除いて再起動する。結果不明の送信IDは解除後も再実行されない。

バックアップを復元する場合、取得後の送信記録が失われている可能性がある。サービスをすべて停止し、復元したディレクトリで各会話の送信をロックしてから起動する（`STATE_DIR` は復元先に設定する）。

```sh
for file in "$STATE_DIR"/*.json; do
  [ -f "$file" ] || continue
  touch "${file%.json}.lock"
done
```

復元した会話は閲覧専用とし、ロックを解除しない。続ける場合は新しい会話を作り、送信前に独立した記録で実行済みの操作を確認する。復元後に存在しない会話IDは受け付けられない。
