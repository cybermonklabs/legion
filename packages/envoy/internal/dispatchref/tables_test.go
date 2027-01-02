package dispatchref

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

const tables = "../dispatch/text/"

func readTable(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(tables + name)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("UNKNOWN: decode %s: %v", name, err)
	}
}

func address(t *testing.T, reference string) (Ref, string) {
	t.Helper()
	rest, ok := strings.CutPrefix(reference, "dispatch://")
	if !ok {
		t.Fatalf("%s is no dispatch:// reference", reference)
	}
	ref, version, ok := ParseAddress(rest)
	if !ok {
		t.Fatalf("ParseAddress(%q) names nothing", rest)
	}
	return ref, version
}

func TestParsePageMatchesTheSharedHrefTable(t *testing.T) {
	const server = "https://dispatch.test"
	var rows []struct {
		Href string `json:"href"`
		Ref  string `json:"ref"`
	}
	readTable(t, "testdata/dispatch-href-references.json", &rows)
	if len(rows) == 0 {
		t.Fatal("UNKNOWN: the shared href table holds no row")
	}
	for _, row := range rows {
		t.Run(row.Href, func(t *testing.T) {
			want, wantVersion := address(t, row.Ref)
			got, version, ok := ParsePage(server+row.Href, NewOrigins(server))
			if !ok || got != want || version != wantVersion {
				t.Errorf("ParsePage(%q) = %#v, %q, %v; %s is %#v, %q", row.Href, got, version, ok, row.Ref, want, wantVersion)
			}
			if located, ok := LocateSpan(server+row.Href, NewOrigins(server), true); !ok || located != want {
				t.Errorf("LocateSpan(%q) = %#v, %v, want %#v", row.Href, located, ok, want)
			}
		})
	}
}

func TestBlockIDsMatchTheSharedEncodingTable(t *testing.T) {
	var rows []struct {
		ID      string `json:"id"`
		Encoded string `json:"encoded"`
	}
	readTable(t, "testdata/dispatch-block-id-encodings.json", &rows)
	if len(rows) == 0 {
		t.Fatal("UNKNOWN: the shared block id table holds no row")
	}
	for _, row := range rows {
		if got := EncodeBlockID(row.ID); got != row.Encoded {
			t.Errorf("EncodeBlockID(%q) = %q, want %q", row.ID, got, row.Encoded)
		}
		written := "dispatch://CORE-1/spec#b-" + row.Encoded + "@v2"
		ref, _ := address(t, written)
		want := Ref{Kind: "block", IssueKey: "CORE-1", ID: "spec", Block: row.ID, Pin: 2}
		if ref != want {
			t.Errorf("%s reads as %#v, want %#v", written, ref, want)
		}
		if formatted, ok := FormatBlockRef(want); !ok || formatted != written {
			t.Errorf("FormatBlockRef(%#v) = %q, %v, want %q", want, formatted, ok, written)
		}
	}
}

func TestEveryReferenceOfTheSharedTextTableIsOneTarget(t *testing.T) {
	var rows []struct {
		Body   string   `json:"body"`
		Refs   []string `json:"refs"`
		InCode []string `json:"inCode"`
	}
	readTable(t, "testdata/dispatch-text-references.json", &rows)
	read := 0
	for _, row := range rows {
		for _, reference := range slices.Concat(row.Refs, row.InCode) {
			read++
			ref, version := address(t, reference)
			if version != "" && (!IsVersion(version) || !strings.HasSuffix(reference, "@v"+version)) {
				t.Errorf("%s of %q reads as version %q, which it does not write", reference, row.Body, version)
			}
			last := reference[strings.LastIndex(reference, "/")+1:]
			if ref.Kind == "artifact" && strings.Contains(last, "@") != (version != "") {
				t.Errorf("%s of %q reads as version %q", reference, row.Body, version)
			}
			if located, ok := LocateSpan(reference, Origins{}, true); !ok || located != ref {
				t.Errorf("LocateSpan(%q) = %#v, %v, want %#v", reference, located, ok, ref)
			}
			if TargetID(ref) == "" {
				t.Errorf("%s of %q has no target id", reference, row.Body)
			}
		}
	}
	if read == 0 {
		t.Fatal("UNKNOWN: the shared text table holds no reference")
	}
}

func TestIssueTabsAndDocumentSegmentsAreTheDashboardPagesFile(t *testing.T) {
	var file struct {
		Tabs []struct {
			Page      string `json:"page"`
			Reference string `json:"reference"`
		} `json:"tabs"`
		DocumentSegments []string `json:"document_segments"`
	}
	readTable(t, "dashboard-pages.json", &file)
	if len(file.Tabs) == 0 || len(file.DocumentSegments) == 0 {
		t.Fatal("UNKNOWN: the dashboard's pages file holds no tab or no document segment")
	}
	var tabs []issueTab
	for _, tab := range file.Tabs {
		tabs = append(tabs, issueTab{page: tab.Page, reference: tab.Reference})
	}
	if !slices.Equal(issueTabs, tabs) {
		t.Errorf("the issue tabs are %q; the dashboard's pages file holds %q", issueTabs, tabs)
	}
	if !slices.Equal(documentSegments, file.DocumentSegments) {
		t.Errorf("the document segments are %q; the dashboard's pages file holds %q", documentSegments, file.DocumentSegments)
	}
}
