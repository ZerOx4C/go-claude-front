# go-claude-front

要望を書くと、Claude Code がタスクに分け、実装、検証、mainへの取り込みまでを進める、個人利用のデスクトップアプリ。GoのサーバーとHTML/JSの画面を、WebView2のウィンドウで開く。
機能は小さく区切って1つずつ完成させる。

## ドキュメントの役割

情報は1箇所にだけ書き、他からはリンクする。必要になった時だけ読む。開発の進め方(作業の手順・役割分担・コミットの作法)はこのリポジトリに書かない。開発フローを替えても資料がそのまま通用するようにするため。

| ファイル | 内容 | 読むタイミング |
|---|---|---|
| CLAUDE.md | 概要・ドキュメントの案内・プロジェクト設定(常時読込のため最小限) | 常時 |
| [docs/architecture.md](docs/architecture.md) | コード構成・文書の形式・処理の流れ・エンドポイント・画面の現状と、設計判断 | 設計・実装時 |
| [docs/development.md](docs/development.md) | 技術制約・実装規約・動作確認の方法 | 設計・実装・依存追加の検討時 |
| [README.md](README.md) | 人間向けの概要・セットアップ・使い方 | 起動・設定時 |
| [config.example.yaml](config.example.yaml) | 設定項目の説明と既定値 | 設定に関わる変更時 |

## プロジェクト設定

| 項目 | 内容 |
|---|---|
| 設計ドキュメント | [docs/architecture.md](docs/architecture.md)。現状は1〜5節、設計判断は6節「設計判断」の該当する見出しの下に書く |
| 開発規約 | [docs/development.md](docs/development.md) |
| 検証コマンド | `go build ./...` と `go vet ./...`、`go test ./...` |
| 動作確認 | 画面やAPIに関わる変更は、普段のデータと分けたフォルダから起動して確かめ、終わったら止める。手順は [docs/development.md](docs/development.md) の「動作確認」 |
