package markdown

import (
	"strings"
	"testing"
)

func TestToHTML(t *testing.T) {
	const attrs = ` target="_blank" rel="noopener noreferrer">`
	tests := []struct{ name, src, want string }{
		{"空", "", ""},
		{"見出し", "## 目的", "<h2>目的</h2>\n"},
		{"段落の中の改行", "一行目\n二行目", "<p>一行目<br>\n二行目</p>\n"},
		{"入れ子の箇条書き", "1. a\n   - b", "<ol>\n<li>a\n<ul>\n<li>b</li>\n</ul>\n</li>\n</ol>\n"},
		{"日本語と隣り合う強調", "これは**「強調」**です", "<p>これは<strong>「強調」</strong>です</p>\n"},
		{"取り消し線", "~~a~~", "<p><del>a</del></p>\n"},
		{"コード", "`<b>`", "<p><code>&lt;b&gt;</code></p>\n"},
		{"コードブロック", "```go\na < b\n```", "<pre><code class=\"language-go\">a &lt; b\n</code></pre>\n"},
		{"引用", "> a", "<blockquote>\n<p>a</p>\n</blockquote>\n"},
		{"リンク", "[a](https://example.com/?a=1&b=2)", `<p><a href="https://example.com/?a=1&amp;b=2"` + attrs + "a</a></p>\n"},
		{"文中の URL", "https://example.com/aを見る", `<p><a href="https://example.com/a"` + attrs + "https://example.com/a</a>を見る</p>\n"},
		{"メール", "<a@example.com>", `<p><a href="mailto:a@example.com"` + attrs + "a@example.com</a></p>\n"},
		{"相対パス", "[a](web/app.js)", "<p>a (web/app.js)</p>\n"},
		{"画像", "![a](https://example.com/a.png)", `<p><a href="https://example.com/a.png"` + attrs + "a</a></p>\n"},
		{"リンクの中の画像", "[![a](https://example.com/a.png)](https://example.com)", `<p><a href="https://example.com"` + attrs + "a</a></p>\n"},
		{"HTML のブロック", "<script>\nalert(1)\n</script>", "<p class=\"raw-html\">&lt;script&gt;\nalert(1)\n&lt;/script&gt;</p>\n"},
		{"文中の HTML", `a <img src=x onerror="alert(1)"> b`, "<p>a &lt;img src=x onerror=&quot;alert(1)&quot;&gt; b</p>\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ToHTML(tt.src)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestToHTMLTable(t *testing.T) {
	got, err := ToHTML("| a | b |\n|---|--:|\n| 1 | 2 |")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<table>", "<th>a</th>", "<td>1</td>"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not contain %q", got, want)
		}
	}
}

// 危険な URL は、どの書き方でもリンクにしない。
func TestToHTMLDangerousURL(t *testing.T) {
	for _, src := range []string{
		"[a](javascript:alert(1))",
		"[a](JavaScript:alert(1))",
		"[a](&#106;avascript:alert(1))",
		"[a](<java\tscript:alert(1)>)",
		"[a]( <\x01javascript:alert(1)>)",
		"[a][x]\n\n[x]: javascript:alert(1)",
		"<javascript:alert(1)>",
		"![a](javascript:alert(1))",
		"[a](data:text/html,<script>alert(1)</script>)",
		"[a](vbscript:x)",
		"[a](file:///c:/x)",
		"[a](//example.com)",
	} {
		got, err := ToHTML(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, ng := range []string{"<a", "<img", "<script", "href="} {
			if strings.Contains(got, ng) {
				t.Errorf("ToHTML(%q) = %q", src, got)
			}
		}
	}
}

// 属性の値から抜け出せないようにする。
func TestToHTMLAttributeEscape(t *testing.T) {
	for _, src := range []string{
		`[a](https://example.com/"onclick="alert(1))`,
		"[a](https://example.com/&quot;onclick=&quot;alert)",
		"```\"onclick=\"alert(1)\nx\n```",
	} {
		got, err := ToHTML(src)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, `"onclick`) {
			t.Errorf("ToHTML(%q) = %q", src, got)
		}
	}
}
