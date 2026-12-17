# go-claude-front

要望を書くと、Claude Code がタスクに分け、実装、検証、mainへの取り込みまでを進める、個人利用のデスクトップアプリ。

## 現在の機能

- 要望を、添付ファイルと対象リポジトリの指定を付けて登録する。名前はClaudeが内容から付ける
- 要望をClaudeがタスクに分ける。タスク案は、承認するか、修正指示を出して直させる
- 再生モードにすると、依存先が完了したタスクから順に、Claudeが専用のworktreeで実装する。別の会話での検証に合格すると、対象リポジトリのmainに取り込む(pushはしない)
- 途中で利用者の判断が要ることは、質問として画面に出る。答えると続きから進む
- 失敗したものは、理由を見てやり直せる
- Claudeの使用量の上限(5時間と週次)の使用割合を見る

## 必要環境

- Windows(WebView2ランタイム)。ほかのOSでは、ウィンドウの代わりにブラウザから使う
- Go 1.26 以上
- make(Git Bash または WSL から実行)
- git
- Claude Code(`claude` コマンド。未ログインなら、起動したときに出る案内からログインできる)。仮の実装で動かすだけなら要らない

## セットアップ

1. 対象にしたいリポジトリを、1つのフォルダの直下に並べて置く。
2. `config.example.yaml` を `config.yaml` という名前で複製し、`workspace_dir` にそのフォルダを書く。既定は、このリポジトリの1つ上のフォルダ。
3. Claudeを使うなら、`claude.enabled` を `true` にする。既定の `false` では、Claudeを呼ばず、決まった質問とタスクを返す仮の実装で動く。
4. `make claude-check` で、Claudeにつながるかを確かめる。Claudeを1回だけ小さく呼ぶ。

設定項目の説明と既定値は [config.example.yaml](config.example.yaml) にある。ほかに、次の環境変数を読む。

| 変数 | 既定値 | 内容 |
|---|---|---|
| `CLAUDE_FRONT_ADDR` | `127.0.0.1:8080` | 待ち受けアドレス。認証は無いので、ほかのPCから届くアドレスにしない |
| `DEV_MODE` | (未設定) | `1` のとき、画面ファイルを作業フォルダの `web/static` から配信する |

### Claudeに許す操作

`claude.enabled` を `true` にすると、タスクの実装と検証で、Claudeは許可を尋ねずにファイルを変え、コマンドを実行する。危ない操作かどうかは、Claude Codeのautoモードと、利用者とリポジトリの `settings.json` の許可の設定が判断する。`git push` は必ず断る。

## 起動

```bash
make build
```

できた `bin/go-claude-front.exe` を開く。エクスプローラーから開いてもよい。すでに開いていれば、そのウィンドウを手前に出す。ウィンドウを閉じるとアプリも終了し、処理中だったものは次の起動で続きから進む。

`-browser` を付けて起動すると、ウィンドウを開かずにサーバーとして動く。`http://127.0.0.1:8080/` を開き、止めるときは Ctrl+C を押す。

開発時の起動は [docs/development.md](docs/development.md) の「動作確認」にある。引数なしの `make` で、ターゲットの一覧が出る。

## データ

要望、タスク、添付、ログなどは、すべて `data_dir`(既定は `data`)の中に置く。中の構成は [docs/architecture.md](docs/architecture.md) の「データの保存形式」にある。

- **ログ**: ウィンドウで動かすときは `go-claude-front.log` に追記する。
- **Claudeの使用量**: 呼び出し1回ごとのモデル、トークン数、所要時間を `claude-usage.jsonl` に追記する。
