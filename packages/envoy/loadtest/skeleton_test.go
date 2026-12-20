package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
)

// fixtureAnswer is one answer of skeleton-production.json or skeleton-stack.json: its status,
// its Content-Type, its Content-Disposition where it is a download, and its body or, for a
// download whose bytes no row reads (a PDF's), its byte length.
type fixtureAnswer struct {
	Status      int             `json:"status"`
	ContentType string          `json:"content_type"`
	Disposition string          `json:"content_disposition,omitempty"`
	Body        json.RawMessage `json:"body,omitempty"`
	Length      int             `json:"length,omitempty"`
}

func (a fixtureAnswer) bytes() []byte {
	if a.Body == nil {
		return bytes.Repeat([]byte{0x25}, a.Length)
	}
	return a.Body
}

// header is the answer's Content-Type and, where it has one, its Content-Disposition.
func (a fixtureAnswer) header() http.Header {
	h := http.Header{"Content-Type": {a.ContentType}}
	if a.Disposition != "" {
		h.Set("Content-Disposition", a.Disposition)
	}
	return h
}

func readFixtureAnswers(t *testing.T, name string) map[string]fixtureAnswer {
	t.Helper()
	var out map[string]fixtureAnswer
	if err := readJSONFile(filepath.Join(issueReadsFixtures, name), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// skeletonRowTargets is the stack's targets.json of the skeleton rows: the document and the two
// files of the issue (a PDF and a JSON file), at the stack's own ids.
var skeletonRowTargets = issueReadsTargets{
	Issues: map[string]seededIssue{"PRJA-1": {Project: "PRJA"}},
	Artifacts: map[string]seededArtifact{
		"doc-1":  {ID: "00000000-0000-4000-8000-000000000201", OwnerKind: "issue", Owner: "PRJA-1", Slug: "doc-1", Filename: "doc-1.md", Newest: 3, Kind: "doc"},
		"file-2": {ID: "00000000-0000-4000-8000-000000000202", OwnerKind: "issue", Owner: "PRJA-1", Slug: "file-2", Filename: "file-2.pdf", Newest: 2, Kind: "file"},
		"file-3": {ID: "00000000-0000-4000-8000-000000000203", OwnerKind: "issue", Owner: "PRJA-1", Slug: "file-3", Filename: "file-3.json", Newest: 1, Kind: "file"},
	},
}

// skeletonReads are the reads of the rows: the stack's answer each is read from, and its entry.
// Three read the version route: the PDF's download, the document's version (a JSON answer, with
// no Content-Disposition) and the JSON file's download (its type application/json as the
// document version's, its Content-Disposition attachment).
var skeletonReads = []struct {
	answer string
	entry  skeletonEntry
}{
	{"issue", skeletonEntry{Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", Path: "/api/v1/issues/{key}", TargetKind: targetIssue, Target: readTarget{Issue: "PRJA-1"}}},
	{"text", skeletonEntry{Variant: "v1-artifact-text", Route: "/api/v1/artifacts/{id}/text", Path: "/api/v1/artifacts/{id}/text", TargetKind: targetArtifact, Target: readTarget{Artifact: "doc-1"}}},
	{"row_text", skeletonEntry{Variant: "v2-artifact", Route: "/api/v2/artifacts/{id}", Path: "/api/v2/artifacts/{id}", Query: "include=text", TargetKind: targetArtifact, Target: readTarget{Artifact: "doc-1"}}},
	{"download", skeletonEntry{Variant: "v1-artifact-version", Route: "/api/v1/artifacts/{id}/versions/{number}", Path: "/api/v1/artifacts/{id}/versions/{number}", TargetKind: targetArtifact, Target: readTarget{Artifact: "file-2", Number: 2}}},
	{"doc_version", skeletonEntry{Variant: "v1-artifact-version", Route: "/api/v1/artifacts/{id}/versions/{number}", Path: "/api/v1/artifacts/{id}/versions/{number}", TargetKind: targetArtifact, Target: readTarget{Artifact: "doc-1", Number: 3}}},
	{"json_file", skeletonEntry{Variant: "v1-artifact-version", Route: "/api/v1/artifacts/{id}/versions/{number}", Path: "/api/v1/artifacts/{id}/versions/{number}", TargetKind: targetArtifact, Target: readTarget{Artifact: "file-3", Number: 1}}},
}

// mutateBody is a copy of an answer with its decoded body changed by change.
func mutateBody(t *testing.T, a fixtureAnswer, change func(body map[string]any)) fixtureAnswer {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(a.Body, &body); err != nil {
		t.Fatal(err)
	}
	change(body)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	a.Body = raw
	return a
}

func at(v any, keys ...any) any {
	for _, k := range keys {
		switch key := k.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		}
	}
	return v
}

// TestTheAnswerSkeletonNamesEachDifference holds the skeleton comparison of plan task 6 step 2
// (skeletonOf, compareStackSkeletons) to committed fixtures of production's answers and the
// stack's, each holding placeholders only: answers that differ only in times, ids, placeholders,
// numbers and free text pass; a difference in an ask's state, a null route_status, a version's
// content type (in a version list and in a download), an array's length or a text's byte length
// names its path and fails; two text answers of the same length whose live text is the newest
// version on the stack and an older one, or none, in production name the text's version and
// fail, for a v1 text read and a v2 row with include=text; a key only one side holds fails (the
// asks production's text read answers and the stack's omits), unless the two builds' response
// schemas differ by it, when it is listed and passes; and a capture answering a status other
// than its route's success is refused. A download is told by its Content-Disposition, which
// both sides read alike, and not by its content type: a JSON file served as one
// (application/json, attachment) is its length alone, so two of one length and different keys
// pass and two of different lengths name the length, while a JSON answer of the same type with
// no Content-Disposition (a document's version) is read as JSON.
func TestTheAnswerSkeletonNamesEachDifference(t *testing.T) {
	production := readFixtureAnswers(t, "skeleton-production.json")
	stack := readFixtureAnswers(t, "skeleton-stack.json")
	type row struct {
		name string
		// productionOf names the production answer of a read other than its own.
		productionOf map[string]string
		change       func(stack map[string]fixtureAnswer)
		differs      schemaDiffers
		// want are the paths the differences name, each with what it says; none for a row that
		// passes. listed are the keys the schemas' difference lists.
		want, listed []string
		// downloads are the reads whose production skeleton is a download's: a length and no
		// nodes.
		downloads []string
	}
	jsonFileLength := len(production["json_file"].Body)
	// The deployed build's v1 document as the run stages it, one JSON file: the committed entries
	// of packages/contracts/schemas/dispatch-openapi/, which openapifiles.Read assembles.
	document, err := openapifiles.Read(filepath.Join("..", "..", "contracts", "schemas", "dispatch-openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(t.TempDir(), "deployed-openapi.json")
	if err := os.WriteFile(staged, document, 0o600); err != nil {
		t.Fatal(err)
	}
	deployed, err := readOpenAPISchemas([]string{staged})
	if err != nil {
		t.Fatal(err)
	}
	// The base's schema: the deployed one whose text answer declares no asks.
	var baseDoc map[string]any
	if err := readJSONFile(staged, &baseDoc); err != nil {
		t.Fatal(err)
	}
	delete(at(baseDoc, "components", "schemas", "ArtifactText", "properties").(map[string]any), "asks")
	schemasDiffer := schemaComparison(deployed, &openAPISchemas{docs: []map[string]any{baseDoc}})
	rows := []row{
		{name: "answers that differ only in times, ids, placeholders, numbers and free text pass"},
		{name: "an ask's state", want: []string{"$.asks[].state: production {enum=answered, enum=open}, the stack {enum=open×2}"},
			change: func(s map[string]fixtureAnswer) {
				s["issue"] = mutateBody(t, s["issue"], func(b map[string]any) { at(b, "asks", 1).(map[string]any)["state"] = "open" })
			}},
		{name: "a null route_status", want: []string{"$.route_status: production {enum=live}, the stack {null}"},
			change: func(s map[string]fixtureAnswer) {
				s["issue"] = mutateBody(t, s["issue"], func(b map[string]any) { b["route_status"] = nil })
			}},
		{name: "a version's content type in a version list", want: []string{"$.artifacts[].versions[].mime: production {enum=application/pdf×2}, the stack {enum=application/octet-stream, enum=application/pdf}"},
			change: func(s map[string]fixtureAnswer) {
				s["issue"] = mutateBody(t, s["issue"], func(b map[string]any) {
					at(b, "artifacts", 1, "versions", 0).(map[string]any)["mime"] = "application/octet-stream"
				})
			}},
		{name: "a version's content type in a download", want: []string{`$ content type: production "application/pdf", the stack "application/octet-stream"`},
			change: func(s map[string]fixtureAnswer) {
				d := s["download"]
				d.ContentType = "application/octet-stream"
				s["download"] = d
			}},
		{name: "an array's length", want: []string{"$.artifacts[].versions: production {array[2], array[3]}, the stack {array[2], array[4]}"},
			change: func(s map[string]fixtureAnswer) {
				s["issue"] = mutateBody(t, s["issue"], func(b map[string]any) {
					doc := at(b, "artifacts", 0).(map[string]any)
					doc["versions"] = append(doc["versions"].([]any), at(doc, "versions", 2))
				})
			}},
		{name: "a download's length", want: []string{"$ length: production 4096 bytes, the stack 1 bytes"},
			change: func(s map[string]fixtureAnswer) {
				d := s["download"]
				d.Length = 1
				s["download"] = d
			}},
		{name: "a text's byte length", want: []string{"$.markdown: production {text[39]}, the stack {text[40]}"},
			change: func(s map[string]fixtureAnswer) {
				s["text"] = mutateBody(t, s["text"], func(b map[string]any) { b["markdown"] = b["markdown"].(string) + "x" })
			}},
		{name: "a same-length text whose live text is an older version in production", productionOf: map[string]string{"text": "text_older"},
			want: []string{"$.(live): production {live=older:2}, the stack {live=newest}"}},
		{name: "a same-length text whose live text is no version in production", productionOf: map[string]string{"text": "text_none"},
			want: []string{"$.(live): production {live=none}, the stack {live=newest}"}},
		{name: "a same-length v2 row with include=text whose live text is an older version in production", productionOf: map[string]string{"row_text": "row_text_older"},
			want: []string{"$.(live): production {live=older:1}, the stack {live=newest}"}},
		{name: "a key only production holds fails", want: []string{"$.asks: a key only production holds"},
			change: func(s map[string]fixtureAnswer) {
				s["text"] = mutateBody(t, s["text"], func(b map[string]any) { delete(b, "asks") })
			}},
		{name: "a key only production holds, by which the two builds' schemas differ, is listed and passes", differs: schemasDiffer,
			listed: []string{"$.asks: a key only production holds, by which the two builds' response schemas differ"},
			change: func(s map[string]fixtureAnswer) {
				s["text"] = mutateBody(t, s["text"], func(b map[string]any) { delete(b, "asks") })
			}},
		{name: "a JSON file served as a download whose two contents have one length and different keys passes, its skeleton a length and no nodes",
			downloads: []string{"json_file"}},
		{name: "a JSON file served as a download whose two contents have different lengths names the length",
			want: []string{fmt.Sprintf("$ length: production %d bytes, the stack %d bytes", jsonFileLength, jsonFileLength+1)},
			change: func(s map[string]fixtureAnswer) {
				f := s["json_file"]
				f.Body = slices.Concat(f.Body, json.RawMessage("\n"))
				s["json_file"] = f
			}},
		{name: "a JSON answer with no Content-Disposition is read as JSON", want: []string{"$.summary: production {null}, the stack {string}"},
			change: func(s map[string]fixtureAnswer) {
				s["doc_version"] = mutateBody(t, s["doc_version"], func(b map[string]any) { b["summary"] = "A summary" })
			}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			answers := map[string]fixtureAnswer{}
			for k, v := range stack {
				answers[k] = v
			}
			if r.change != nil {
				r.change(answers)
			}
			byPath := map[string]fixtureAnswer{}
			var entries []skeletonEntry
			for _, read := range skeletonReads {
				e := read.entry
				e.ExpectedStatus, e.Credential, e.From = http.StatusOK, credentialAgent, "production"
				name := read.answer
				if other, ok := r.productionOf[name]; ok {
					name = other
				}
				p := production[name]
				newest := 0
				if readsText(e.Route) {
					newest = 3
				}
				s, err := productionSkeleton(http.StatusOK, p.Status, p.header(), p.bytes(), newest)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(r.downloads, read.answer) && (s.Length == nil || s.Nodes != nil) {
					t.Errorf("production's skeleton of %s is %+v; want a download's, a length and no nodes", read.answer, s)
				}
				e.Skeleton = s
				entries = append(entries, e)
				path, _, err := fillPath(e.Path, e.TargetKind, e.Target, skeletonRowTargets)
				if err != nil {
					t.Fatal(err)
				}
				if e.Query != "" {
					path += "?" + e.Query
				}
				byPath[path] = answers[read.answer]
			}
			get := func(_ context.Context, path string, _ who) (int, http.Header, []byte, error) {
				a, ok := byPath[path]
				if !ok {
					return http.StatusNotFound, http.Header{"Content-Type": {"application/json"}}, []byte(`{"code":"NOT_FOUND"}`), nil
				}
				return a.Status, a.header(), a.bytes(), nil
			}
			compared, err := compareStackSkeletons(context.Background(), get, entries, skeletonRowTargets, r.differs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(strip(compared.differences), r.want) {
				t.Errorf("differences:\n  %s\nwant:\n  %s", strings.Join(compared.differences, "\n  "), strings.Join(r.want, "\n  "))
			}
			if !slices.Equal(strip(compared.listed), r.listed) {
				t.Errorf("listed:\n  %s\nwant:\n  %s", strings.Join(compared.listed, "\n  "), strings.Join(r.listed, "\n  "))
			}
		})
	}
	t.Run("a capture answering a status other than its route's success is refused", func(t *testing.T) {
		jsonHeader := http.Header{"Content-Type": {"application/json"}}
		for _, status := range []int{http.StatusNotFound, http.StatusBadRequest, http.StatusInternalServerError} {
			if _, err := productionSkeleton(http.StatusOK, status, jsonHeader, []byte(`{"code":"X"}`), 0); err == nil {
				t.Errorf("a capture answering %d made a skeleton", status)
			}
		}
		if s, err := productionSkeleton(http.StatusNotFound, http.StatusNotFound, jsonHeader, []byte(`{"code":"NOT_FOUND"}`), 0); err != nil || s.Status != http.StatusNotFound {
			t.Errorf("a recorded miss's 404 = %+v, %v; want its status", s, err)
		}
	})
	t.Run("the deployed build's refusal of a key takes the read without it, the part the key leaves out removed", func(t *testing.T) {
		key, refused := captureRefusal(http.StatusBadRequest, []byte(`{"code":"QUERY_KEY_UNKNOWN","error":"the query key exclude is not one this route reads","key":"exclude","declared":["include"]}`), "exclude=artifacts&include=children")
		query, dropped := withoutKey("exclude=artifacts&include=children", key)
		if !refused || key != "exclude" || query != "include=children" || len(dropped) != 1 || dropped[0] != "$.artifacts" {
			t.Fatalf("refusal %t of %q: read %q, dropped %q; want exclude refused, include=children read, $.artifacts dropped", refused, key, query, dropped)
		}
		s, err := skeletonOf(http.StatusOK, "application/json", false, production["issue"].Body, 0)
		if err != nil {
			t.Fatal(err)
		}
		s.drop(dropped)
		for p := range s.Nodes {
			if strings.HasPrefix(p, "$.artifacts") {
				t.Errorf("the derived skeleton still holds %s", p)
			}
		}
	})
}

// strip is each difference without the variant and target it names first.
func strip(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if i := strings.Index(l, " $"); i >= 0 {
			l = l[i+1:]
		}
		out = append(out, l)
	}
	return out
}
