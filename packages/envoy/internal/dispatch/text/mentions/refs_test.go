package mentions

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// Mentions' half of the shared text table: every row, the grammar rows included, cites what its
// row lists, read with a resolver built from the row's `issues`, `questions` and `items` - the
// issue keys that exist, the question map of the row's document, and the items and blocks a short
// id can name. A row that writes no bare key, no `#id` and no short id cites what text.Extract cites,
// so the two readers agree on every row. A key and a `#id` carry the code fact as an address
// does, so the `inCode` column holds for this reader too.
func TestMentionsMatchesTheSharedTextTable(t *testing.T) {
	raw, err := os.ReadFile("../testdata/dispatch-text-references.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		Body      string            `json:"body"`
		Origin    string            `json:"origin"`
		Refs      []string          `json:"refs"`
		InCode    []string          `json:"inCode"`
		Grammar   bool              `json:"grammar"`
		Issues    []string          `json:"issues"`
		Questions map[string]string `json:"questions"`
		Items     map[string]string `json:"items"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared text table is empty")
	}

	for _, row := range rows {
		t.Run(row.Body, func(t *testing.T) {
			server := row.Origin
			if server == "" {
				server = "https://dispatch.test"
			}
			resolver := mapResolver{issues: map[string]bool{}, questions: map[string]text.Ref{}}
			for _, key := range row.Issues {
				resolver.issues[key] = true
			}
			for id, written := range row.Questions {
				ref, ok := text.ParseRef(written, text.NewOrigins(server))
				if !ok {
					t.Fatalf("question %s names %s, which is no reference", id, written)
				}
				resolver.questions[id] = ref
			}
			for id := range row.Items {
				resolver.items = append(resolver.items, id)
			}
			want := []text.Ref{}
			for _, ref := range row.Refs {
				parsed := text.Extract(ref, text.NewOrigins(server))
				if len(parsed) != 1 || parsed[0].Kind == "url" {
					t.Fatalf("%s is not a reference: %#v", ref, parsed)
				}
				want = append(want, parsed[0])
			}
			located, err := Mentions(row.Body, text.NewOrigins(server), resolver)
			if err != nil {
				t.Fatalf("Mentions() error: %v", err)
			}
			got := []text.Ref{}
			for _, ref := range text.Refs(located) {
				if ref.Kind != "url" && !slices.Contains(got, ref) {
					got = append(got, ref)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Mentions() cites %#v; want %#v", got, want)
			}
			if code, wantCode := inCodeRefs(located), tableRefs(t, row.InCode, server); !reflect.DeepEqual(code, wantCode) {
				t.Errorf("Mentions() reads %#v in code; want %#v", code, wantCode)
			}
		})
	}
}

// tableRefs is each reference a row of the shared table writes, parsed as text.Extract reads that
// address on its own.
func tableRefs(t *testing.T, written []string, server string) []text.Ref {
	t.Helper()
	refs := []text.Ref{}
	for _, ref := range written {
		parsed := text.Extract(ref, text.NewOrigins(server))
		if len(parsed) != 1 || parsed[0].Kind == "url" {
			t.Fatalf("%s is not a reference: %#v", ref, parsed)
		}
		refs = append(refs, parsed[0])
	}
	return refs
}

// inCodeRefs is the distinct references of located that a code context holds, in the order they
// are first read. A reference written both inside code and outside it is not one of them: the
// party set keeps a party named anywhere outside code (api.commentPartiesOf), so the row's
// column names only what nothing outside code names.
func inCodeRefs(located []text.Located) []text.Ref {
	refs := []text.Ref{}
	outside := []text.Ref{}
	for _, item := range located {
		if item.Kind == "url" {
			continue
		}
		if !item.InCode {
			outside = append(outside, item.Ref)
			continue
		}
		if !slices.Contains(refs, item.Ref) {
			refs = append(refs, item.Ref)
		}
	}
	return slices.DeleteFunc(refs, func(ref text.Ref) bool { return slices.Contains(outside, ref) })
}
