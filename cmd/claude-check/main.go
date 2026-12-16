// claude-check は、config.yaml の設定で Claude を1回だけ小さく呼び、つながるかと使用量を確かめる。
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/config"
)

func main() {
	log.SetFlags(0)
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	fmt.Println("リポジトリの置き場所:", cfg.WorkspaceDir)
	repos, err := filepath.Glob(filepath.Join(cfg.WorkspaceDir, "*", ".git"))
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range repos {
		fmt.Println("  -", filepath.Base(filepath.Dir(r)))
	}

	c, err := claude.New(cfg.Claude.Options())
	if err != nil {
		log.Fatal(err)
	}
	var out struct {
		Answer string `json:"answer"`
	}
	// どのフォルダで動かしても同じになるよう、作業フォルダは一時フォルダにする。
	res, err := c.Run(context.Background(), claude.Request{
		Label:  "check",
		Model:  cfg.Claude.Models.Naming,
		System: "接続の確認です。短く答えてください。",
		Prompt: "answer に ok と入れて返してください。",
		Schema: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`,
		Dir:    os.TempDir(),
	}, &out)
	if err != nil {
		log.Fatal(err)
	}
	u := res.Usage
	fmt.Printf("答え: %s(モデル %s、%.1f 秒)\n", out.Answer, cfg.Claude.Models.Naming, res.Duration.Seconds())
	fmt.Printf("トークン: 入力 %d、キャッシュ書き込み %d、キャッシュ読み出し %d、出力 %d(定価換算 $%.5f)\n",
		u.Input, u.CacheWrite, u.CacheRead, u.Output, res.SessionCostUSD)
	fmt.Println("記録:", cfg.Claude.UsageLog)
}
