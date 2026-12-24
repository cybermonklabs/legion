package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// CollectMentions reads every bare issue key its scan meets with one issue read: the first scan
// takes each key as naming an issue and collects them, one read resolves them all, and only where
// one of them names nothing does it scan again, with that read's answers held so the second scan
// reads nothing. Either way it answers what the reader's own Mentions answers of the same text. A
// scan that cannot answer is answered as it is, with no read.
func TestCollectMentionsResolvesTheScansIssueKeysInOneRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "ACME")
	insertResolverIssue(t, tx, "ACME-1", 1)

	for _, test := range []struct {
		name         string
		body         string
		scans, reads int
	}{
		{"every key names an issue", "Blocked on ACME-1, then ACME-1 again.", 1, 1},
		{"one key names nothing", "Blocked on ACME-1 and ACME-9.", 2, 1},
		{"no key at all", "Blocked on nothing written bare.", 1, 0},
		{"a key in prose and one shown in code", "Blocked on ACME-1, shown as `ACME-1` in code.", 1, 1},
	} {
		reads, scans := 0, 0
		reader := NewReader(ctx, countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
		got, ok := reader.CollectMentions(test.body, func(resolver mentions.Resolver) ([]text.Located, bool) {
			scans++
			located, err := mentions.Mentions(test.body, testOrigins, resolver)
			return located, err == nil
		})
		want := NewReader(ctx, tx, prefixAuthor, "comment", resolverSource(1), testOrigins).Mentions(test.body)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: CollectMentions() = %#v, %t; want Mentions() = %#v, true", test.name, got, ok, want)
		}
		if scans != test.scans || reads != test.reads {
			t.Errorf("%s: CollectMentions() scanned %d times and read %d times; want %d and %d", test.name, scans, reads, test.scans, test.reads)
		}
	}

	reads := 0
	reader := NewReader(ctx, countingQueryer{Queryer: tx, reads: &reads}, prefixAuthor, "comment", resolverSource(1), testOrigins)
	partial := []text.Located{{Offset: 3}}
	got, ok := reader.CollectMentions("Blocked on ACME-1.", func(resolver mentions.Resolver) ([]text.Located, bool) {
		if _, err := resolver.Issues([]string{"ACME-1"}); err != nil {
			t.Fatalf("the collecting resolver refused a key: %v", err)
		}
		return partial, false
	})
	if ok || !reflect.DeepEqual(got, partial) || reads != 0 {
		t.Errorf("a scan that cannot answer: CollectMentions() = %#v, %t after %d reads; want its own answer, false, after none", got, ok, reads)
	}
}
