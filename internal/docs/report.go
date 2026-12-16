package docs

// 作業の記録の Role の値。
const (
	RoleImplement = "implement"
	RoleVerify    = "verify"
)

// Report はタスクの作業の記録1件。実装か検証が1回終わるたびに足す。
type Report struct {
	// Role は RoleImplement か RoleVerify。
	Role string `yaml:"role" json:"role"`
	// Passed は検証に合格したら true。実装の記録では使わない。
	Passed bool `yaml:"passed,omitempty" json:"passed"`
	// Text は報告の内容。
	Text string `yaml:"text" json:"text"`
}

const (
	// reportsMarker は作業の記録の欄の始まりの行。ほかの欄の後ろに置く。
	reportsMarker = "<!-- go-claude-front:reports -->"
	reportsHeader = "## 作業の記録\n\n実装と検証の報告。go-claude-front が書き換えるので、手で直さない。\n"
)

// AddReport はタスクに作業の記録を足す。
func (s *Store) AddReport(id string, r Report) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	raw.reports = append(raw.reports, r)
	return s.write(id, raw)
}

// SetCheckpoint はタスクの作業をどこまで終えたかを記録する。空なら checkpoint の行を消す。
func (s *Store) SetCheckpoint(id, checkpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	raw.setField(Field{Key: "checkpoint", Value: checkpoint})
	return s.write(id, raw)
}
