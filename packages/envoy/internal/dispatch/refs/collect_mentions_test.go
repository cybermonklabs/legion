package refs

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func TestAScannedMentionSetResolvesItsIssueKeysInOneRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	createReferenceProject(t, tx, "ACME")
	insertResolverIssue(t, tx, "ACME-1", 1)
	issue := text.Ref{Kind: "issue", IssueKey: "ACME-1", ID: "ACME-1"}
	for _, row := range []struct {
		body  string
		want  []text.Located
		reads int
		known map[string]bool
	}{
		{"ACME-1 first.\n\nACME-1 again.", []text.Located{{Ref: issue, Offset: 0}, {Ref: issue, Offset: 15}}, 1, map[string]bool{"ACME-1": true}},
		{"ACME-1 exists.\n\nACME-9 does not.", []text.Located{{Ref: issue, Offset: 0}}, 1, map[string]bool{"ACME-1": true, "ACME-9": false}},
		{"No reference.", nil, 0, nil},
		{"`ACME-1` is in code.", nil, 1, map[string]bool{"ACME-1": true}},
	} {
		reads := 0
		reader := NewReader(t.Context(), countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
		scan := mentions.ScanCandidates(row.body)
		got := reader.ScannedMentions(row.body, scan)
		if !slices.Equal(got, row.want) || reads != row.reads || !reflect.DeepEqual(reader.source.issues, row.known) {
			t.Errorf("%q: mentions %#v, reads %d, known %v; want %#v, reads %d, known %v", row.body, got, reads, reader.source.issues, row.want, row.reads, row.known)
		}
	}
	const body = "ACME-1 exists.\n\nACME-9 is not selected."
	cut := strings.Index(body, "\n\n")
	scan := mentions.ScanCandidates(body)
	selected, ok := scan.Within([][2]int{{0, cut}})
	if !ok {
		t.Fatal("a complete selected paragraph was refused")
	}
	reads := 0
	reader := NewReader(t.Context(), countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
	got := reader.ScannedMentions(body, selected)
	if !slices.Equal(got, []text.Located{{Ref: issue, Offset: 0}}) || reads != 1 || !reflect.DeepEqual(reader.source.issues, map[string]bool{"ACME-1": true}) {
		t.Fatalf("selected scan: mentions %#v, reads %d, known %v; want ACME-1 at 0, one read, only ACME-1 resolved", got, reads, reader.source.issues)
	}
	if _, ok := scan.Within([][2]int{{0, 3}}); ok || reads != 1 {
		t.Fatalf("a cut candidate was accepted or read: accepted %t, reads %d", ok, reads)
	}
}
