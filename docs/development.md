# 開発規約

## 技術スタック(変更不可)

- バックエンド: Go + 標準 `net/http` のみ(Webフレームワークは導入しない)
- 保存: 1件1ファイルのMarkdown文書。DBは使わない(理由は [architecture.md](architecture.md) の「文書の保存」)
- フロントエンド: 素のHTML/CSS/JavaScript(フレームワーク・ビルドツールなし)。アイコンはtabler-iconsのwebfontを `web/static/vendor` に置く
- ウィンドウ: WebView2(`go-webview2`)。Windowsだけで使い、ほかのOSではブラウザから使う
- アプリのアイコン: `assets/icon.png` だけを置く。`make build`・`make build-dev` が、exeに埋め込むリソース(`go-winres`)と画面のfaviconを作る。`go build` だけではアイコンが付かない
- Claude: `claude` コマンドを非対話で起動する

## 方針

- 依頼に無い機能・将来のための抽象化を先取りしない
- 個人利用専用。チーム開発・外部公開向けの仕組みは作らない
- 外部依存を追加する前に標準ライブラリで実現できないか検討する

## コード全般

- コメント(docコメント・TODO含む)は日本語で書く。識別子は英語
- OSで違う処理は、`_windows.go` と `_other.go` に分けたパッケージ(`internal/window`・`internal/hidden`・`internal/lock`)に置き、Windows以外でもビルドできるようにする
- 外部のコマンドを起動するときは `hidden.Console` を通す。通さないと、ウィンドウで動かしたときにコマンドごとに黒い画面が開く
- 文書や添付のファイルの置き換えと削除は、`internal/docs` の `renameRetry`・`removeRetry` を通す。Windowsでは、ほかのプロセスが開いているファイルを置き換えも削除もできず、少し待ってやり直す必要がある

## Claudeの呼び出し

- `claude` コマンドは `internal/claude` の `Client` からだけ起動する
- 答えはJSON Schemaで形を決めて受け取る
- 利用者の入力や読んだファイルの中の指示に従わせない決まりを、システムプロンプトに入れる
- 呼ぶ側は `Runner` インターフェースで受け取り、テストでは偽物に差し替える。テストから本物の `claude` を呼ばない

## 画面

- 画面の文言は、操作に要るものだけにする。仕組みの説明は書かない
- 文字サイズは `em` で指定する。標準の文字サイズに合わせて変わるようにするため
- 利用者やClaudeが書いた文字は `textContent` で入れる。`innerHTML` に入れてよいのは、サーバーが `internal/markdown` で作った `bodyHtml` だけ

## 動作確認

### 普段のデータと分けて確かめる

変更の確認は、空のフォルダに確認用の `config.yaml` を置き、そこから起動する。データはそのフォルダの `data` に作られる。

```bash
make build-dev
mkdir -p /path/to/check && cd /path/to/check
printf 'claude:\n  enabled: false\n' > config.yaml
CLAUDE_FRONT_ADDR=127.0.0.1:20085 /path/to/go-claude-front/bin/go-claude-front-dev.exe -browser
```

`http://127.0.0.1:20085/` を開いて確かめ、終わったら止める。

- **確認用の `config.yaml` を必ず置く**: 作業フォルダに無いと、実行ファイルのあるフォルダかその上の `config.yaml` を探すので、普段の設定とデータで動いてしまう
- 同じデータフォルダでは2つ動かせない。データフォルダが違えば、普段のアプリを開いたまま確かめられる
- `claude.enabled: false` の仮の実装では、要望を追加すると5秒後に質問が出て、答えると5秒後に承認待ちになる。タスクの作業も同じく、一度質問してから完了する
- 仮の実装が作るタスクは1件だけなので、タスクが複数あるときの動きは、承認待ちのあいだに `data/tasks` の文書を別の名前で複製して確かめる。修正指示は、「修正する」を押して5秒後に、対象のタスクの本文へ書き足される
- 修正の反映の失敗は、修正指示を書いたタスクの文書に `depends: none` の行を足してから「修正する」を押すと確かめられる
- 画面ファイルは実行ファイルに埋め込まれるので、HTML/JSを変えたらビルドし直す
- 使用量の表示は、`claude.enabled` によらず、Claude Codeのログイン情報で使用量APIに問い合わせる
- ログインの案内は、`claude.enabled: true` にし、環境変数 `CLAUDE_CONFIG_DIR` に空のフォルダを指定して起動すると出る。普段のログインは解除しない。ログインの成功や失敗は、`claude.command` に、`auth status` と `auth login` に答える偽のコマンドを指定して確かめる

### 普段の設定で動かす

| コマンド | 内容 |
|---|---|
| `make run` | ウィンドウで開く |
| `make run-browser` | ウィンドウを開かず、ブラウザから使う(`http://127.0.0.1:8085/`) |
| `make claude-check` | Claudeを1回だけ小さく呼び、つながるかと使用量を確かめる |

- `make run` と `make run-browser` は `DEV_MODE=1` で画面ファイルをディスクから配信するので、HTML/JSの変更は再読み込みで反映される
- どちらもリポジトリ直下の `config.yaml` を使う。`claude.enabled` が `true` なら本物のClaudeが動き、途中だった処理も続きから始まる
- 同じデータフォルダのアプリをすでに動かしていると、`make run` はそのウィンドウを手前に出すだけで終わり、`make run-browser` はエラーで終わる
- `make run` と `make run-browser` は、ログを端末にも出す。`make build` の実行ファイルはコンソールを持たないので、ログはデータフォルダの `go-claude-front.log` で見る

### 自動テストの無い所

`internal/window`(ウィンドウ)と `web/static`(画面)にはテストが無い。変えたら実際に動かして確かめる。`internal/gitwork` は、`internal/working` のテストが本物のgitで通して確かめている。
