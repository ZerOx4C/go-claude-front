package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
)

// LabelTokens は、1つの処理(Request の Label)で使ったトークンの合計。
type LabelTokens struct {
	Label  string `json:"label"`
	Tokens int    `json:"tokens"`
}

// labelOrder は処理を並べる順。ここに無い処理は、後ろに名前の順で並べる。
var labelOrder = []string{"naming", "tasking", "implement", "verify"}

// TokensByLabel は、使用量の記録 path のうち文書 doc の行を、処理ごとに合計して返す。
// トークンは入力・キャッシュの書き込みと読み込み・出力の合計。doc の無い行と読めない行は数えない。
// 記録が無ければ空を返す。
func TokensByLabel(path, doc string) ([]LabelTokens, error) {
	if path == "" || doc == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sums := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var e struct {
			Label string `json:"label"`
			Doc   string `json:"doc"`
			Usage
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Doc != doc {
			continue
		}
		if n := e.Input + e.CacheWrite + e.CacheRead + e.Output; n > 0 {
			sums[e.Label] += n
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	out := make([]LabelTokens, 0, len(sums))
	for label, n := range sums {
		out = append(out, LabelTokens{Label: label, Tokens: n})
	}
	rank := func(label string) int {
		if i := slices.Index(labelOrder, label); i >= 0 {
			return i
		}
		return len(labelOrder)
	}
	slices.SortFunc(out, func(a, b LabelTokens) int {
		if d := rank(a.Label) - rank(b.Label); d != 0 {
			return d
		}
		if a.Label < b.Label {
			return -1
		}
		if a.Label > b.Label {
			return 1
		}
		return 0
	})
	return out, nil
}
