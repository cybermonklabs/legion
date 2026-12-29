package refs

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func TestCollectMentionsResolvesTheScansIssueKeysInOneRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	createReferenceProject(t, tx, "ACME")
	insertResolverIssue(t, tx, "ACME-1", 1)
	for _, row := range []struct {
		body string
		scans, reads int
	}{
		{"ACME-1 first.\n\nACME-1 again.", 1, 1},
		{"ACME-1 exists.\n\nACME-9 does not.", 2, 1},
		{"No reference.", 1, 0},
		{"`ACME-1` is in code.", 1, 1},
	} {
		reads, scans := 0, 0
		reader := NewReader(t.Context(), countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
		got, ok := reader.CollectMentions(row.body, func(resolver mentions.Resolver) ([]text.Located, bool) {
			scans++
			found, err := mentions.Mentions(row.body, testOrigins, resolver)
			return found, err == nil
		})
		want := NewReader(t.Context(), tx, prefixAuthor, "comment", resolverSource(1), testOrigins).Mentions(row.body)
		if !ok || !reflect.DeepEqual(got, want) || reads != row.reads || scans != row.scans {
			t.Errorf("%q: mentions %#v, ok %t, scans %d, reads %d; want %#v, scans %d, reads %d", row.body, got, ok, scans, reads, want, row.scans, row.reads)
		}
	}
	reads := 0
	reader := NewReader(t.Context(), countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
	if _, ok := reader.CollectMentions("ACME-1", func(resolver mentions.Resolver) ([]text.Located, bool) {
		_, _ = resolver.Issues([]string{"ACME-1"})
		return nil, false
	}); ok || reads != 0 {
		t.Fatalf("undecided scan returned %t after %d reads", ok, reads)
	}
}
