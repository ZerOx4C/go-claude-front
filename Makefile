# 開発起動とビルドの入口。Git Bash/WSLのshで実行する前提。

# WindowsではGOEXEが ".exe"、Linux(WSL含む)では空になる。
GOEXE := $(shell go env GOEXE)

# 引数なしのmakeで開発サーバーが起動しないよう、ターゲットの一覧を出す。
.DEFAULT_GOAL := help

.PHONY: run build claude-check help

# 開発起動。go runは実行のたびにバイナリのパスが変わりWindowsファイアウォールの許可を何度も求められるため、固定パスへビルドしてから実行する。
# DEV_MODE=1 で画面ファイルをディスクから配信し、HTML/JSの変更をビルドし直さずに反映する。
run: build ## 開発起動(DEV_MODE=1、:8085)
	DEV_MODE=1 CLAUDE_FRONT_ADDR=:8085 ./bin/go-claude-front$(GOEXE)

build: ## bin/ へビルドする
	go build -o bin/go-claude-front$(GOEXE) ./cmd/server

claude-check: ## Claude を1回だけ小さく呼び、つながるかと使用量を確かめる
	go run ./cmd/claude-check

# ターゲット行末尾の「## 説明」を拾って一覧にする。ターゲットを増やしてもここは書き換えない。
help: ## ターゲットの一覧を表示する
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
