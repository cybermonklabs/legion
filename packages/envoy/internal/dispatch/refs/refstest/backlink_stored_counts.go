package refstest

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Private part prefixes keep author, whole-credential and scoped-author keys disjoint.
const (
	BacklinkAuthorPart       = "author:"
	BacklinkCredentialPart   = "credential:"
	BacklinkScopedAuthorPart = "scoped-author:"
)

// BacklinkCount is Q(credential) of issue key, read through q: the base's statement, bound as the
// oracle binds it, 0 for an issue it counts nothing of.
func BacklinkCount(t testing.TB, q store.Queryer, key string, credential any) int {
	t.Helper()
	rows, err := q.Query(context.Background(), Base5b70d2adBacklinkCountSQL(), key, BacklinkKinds(), credential)
	if err != nil {
		t.Fatalf("count %s with the base's statement: %v", key, err)
	}
	count := 0
	var id string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error {
		if id == key {
			count = n
		}
		return nil
	}); err != nil {
		t.Fatalf("count %s with the base's statement: %v", key, err)
	}
	return count
}

// BacklinkOwed is what definition still owes, read through q: the raw marks it has not taken,
// those no distribution has moved out of the shared inbox yet and those pending in its own queue,
// and its issue marks.
func BacklinkOwed(t testing.TB, q store.Queryer, definition string) (untaken, issueMarks int64) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select (select count(*) from issue_backlink_marks)
		         + (select count(*) from issue_backlink_mark_queue where definition_id = $1),
		       (select count(*) from issue_backlink_issue_marks where definition_id = $1)
	`, definition).Scan(&untaken, &issueMarks); err != nil {
		t.Fatalf("read what definition %s owes: %v", definition, err)
	}
	return untaken, issueMarks
}

// SettleBacklinks runs pass, one pass of each worker of definitions, until the workers settle:
// none of definitions has a raw mark it has not taken or an issue mark, read through q, a
// connection none of the passes holds, after a round of passes. A pass that fails fails t.
func SettleBacklinks(t testing.TB, q store.Queryer, pass func(context.Context) error, definitions ...string) {
	t.Helper()
	var failure error
	testwait.Eventually(t, "the backlink workers to settle", func() bool {
		if failure = pass(context.Background()); failure != nil {
			return true
		}
		for _, definition := range definitions {
			if untaken, issueMarks := BacklinkOwed(t, q, definition); untaken+issueMarks > 0 {
				return false
			}
		}
		return true
	})
	if failure != nil {
		t.Fatalf("a backlink pass failed: %v", failure)
	}
}

// StoredBacklinkParts is every part definition stores of issue key, by part, read through q.
func StoredBacklinkParts(t testing.TB, q store.Queryer, key, definition string) map[string]int {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select part, count from issue_backlink_counts where issue_key = $1 and definition_id = $2
	`, key, definition)
	if err != nil {
		t.Fatalf("read the stored parts of %s: %v", key, err)
	}
	parts := map[string]int{}
	var part string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&part, &count}, func() error {
		parts[part] = count
		return nil
	}); err != nil {
		t.Fatalf("read the stored parts of %s: %v", key, err)
	}
	return parts
}

// BacklinkReaderPart is one private contribution, counted as Q(Credential) minus Q(Base).
type BacklinkReaderPart struct {
	Key        string
	Credential []byte
	Base       []byte
}

func (p BacklinkReaderPart) Count(t testing.TB, q store.Queryer, key string) int {
	t.Helper()
	return BacklinkCount(t, q, key, p.Credential) - BacklinkCount(t, q, key, p.Base)
}

// BacklinkReaderParts is the two parts the stored read of a reader bound as credential
// (refs.VisibilityArg), a reader who proves an author, sums beside the first part, read through q:
// its author part, keyed by the bound side of the author rule (graphstore.BoundAuthorKeySQL), and its
// credential part, keyed by the bound side of the credential comparison
// (graphstore.BoundCredentialKeySQL). Each names its part whether or not one is stored.
func BacklinkReaderParts(t testing.TB, q store.Queryer, credential any) (author, credentialPart BacklinkReaderPart) {
	t.Helper()
	authorKey, credentialAlone := graphstore.BoundAuthorKeySQL("$1"), graphstore.BoundCredentialKeySQL("$1")
	if err := q.QueryRow(context.Background(), `
		select '`+BacklinkAuthorPart+`' || (`+authorKey+`)::text, jsonb_build_object('author', `+authorKey+`),
			'`+BacklinkCredentialPart+`' || (`+credentialAlone+`)::text, `+credentialAlone,
		credential).Scan(&author.Key, &author.Credential, &credentialPart.Key, &credentialPart.Credential); err != nil {
		t.Fatalf("read the parts of the reader bound as %s: %v", credential, err)
	}
	return author, credentialPart
}

func BacklinkReaderScopedPart(t testing.TB, q store.Queryer, credential any) BacklinkReaderPart {
	t.Helper()
	var part BacklinkReaderPart
	author := graphstore.BoundAuthorKeySQL("$1")
	if err := q.QueryRow(context.Background(), `
		select '`+BacklinkScopedAuthorPart+`' || (`+author+`)::text,
			jsonb_build_object('author', `+author+`, 'person_scope', true),
			jsonb_build_object('author', `+author+`)`, credential).Scan(&part.Key, &part.Credential, &part.Base); err != nil {
		t.Fatalf("read the scoped author part of %s: %v", credential, err)
	}
	return part
}

func backlinkCandidateParts(t testing.TB, q store.Queryer) []BacklinkReaderPart {
	t.Helper()
	author, credential := graphstore.AuthorKeySQL("n.made_by"), graphstore.CredentialKeySQL("n.made_by")
	rows, err := q.Query(context.Background(), `
		select distinct p.part, p.credential, p.base from graph_nodes n
		cross join lateral (
			select '`+BacklinkAuthorPart+`' || a.author::text, jsonb_build_object('author', a.author), null::jsonb
			from (select `+author+`) a (author) where a.author is not null
			union all
			select '`+BacklinkCredentialPart+`' || c.credential::text, c.credential, null::jsonb
			from (select `+credential+`) c (credential) where c.credential is not null
			union all
			select '`+BacklinkScopedAuthorPart+`' || a.author::text,
				jsonb_build_object('author', a.author, 'person_scope', true), jsonb_build_object('author', a.author)
			from (select `+author+`) a (author) where a.author is not null
		) p (part, credential, base)
		where n.visibility = 'author'
		order by 1`)
	if err != nil {
		t.Fatalf("read the authors and the credentials of the nodes reserved for their author: %v", err)
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (BacklinkReaderPart, error) {
		var part BacklinkReaderPart
		err := row.Scan(&part.Key, &part.Credential, &part.Base)
		return part, err
	})
	if err != nil {
		t.Fatalf("read the authors and the credentials of the nodes reserved for their author: %v", err)
	}
	return parts
}

func WantBacklinkParts(t testing.TB, q store.Queryer, issue string) map[string]int {
	t.Helper()
	return wantBacklinkParts(t, q, issue, backlinkCandidateParts(t, q))
}

func wantBacklinkParts(t testing.TB, q store.Queryer, issue string, candidates []BacklinkReaderPart) map[string]int {
	t.Helper()
	public := BacklinkCount(t, q, issue, nil)
	want := map[string]int{"": public}
	for _, candidate := range candidates {
		if part := candidate.Count(t, q, issue); part != 0 {
			want[candidate.Key] = part
		}
	}
	return want
}

// BacklinkReads is what of refs RequireBacklinkCountsAreQ reads a reader's counts through, which
// the check hands in: Credential is the credential every visibility predicate binds for who
// (refs.VisibilityArg), and Stored the stored read of issue's count under definition for who
// (refs.ReadStoredBacklinkCount), with whether a count is stored. R is the caller's actor type,
// model.Actor at every caller, which this package takes as a type argument rather than importing.
type BacklinkReads[R any] struct {
	Credential func(who R) any
	Stored     func(ctx context.Context, issue, definition string, who R) (count int, stored bool, err error)
}

// Removed issues can leave derived rows behind, so the oracle check includes stored-only keys.
func RequireBacklinkCountsAreQ[R any](t testing.TB, q store.Queryer, reads BacklinkReads[R], definition string, readers []R, issues ...string) {
	t.Helper()
	ctx := context.Background()
	if len(issues) == 0 {
		rows, err := q.Query(ctx, `
			select key from issues union select issue_key from issue_backlink_counts where definition_id = $1 order by 1`, definition)
		if err != nil {
			t.Fatalf("list the issues: %v", err)
		}
		if issues, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("list the issues: %v", err)
		}
	}
	candidates := backlinkCandidateParts(t, q)
	for _, issue := range issues {
		var exists bool
		if err := q.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&exists); err != nil {
			t.Fatalf("read whether %s exists: %v", issue, err)
		}
		stored := StoredBacklinkParts(t, q, issue, definition)
		if !exists {
			if len(stored) > 0 {
				t.Errorf("%s is no issue the store holds, and definition %s stores its parts %v", issue, definition, stored)
			}
			continue
		}
		want := wantBacklinkParts(t, q, issue, candidates)
		if !maps.Equal(stored, want) {
			t.Errorf("definition %s stores %s's parts %v, want %v from the oracle's public, author, whole-credential and scoped-author bindings",
				definition, issue, stored, want)
		}
		for _, reader := range readers {
			count, isStored, err := reads.Stored(ctx, issue, definition, reader)
			if err != nil {
				t.Fatalf("the stored read of %s for %+v: %v", issue, reader, err)
			}
			if oracle := BacklinkCount(t, q, issue, reads.Credential(reader)); !isStored || count != oracle {
				t.Errorf("the stored read of %s for %+v under definition %s answers %s, want the stored count Q(a) = %d",
					issue, reader, definition, storedText(count, isStored), oracle)
			}
		}
	}
}

func storedText(count int, stored bool) string {
	if !stored {
		return "no stored count"
	}
	return fmt.Sprintf("the stored count %d", count)
}
