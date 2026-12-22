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

// The checks of the count kept in the background hold what a definition stores to the oracle,
// Q(a): the base's statement of an issue's own count (Basea190916bBacklinkCountSQL), with $1 the
// issue's key, $2 BacklinkKinds and $3 the reader's credential (refs.VisibilityArg). A check
// writes, lets the worker settle (SettleBacklinks) and then holds what is stored
// (RequireBacklinkCountsAreQ): the first part is Q(NULL), each author's part Q bound as that
// author alone less Q(NULL), each credential's part Q for that credential with no author bound
// less Q(NULL), and the stored read for a reader a is Q(a). refs's own checks run them, and so do
// the checks of the packages whose writers write what the count reads (api's
// TestEveryWriterGroupKeepsQ, docs's TestADocumentVersionKeepsQ). What of refs they read through,
// the worker's pass, the reader's credential and the stored read, each check hands in, since this
// package imports nothing of refs.

// The kinds of a stored part's key beside the first part's empty one: an author's part is keyed
// by BacklinkAuthorPart and the author's key (graphstore.AuthorKeySQL), a credential's by
// BacklinkCredentialPart and the credential (graphstore.CredentialKeySQL), so no author's key and no
// credential name one part.
const (
	BacklinkAuthorPart     = "author:"
	BacklinkCredentialPart = "credential:"
)

// BacklinkCount is Q(credential) of issue key, read through q: the base's statement, bound as the
// oracle binds it, 0 for an issue it counts nothing of.
func BacklinkCount(t testing.TB, q store.Queryer, key string, credential any) int {
	t.Helper()
	rows, err := q.Query(context.Background(), Basea190916bBacklinkCountSQL(), key, BacklinkKinds(), credential)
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

// BacklinkReaderPart is one part a reader's count can hold beside the first part: its key, and
// the credential the oracle counts it with, Q of which less Q(NULL) is the part. An author's part
// is counted bound as that author alone, with no credential, and a credential's part bound as that
// credential alone, with no author.
type BacklinkReaderPart struct {
	Key        string
	Credential []byte
}

// Count is the part p of issue key holds now, read through q from the oracle: Q of p's credential
// less Q(NULL).
func (p BacklinkReaderPart) Count(t testing.TB, q store.Queryer, key string) int {
	t.Helper()
	return BacklinkCount(t, q, key, p.Credential) - BacklinkCount(t, q, key, nil)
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

// backlinkCandidateParts is every part a node reserved for its author can add to a count, read
// through q: for each author such a node names (graphstore.AuthorKeySQL), that author's part, and for
// each credential such a node records (graphstore.CredentialKeySQL), that credential's part. A node
// whose kind's predicate compares the author adds nothing to a credential's count, and one whose
// kind's predicate compares the credential nothing to an author's, so the part it cannot reach
// counts 0 and is no part (wantBacklinkParts).
func backlinkCandidateParts(t testing.TB, q store.Queryer) []BacklinkReaderPart {
	t.Helper()
	author, credential := graphstore.AuthorKeySQL("n.made_by"), graphstore.CredentialKeySQL("n.made_by")
	rows, err := q.Query(context.Background(), `
		select distinct p.part, p.credential from graph_nodes n
		cross join lateral (
			select '`+BacklinkAuthorPart+`' || a.author::text, jsonb_build_object('author', a.author)
			from (select `+author+`) a (author) where a.author is not null
			union all
			select '`+BacklinkCredentialPart+`' || c.credential::text, c.credential
			from (select `+credential+`) c (credential) where c.credential is not null
		) p (part, credential)
		where n.visibility = 'author'
		order by 1`)
	if err != nil {
		t.Fatalf("read the authors and the credentials of the nodes reserved for their author: %v", err)
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (BacklinkReaderPart, error) {
		var part BacklinkReaderPart
		err := row.Scan(&part.Key, &part.Credential)
		return part, err
	})
	if err != nil {
		t.Fatalf("read the authors and the credentials of the nodes reserved for their author: %v", err)
	}
	return parts
}

// WantBacklinkParts is every part issue's stored count must hold now, read through q from the
// oracle: the first part Q(NULL), and for each author and each credential of a node reserved for
// its author, its part (BacklinkReaderPart.Count) where that is not 0.
func WantBacklinkParts(t testing.TB, q store.Queryer, issue string) map[string]int {
	t.Helper()
	return wantBacklinkParts(t, q, issue, backlinkCandidateParts(t, q))
}

// wantBacklinkParts is WantBacklinkParts over candidates, the parts backlinkCandidateParts read.
func wantBacklinkParts(t testing.TB, q store.Queryer, issue string, candidates []BacklinkReaderPart) map[string]int {
	t.Helper()
	public := BacklinkCount(t, q, issue, nil)
	want := map[string]int{"": public}
	for _, candidate := range candidates {
		if part := BacklinkCount(t, q, issue, candidate.Credential) - public; part != 0 {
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

// RequireBacklinkCountsAreQ holds what definition stores to the oracle, read through q, for each of
// issues, or, with none named, for every issue the store holds and every key definition stores a
// part of: an issue the store holds has its first part Q(NULL) and, for each author and each
// credential of a node reserved for its author, its part (BacklinkReaderPart.Count) where that is
// not 0 and none where it is, and no other part; the stored read for each of readers is that
// reader's Q; an issue the store does not hold has no part and no stored count. R, each reader's
// type, is the caller's actor type, model.Actor at every caller.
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
			t.Errorf("definition %s stores %s's parts %v, want %v (Q(NULL) = %d, and Q less Q(NULL) for each author alone and each credential alone)",
				definition, issue, stored, want, want[""])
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

// storedText is what a stored read answered, as a failure names it.
func storedText(count int, stored bool) string {
	if !stored {
		return "no stored count"
	}
	return fmt.Sprintf("the stored count %d", count)
}
