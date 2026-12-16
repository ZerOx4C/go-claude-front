// Package markdown は文書の本文の Markdown を、画面にそのまま差し込める安全な HTML にする。
// 本文は Claude の出力や利用者の入力に由来するので、書かれた HTML は文字として出し、リンク先は種類を絞る。
package markdown

import (
	"bytes"
	"regexp"

	cjkfriendly "github.com/tats-u/goldmark-cjk-friendly/v2"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

// linkable はリンクにする URL。相対パスや # だけのものは、開くとアプリの画面から離れてしまうのでリンクにしない。
var linkable = regexp.MustCompile(`(?i)^(https?://|mailto:)`)

// cjkfriendly は、「**強調。**する」のように記号と日本語の文字が隣り合う強調も効くようにする。
// 本文は書かれたときの改行を見せてきたので、段落の中の改行も残す。
var converter = goldmark.New(
	goldmark.WithExtensions(extension.GFM, cjkfriendly.CJKFriendlyEmphasisAndStrikethrough),
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		renderer.WithNodeRenderers(util.Prioritized(safeRenderer{}, 100)),
	),
)

// ToHTML は Markdown の src を HTML にする。
func ToHTML(src string) (string, error) {
	var buf bytes.Buffer
	if err := converter.Convert([]byte(src), &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// safeRenderer は、goldmark の標準の描画のうち HTML とリンクと画像を置き換える。
type safeRenderer struct{}

func (safeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHTMLBlock, renderHTMLBlock)
	reg.Register(ast.KindRawHTML, renderRawHTML)
	reg.Register(ast.KindAutoLink, renderAutoLink)
	reg.Register(ast.KindLink, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		renderLink(w, n, n.(*ast.Link).Destination, entering)
		return ast.WalkContinue, nil
	})
	// 画像は読み込まず、画像へのリンクにする。本文を開いただけで外部に接続しないようにする。
	reg.Register(ast.KindImage, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		renderLink(w, n, n.(*ast.Image).Destination, entering)
		return ast.WalkContinue, nil
	})
}

// renderHTMLBlock は HTML のブロックを、書かれたままの文字として出す。
func renderHTMLBlock(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.HTMLBlock)
	text := n.Lines().Value(src)
	if n.HasClosure() {
		text = append(text, n.ClosureLine.Value(src)...)
	}
	w.WriteString(`<p class="raw-html">`)
	w.Write(util.EscapeHTML(bytes.TrimRight(text, "\n")))
	w.WriteString("</p>\n")
	return ast.WalkContinue, nil
}

// renderRawHTML は文中の HTML のタグを、書かれたままの文字として出す。
func renderRawHTML(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		w.Write(util.EscapeHTML(node.(*ast.RawHTML).Segments.Value(src)))
	}
	return ast.WalkSkipChildren, nil
}

// renderAutoLink は <URL> の形と、文中にそのまま書かれた URL をリンクにする。
func renderAutoLink(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.AutoLink)
	dest := util.URLEscape(n.URL(src), false)
	if n.AutoLinkType == ast.AutoLinkEmail && !linkable.Match(dest) {
		dest = append([]byte("mailto:"), dest...)
	}
	label := util.EscapeHTML(n.Label(src))
	if !linkable.Match(dest) || insideLink(n) {
		w.Write(label)
		return ast.WalkContinue, nil
	}
	openLink(w, dest)
	w.Write(label)
	w.WriteString("</a>")
	return ast.WalkContinue, nil
}

// renderLink は n の中身を dest へのリンクで囲む。リンクにしない URL なら、中身の後ろに URL を文字で添える。
func renderLink(w util.BufWriter, n ast.Node, dest []byte, entering bool) {
	if insideLink(n) {
		return
	}
	escaped := util.URLEscape(dest, true)
	switch ok := linkable.Match(escaped); {
	case ok && entering:
		openLink(w, escaped)
	case ok:
		w.WriteString("</a>")
	case !entering && len(dest) > 0:
		w.WriteString(" (")
		w.Write(util.EscapeHTML(dest))
		w.WriteString(")")
	}
}

// openLink は、アプリの画面を残して別のウィンドウで開くリンクを始める。
func openLink(w util.BufWriter, dest []byte) {
	w.WriteString(`<a href="`)
	w.Write(util.EscapeHTML(dest))
	w.WriteString(`" target="_blank" rel="noopener noreferrer">`)
}

// insideLink は、n がほかのリンクか画像の中にあれば true を返す。リンクは入れ子にできない。
func insideLink(n ast.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == ast.KindLink || p.Kind() == ast.KindImage {
			return true
		}
	}
	return false
}
