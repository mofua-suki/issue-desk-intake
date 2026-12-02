# 失敗パターン

運用代行を許可したPC別トークンで記録と一覧を利用できる。接続先とトークンファイルは `--url` と `--token-file`、または `ISSUE_DESK_URL` と `ISSUE_DESK_TOKEN_FILE` で指定する。既存のPC接続設定も利用できる。

```sh
node scripts/failure-patterns.ts add --id example-1 --kind reply --what '起きたこと' --cause '原因' --next '次の対応' --evidence '根拠' --project owner/repo
node scripts/failure-patterns.ts list --kind reply --project owner/repo
```

`id` は再送時に同じ記録を識別する。`project` は任意。日時と送り手PCはサーバーが記録する。一覧は `--limit`（1〜200）と `--page` でページを指定でき、JSONの `total` が絞り込み後の件数を示す。詳しい引数は `node scripts/failure-patterns.ts --help` を参照する。
