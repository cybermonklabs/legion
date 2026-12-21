// Package citarget holds the immutable Bazel observations a CI job reports to Dispatch, per test
// target, and the selector's snapshot of which targets it chose: the wire inputs of
// POST /api/v2/projects/{key}/ci-targets and .../ci-selections, and the checks both the writer
// (ci-report) and Dispatch make of them before either side keeps one. It never uses a CI job's
// conclusion as the outcome of a target or a case.
package citarget

import (
	"slices"
	"strings"
)

type ConfigurationID struct {
	ID string `json:"id"`
}
type ResultID struct {
	Label         string          `json:"label"`
	Configuration ConfigurationID `json:"configuration"`
	Run           int             `json:"run"`
	Shard         int             `json:"shard"`
	Attempt       int             `json:"attempt"`
}
type Case struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}
type Record struct {
	ID        ResultID `json:"id"`
	Status    string   `json:"status"`
	Execution string   `json:"execution"`
	Tags      []string `json:"tags"`
	Cases     []Case   `json:"cases"`
}

// Canonical is the record's one stored spelling: Bazel's main-repository label spelling
// normalized, and an absent tag or case list written as an empty one. Validation, derivation and
// the store's contradiction check all compare this spelling, so a canonical label and an absent
// list never read as a contradiction of an identical observation.
func (r Record) Canonical() Record {
	r.ID.Label = NormalizeLabel(r.ID.Label)
	if r.Tags == nil {
		r.Tags = []string{}
	}
	if r.Cases == nil {
		r.Cases = []Case{}
	}
	return r
}

// Summary is Bazel's completed TestSummary, not a job or reporter verdict.
// Total includes raw retry attempts; Runs and Shards describe the final grid.
type Summary struct {
	Label         string `json:"label"`
	Configuration string `json:"configuration"`
	Status        string `json:"status"`
	Runs          int    `json:"runs"`
	Shards        int    `json:"shards"`
	Total         int    `json:"total"`
}

// Canonical is the summary's one stored spelling, its label normalized as Record.Canonical's.
func (s Summary) Canonical() Summary {
	s.Label = NormalizeLabel(s.Label)
	return s
}

// IsFailureStatus classifies Bazel test statuses for both the CI report sender and
// Dispatch's reader. An oversized report must preserve the failures the reader can prove.
func IsFailureStatus(status string) bool {
	switch status {
	case "FAILED", "TIMEOUT", "REMOTE_FAILURE", "INCOMPLETE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING":
		return true
	}
	return false
}

// NormalizeLabel normalizes only Bazel's main-repository canonical spelling.
// In particular, @@rules_go+//x:y remains a different repository from //x:y.
func NormalizeLabel(label string) string {
	label = strings.TrimSpace(label)
	if strings.HasPrefix(label, "@@//") {
		return label[2:]
	}
	return label
}

// ValidLabel accepts one absolute, explicit target label, never a pattern.
func ValidLabel(label string) bool {
	label = NormalizeLabel(label)
	if strings.ContainsAny(label, " \t\r\n\\") {
		return false
	}
	if strings.HasPrefix(label, "@") {
		repository, rest, ok := strings.Cut(label, "//")
		if !ok || strings.Trim(repository, "@") == "" {
			return false
		}
		label = "//" + rest
	}
	if !strings.HasPrefix(label, "//") {
		return false
	}
	pkg, name, ok := strings.Cut(label[2:], ":")
	if !ok || name == "" || name == "all" || name == "*" || strings.ContainsAny(name, ":*") || strings.Contains(pkg, "...") {
		return false
	}
	for _, part := range strings.Split(pkg, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return !strings.Contains(name, "...")
}

// sameRecord is the one comparison of two observations of one immutable result identity, in
// their canonical spelling (Record.Canonical): validation and derivation both use it.
func sameRecord(a, b Record) bool {
	a, b = a.Canonical(), b.Canonical()
	return a.ID == b.ID && a.Status == b.Status && a.Execution == b.Execution &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Cases, b.Cases)
}
