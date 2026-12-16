# 開発起動とビルドの入口。Git Bash/WSLのshで実行する前提。

# WindowsではGOEXEが ".exe"、Linux(WSL含む)では空になる。
GOEXE := $(shell go env GOEXE)

# 引数なしのmakeで開発サーバーが起動しないよう、ターゲットの一覧を出す。
.DEFAULT_GOAL := help

.PHONY: run run-browser build build-dev claude-check help

# 開発起動。
# DEV_MODE=1 で画面ファイルをディスクから配信し、HTML/JSの変更をビルドし直さずに反映する。
run: build-dev ## 開発起動(DEV_MODE=1、:8085)。ウィンドウで開く
	DEV_MODE=1 CLAUDE_FRONT_ADDR=127.0.0.1:8085 ./bin/go-claude-front-dev$(GOEXE)

run-browser: build-dev ## 開発起動(DEV_MODE=1、:8085)。ウィンドウを開かず、ブラウザから使う
	DEV_MODE=1 CLAUDE_FRONT_ADDR=127.0.0.1:8085 ./bin/go-claude-front-dev$(GOEXE) -browser

# Windowsでは、起動したときに黒い画面が出ないようにする。ログはデータフォルダの go-claude-front.log で見る。
build: ## bin/ へビルドする
	go build $(if $(GOEXE),-ldflags "-H windowsgui") -o bin/go-claude-front$(GOEXE) ./cmd/server

# ログを端末で見られるよう、普通のコンソールのアプリとしてビルドする。
build-dev:
	go build -o bin/go-claude-front-dev$(GOEXE) ./cmd/server

claude-check: ## Claude を1回だけ小さく呼び、つながるかと使用量を確かめる
	go run ./cmd/claude-check

# ターゲット行末尾の「## 説明」を拾って一覧にする。ターゲットを増やしてもここは書き換えない。
help: ## ターゲットの一覧を表示する
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
