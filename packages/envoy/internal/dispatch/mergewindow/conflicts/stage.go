package conflicts

import "net/http"

type StageMember struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Below  string `json:"below"`
}

type StageRequest struct {
	Repo      string        `json:"repo"`
	Token     string        `json:"token"`
	Base      string        `json:"base"`
	Members   []StageMember `json:"members"`
	Push      bool          `json:"push"`
	Ref       string        `json:"ref"`
	ExpectSHA string        `json:"expect_sha"`
}

type StageConflict struct {
	Number    int      `json:"number"`
	Files     []string `json:"files"`
	FileCount int      `json:"file_count"`
}

type StageAnswer struct {
	Commits  []string       `json:"commits"`
	SHA      string         `json:"sha"`
	Tree     string         `json:"tree"`
	Conflict *StageConflict `json:"conflict"`
	Changed  bool           `json:"staging_changed"`
	Pushed   bool           `json:"pushed"`
	Method   int            `json:"method"`
}

type DeleteRefsRequest struct {
	Repo  string   `json:"repo"`
	Token string   `json:"token"`
	Refs  []string `json:"refs"`
}

func (h *handler) stage(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "staging is not built", http.StatusNotImplemented)
}

func (h *handler) deleteStagingRefs(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "staging ref deletion is not built", http.StatusNotImplemented)
}
