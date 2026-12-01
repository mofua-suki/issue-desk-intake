# issue-desk-intake

NASで動くServerとブラウザのClient。相談、仕事の割り当て、状態管理、認証、APIを担当する。各PCの実行処理とhostdは`issue-desk-worker`で管理する。

| 場所 | 内容 |
| --- | --- |
| `server/` | Goの業務API、永続化、AI相談、仕事の制御 |
| `client/` | TypeScriptのブラウザ画面とAPI通信 |
| `api/` | OpenAPI、通信型、契約の検証データ |
| `deploy/nas/` | NASの配置・更新・バックアップ |
| `deploy/clients/` | Linux実行PCの導入・チャット補助の配布 |
| `scripts/` | API経由の管理操作と検証 |
| `skills/` | チャット用の操作手順。受付AIの指示の正本は `server/internal/consultationai/` の固定指示（`prompt.go`・`turn_response.go`）と `server/internal/tierpolicy`（詳細資料 `docs/intake-skill-details.md` は要求されたときだけ渡る） |

## 開発と検証

Go 1.27、Node.js 24、pnpm 11.26.0を使う。次のコマンドは検証担当PCの作業ツリーで実行する。NASのチャットから全体検証を依頼するときは、[nas-verify](skills/nas-verify/SKILL.md) に従って担当PCへ送る。

```sh
sh scripts/verify.sh
```

固定検証はServerの整形・テスト・静的検査とrace検出、Clientの型検査・テスト・ビルド、管理スクリプトの検査を実行する。race検出にはCGOとCコンパイラが必要で、対応するLinux環境ではコンパイラを自動準備できる。単独のテストは `sh scripts/with-run-tmpdir.sh <コマンド>` で隔離した一時領域を使える。

Goの未使用コードと静的検査にはdeadcodeとstaticcheckを使う。TypeScript/JavaScriptの整形を個別に確認するには `node scripts/check-ts-quality.ts format` を実行する。lintは最後の引数を `lint`、未使用exportの検査は `exports` に替える。リポジトリ内に無い資料・ファイルへのパス参照は `node scripts/check-references.ts` で検査し、他リポジトリなどを指す正当な参照は理由付きで `scripts/check-references-allow.json` に置く。生成物は固定検証で再生成結果との一致も確認する。

契約の正本は `shared/src/desk-contract.ts`。`node scripts/generate-desk-contract.ts --write` で配布用moduleと `chat-instructions.md` 内の契約生成範囲を同期する。固定検証は書き込まず再現一致を確認する。`chat-instructions.md` は共通設定（`~/.claude/CLAUDE.md`・`~/.codex/AGENTS.md`）へ配らず、このリポジトリの `AGENTS.md` から参照する（配置先の更新で既存の目印の範囲が残っていれば消す。詳細は [docs/chat-operations.md](docs/chat-operations.md)）。

`ISSUE_DESK_TEST_POSTGRES_DSN` を省略すると、固定検証は隔離されたPostgreSQL 17.11と専用DBを自動準備する。Linux x64/arm64の一般ユーザー、npmレジストリへの接続、tarが必要。バイナリは固定SHA-512で照合するが、配布元の信頼性は別途確認が必要。取得済みの同版の実行ファイルを使う場合は、postgres・initdb・pg_ctlのあるディレクトリを `ISSUE_DESK_TEST_POSTGRES_BIN` に指定できる。第三者のnpm配布物を使えない場合は専用検証DBとクライアントを別途用意する。

一時DBはループバックの空きポートだけで待ち受け、成功・失敗・SIGINT/SIGTERM時に停止して一時領域を削除する。既存の検証DBを使う場合は、DB名が`issue_desk_test`で始まる破棄可能な専用DBのPostgreSQL URLを`ISSUE_DESK_TEST_POSTGRES_DSN`に指定する。不正な指定は自動DBへ切り替えず失敗する。本番の接続先・資格情報・状態ボリュームを渡さない。

注意点分類と起動・停止・AI枠の固定テストは実PostgreSQLが必須で、準備失敗・SKIP・テストの欠落は検証失敗とする。`scripts/verify-review-notes.ts`がキャッシュなしで実行し、対象テストごとのPASSを出力する。通常の`go test ./...`だけではDB未指定時に結合テストがSKIPになるため、固定検証の代わりにはならない。また固定検証はNAS健康照合のNode経路をキャッシュなしで実行し、対象サブテストのPASSがない場合は失敗する。

受付の設計は [API契約](docs/api-compatibility.md)、[相談の範囲](docs/consultation-spec.md)、[受入条件](docs/consultation-acceptance.md)、[受入条件の実行計画](docs/execution-plan.md) を参照する。

個別の計測手順は [利用量の通知](docs/usage-review-alert-measurement.md)、[相談からマージまで](docs/consultation-throughput-measurement.md)、[SSH申請の期限切れ](docs/ssh-expiry-measurements.md)、[起票比較資料の祖先読取](docs/filing-material-measurements.md) にある。祖先読取の大規模計測は明示指定で実行する。

Serverを手元で起動する場合は専用の設定とDBを用意する。

```sh
cd server
go build -o bin/intake ./cmd/intake
./bin/intake --config /absolute/path/config.local.json --application-dir .. --assets ../client/dist
```

待受アドレスは設定ファイルの`intake.bind`と`intake.port`で指定する。ClientはServerと同じOriginで配信する。静的ファイルとキャッシュの仕様は[client/README.md](client/README.md)を参照。

管理設定の `intake.noticeRetentionHours` はIssueの付いていない運用通知を整理するまでの時間を正の整数で指定する（省略時24時間、最大2562047時間）。`updatedAt` から指定時間が経過した後、次の周期整理で保管庫へ移る。保管から30日間は復元でき、期限を超えると削除される。復元後も元の更新日時が期限を過ぎていれば次の整理で再び保管される。設定変更の反映にはServerの再起動が必要。Issue付き通知は解決・再試行により整理する。

新しいプロジェクトの作成・登録は、宣言設定（`deploy/nas/intake-settings.json`）の `projectCreation.owner` で作成先を、`projectCreation.strategyOfficer` で参謀（issue-desk の上位のシステム）のPC別トークン名を1つ指定する。作成系・登録系の操作（相談の開始・会話・作成への同意・作成の再開・分割案の起票・既存リポジトリの登録）はそのトークンからだけ受け付け、運用の代行も利用者の発言も求めない。同意には `via: strategy-officer` と送り手のPC名が残る。受付画面とほかのPC別トークン（運用の代行付きを含む）・hostd・一時キーは403になり、`strategyOfficer` を指定しない設定ではすべての送り手が403になる。参謀がGiteaへ作成済みのリポジトリを担当表・配置へ登録するだけの操作は `POST /api/projects/register`（`repository`・`placement`・`description`・`testCommand`・`autoMerge`・`autoDeploy`、任意の `displayName`・`setupCommand`）で行う。受付はリポジトリを作成せず、`projectCreation.owner` が未設定なら404、登録先設定が利用できなければ503、新規登録時に Gitea API で存在しないリポジトリは404、既に登録完了済みまたは実行中のリポジトリは409で断り、既存の `Preflight`・`Publish`・`Registered` で担当表PRの作成・マージ完了確認とローカル設定への登録だけを進める（相談・同意・リポジトリ作成・起票を通らない。既存の作成の流れでの `Publish` の挙動は変えず、登録のときだけ非NAS配置でもマージ完了を待つ）。担当表PRのマージ前やNAS配置の反映前は `registering` のまま `creation.waiting` に待ち理由（マージ待ち・NAS反映待ち）を示し、マージ完了と配置反映を確かめてから `registered` にする。待機中の `registering` 記録は作成と同じ周期復旧（`RunRecovery` の1分ごとの `Recover`）で続きが進むほか、待機中または途中まで反映して `registration_failed`・`registration_blocked` になった記録（ローカル設定反映後の失敗を含む）へ参謀が同じ内容で `POST /api/projects/register` を再送したときも重複の409にせず、同じ記録を使って反映済みの段を飛ばして続きから進める。再開のたび（再送・周期復旧のどちらも）に `registered` へ進める前に Gitea でリポジトリの存在を確かめ直し、無ければ `registration_blocked` にして理由を残す。担当表PRのマージ依頼が失敗で確定した記録を再送したときは、保存済みのマージ依頼IDを使い回さず、同じPRが開いていればそのPRに対して新しいマージ依頼を出し直す。相談と登録の進み具合・結果の読取（`GET /api/projects`・`GET /api/projects/{id}`）は画面・運用代行トークンと、指名した参謀のトークン（運用の代行なしでも可）。作成中・登録中の記録の再開は送り手に関係なく続く。設定の変更にはServerの再起動が必要。

参謀のトークンは `/api/tokens` で、運用の代行なしに次の操作ができる。一覧、予約の接頭辞「<参謀の名前>-」（`strategy-officer` なら `strategy-officer-`）で始まり今ある名前と重ならない名前のトークンの発行（`POST /api/tokens` に `name`。値は201の応答にだけ入る。接頭辞の無い名前は403）、参謀自身が発行したトークンの取り消し（`POST /api/tokens/<id>/revoke`）と運用の代行の付け外し、参謀自身への運用の代行の付与。参謀がほかのPCになりすまさないよう、管理CLIの `pc-token issue` は参謀が指名されているとき接頭辞「<参謀の名前>-」の名前を断り、参謀が発行していないトークン（Workerの `nas`・`gt12-pro` など）の取り消し・付け外しは403。参謀が発行したかは、監査（`admin_audit`）にある参謀からのそのidと名前の発行の記録で確かめる。参謀は自分のトークンを取り消せず、自分の運用の代行も外せない（409）。発行・取り消し・付け外しは監査に送り手 `token:<参謀の名前>` と対象 `<id>:<名前>` を残す。画面は今までどおり一覧と付け外しだけで、ほかのPC別トークン・hostd・一時キーは403。管理CLIの `pc-token` もそのまま使える。

参謀の最初のトークンは受付が用意する。書き手になった受付は、`projectCreation.strategyOfficerCredentialFile`（宣言設定は `token` を含む鍵名を断るので Credential と呼ぶ）に参謀の名前の有効なトークンが無ければ、その名前のトークンを発行し直し（運用の代行は引き継ぐ）、ディレクトリ0700・ファイル0600で書き出す。有効なら権限だけ直す。発行し直すときは、先に新しい値をファイルへ置いて権限を確かめ、最後に古いトークンの取り消しと新しいトークンの発行・代行の引き継ぎを1つのトランザクションで確定する（`store.ReplacePCToken`）。書き出し・権限の確認・確定のどれかに失敗したらファイルを消し、古いトークンと代行は残る。値はログに出さない。管理CLIで参謀のトークンを失効させても次の起動で発行し直されるので、参謀を止めるには設定から `projectCreation.strategyOfficer` を外す。用意できなくても受付は止まらず、理由をログに残して次の起動で確かめ直す。NASでは受付のコンテナの `/strategy-officer` に利用者のホームの `~/.strategy-officer/issue-desk` だけを渡し（`deploy/nas/compose.yaml`。`~/.strategy-officer` にある参謀のほかの資格情報は見せない。コンテナの node は uid 1000 で利用者と同じ）、`deploy/nas/deploy-server.sh` が起動の前にそのディレクトリと親を0700で作る。ホストでの書き出し先は `~/.strategy-officer/issue-desk/issue-desk-token` になる。受付AIのサンドボックスはこのディレクトリを読めない。

参謀へ委任された上限超えの再試行（`implementation-limit-retry`）は、撤回できる恒久の「委任の記録」（`GET/POST /api/strategist-delegations`・`GET /api/strategist-delegations/{id}`・`POST /api/strategist-delegations/{id}/revoke`）として登録できる。対象は `projects`（`["*"]` または `owner/repo` の配列）、根拠の `evidence.statedAt` は未来不可で古さの制限はない。認証は指名した参謀のPC別トークン（運用の代行は不要）と運用の代行を許したPC別トークンだけで、画面・一時キー・hostd・代行なしの他のPCは403。登録と取消は `admin_audit` に残り、取消時はその委任を根拠にした有効な `permission_grants` も同じトランザクションで取り消す。`POST /api/permission-grants` の `implementation-limit-retry` で有効かつ種別・対象（大文字小文字を区別しない）が一致する `evidence.delegationId` を添えたときだけ、`statedAt` の7日制限を飛ばす（未来不可・TTL 60〜86400秒・有効10件上限・重複409・依頼ごとの累計2回上限は変わらない）。

ホスト作業用SSHの `host-ssh.json` には、任意の `operationHosts` を操作名からPC名の配列への対応として指定できる。指定した操作は登録済みの列挙されたPCに限り、省略した操作は従来どおり全登録PCを対象とする。指定する対応と各配列は空にできず、未登録の操作・PCやPCの重複は設定エラーとなる。許可の登録・反映、申請・個別承認・発券時に現在の方針を確認する。

### 実装難易度の自動判定

受付は起票時に次の順で決める（`server/internal/filing/tier.go`）。

1. 依頼者が明示した難易度
2. 止まりの修正 → standard
3. 複数プロジェクトの案、または分けられない理由（heavyReason）がある → heavy
4. 有効な変更範囲の宣言（1〜40パス）と1件以上の受入条件がある → light
5. それ以外（変更範囲の宣言なし・宣言が不明・受入条件なし）→ standard

変更範囲の宣言が不明なだけでは heavy にしない（小さな依頼が混ざるため）。PRの軽微な指摘への対応（後続案）も同じ規則で決め、案の変更範囲と指摘ごとのテスト方法を宣言と受入条件として扱う（[後続案](docs/followup-proposals.md)）。受入条件の具体的な確認手段と期待結果は受付時に検査する。light の件数や見込み規模に上限は設けない。

`assignments.json` の共通設定 `models.implementation.disableLightTier` を `true` にすると、受付が自動で light と判定する依頼を standard で起票する。省略または `false` では light の判定をそのまま使う。依頼者が明示した難易度、止まりの修正、heavy の優先順位は変わらない。共通 `models` がある場合、このキーの省略はローカル設定を消して既定値に戻す。

[issue-desk-stats Skill](skills/issue-desk-stats/SKILL.md)で設定変更前後の手戻りやレビューを比較するときは、期間・件数・欠測・設定と配置版を記録する。standard の母集団は変更され、明示指定の light や難易度不明も残るため、前後差だけで設定の因果効果とは判断しない。

## 保存と認証

仕事・lease・配布状態・相談・認証・設定はPostgreSQLに保存する。共有DBとアプリ用ストアは接続経路が分かれ、アプリ用ストアは `issue_desk_app_migration` スキーマを使う。接続先は `ISSUE_DESK_DATABASE_URL` または `PGHOST`・`PGUSER`・`PGDATABASE` で指定し、接続先がなければ起動しない。PostgreSQLに `app_store_cutover` の記録がない場合は起動を止める。DBへ接続するのはServerだけで、WorkerとClientはAPIを使う。適用済みスキーマは保持し、追加のマイグレーションで更新する。

`runtime/state` の番号台帳（`intake-desk-numbers.jsonl`）は今も使うので消さない。切替の記録が無いときの復旧は `docs/pg-cutover.md`。

PC別トークン、hostd用トークン、画面セッション、一時キーの権限を区別する。認証失敗時に別の認証方式へ戻らず、画面の変更操作はOriginとCSRFを検査する。ローカル管理CLIとチャット補助の配置は[docs/chat-operations.md](docs/chat-operations.md)を参照。

別プロセス（`intake admin` の一時キー発行など）も同じPostgreSQLを使う。書き手の排他は共有DBのリース（`server/internal/leadership/leader.go`）だけが担う。

## NASへの配置

遅延有事の起票結果が不明な場合は[照合と引継ぎの手順](docs/slow-incident-recovery.md)を参照する。

`deploy/nas/.env.example`をもとに配置先専用の`.env`を用意する。既存のPostgreSQL・状態・認証ボリュームとComposeプロジェクト名を保持する。CLIツールのベースはWorkerリポジトリの`Dockerfile.tools`からビルドした固定版を`ISSUE_DESK_TOOLS_IMAGE`に指定する。Codexは `deploy/nas/Dockerfile` の `CODEX_TOOLS_IMAGE` で固定したWorkerのツールイメージから導入し、受付イメージの構築時に `deploy/versions.json` の版と照合する。Codexを更新するときは、その版を含むWorkerのツールイメージを発行してからこの2つの指定をそろえる。受付の実行時のNodeはツールイメージから写さず、`deploy/nas/Dockerfile` の最後の段の基本イメージ（`deploy/versions.json` の `node` と同じ版）を使う。NAS本体の `~/.local/bin/node`（npm・npx・corepack・pnpm・pnpxを含む）も、`deploy/nas/update.sh` が `deploy/nas/update-host-node.sh` で同じ版にそろえる（nodejs.orgの配布物をSHASUMS256で照合して `~/.local/lib/nodejs/node-v<版>-linux-<arch>` に展開し、`current` を切り替える。前の版は消さない）。OS付属の `/usr/bin/node` は対象外。

受付画面または `create-issue.ts --consultation-provider antigravity` で、文章の相談に Antigravity を選べる。受付コンテナで `agy` に契約アカウントでログインし、受付用ボリュームに認証を保存する。実装担当PCのログインは実装先の準備状態にだけ使う。受付の相談は専用の読み取り制限内で実行し、追加資料は相談の既存の読取経路から渡す。画像付きの相談は Codex か Claude を指定する。

実行先の一時的な無効（`GET /api/provider-disables`・`POST /api/provider-disables/{provider}`・`POST /api/provider-disables/{provider}/cancel`）は `codex`・`claude`・`antigravity` を対象とする。`codex` と `claude` は同時に無効にできない。`antigravity` は `codex`（`codex` も無効なら `claude`）の準備ができているときに無効にでき、無効の間は受付のモデル解決では `codex`（`codex` も無効なら `claude`）へ切り替え、実装の配布では `antigravity` 指定のジョブを見送る（`dispatch_skip` の理由は `provider`、PCが `antigravity` を申告していないときと同じ形）。`capabilities.providers` を申告していない旧 Worker には `antigravity` 指定のジョブを配らない。`antigravity` の使用量は受付（`source: "intake"`）とWorker（`source: "worker"`）のどちらも `inputTokens`・`cacheReadTokens`・`outputTokens` から重み付き使用量を計算し（`cacheWrite` は 0）、いずれかが欠けた旧い行は欠測のまま保って自動再実装を止める。

Worker の heartbeat の保留（`intakeHold.reasons`）は、`capabilities.intakeHoldVersion: 2` を申告した対応 Worker からの新鮮な heartbeat があるときだけホスト全体の保留（`environment_hold`・`swap_wait` 等）と実行先ごとの保留（`usage_limit`・`auth_unavailable` の `codex`・`claude`・`antigravity`）を区別する。これにより、例えば `antigravity` の利用上限や認証切れで保留中でも、同じ PC への `codex`・`claude` の配布は続く（該当実行先のジョブだけ `dispatch_skip` の理由 `provider_hold` で見送り、画面のPC一覧でも実行先ごとの保留として表示する）。旧い Worker や期限切れの heartbeat では従来どおり理由が1件でもあればホスト全体の保留として扱う。

```sh
sh deploy/nas/update.sh --dry-run
sh deploy/nas/update.sh --intake-now
```

更新はホストから実行し、待機色の確認と処理完了後に書き手を交代する。入口の確認に失敗したら旧色へ戻す。未受理の印のない失敗は到達したか不明なため、送信IDで照合できる経路だけ再送する。交代中の要求と一時キーの扱いは[交代時の要求処理](docs/chat-operations.md#交代時の要求処理)を参照。`deploy/nas/intake.sh status` で稼働色とrevisionを確認できる。

共有DBの設定変更は両色の停止を伴う。[共有DBの設定保守](docs/db-settings-maintenance.md) に従い、通常のServer更新と別に実施する。

交代失敗時は書き手の多重化を避け、[復旧手順](docs/chat-operations.md#交代時の要求処理)に従う。交代後は要対応（`node scripts/desk-alerts.ts`）も確認する。

## 実装担当と配布

リポジトリごとの実装担当と順位は [assignments.json](assignments.json) の `hosts.<PC>.repositories`、PC全体の同時実装上限は `maxImplementations` で確認する。NASは受付の稼働先。一般アプリの自動配置と、受付・Worker自身の更新にはそれぞれの更新経路を使う。

受付は起票前に `fleet.json` の `hosts.<PC>.environment` を、対象リポジトリの `assignments.json` 実装担当と照合する。fleetのリポジトリ設定だけでは実装担当にならない。例えば `{"platform":"linux","gcc":true,"cgo":true,"race":true,"docker":null,"realDevice":null,"liveMeasurement":null,"network":"allowlist"}` と宣言する。`platform` は実行環境を示し、実装Workerは `linux`、MacネイティブテストIDは `darwin`、未確認は `null`。実装用のLinuxコンテナとMac本体のネイティブテストは別IDで登録する。Macをテスト専用・実装兼用に分ける登録方法は [Macの役割別追加](docs/mac-roles.md) を参照。`gcc`・`cgo`・`race`・`docker`・`realDevice`・`liveMeasurement` は真偽値または `null`、`network` は `allowlist`・`none`・`null`。欠落または `null` は未確認であり、ホスト名や実行ファイルから能力を推定しない。`realDevice` と `liveMeasurement` の真は対象を識別できないため、要求された実機や測定先の充足は未確認として扱う。偽は該当能力がないことを示す。一般的なPCや測定ツールの存在から能力を推定しない。networkは接続権限を付与せず、許可リスト外の要求は従来の検査で扱う。

必要な能力は各担当PCで個別に照合する。担当PCが空、能力の取得失敗、または結果を決められない未確認値がある場合、能力不足とは断定しない。全担当PCで満たせない条件や一部PCだけで満たす条件は、起票時にPCを固定できないため原則「マージ後の運用作業（自動化の対象外）」へ移し、担当・手順・確認・自動化できない理由を残す。依頼の価値に不可欠な条件は利用者に範囲や完成物の選択を確認する。修復後も問題が残れば未確定とする。

`assignments.json` の `monitorHost` は監視PC、`releaseCanaryHosts` はカナリア候補の優先順を指定する。未設定の場合はそれぞれ監視なし、カナリアの段階を踏まずに配布する。

自動再実装の使用量判定と影響の確認手順は[使用量判定の計測](docs/usage-review-alert-measurement.md#自動再実装の使用量判定)を参照。

### テスト変更の並列着手

変更範囲にはテストも宣言し、範囲の拡大・実変更の照合・監査記録に残す。配布時の実行中ジョブとの重なり、待機予約、作業中の範囲拡大では、テストのパスだけが重なる場合は待機しない。製品コードが重なる場合は従来どおり待機する。

テストはファイル数の目安と同じ分類を使う。`_test.go`、`.test.`・`.spec.`を含むファイル名、`test_*.py`・`*_test.py`、`test`・`tests`・`testdata`・`__tests__` 配下が対象。テスト専用ディレクトリの宣言も対象だが、`*` や製品コードを含みうるディレクトリの宣言は除外しない。共通fixtureや削除・移動を含め、競合が消える保証ではない。マージの番と、最新の既定ブランチへの統合・検証は引き続き必要になる。

待ち原因の推定は現在の重なり規則で過去分も再計算する。変更前後の効果を比較する際は、当時の `dispatch_skip` などの記録と着手までの実時間も照合し、再分類だけを待ち時間の短縮と扱わない。

PC負荷標本の保持と画面への表示範囲は[稼働計測](docs/go-runtime-measurements.md#pc負荷標本の保持)を参照。
