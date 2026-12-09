package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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

// v1SameCounts are the numbers of the comparison's last line.
type v1SameCounts struct{ identical, refusals, reads, differences int }

var v1SameCountsLine = regexp.MustCompile(`: (\d+) identical bodies and (\d+) equal refusals of (\d+) reads, (\d+) differences\n`)

// TestTheV1SameComparisonNamesEachDifferentBody holds c-v1-same's comparison (loadgen
// issue-reads-v1same compare) to two captures of one template: equal bodies (the issue read's
// top-level referenced_by_count masked) and equal expected 400 refusals pass, counted:
// AS_OF_NOT_SERVED, or QUERY_KEY_UNKNOWN naming key=as_of for a decoded query.
// Each other answer fails, naming the one read it is about. Its negative control: one version's
// author changed between the two reads names each body that holds that version as different, the
// issue read's and its project's document list's, at the path of the author.
func TestTheV1SameComparisonNamesEachDifferentBody(t *testing.T) {
	const json1 = "application/json; charset=utf-8"
	versions := func(author string) string {
		return `"versions":[{"number":1,"authors":[{"kind":"session","id":"session-1"}]},{"number":2,"authors":[{"kind":"session","id":"` + author + `"}]}]`
	}
	issueBody := func(count int, author string, nested int) string {
		return `{"key":"PRJA-1","referenced_by_count":` + strconv.Itoa(count) +
			`,"artifacts":[{"id":"00000000-0000-4000-8000-000000000001","referenced_by_count":` + strconv.Itoa(nested) +
			`,` + versions(author) + `}],"children":[]}`
	}
	// The project's document list holds every document of the project, the issue's among them.
	listBody := func(author string) string {
		return `[{"id":"00000000-0000-4000-8000-000000000001","slug":"doc-1",` + versions(author) + `}]`
	}
	issue := v1SameRead{Key: "0000000000000001", Entry: "GET /api/v1/issues/{key}", Variant: "trees=0;as_of=none;form=plain", Target: "PRJA-1", Path: "/api/v1/issues/PRJA-1", Headers: []string{"credential: agent"}, Expect: "success"}
	row := v1SameRead{Key: "0000000000000002", Entry: "GET /api/v1/artifacts/{id}", Variant: "trees=1;as_of=cut;form=plain", Target: "doc-1", Path: "/api/v1/artifacts/00000000-0000-4000-8000-000000000001?as_of=2026-12-01T00:00:00.5Z", Headers: []string{"Dispatch-Trees: 1", "credential: agent"}, Expect: "success"}
	summary := v1SameRead{Key: "0000000000000003", Entry: "GET /api/v1/issues/{key}/summary", Variant: "trees=0;as_of=cut;form=plain", Target: "PRJA-1", Path: "/api/v1/issues/PRJA-1/summary?as_of=2026-12-01T00:00:00.5Z", Headers: []string{"credential: agent"}, Expect: "refusal"}
	list := v1SameRead{Key: "0000000000000004", Entry: "GET /api/v1/projects/{key}/artifacts", Variant: "trees=0;as_of=none;form=plain", Target: "PRJA", Path: "/api/v1/projects/PRJA/artifacts", Headers: []string{"credential: agent"}, Expect: "success"}
	mapRead := v1SameRead{Key: "0000000000000005", Entry: "GET /api/v1/issues/{key}/map", Variant: "trees=0;as_of=cut;form=plain", Target: "PRJA-1", Path: "/api/v1/issues/PRJA-1/map?as_of=2026-12-01T00:00:00.5Z", Headers: []string{"credential: agent"}, Expect: "query-refusal"}
	const notServed = `{"code":"AS_OF_NOT_SERVED","error":"as_of: GET /api/v1/issues/{key}/summary holds no history; it answers the present only"}`
	const undeclared = `{"code":"QUERY_KEY_UNKNOWN","error":"this route does not declare the query key \"as_of\"; it declares session","key":"as_of","declared":["session"]}`
	base := []v1SameFixture{
		{issue, 200, json1, issueBody(3, "session-2", 1)},
		{row, 200, json1, `{"id":"00000000-0000-4000-8000-000000000001","slug":"doc-1"}`},
		{summary, 400, json1, notServed},
		{list, 200, json1, listBody("session-2")},
		{mapRead, 400, json1, undeclared},
	}
	withHead := func(change func(reads []v1SameFixture) []v1SameFixture) []v1SameFixture {
		head := slices.Clone(base)
		head[0].body = issueBody(7, "session-2", 1)
		if change != nil {
			head = change(head)
		}
		return head
	}
	// both is the base and the head with the read at index answered alike on both sides.
	both := func(index, status int, contentType, body string) ([]v1SameFixture, []v1SameFixture) {
		answer := func(reads []v1SameFixture) []v1SameFixture {
			reads[index].status, reads[index].contentType, reads[index].body = status, contentType, body
			return reads
		}
		return answer(slices.Clone(base)), withHead(answer)
	}
	// difference is one read the comparison must name different, and what its line must name of
	// where the two differ, "" for nothing more than the read.
	type difference struct {
		read *v1SameRead
		at   string
	}
	type comparison struct {
		name string
		base []v1SameFixture
		head []v1SameFixture
		// differs is each read named different, in the order the comparison reads them, none for
		// a pass.
		differs []difference
		counts  v1SameCounts
	}
	failsBoth := func(name string, index, status int, contentType, body string, counts v1SameCounts) comparison {
		b, h := both(index, status, contentType, body)
		return comparison{name: name, base: b, head: h, differs: []difference{{read: &base[index].read}}, counts: counts}
	}
	successFails := v1SameCounts{identical: 2, refusals: 2, reads: 5, differences: 1}
	refusalFails := v1SameCounts{identical: 3, refusals: 1, reads: 5, differences: 1}
	for _, r := range []comparison{
		{name: "bodies the same but the top-level referenced_by_count, and equal refusals, pass", head: withHead(nil),
			counts: v1SameCounts{identical: 3, refusals: 2, reads: 5}},
		{name: "one version's author changed between the two reads names each body that holds it", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[0].body = issueBody(7, "session-3", 1)
			h[3].body = listBody("session-3")
			return h
		}), differs: []difference{{&issue, "$.artifacts[0].versions[1].authors[0].id"}, {&list, "$[0].versions[1].authors[0].id"}},
			counts: v1SameCounts{identical: 1, refusals: 2, reads: 5, differences: 2}},
		{name: "a referenced_by_count below the top level is compared", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[0].body = issueBody(7, "session-2", 2)
			return h
		}), differs: []difference{{&issue, "$.artifacts[0].referenced_by_count"}}, counts: successFails},
		failsBoth("a success expected and the same 404 on both sides fails", 1, 404, json1, `{"code":"NOT_FOUND","error":"not found"}`, successFails),
		failsBoth("a success expected and the same 403 OAUTH_SCOPE_REQUIRED on both sides fails", 1, 403, json1, `{"code":"OAUTH_SCOPE_REQUIRED","error":"this route needs the person scope"}`, successFails),
		failsBoth("a success expected and the planned refusal on both sides fails", 1, 400, json1, notServed, successFails),
		failsBoth("a success expected and the query refusal on both sides fails", 1, 400, json1, undeclared, successFails),
		{name: "a refusal expected and a 200 answered fails", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].status, h[2].body = 200, `{"summary":""}`
			return h
		}), differs: []difference{{read: &summary}}, counts: refusalFails},
		{name: "two refusals of different codes fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].body = `{"code":"INVALID_QUERY","error":"as_of: GET /api/v1/issues/{key}/summary holds no history; it answers the present only"}`
			return h
		}), differs: []difference{{read: &summary}}, counts: refusalFails},
		failsBoth("a refusal expected and the same 400 of another code on both sides fails", 2, 400, json1, `{"code":"INVALID_QUERY","error":"ids is required"}`, refusalFails),
		failsBoth("an as_of refusal expected and the query refusal on both sides fails", 2, 400, json1, undeclared, refusalFails),
		failsBoth("a refusal expected and the same 403 on both sides fails", 2, 403, json1, `{"code":"OAUTH_SCOPE_REQUIRED","error":"this route needs the person scope"}`, refusalFails),
		failsBoth("a refusal expected and the same 500 on both sides fails", 2, 500, json1, `{"code":"INTERNAL","error":"internal error"}`, refusalFails),
		failsBoth("a refusal expected and the same body that does not parse on both sides fails", 2, 400, "text/html", `<html>bad request</html>`, refusalFails),
		failsBoth("a refusal expected and the same empty body on both sides fails", 2, 400, "", ``, refusalFails),
		failsBoth("a refusal expected and the same empty code on both sides fails", 2, 400, json1, `{"code":"","error":""}`, refusalFails),
		failsBoth("a refusal expected and the same missing code on both sides fails", 2, 400, json1, `{"error":"bad request"}`, refusalFails),
		failsBoth("a refusal expected and the same malformed code on both sides fails", 2, 400, json1, `{"code":7,"error":"bad request"}`, refusalFails),
		{name: "two refusals whose bodies differ fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].body = `{"code":"AS_OF_NOT_SERVED","error":"as_of is not served here"}`
			return h
		}), differs: []difference{{&summary, "$.error"}}, counts: refusalFails},
		{name: "refusal bytes are compared even when the JSON values are equal", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].body = notServed + "\n"
			return h
		}), differs: []difference{{&summary, "byte"}}, counts: refusalFails},
		{name: "two refusals of two Content-Types fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[2].contentType = "text/plain"
			return h
		}), differs: []difference{{&summary, `"text/plain"`}}, counts: refusalFails},
		failsBoth("a query refusal expected and the same AS_OF_NOT_SERVED on both sides fails", 4, 400, json1, notServed, refusalFails),
		failsBoth("a query refusal expected and the same arbitrary code on both sides fails", 4, 400, json1, `{"code":"INVALID_QUERY","error":"bad query"}`, refusalFails),
		failsBoth("a query refusal expected and the same 200 on both sides fails", 4, 200, json1, undeclared, refusalFails),
		failsBoth("a query refusal expected and the same 403 on both sides fails", 4, 403, json1, undeclared, refusalFails),
		failsBoth("a query refusal expected and the same refusal of some_other_query on both sides fails", 4, 400, json1, `{"code":"QUERY_KEY_UNKNOWN","error":"undeclared key","key":"some_other_query"}`, refusalFails),
		failsBoth("a query refusal expected and the same missing key on both sides fails", 4, 400, json1, `{"code":"QUERY_KEY_UNKNOWN","error":"undeclared key"}`, refusalFails),
		{name: "the two refusal expectations must match", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[4].read.Expect = "refusal"
			return h
		}), differs: []difference{{&mapRead, "the two indexes name the key differently"}}, counts: refusalFails},
		{name: "a query refusal key must be as_of on each side", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[4].body = `{"code":"QUERY_KEY_UNKNOWN","error":"undeclared key","key":"some_other_query"}`
			return h
		}), differs: []difference{{&mapRead, "a refusal of query key"}}, counts: refusalFails},
		{name: "two query refusals whose bodies differ fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[4].body = `{"code":"QUERY_KEY_UNKNOWN","error":"as_of is undeclared","key":"as_of","declared":["session"]}`
			return h
		}), differs: []difference{{&mapRead, "$.error"}}, counts: refusalFails},
		{name: "query refusal bytes are compared even when the JSON values are equal", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[4].body = undeclared + "\n"
			return h
		}), differs: []difference{{&mapRead, "byte"}}, counts: refusalFails},
		{name: "two query refusals of two Content-Types fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[4].contentType = "text/plain"
			return h
		}), differs: []difference{{&mapRead, `"text/plain"`}}, counts: refusalFails},
		{name: "two Content-Types of a success fail", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			h[1].contentType = "text/plain"
			return h
		}), differs: []difference{{&row, `"text/plain"`}}, counts: successFails},
		{name: "a read missing from one side fails", head: withHead(func(h []v1SameFixture) []v1SameFixture {
			return []v1SameFixture{h[0], h[1], h[3], h[4]}
		}), differs: []difference{{read: &summary}}, counts: v1SameCounts{identical: 3, refusals: 1, reads: 4, differences: 1}},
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
			printed := out.String()
			if len(r.differs) == 0 && err != nil {
				t.Fatalf("the comparison exits %v, want a pass:\n%s", err, printed)
			}
			if len(r.differs) != 0 && err == nil {
				t.Fatalf("the comparison passes, want it to name %s:\n%s", r.differs[0].read.Key, printed)
			}
			m := v1SameCountsLine.FindStringSubmatch(printed)
			if m == nil {
				t.Fatalf("the comparison prints no line of counts:\n%s", printed)
			}
			got := v1SameCounts{}
			for i, n := range []*int{&got.identical, &got.refusals, &got.reads, &got.differences} {
				*n, _ = strconv.Atoi(m[i+1])
			}
			if got != r.counts {
				t.Errorf("the comparison counts %+v, want %+v:\n%s", got, r.counts, printed)
			}
			var different []string
			for _, line := range strings.Split(printed, "\n") {
				if strings.HasPrefix(line, "DIFFERENT ") {
					different = append(different, line)
				}
			}
			if len(different) != len(r.differs) {
				t.Fatalf("the comparison names %q, want %d lines", different, len(r.differs))
			}
			for i, d := range r.differs {
				if want := "DIFFERENT " + d.read.Key + " " + d.read.Entry + " " + d.read.Variant + " " + d.read.Target + ": "; !strings.HasPrefix(different[i], want) {
					t.Errorf("the comparison names %q, want a line of %q", different[i], want)
				}
				if d.at != "" && !strings.Contains(different[i], d.at) {
					t.Errorf("the comparison names %q, want it to name %s", different[i], d.at)
				}
			}
		})
	}
	t.Run("unknown expectation values are rejected", func(t *testing.T) {
		for _, expect := range []string{"", "matching-error", "query-refusall"} {
			head := withHead(nil)
			head[4].read.Expect = expect
			baseDir := writeV1SameSide(t, "base-commit", base)
			headDir := writeV1SameSide(t, "head-commit", head)
			var out strings.Builder
			err := issueReadsV1Same([]string{"compare", "-base", baseDir, "-head", headDir}, &out)
			if err == nil {
				t.Errorf("expect=%q: the comparison passes, want it to refuse the capture", expect)
			}
			if printed := out.String(); v1SameCountsLine.MatchString(printed) {
				t.Errorf("expect=%q: the comparison prints its counts, want no comparison of a capture it refuses:\n%s", expect, printed)
			}
		}
	})
	t.Run("only the top-level number is masked", func(t *testing.T) {
		got := string(maskTopLevelNumber([]byte(`{"a":{"referenced_by_count":5},"referenced_by_count": 12,"b":"referenced_by_count"}`), "referenced_by_count"))
		if want := `{"a":{"referenced_by_count":5},"referenced_by_count": 0,"b":"referenced_by_count"}`; got != want {
			t.Errorf("masked %s, want %s", got, want)
		}
	})
}
