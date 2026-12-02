# 別PCでの実装・検証

## NASから別PCへ実装・検証を分担する

NASで重い実装を分担するときは `develop` を使います。固定検証だけなら、実装場所にかかわらず次節の `verify` を使い、NASで全体検証を始めません。SSHの許可は、この会話で対象PC・操作について既に与えられていれば聞き直さず、未許可の操作だけ質問します。
質問には対象依頼・PC・`develop` 操作・期限と【質問分類：新しい権限】を含めます。
直接PRの許可をSSH接続の許可へ読み替えません。既に同じ対象・PC・操作・期限で承認済みなら聞き返しません。
手順は mofua-suki/issue-desk-intake の `docs/chat-operations.md`『SSHで別PCに直接PRの実装・検証を分担する』 を参照します。
承認後は `scripts/ssh-development.ts` を使い、結果と差分を回収し、既存のPR作成・マージ経路を続けます。

## 別PCで固定テストだけを流す

実装は済んでいて、そのリポジトリの固定テストだけを担当PCで流すときは、リポジトリを問わず `host-ssh` の操作 `verify` を使います。
この会話で対象PCへの検証SSHが許可済みなら、発言の原文・日時を添えて、対象 `<PC名>:verify` の許可付与を必要最小TTLで登録します。未許可なら、質問に対象PC・`verify` 操作・期限と【質問分類：新しい権限】を含め、承認後に登録します。直接PRの許可だけではSSHを許可済みにしません。
1つの許可でそのPCが担当するどのリポジトリも流せますが、用が済んだら取り消します。
送り先のPCは自分で選ばず、担当表（`assignments.json`）の順位で決めます。`~/.local/bin/node ~/Workspace/issue-desk-intake/scripts/ssh-host-select.ts --repo <owner/repo>` が出したPCで許可の付与を登録し、入口は `~/.local/bin/node ~/Workspace/issue-desk-intake/scripts/ssh-verify.ts --host auto --repo <owner/repo> --cwd <作業ツリーの絶対パス>` です（`--host` の省略も auto）。
issue-desk-intakeはGT12（`gt12-pro`）が優先、次がNAB-9S（`nab-9s`）です。優先PCが停止中・利用できない場合や並行実行が必要な場合は、そのPCへの許可を確認して次順位を名指しし、`--reason` に理由を書きます。SSHで流せないことを理由にNASで全体検証を始めません。
コマンドは `fleet.json` の固定テスト（Workerと同じ）から作り、稼働Workerのイメージで流します。
手順は mofua-suki/issue-desk-intake の `docs/chat-operations.md`『SSHでリポジトリの固定テストを担当PCで流す』 を参照します。
