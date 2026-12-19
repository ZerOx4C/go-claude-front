package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
)

// LabelUsage は、1つの処理(Request の Label)で使ったトークンと費用の合計。
type LabelUsage struct {
	Label  string `json:"label"`
	Tokens int    `json:"tokens"`
	// Cost は定価で換算した費用(米ドル)。会話を続けた呼び出しは、その呼び出しの分だけを数える。
	Cost float64 `json:"cost"`
}

// labelOrder は処理を並べる順。ここに無い処理は、後ろに名前の順で並べる。
var labelOrder = []string{"naming", "tasking", "implement", "verify"}

// UsageByLabel は、使用量の記録 path のうち文書 doc の行を、処理ごとに合計して返す。
// トークンは入力・キャッシュの書き込みと読み込み・出力の合計。
// 費用は session_cost_usd で、会話を続けた行はそれまでの会話の分を含むため、同じ会話の前の行の値を引く。
// doc の無い行と読めない行は数えない。記録が無ければ空を返す。
func UsageByLabel(path, doc string) ([]LabelUsage, error) {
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
	sums := map[string]*LabelUsage{}
	// last は会話ごとの、最後に記録した session_cost_usd。会話は文書をまたがないが、行の順に追うため全行で数える。
	last := map[string]float64{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var e struct {
			Label   string  `json:"label"`
			Doc     string  `json:"doc"`
			Session string  `json:"session"`
			Resumed bool    `json:"resumed"`
			Cost    float64 `json:"session_cost_usd"`
			Usage
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		cost := e.Cost
		if prev, ok := last[e.Session]; ok && e.Resumed && cost >= prev {
			cost -= prev
		}
		if e.Session != "" && e.Cost > 0 {
			last[e.Session] = e.Cost
		}
		if e.Doc != doc {
			continue
		}
		n := e.Input + e.CacheWrite + e.CacheRead + e.Output
		if n <= 0 && cost <= 0 {
			continue
		}
		s := sums[e.Label]
		if s == nil {
			s = &LabelUsage{Label: e.Label}
			sums[e.Label] = s
		}
		s.Tokens += n
		s.Cost += cost
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	out := make([]LabelUsage, 0, len(sums))
	for _, s := range sums {
		out = append(out, *s)
	}
	rank := func(label string) int {
		if i := slices.Index(labelOrder, label); i >= 0 {
			return i
		}
		return len(labelOrder)
	}
	slices.SortFunc(out, func(a, b LabelUsage) int {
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
