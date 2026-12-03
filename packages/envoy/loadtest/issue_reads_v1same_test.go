package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// v1SameFixture is one read of a capture directory: its index line and its answer.
type v1SameFixture struct {
	read        v1SameRead
	status      int
	contentType string
	body        string
}

// writeV1SameSide writes a capture directory in the layout the Job's curl capture writes.
func writeV1SameSide(t *testing.T, commit string, reads []v1SameFixture) string {
	t.Helper()
	dir := t.TempDir()
	if err := writeJSONOut(filepath.Join(dir, "build.json"), map[string]string{"dispatch_commit": commit}, false); err != nil {
		t.Fatal(err)
	}
	var index strings.Builder
	for _, r := range reads {
		line, err := json.Marshal(r.read)
		if err != nil {
			t.Fatal(err)
		}
		index.Write(append(line, '\n'))
		if err := os.WriteFile(filepath.Join(dir, r.read.Key+".status"), []byte(strconv.Itoa(r.status)+"\n"+r.contentType+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, r.read.Key+".body"), []byte(r.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "index.jsonl"), []byte(index.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestTheV1SameComparisonNamesEachDifferentBody holds c-v1-same's comparison (loadgen
// issue-reads-v1same compare) to two captures of one template: the v1 issue read's bodies that
// differ only in their top-level referenced_by_count, equal bodies of another entry, and two
// equal refusals at a cut of a route that refuses one pass, counted. Its negative control: one
// version's author changed between the two reads names that body as different, at the path of
// the author. And each of these fails, named: a referenced_by_count that is not the top-level
// member; a success expected and a 404 answered on both sides, which two equal refusals cannot
// pass; a refusal expected and a 200 answered; two refusals of different codes; two
// Content-Types; and a read missing from one side.
func TestTheV1SameComparisonNamesEachDifferentBody(t *testing.T) {
	const json1 = "application/json; charset=utf-8"
	issueBody := func(count int, author string, nested int) string {
		return `{"key":"PRJA-1","referenced_by_count":` + strconv.Itoa(count) +
			`,"artifacts":[{"id":"00000000-0000-4000-8000-000000000001","referenced_by_count":` + strconv.Itoa(nested) +
			`,"versions":[{"number":1,"authors":[{"kind":"session","id":"session-1"}]},{"number":2,"authors":[{"kind":"session","id":"` + author + `"}]}]}],"children":[]}`
	}
	issue := v1SameRead{Key: "0000000000000001", Entry: "GET /api/v1/issues/{key}", Variant: "trees=0;as_of=none;form=plain", Target: "PRJA-1", Path: "/api/v1/issues/PRJA-1", Headers: []string{"credential: agent"}, Expect: "success"}
	row := v1SameRead{Key: "0000000000000002", Entry: "GET /api/v1/artifacts/{id}", Variant: "trees=1;as_of=cut;form=plain", Target: "doc-1", Path: "/api/v1/artifacts/00000000-0000-4000-8000-000000000001?as_of=2026-12-01T00:00:00.5Z", Headers: []string{"Dispatch-Trees: 1", "credential: agent"}, Expect: "success"}
	summary := v1SameRead{Key: "0000000000000003", Entry: "GET /api/v1/issues/{key}/summary", Variant: "trees=0;as_of=cut;form=plain", Target: "PRJA-1", Path: "/api/v1/issues/PRJA-1/summary?as_of=2026-12-01T00:00:00.5Z", Headers: []string{"credential: agent"}, Expect: "refusal"}
	base := []v1SameFixture{
		{issue, 200, json1, issueBody(3, "session-2", 1)},
		{row, 200, json1, `{"id":"00000000-0000-4000-8000-000000000001","slug":"doc-1"}`},
		{summary, 400, json1, `{"code":"AS_OF_NOT_SERVED","error":"this route answers the present only"}`},
	}
	withHead := func(change func(reads []v1SameFixture) []v1SameFixture) []v1SameFixture {
		head := slices.Clone(base)
		head[0].body = issueBody(7, "session-2", 1)
		if change != nil {
			head = change(head)
		}
		return head
	}
	for _, r := range []struct {
		name string
		base []v1SameFixture
		head []v1SameFixture
		// want is the difference's text after its key, entry, variant and target; "" for a pass.
		want string
	}{
		{name: "bodies the same but the top-level referenced_by_count, and equal refusals, pass", head: withHead(nil)},
		{name: "one version's author changed between the two reads names that body", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[0].body = issueBody(7, "session-3", 1)
			return h
		}), want: "0000000000000001 GET /api/v1/issues/{key} trees=0;as_of=none;form=plain PRJA-1: the bodies differ at $.artifacts[0].versions[1].authors[0].id"},
		{name: "a referenced_by_count below the top level is compared", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[0].body = issueBody(7, "session-2", 2)
			return h
		}), want: "0000000000000001 GET /api/v1/issues/{key} trees=0;as_of=none;form=plain PRJA-1: the bodies differ at $.artifacts[0].referenced_by_count"},
		{name: "a success expected and a 404 on both sides fails", base: func() []v1SameFixture {
			b := slices.Clone(base)
			b[1].status, b[1].body = 404, `{"code":"NOT_FOUND"}`
			return b
		}(), head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[1].status, h[1].body = 404, `{"code":"NOT_FOUND"}`
			return h
		}), want: "0000000000000002 GET /api/v1/artifacts/{id} trees=1;as_of=cut;form=plain doc-1: a success expected, and the base answered 404, the head 404"},
		{name: "a refusal expected and a 200 answered fails", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].status, h[2].body = 200, `{"summary":""}`
			return h
		}), want: "0000000000000003 GET /api/v1/issues/{key}/summary trees=0;as_of=cut;form=plain PRJA-1: a refusal expected, and the base answered 400, the head 200"},
		{name: "two refusals of different codes fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].body = `{"code":"INVALID_QUERY"}`
			return h
		}), want: "0000000000000003 GET /api/v1/issues/{key}/summary trees=0;as_of=cut;form=plain PRJA-1: the refusals differ: the base 400 AS_OF_NOT_SERVED, the head 400 INVALID_QUERY"},
		{name: "two Content-Types fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[1].contentType = "text/plain"
			return h
		}), want: `0000000000000002 GET /api/v1/artifacts/{id} trees=1;as_of=cut;form=plain doc-1: Content-Type: the base "application/json; charset=utf-8", the head "text/plain"`},
		{name: "a read missing from one side fails", head: withHead(func(h []v1SameFixture) []v1SameFixture { return h[:2] }),
			want: "0000000000000003 GET /api/v1/issues/{key}/summary trees=0;as_of=cut;form=plain PRJA-1: read at the base and not at the head"},
	} {
		t.Run(r.name, func(t *testing.T) {
			b := r.base
			if b == nil {
				b = base
			}
			baseDir := writeV1SameSide(t, "base-commit", b)
			headDir := writeV1SameSide(t, "head-commit", r.head)
			var out strings.Builder
			err := issueReadsV1Same([]string{"compare", "-base", baseDir, "-head", headDir}, &out)
			if r.want == "" {
				if err != nil {
					t.Fatalf("the comparison exits %v, want a pass:\n%s", err, out.String())
				}
				if !strings.Contains(out.String(), "2 identical bodies and 1 equal refusals of 3 reads, 0 differences") {
					t.Errorf("the comparison prints %q, want 2 identical bodies and 1 equal refusal counted", out.String())
				}
				return
			}
			if err == nil {
				t.Fatalf("the comparison passes, want it to name %q:\n%s", r.want, out.String())
			}
			if !strings.Contains(out.String(), "DIFFERENT "+r.want+"\n") {
				t.Errorf("the comparison prints:\n%s\nwant the line DIFFERENT %s", out.String(), r.want)
			}
		})
	}
	t.Run("only the top-level number is masked", func(t *testing.T) {
		got := string(maskTopLevelNumber([]byte(`{"a":{"referenced_by_count":5},"referenced_by_count": 12,"b":"referenced_by_count"}`), "referenced_by_count"))
		if want := `{"a":{"referenced_by_count":5},"referenced_by_count": 0,"b":"referenced_by_count"}`; got != want {
			t.Errorf("masked %s, want %s", got, want)
		}
	})
}
