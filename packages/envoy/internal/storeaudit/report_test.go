package storeaudit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type span time.Duration

func (s span) String() string { return time.Duration(s).Round(time.Millisecond).String() }

func (s span) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

type operation struct{ verb, store string }

func (o operation) String() string { return strings.TrimSpace(o.verb + " " + o.store) }

func (o operation) MarshalText() ([]byte, error) { return []byte(o.String()), nil }

func (o operation) makes() bool { return o.verb == "CREATE" || o.verb == "UPDATE" }

func (o operation) writes() bool {
	return o.makes() || o.verb == "DELETE" || o.verb == "RESTORE"
}

func streamOperation(subject string) (operation, bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.STREAM.")
	if !ok {
		return operation{}, false
	}
	if rest == "NAMES" || rest == "LIST" {
		return operation{verb: rest}, true
	}
	for _, verb := range []string{"INFO", "CREATE", "UPDATE", "DELETE", "PURGE", "RESTORE", "MSG.GET", "MSG.DELETE"} {
		if store, found := strings.CutPrefix(rest, verb+"."); found {
			return operation{verb: verb, store: store}, store != "" && !strings.ContainsAny(store, ".*> \t\r\n")
		}
	}
	return operation{}, false
}

const (
	sourceTrace       = "request trace"
	sourceAuditEvents = "audit events"
	sourceSubscriber  = "request subscriber"
	sourceViolations  = "permissions violations"
)

type write struct {
	Source    string    `json:"source"`
	Operation operation `json:"operation"`
	Evidence  string    `json:"evidence"`
}

type naming struct {
	Store        string `json:"store"`
	Lines        int    `json:"lines"`
	AfterServing int    `json:"lines_after_serving"`
}

type eventReport struct {
	Name   string `json:"name"`
	Steps  string `json:"steps"`
	Failed string `json:"failed,omitempty"`
	Judged bool   `json:"judged"`
}

type startReport struct {
	Began       time.Time      `json:"began"`
	Served      bool           `json:"served"`
	ServedAfter span           `json:"served_after"`
	ServedFor   span           `json:"served_for"`
	NamedFor    span           `json:"ran_on_after_first_naming"`
	KeptServing bool           `json:"served_at_the_end"`
	Unready     []string       `json:"unready,omitempty"`
	Exited      bool           `json:"exited_by_itself"`
	ExitCode    int            `json:"exit_code"`
	Named       []naming       `json:"named_missing"`
	Logged      map[string]int `json:"logged"`
	NotFound    []string       `json:"not_found_lines,omitempty"`
	Durables    []string       `json:"durables_on_the_hub"`
	Bound       []string       `json:"durables_bound"`
}

func (s startReport) naming(store string) naming {
	if i := slices.IndexFunc(s.Named, func(n naming) bool { return n.Store == store }); i >= 0 {
		return s.Named[i]
	}
	return naming{Store: store}
}

type report struct {
	Run           string            `json:"run"`
	Unnamed       []string          `json:"unnamed"`
	Failures      []string          `json:"failures"`
	Lacks         string            `json:"lacks,omitempty"`
	Counted       []string          `json:"stores_asked_for_and_held"`
	Unheld        []string          `json:"stores_asked_for_and_not_held"`
	Process       string            `json:"process"`
	ProgramSHA256 string            `json:"program_sha256"`
	Settings      map[string]string `json:"settings"`
	Hub           string            `json:"hub"`
	Grant         string            `json:"grant"`
	Window        span              `json:"window"`
	Held          []string          `json:"held"`
	Requests      []operation       `json:"requests"`
	Writes        []write           `json:"writes"`
	Events        []eventReport     `json:"events"`
	Starts        []startReport     `json:"starts"`
	Fill          []string          `json:"fill"`
	Problems      []string          `json:"problems"`
	Took          span              `json:"took"`

	user string
}

func (r *report) count() {
	for _, request := range r.Requests {
		switch store := request.store; {
		case store == "":
		case slices.Contains(r.Held, store):
			r.Counted = append(r.Counted, store)
		default:
			r.Unheld = append(r.Unheld, store)
		}
	}
	slices.Sort(r.Counted)
	slices.Sort(r.Unheld)
	r.Counted, r.Unheld = slices.Compact(r.Counted), slices.Compact(r.Unheld)
	r.Unnamed = []string{}
	for _, store := range r.Unheld {
		if !slices.ContainsFunc(r.Starts, func(start startReport) bool { return start.naming(store).Lines > 0 }) {
			r.Unnamed = append(r.Unnamed, store)
		}
	}
}

func (r *report) finish(t testing.TB, failures []string) {
	t.Helper()
	r.Failures = slices.Concat(r.Problems, failures)
	for _, failure := range r.Failures {
		t.Errorf("%s: %s", r.Run, failure)
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatalf("encode the report of %s: %v", r.Run, err)
	}
	t.Logf("report %s", raw)
	keepOutput(t, fileName(r.Run)+".storeaudit.json", append(raw, '\n'))
}

func fileName(run string) string {
	return strings.NewReplacer("/", "_", "=", "-", ",", "-").Replace(run)
}

func keepOutput(t testing.TB, name string, content []byte) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
		t.Errorf("keep %s: %v", name, err)
	}
}
