// Package gitwork は、タスクごとの作業フォルダ(git worktree)を用意し、main への取り込みまでを git コマンドで行う。
package gitwork

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"go-claude-front/internal/hidden"
)

// ErrMainMoved は、取り込もうとしたコミットに main の最新のコミットが入っていないときのエラー。
var ErrMainMoved = errors.New("main が進んでいます")

// ConflictError は rebase で衝突したときのエラー。rebase は取りやめてある。
type ConflictError struct{ Files []string }

func (e ConflictError) Error() string {
	return "rebase で衝突しました: " + strings.Join(e.Files, " ")
}

// Tree はタスク1件の作業フォルダ。ブランチ Branch を Main から作って使う。
type Tree struct {
	// Repo は対象リポジトリのフォルダ。
	Repo string
	// Dir は作業フォルダの絶対パス。
	Dir string
	// Branch は作業用のブランチの名前。
	Branch string
	// Main は取り込む先のブランチの名前。
	Main string
}

// New は Tree を返す。作業フォルダはまだ作らない。
// 取り込む先は origin の既定のブランチと同じ名前のもの。分からなければ main、それも無ければ master にする。
func New(ctx context.Context, repo, dir, branch string) (Tree, error) {
	candidates := []string{"main", "master"}
	if ref, err := git(ctx, repo, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		candidates = append([]string{strings.TrimPrefix(ref, "origin/")}, candidates...)
	}
	for _, c := range candidates {
		if exists(ctx, repo, c) {
			return Tree{Repo: repo, Dir: dir, Branch: branch, Main: c}, nil
		}
	}
	return Tree{}, fmt.Errorf("%s に main ブランチがありません", filepath.Base(repo))
}

// Open は作業フォルダを用意する。前に作ったものやブランチが残っていれば、それを使う。
func (t Tree) Open(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(t.Dir, ".git")); err == nil {
		return t.checkBranch(ctx)
	}
	if err := os.MkdirAll(filepath.Dir(t.Dir), 0o755); err != nil {
		return err
	}
	// フォルダだけが手で消されていると、git にはまだ使用中に見える。
	if _, err := git(ctx, t.Repo, "worktree", "prune"); err != nil {
		return err
	}
	args := []string{"worktree", "add", "-b", t.Branch, t.Dir, t.Main}
	if exists(ctx, t.Repo, t.Branch) {
		args = []string{"worktree", "add", t.Dir, t.Branch}
	}
	_, err := git(ctx, t.Repo, args...)
	return err
}

func (t Tree) checkBranch(ctx context.Context) error {
	b, err := git(ctx, t.Dir, "symbolic-ref", "--short", "HEAD")
	if err != nil || b != t.Branch {
		return fmt.Errorf("作業フォルダのブランチが %s ではなくなっています: %s", t.Branch, t.Dir)
	}
	return nil
}

// Head は作業フォルダの最新のコミットを返す。ブランチが切り替わっていればエラーにする。
func (t Tree) Head(ctx context.Context) (string, error) {
	if err := t.checkBranch(ctx); err != nil {
		return "", err
	}
	return git(ctx, t.Dir, "rev-parse", "HEAD")
}

// Uncommitted はコミットしていない変更と、無視の対象でない新しいファイルの一覧を返す。無ければ空文字を返す。
func (t Tree) Uncommitted(ctx context.Context) (string, error) {
	return git(ctx, t.Dir, "status", "--short")
}

// Reset は作業フォルダをコミット commit の状態に戻す。無視しているファイル(取得した依存など)は残す。
func (t Tree) Reset(ctx context.Context, commit string) error {
	if err := t.checkBranch(ctx); err != nil {
		return err
	}
	if _, err := git(ctx, t.Dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := git(ctx, t.Dir, "clean", "-fd")
	return err
}

// Rebase は作業用のブランチを main の最新のコミットの上に移す。すでに上にあれば何もしない。
// 衝突したら取りやめて ConflictError を返す。
func (t Tree) Rebase(ctx context.Context) error {
	if t.isAncestor(ctx, t.Main, t.Branch) {
		return nil
	}
	_, err := git(ctx, t.Dir, "rebase", t.Main)
	if err == nil {
		return nil
	}
	// ここで終了することになっても、rebase の途中のまま残さない。
	ctx = context.WithoutCancel(ctx)
	files, _ := git(ctx, t.Dir, "diff", "--name-only", "--diff-filter=U")
	git(ctx, t.Dir, "rebase", "--abort")
	if files == "" {
		return err
	}
	return ConflictError{Files: strings.Split(files, "\n")}
}

// Merge は main をコミット commit まで進める。commit は作業用のブランチの先頭でなければならない。
// commit に main の最新のコミットが入っていなければ ErrMainMoved を返す。push はしない。
func (t Tree) Merge(ctx context.Context, commit string) error {
	if !t.isAncestor(ctx, t.Main, commit) {
		return ErrMainMoved
	}
	head, _ := git(ctx, t.Repo, "symbolic-ref", "--short", "HEAD")
	var err error
	if head == t.Main {
		// 元のフォルダで main を開いているので、ファイルも一緒に進める。
		// 書きかけの変更とぶつかるときは、git が何も変えずに断る。
		_, err = git(ctx, t.Repo, "merge", "--ff-only", commit)
	} else {
		_, err = git(ctx, t.Repo, "fetch", ".", t.Branch+":"+t.Main)
	}
	if err != nil {
		return fmt.Errorf("%s の %s に取り込めませんでした: %w", filepath.Base(t.Repo), t.Main, err)
	}
	return nil
}

// Merged はコミット commit が main に入っていれば true を返す。
func (t Tree) Merged(ctx context.Context, commit string) bool {
	return commit != "" && t.isAncestor(ctx, commit, t.Main)
}

// Remove は作業フォルダを消す。作業用のブランチは、main に取り込み済みのときだけ消す。
func (t Tree) Remove(ctx context.Context) error {
	if _, err := os.Stat(t.Dir); err == nil {
		if _, err := git(ctx, t.Repo, "worktree", "remove", "--force", t.Dir); err != nil {
			return err
		}
	}
	if !exists(ctx, t.Repo, t.Branch) || !t.isAncestor(ctx, t.Branch, t.Main) {
		return nil
	}
	_, err := git(ctx, t.Repo, "branch", "-D", t.Branch)
	return err
}

func (t Tree) isAncestor(ctx context.Context, a, b string) bool {
	_, err := git(ctx, t.Repo, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

func exists(ctx context.Context, repo, branch string) bool {
	_, err := git(ctx, repo, "rev-parse", "-q", "--verify", "refs/heads/"+branch)
	return err == nil
}

// git は dir で git を動かし、標準出力を末尾の空白を除いて返す。
// ctx が終わっていれば始めない。始めた git は、リポジトリを書きかけのまま残さないよう、ctx が終わっても最後まで動かす。
func git(ctx context.Context, dir string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotepath=false", "-c", "core.longpaths=true"}, args...)...)
	// 入力を待って止まらないようにする。
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true")
	hidden.Console(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\r\n "), nil
}
