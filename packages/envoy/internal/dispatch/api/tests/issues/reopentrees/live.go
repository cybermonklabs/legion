//go:build testhooks

package reopentrees

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequireLiveTreesAsRestored files one tree of each kind through issues' live API, with the
// requests Build makes and titles that begin with LivePrefix, and fails t unless each tree's issue
// rows and event rows equal those of the restored tree of the kind's first row (restored), but for
// the fields that differ by design between two trees filed at two times into two states of a
// project (treeRows). So a server, a clock or a setting under which the fixture action filed its
// trees otherwise than the run's server files them fails the case.
func RequireLiveTreesAsRestored(t *testing.T, issues testserver.RuleRig, restored Restored) {
	t.Helper()
	var problems []string
	issueRows, eventRows := 0, 0
	for _, tree := range Trees {
		row := Row{Tree: tree, Door: Doors[0], Writer: Writers[0]}
		counterpart, ok := restored[row.Label()]
		if !ok {
			t.Fatalf("no restored tree is the one of %s", row.Label())
		}
		live := Build(t, issues, LivePrefix+row.Label(), tree)
		want, err := treeRows(t.Context(), issues.Database, counterpart, row.Label())
		if err != nil {
			t.Fatalf("read the restored tree of %s: %v", row.Label(), err)
		}
		got, err := treeRows(t.Context(), issues.Database, live, LivePrefix+row.Label())
		if err != nil {
			t.Fatalf("read the live tree of %s: %v", row.Label(), err)
		}
		if diff := lineDiff(want, got); diff != "" {
			problems = append(problems, tree.Name+":\n"+diff)
		}
		for _, line := range want {
			if strings.HasPrefix(line, "issue ") {
				issueRows++
			} else {
				eventRows++
			}
		}
	}
	if len(problems) > 0 {
		t.Fatalf("a tree the live API filed differs from its restored counterpart:\n%s", strings.Join(problems, "\n"))
	}
	t.Logf("the live trees of the %d kinds hold the %d issue rows and %d event rows of their restored counterparts", len(Trees), issueRows, eventRows)
}

// The fields of a tree's rows that differ by design between two trees of one kind, filed by the
// same requests at two times into two states of their projects. Each other field is compared, with
// the tree's own issue keys named by their roles and its label left out (normalizer).
var (
	// An issue's number and key are the next its project hands out; its board rank follows the
	// project's other issues; its search vector and title lexemes index its title, which
	// LivePrefix lengthens.
	issueByDesign = []string{"number", "rank", "search", "title_lexemes"}
	// An event's id is its place among every event of the server; the rest is its delivery's
	// progress, which goes by the time since it was written.
	eventByDesign = []string{"id", "published_at", "attempt_count", "next_attempt_at", "published_destinations", "publish_error", "refused_destinations"}
	// An issue event's payload copies the issue's number and rank, and its rank revision, the
	// project's; forced, on issue.created, is the near-copy gate's answer, which reads the issues
	// the project held as the create went in.
	payloadByDesign = []string{"number", "rank", "rank_revision", "forced"}
)

// treeRows reads the issue rows and event rows of the tree of keys, titled from label, each a line
// of normalized JSON (normalizer), sorted: "issue <role> <row>" and "event <role> <seq> <row>".
func treeRows(ctx context.Context, database *store.Store, keys Keys, label string) ([]string, error) {
	roles := map[string]string{keys.Parent: "parent", keys.Child: "child"}
	if keys.Middle != "" {
		roles[keys.Middle] = "middle"
	}
	normalize := newNormalizer(roles, label)
	held := slices.Sorted(maps.Keys(roles))
	var lines []string
	issueRows, err := database.Pool.Query(ctx, `select key, to_jsonb(i)::text from issues i where key = any($1)`, held)
	if err != nil {
		return nil, err
	}
	for issueRows.Next() {
		var key, text string
		if err := issueRows.Scan(&key, &text); err != nil {
			issueRows.Close()
			return nil, err
		}
		row, err := normalize.row(text, issueByDesign, nil)
		if err != nil {
			issueRows.Close()
			return nil, fmt.Errorf("issue %s: %w", key, err)
		}
		lines = append(lines, "issue "+roles[key]+" "+row)
	}
	if err := issueRows.Err(); err != nil {
		return nil, err
	}
	if len(lines) != len(roles) {
		return nil, fmt.Errorf("%d of the tree's %d issues %v are on the server", len(lines), len(roles), held)
	}
	eventRows, err := database.Pool.Query(ctx, `select issue_key, seq, to_jsonb(e)::text from events e where issue_key = any($1)`, held)
	if err != nil {
		return nil, err
	}
	eventIssues := make(map[string]bool, len(held))
	for eventRows.Next() {
		var key, text string
		var seq int
		if err := eventRows.Scan(&key, &seq, &text); err != nil {
			eventRows.Close()
			return nil, err
		}
		row, err := normalize.row(text, eventByDesign, payloadByDesign)
		if err != nil {
			eventRows.Close()
			return nil, fmt.Errorf("event %d of %s: %w", seq, key, err)
		}
		lines = append(lines, fmt.Sprintf("event %s %06d %s", roles[key], seq, row))
		eventIssues[key] = true
	}
	if err := eventRows.Err(); err != nil {
		return nil, err
	}
	for _, key := range held {
		if !eventIssues[key] {
			return nil, fmt.Errorf("no event rows for the tree's %s issue %s", roles[key], key)
		}
	}
	slices.Sort(lines)
	return lines, nil
}

var (
	timeText = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}(:?\d{2})?)$`)
	uuidText = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// normalizer rewrites the text of a tree's rows so that two trees of one kind compare: each of the
// tree's issue keys becomes its role (<parent>, <middle>, <child>), its label <label>, a time
// <time> and a UUID <uuid>, in every string and object key at any depth.
type normalizer struct {
	roles map[string]string
	keys  *regexp.Regexp
	label string
}

func newNormalizer(roles map[string]string, label string) normalizer {
	keys := slices.SortedFunc(maps.Keys(roles), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	quoted := make([]string, len(keys))
	for index, key := range keys {
		quoted[index] = regexp.QuoteMeta(key)
	}
	return normalizer{roles: roles, keys: regexp.MustCompile(`\b(?:` + strings.Join(quoted, "|") + `)\b`), label: label}
}

// row is text, a row's to_jsonb, normalized, without the top-level fields of dropped or the
// top-level fields of its payload object of droppedPayload, encoded with sorted keys.
func (n normalizer) row(text string, dropped, droppedPayload []string) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var row map[string]any
	if err := decoder.Decode(&row); err != nil {
		return "", err
	}
	for _, field := range dropped {
		delete(row, field)
	}
	if payload, ok := row["payload"].(map[string]any); ok {
		for _, field := range droppedPayload {
			delete(payload, field)
		}
	}
	encoded, err := json.Marshal(n.value(row))
	return string(encoded), err
}

func (n normalizer) value(value any) any {
	switch typed := value.(type) {
	case string:
		return n.text(typed)
	case []any:
		for index, each := range typed {
			typed[index] = n.value(each)
		}
		return typed
	case map[string]any:
		rewritten := make(map[string]any, len(typed))
		for key, each := range typed {
			rewritten[n.text(key)] = n.value(each)
		}
		return rewritten
	default:
		return value
	}
}

func (n normalizer) text(text string) string {
	switch {
	case timeText.MatchString(text):
		return "<time>"
	case uuidText.MatchString(text):
		return "<uuid>"
	}
	text = strings.ReplaceAll(text, n.label, "<label>")
	return n.keys.ReplaceAllStringFunc(text, func(key string) string { return "<" + n.roles[key] + ">" })
}

// shownPerTree bounds the lines lineDiff prints.
const shownPerTree = 20

// lineDiff names each line of want that got lacks and each of got that want lacks, or nothing
// where they hold the same lines.
func lineDiff(want, got []string) string {
	onlyWant, onlyGot := multisetDifference(want, got)
	var shown []string
	for _, line := range onlyWant {
		shown = append(shown, "  restored, not filed live: "+line)
	}
	for _, line := range onlyGot {
		shown = append(shown, "  filed live, not restored: "+line)
	}
	if len(shown) > shownPerTree {
		shown = append(shown[:shownPerTree], fmt.Sprintf("  and %d more lines", len(shown)-shownPerTree))
	}
	return strings.Join(shown, "\n")
}
