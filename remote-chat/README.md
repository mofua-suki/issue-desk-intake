# Remote Chat iOS

Flutter 3.47.9（Dart 3.13.7、SDK ref `c197ca5199e9ee5661e865596c9c07294dfab51c`）を使う。リポジトリのルートから次のコマンドを実行し、別ディレクトリに生成した雛形へ `ios-client` の内容を重ねる。

```sh
source_dir="$PWD/remote-chat/ios-client"
cd "$(mktemp -d)"
flutter create --empty --platforms=ios --project-name remote_chat remote_chat
cp -R "$source_dir/." remote_chat/
cd remote_chat
flutter pub get
flutter devices
```

起動前に生成された `ios/Runner/Info.plist` の `<dict>` に `NSLocalNetworkUsageDescription` と、PCへの接続にローカルネットワークを使う旨の説明文字列を追加する。ATSの全体緩和は設定しない。Macで `ios/Runner.xcworkspace` をXcodeで開き、対象端末と通常の署名を設定する。`flutter devices` で端末IDを確認し、`flutter run -d <端末ID>` で起動する。実機とシミュレーターでの動作は未確認。

PCサービスは許可された送信元IP、クライアント証明書とBearerトークンを要求する。接続画面にHTTPSのオリジン、トークン、私設CAの単一DER証明書をBase64にした値、証明書鎖と秘密鍵を含むPKCS12のBase64値、パスワードを入力する。接続トークン、証明書とパスワードは画面のメモリ内で扱い、保存しない。CA証明書と接続先のホスト名は検証され、リダイレクト先に資格情報を送らない。PC側の準備と個別承認は [PCサービスの手順](pc/service/README.md) に従う。接続または一覧の取得に失敗したらPCサービスの稼働、接続先、許可IP、証明書とトークンに加え、PC側のCodexの稼働・ログイン状態とモデル一覧を確認して接続し直す。Codexのモデル一覧を取得できない場合は一覧全体の取得が失敗する。取得した一覧から作業先（`issue-desk-intake` または `demo-image-generator`）、CLI、モデルの順に選び「新規会話」を押す。利用できないオプションCLI（Claude、Antigravity）は一覧に表示されない。画像生成の指示は `demo-image-generator` を選び、テキストで入力する。メッセージを入力して「送信」を押すと、同じ会話に続けて送信できる。会話の履歴と途中の応答は自動更新され、「履歴を再取得」でも更新できる。取得に失敗した場合は表示済みの履歴を残し、再取得を案内する。送達不明と表示された場合は「再試行」で同じ送信を照会する。結果が引き続き不明な場合はPC側の保存結果を確認する。アプリを閉じた後は同じPCへ再認証し、保存した作業先を選んで「保存済み会話を再開」を押す。端末のApplication Supportには接続先オリジン、CAのハッシュ、作業先と会話のID、および送達不明時の送信IDと本文のハッシュだけを保存する。本文や認証情報は保存しない。再開後に送達不明の本文を原文のまま入力し「再試行」を押すと同じ送信IDで照会する。結果が不明のままならPC側の保存結果を確認する。

会話に操作確認が届いたら、表示されたコマンドと作業ディレクトリを確認し、必要な選択肢を押す。「一回許可」はその操作だけを許可し、「拒否」は拒否、「中断」は取り消す。Claudeでは拒否と中断だけを選べる。再開した会話では提供元を判別できないため、明示された拒否と中断だけを選べる。失効や会話・作業先の不一致、送達不明が表示された場合はPC側で状況を確認する。回答は自動再送されず、端末に保存されない。
