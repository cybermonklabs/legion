package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestClaimIsNotACount holds that an issue has a stored count of a definition only once a count
// of it has completed, and from then on whatever it counts: a worker that made the issue's claim
// row and stopped before its count leaves no stored count, the read answers none, and the next
// worker counts it; two workers that make the claim row at once both go on, and one claim row
// and a count Q stand; an issue whose count is 0 has a stored count of 0; and a count another
// definition stored is no stored count of this one.
func TestClaimIsNotACount(t *testing.T) {
	t.Parallel()
	t.Run("crash-after-claim-row", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		worker := newBacklinkWorker(t, database, "definition")
		takeBacklinks(t, worker)
		worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkCountBegun {
				return errBacklinkStopped
			}
			return nil
		}
		if _, err := worker.count(ctx, "ACME-1"); !errors.Is(err, errBacklinkStopped) {
			t.Fatalf("the count stopped after its claim row answered %v, want the stop", err)
		}
		requireClaimRows(t, database, "ACME-1", 1)
		if read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-1", worker.Definition, backlinkAlice); err != nil || read.Stored {
			t.Errorf("with a claim row and no count, ACME-1's stored read is %+v (%v), want no stored count", read, err)
		}
		if _, issueMarks := backlinkOwed(t, database.Pool, worker.Definition); issueMarks == 0 {
			t.Error("the count stopped after its claim row acknowledged the issue's marks")
		}
		next := &BacklinkWorker{Pool: database.Pool, Definition: worker.Definition, Process: "backlink-test-next", Logger: worker.Logger}
		settleBacklinks(t, database, next)
		requireBacklinkCountsAreQ(t, database, next.Definition, backlinkReaders)
	})
	t.Run("two-first-claims", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		first := newBacklinkWorker(t, database, "definition")
		second := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-second", Logger: first.Logger}
		takeBacklinks(t, first)
		arrived, both := make(chan struct{}, 2), make(chan struct{})
		for _, worker := range []*BacklinkWorker{first, second} {
			worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
				if point == backlinkCountBegun {
					arrived <- struct{}{}
					<-both
				}
				return nil
			}
		}
		type answer struct {
			stored bool
			err    error
		}
		answers := make(chan answer, 2)
		for _, worker := range []*BacklinkWorker{first, second} {
			go func() {
				stored, err := worker.count(ctx, "ACME-1")
				answers <- answer{stored, err}
			}()
		}
		testwait.Receive(t, "the first worker to make ACME-1's claim row", arrived)
		testwait.Receive(t, "the second worker to make ACME-1's claim row", arrived)
		close(both)
		counted := 0
		for range 2 {
			got := testwait.Receive(t, "a worker's count of ACME-1 to end", answers)
			if got.err != nil {
				t.Fatalf("a count of ACME-1 whose claim row two workers made: %v", got.err)
			}
			if got.stored {
				counted++
			}
		}
		if counted == 0 {
			t.Error("neither worker counted ACME-1")
		}
		requireClaimRows(t, database, "ACME-1", 1)
		first.at, second.at = nil, nil
		settleBacklinks(t, database, first, second)
		requireBacklinkCountsAreQ(t, database, first.Definition, backlinkReaders)
	})
	t.Run("completed-zero", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database, _, worker := backlinkSettledSeed(t, "definition")
		if q := baseBacklinkCount(t, database.Pool, "ACME-5", nil); q != 0 {
			t.Fatalf("ACME-5's Q(NULL) is %d, want an issue nothing links into", q)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-5", worker.Definition); !maps.Equal(parts, map[string]int{"": 0}) {
			t.Errorf("ACME-5's stored parts are %v, want a first part of 0", parts)
		}
		for _, reader := range backlinkReaders {
			if read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-5", worker.Definition, reader); err != nil || read != (StoredBacklinkCount{Count: 0, Stored: true}) {
				t.Errorf("ACME-5's stored read for %+v is %+v (%v), want a stored count of 0", reader, read, err)
			}
		}
	})
	t.Run("other-definition-only", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		unfilled := newBacklinkWorker(t, database, "definition-a")
		counted := newBacklinkWorker(t, database, "definition-b")
		pass, err := counted.Pass(ctx)
		if err != nil || pass.Counted == 0 {
			t.Fatalf("definition B's pass counted %d issues (%v), want the seed's", pass.Counted, err)
		}
		for _, issue := range []string{"ACME-1", "ACME-2"} {
			if read, err := ReadStoredBacklinkCount(ctx, database.Pool, issue, unfilled.Definition, backlinkAlice); err != nil || read.Stored {
				t.Errorf("with only definition B's count stored, %s's stored read under definition A is %+v (%v), want none", issue, read, err)
			}
		}
		requireBacklinkCountsAreQ(t, database, counted.Definition, backlinkReaders, "ACME-1", "ACME-2")
	})
}

// requireClaimRows fails t unless issue has want claim rows.
func requireClaimRows(t *testing.T, database *store.Store, issue string, want int) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issue_backlink_count_claims where issue_key = $1`, issue).Scan(&rows); err != nil {
		t.Fatalf("read %s's claim rows: %v", issue, err)
	}
	if rows != want {
		t.Errorf("%s has %d claim rows, want %d", issue, rows, want)
	}
}

// privateCitation writes, in tx, a comment on ACME-1 whose node is reserved for the author
// madeBy records, when madeBy is not empty, and its mention of ACME-4, and answers the comment.
func privateCitation(t *testing.T, tx pgx.Tx, madeBy string) string {
	t.Helper()
	comment := createReferenceComment(t, tx, "ACME-1")
	if madeBy != "" {
		execFixture(t, tx, "reserve the comment for its author", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment', $1, 'comment', 'author', 'live', now(), $2, 0)
		`, comment, madeBy)
	}
	execFixture(t, tx, "cite ACME-4 from the comment", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
	`, comment)
	return comment
}

// For each author a of a node reserved for its author linking into the issue,
// the stored part is Q(a) − Q(NULL), and a reader's stored read,
// the first part and the part the bound side of the author rule finds for the reader's credential,
// is Q(reader), over every branch of that rule: two authors of one issue; one person's two
// credentials, a cookie and a session she owns, which read one part; a session the broker proved;
// a workload; an author whose record proves nobody, which no reader sees and so has no part; a
// citing node the store holds no row of, which every reader sees; a node whose author changes;
// and the last link of an author's node removed, whose part goes.
//
// An interaction's predicate compares the whole credential, so an interaction reserved for
// credential c that a refs row links into the issue (no route writes one, so the check does) is
// counted in c's credential part, Q for c with no author bound less Q(NULL), and the stored read
// of c adds that part to the first part and c's author part. Each row first shows that the link
// raises Q(c) above Q(NULL) plus c's author part, so no row passes with the interaction uncounted:
//
//   - interaction-credential: c's read answers Q(c), and alice's cookie, another credential of
//     c's person, answers its own Q, which holds no part of the interaction;
//   - author-and-interaction: c's person also authors a reserved comment that cites the issue, and
//     c's read answers Q(c), its author part and its credential part both stored;
//   - interaction-part-gone: the refs row deleted, no credential part of c is stored once the
//     worker settles;
//   - credential-without-author-part: c's author has no part, and c's credential part is still
//     stored and is Q(c) − Q(NULL).
func TestPrivateParts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		madeBy  []string
		readers []model.Actor
		// then is a write after the first count, given the comments the row wrote.
		then func(t *testing.T, tx pgx.Tx, comments []string)
		// parts is how many parts ACME-4 holds once the worker settles, its first part among them.
		parts int
	}{
		{name: "two-authors", madeBy: []string{backlinkAliceMadeBy, backlinkBobMadeBy},
			readers: []model.Actor{backlinkAlice, backlinkBob, backlinkCarol, backlinkNobody}, parts: 3},
		{name: "same-person-two-credentials", madeBy: []string{`{"kind":"user","id":" Alice "}`},
			readers: []model.Actor{backlinkAlice, {Kind: "session", ID: "alices-session", Owner: new("alice")}, backlinkCarol}, parts: 2},
		{name: "proved-session", madeBy: []string{`{"kind":"session","id":"s1","proven":true}`},
			readers: []model.Actor{{Kind: "session", ID: "s1", Proven: true}, {Kind: "session", ID: "s1"}, backlinkNobody}, parts: 2},
		{name: "workload", madeBy: []string{`{"kind":"session","id":"s2","service":"pod-a"}`},
			readers: []model.Actor{{Kind: "session", ID: "s7", Service: new("pod-a")}, {Kind: "session", ID: "s2"}, backlinkNobody}, parts: 2},
		{name: "unproved-author", madeBy: []string{`{"kind":"session","id":"s3"}`},
			readers: []model.Actor{{Kind: "session", ID: "s3"}, backlinkAlice, backlinkNobody}, parts: 1},
		{name: "missing-node", madeBy: []string{""}, readers: []model.Actor{backlinkAlice, backlinkNobody}, parts: 1},
		{name: "owner-changes", madeBy: []string{backlinkAliceMadeBy}, readers: []model.Actor{backlinkAlice, backlinkBob, backlinkNobody},
			then: func(t *testing.T, tx pgx.Tx, comments []string) {
				execFixture(t, tx, "give the comment to bob", `update graph_nodes set made_by = $2 where kind = 'comment' and id = $1`, comments[0], backlinkBobMadeBy)
			}, parts: 2},
		{name: "last-private-link-gone", madeBy: []string{backlinkAliceMadeBy}, readers: []model.Actor{backlinkAlice, backlinkNobody},
			then: func(t *testing.T, tx pgx.Tx, comments []string) {
				execFixture(t, tx, "remove the comment's mention", `delete from refs where from_kind = 'comment' and from_id = $1`, comments[0])
			}, parts: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			newMarkSeed(t, database)
			var comments []string
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				for _, madeBy := range row.madeBy {
					comments = append(comments, privateCitation(t, tx, madeBy))
				}
			})
			worker := newBacklinkWorker(t, database, "definition")
			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, row.readers)
			if row.then != nil {
				before := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition)
				commitBacklinkWrite(t, database, func(tx pgx.Tx) { row.then(t, tx, comments) })
				settleBacklinks(t, database, worker)
				if after := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition); maps.Equal(after, before) {
					t.Errorf("the write after the first count left ACME-4's parts at %v", after)
				}
				requireBacklinkCountsAreQ(t, database, worker.Definition, row.readers)
			}
			if parts := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition); len(parts) != row.parts {
				t.Errorf("ACME-4 holds the parts %v, want %d", parts, row.parts)
			}
			if row.name == "same-person-two-credentials" {
				if cookie, session := backlinkPartOf(t, database.Pool, row.readers[0]), backlinkPartOf(t, database.Pool, row.readers[1]); cookie != session {
					t.Errorf("alice's cookie reads the part %s and her session the part %s, want one", cookie, session)
				}
			}
		})
	}
	t.Run("interaction-credential", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newMarkSeed(t, database)
		linkInteraction(t, database, backlinkAliceSessionMadeBy, "ACME-4")
		requireTheInteractionCounts(t, database.Pool, "ACME-4", backlinkAliceSession)
		cookie, session := baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkAlice)),
			baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkAliceSession))
		if public := baseBacklinkCount(t, database.Pool, "ACME-4", nil); cookie != public {
			t.Fatalf("alice's cookie counts %d of ACME-4 against Q(NULL) = %d: the interaction counts for a credential that did not ask it", cookie, public)
		}
		worker := newBacklinkWorker(t, database, "definition")
		settleBacklinks(t, database, worker)
		for _, reader := range []struct {
			name string
			who  model.Actor
			want int
		}{{"alice's session", backlinkAliceSession, session}, {"alice's cookie", backlinkAlice, cookie}} {
			if read, err := ReadStoredBacklinkCount(context.Background(), database.Pool, "ACME-4", worker.Definition, reader.who); err != nil || read != (StoredBacklinkCount{Count: reader.want, Stored: true}) {
				t.Errorf("%s's stored read of ACME-4 is %+v (%v), want its Q, %d", reader.name, read, err, reader.want)
			}
		}
		requireTheCredentialPart(t, database.Pool, "ACME-4", worker.Definition, backlinkAliceSession)
		requireBacklinkCountsAreQ(t, database, worker.Definition, []model.Actor{backlinkAliceSession, backlinkAlice, backlinkBob, backlinkNobody})
	})
	t.Run("author-and-interaction", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newMarkSeed(t, database)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) { privateCitation(t, tx, backlinkAliceMadeBy) })
		linkInteraction(t, database, backlinkAliceSessionMadeBy, "ACME-4")
		requireTheInteractionCounts(t, database.Pool, "ACME-4", backlinkAliceSession)
		author, _ := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkAliceSession))
		authored := author.Count(t, database.Pool, "ACME-4")
		if authored == 0 {
			t.Fatal("alice's reserved comment adds nothing to her author part of ACME-4: the row would hold no author part")
		}
		worker := newBacklinkWorker(t, database, "definition")
		settleBacklinks(t, database, worker)
		want := baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkAliceSession))
		if read, err := ReadStoredBacklinkCount(context.Background(), database.Pool, "ACME-4", worker.Definition, backlinkAliceSession); err != nil || read != (StoredBacklinkCount{Count: want, Stored: true}) {
			t.Errorf("alice's session's stored read of ACME-4 is %+v (%v), want Q(c) = %d", read, err, want)
		}
		if stored, ok := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition)[author.Key]; !ok || stored != authored {
			t.Errorf("definition %s stores alice's author part %s of ACME-4 as %d (stored %t), want Q bound as her alone less Q(NULL) = %d",
				worker.Definition, author.Key, stored, ok, authored)
		}
		requireTheCredentialPart(t, database.Pool, "ACME-4", worker.Definition, backlinkAliceSession)
		requireBacklinkCountsAreQ(t, database, worker.Definition, []model.Actor{backlinkAliceSession, backlinkAlice, backlinkBob, backlinkNobody})
	})
	t.Run("interaction-part-gone", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newMarkSeed(t, database)
		interaction := linkInteraction(t, database, backlinkAliceSessionMadeBy, "ACME-4")
		requireTheInteractionCounts(t, database.Pool, "ACME-4", backlinkAliceSession)
		worker := newBacklinkWorker(t, database, "definition")
		settleBacklinks(t, database, worker)
		requireTheCredentialPart(t, database.Pool, "ACME-4", worker.Definition, backlinkAliceSession)
		before := baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkAliceSession))
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "remove the interaction's link", `delete from refs where from_kind = $1 and from_id = $2`, graphstore.KindInteraction, interaction)
		})
		requireBacklinkQChanged(t, database, "ACME-4", VisibilityArg(backlinkAliceSession), before)
		settleBacklinks(t, database, worker)
		_, credential := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkAliceSession))
		if count, stored := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition)[credential.Key]; stored {
			t.Errorf("with the interaction's link gone definition %s still stores alice's session's credential part %s of ACME-4, %d", worker.Definition, credential.Key, count)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, []model.Actor{backlinkAliceSession, backlinkAlice, backlinkNobody})
	})
	t.Run("credential-without-author-part", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newMarkSeed(t, database)
		linkInteraction(t, database, backlinkProvedSessionMadeBy, "ACME-4")
		requireTheInteractionCounts(t, database.Pool, "ACME-4", backlinkProvedSession)
		author, credential := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkProvedSession))
		if authored := author.Count(t, database.Pool, "ACME-4"); authored != 0 {
			t.Fatalf("the proved session's author part of ACME-4 is %d: the row is of a credential whose author has no part", authored)
		}
		worker := newBacklinkWorker(t, database, "definition")
		settleBacklinks(t, database, worker)
		parts := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition)
		if count, stored := parts[author.Key]; stored {
			t.Errorf("definition %s stores the proved session's author part %s of ACME-4, %d, want none", worker.Definition, author.Key, count)
		}
		want := baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkProvedSession)) - baseBacklinkCount(t, database.Pool, "ACME-4", nil)
		if count, stored := parts[credential.Key]; !stored || count != want {
			t.Errorf("definition %s stores the proved session's credential part %s of ACME-4 as %d (stored %t), want Q(c) − Q(NULL) = %d",
				worker.Definition, credential.Key, count, stored, want)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, []model.Actor{backlinkProvedSession, {Kind: "session", ID: "s9"}, backlinkNobody})
	})
}

// The credentials the interaction rows reserve an interaction for, each with the made_by a write
// on it records: a session alice owns, which proves her as its author as her cookie
// (backlinkAlice) does, so the two read one author part and two credential parts; and a session
// the broker proved and nobody owns, whose author is the session itself.
var (
	backlinkAliceSession  = model.Actor{Kind: "session", ID: "alices-session", Owner: new("alice")}
	backlinkProvedSession = model.Actor{Kind: "session", ID: "s9", Proven: true}
)

const (
	backlinkAliceSessionMadeBy  = `{"kind":"session","id":"alices-session","owner":"alice"}`
	backlinkProvedSessionMadeBy = `{"kind":"session","id":"s9","proven":true}`
)

// linkInteraction commits an interaction reserved for the credential madeBy records and a refs
// row that links it into issue, and answers the interaction's id.
func linkInteraction(t *testing.T, database *store.Store, madeBy, issue string) string {
	t.Helper()
	var interaction string
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		if err := tx.QueryRow(context.Background(), `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, gen_random_uuid()::text, $1, 'author', 'live', now(), $2, 0) returning id
		`, graphstore.KindInteraction, madeBy).Scan(&interaction); err != nil {
			t.Fatalf("reserve an interaction for %s: %v", madeBy, err)
		}
		execFixture(t, tx, "link the interaction into "+issue, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ($1, $2, 'issue', $3, 'mentions')
		`, graphstore.KindInteraction, interaction, issue)
	})
	return interaction
}

// requireTheInteractionCounts fails t unless issue's Q(reader) is above Q(NULL) plus reader's
// author part: the interaction linked into it counts for reader, so a check of reader's credential
// part holds a part the count counts.
func requireTheInteractionCounts(t *testing.T, q store.Queryer, issue string, reader model.Actor) {
	t.Helper()
	credential := VisibilityArg(reader)
	author, _ := refstest.BacklinkReaderParts(t, q, credential)
	public, authored := baseBacklinkCount(t, q, issue, nil), author.Count(t, q, issue)
	if counted := baseBacklinkCount(t, q, issue, credential); counted <= public+authored {
		t.Fatalf("%s's Q(%+v) is %d, not above Q(NULL) = %d plus its author part %d: the interaction does not count for it",
			issue, reader, counted, public, authored)
	}
}

// requireTheCredentialPart fails t unless definition stores, of issue, reader's credential part:
// Q for reader's credential with no author bound less Q(NULL), which is not 0.
func requireTheCredentialPart(t *testing.T, q store.Queryer, issue, definition string, reader model.Actor) {
	t.Helper()
	_, credential := refstest.BacklinkReaderParts(t, q, VisibilityArg(reader))
	want := credential.Count(t, q, issue)
	if want == 0 {
		t.Fatalf("%+v's credential part of %s is 0 by the oracle: the check would hold no part", reader, issue)
	}
	if count, stored := storedBacklinkParts(t, q, issue, definition)[credential.Key]; !stored || count != want {
		t.Errorf("definition %s stores %+v's credential part %s of %s as %d (stored %t), want Q for the credential alone less Q(NULL) = %d",
			definition, reader, credential.Key, issue, count, stored, want)
	}
}

// citedByTheNotes writes, committed, the notes document's node reserved for alice and its
// mention of ACME-5, which the refs row names by the document's id and whose source is read
// through the document's ref_key, so the mention counts only for alice.
func citedByTheNotes(t *testing.T, database *store.Store, seed markSeed) {
	t.Helper()
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "reserve the notes for alice", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('artifact', $1, 'doc', 'author', 'live', now(), $2, 0)
		`, seed.notesRef, backlinkAliceMadeBy)
		execFixture(t, tx, "cite ACME-5 from the notes", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'issue', 'ACME-5', 'mentions')
		`, seed.notesID)
	})
}

// TestArtifactReaddressChangesAnotherIssue holds the artifact's marks: a document's mention of
// ACME-5, which only its author sees, is read through the document's ref_key; renaming the
// document moves that ref_key off its node, so the mention counts for every reader, a change of
// ACME-5's count that no row of the write names. The mark names the document by its id, which
// the worker turns into the issues the document's refs rows reach, and ACME-5's count is Q.
func TestArtifactReaddressChangesAnotherIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	citedByTheNotes(t, database, seed)
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	public := baseBacklinkCount(t, database.Pool, "ACME-5", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "rename the notes", `update artifacts set slug = 'renamed' where id = $1::uuid`, seed.notesID)
	})
	requireBacklinkQChanged(t, database, "ACME-5", nil, public)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestArtifactRemovedWithSurvivingRefs holds the same of a document's delete: its refs rows
// outlive it (no foreign key reaches them), and with no document to read the ref_key of, the
// mention only its author saw counts for every reader; the delete's mark names the document's
// id, which still reaches those rows, and ACME-5's count is Q.
func TestArtifactRemovedWithSurvivingRefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	citedByTheNotes(t, database, seed)
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	public := baseBacklinkCount(t, database.Pool, "ACME-5", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "delete the notes", `delete from artifacts where id = $1::uuid`, seed.notesID)
	})
	var surviving int
	if err := database.Pool.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, seed.notesID).Scan(&surviving); err != nil || surviving != 1 {
		t.Fatalf("the notes' refs rows after its delete: %d (%v), want its mention of ACME-5", surviving, err)
	}
	requireBacklinkQChanged(t, database, "ACME-5", nil, public)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

func TestMoveTargetOldAndNew(t *testing.T) {
	t.Parallel()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	old, moved := baseBacklinkCount(t, database.Pool, "ACME-3", nil), baseBacklinkCount(t, database.Pool, "ACME-5", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "move the comment's mention to ACME-5", `
			update refs set to_id = 'ACME-5' where from_kind = 'comment' and from_id = $1 and to_id = 'ACME-3'
		`, seed.comment)
	})
	requireBacklinkQChanged(t, database, "ACME-3", nil, old)
	requireBacklinkQChanged(t, database, "ACME-5", nil, moved)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-3", "ACME-5")
}

// TestOneStatementChangesSeveralNodeKinds holds the expansion of a mark that names nodes of
// several kinds at once: one statement reserves for carol a document's block, a comment's block
// and an issue's node; its one mark names the three, the worker turns each into the issues it
// reaches - the block's and the comment block's ACME-2, and ACME-1, the issue's parent - and each
// count is Q.
func TestOneStatementChangesSeveralNodeKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	commentBlock := itemBlockNodeID(ItemComment, seed.items[ItemComment][0], "b1")
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'ACME-2', 'issue', 'project', 'live', now(), $1, 0)
	`, backlinkAliceMadeBy); err != nil {
		t.Fatalf("store ACME-2's node: %v", err)
	}
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	parent, cited := baseBacklinkCount(t, database.Pool, "ACME-1", nil), baseBacklinkCount(t, database.Pool, "ACME-2", nil)
	marked := lastMark(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `
		update graph_nodes set visibility = 'author', made_by = $4
		where (kind, id) in (('block', $1), ('comment_block', $2), ('issue', $3))
	`, seed.specBlock, commentBlock, "ACME-2", backlinkCarolMadeBy); err != nil {
		t.Fatalf("reserve three nodes for carol: %v", err)
	}
	marks := readMarks(t, database.Pool, marked)
	if len(marks) != 1 {
		t.Fatalf("the one statement left\n%s\nwant one mark", marksText(marks))
	}
	kinds := map[string]bool{}
	for _, node := range marks[0].nodes {
		kinds[node[0]] = true
	}
	if !maps.Equal(kinds, map[string]bool{"block": true, "comment_block": true, "issue": true}) {
		t.Errorf("the one statement's mark names the node kinds %v, want the three", slices.Sorted(maps.Keys(kinds)))
	}
	requireBacklinkQChanged(t, database, "ACME-1", nil, parent)
	requireBacklinkQChanged(t, database, "ACME-2", nil, cited)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestNoticeOnlyAfterCommit holds the notice: the count's pg_notify on BacklinkCountsChannel is
// sent in the count's transaction, so a listener has it only after the commit. With the worker
// stopped after it stored, deleted and notified, a notification another connection sends then
// reaches the listener first; let go, the worker's notice follows, naming the issue, the
// definition and the generation another connection reads stored by then.
func TestNoticeOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the listener: %v", err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen `+BacklinkCountsChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _, _ = listener.Exec(context.Background(), `unlisten *`) }()
	citeFromTheComment(t, database, seed, "ACME-2")
	held := false
	worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point != backlinkCountAfterStoreAndDelete || issue != "ACME-2" {
			return nil
		}
		held = true
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'before the commit')`, BacklinkCountsChannel); err != nil {
			t.Fatalf("notify from another connection: %v", err)
		}
		notification, err := listener.Conn().WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for the first notification: %v", err)
		}
		if notification.Payload != "before the commit" {
			t.Errorf("before the count's commit the listener has %q, want the other connection's notification first", notification.Payload)
		}
		return nil
	}
	if _, err := worker.Pass(ctx); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if !held {
		t.Fatal("the pass never counted ACME-2")
	}
	notification, err := listener.Conn().WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the worker's notice: %v", err)
	}
	var notice struct {
		Issue      string `json:"i"`
		Definition string `json:"d"`
		Generation int64  `json:"g"`
	}
	if err := json.Unmarshal([]byte(notification.Payload), &notice); err != nil {
		t.Fatalf("the notice %q: %v", notification.Payload, err)
	}
	var generation int64
	if err := database.Pool.QueryRow(ctx, `
		select generation from issue_backlink_counts where issue_key = 'ACME-2' and definition_id = $1 and part = ''
	`, worker.Definition).Scan(&generation); err != nil {
		t.Fatalf("read ACME-2's stored generation: %v", err)
	}
	if notification.Channel != BacklinkCountsChannel || notice.Issue != "ACME-2" || notice.Definition != worker.Definition || notice.Generation != generation {
		t.Errorf("the worker's notice is %q on %s, want ACME-2, %s and the generation stored, %d", notification.Payload, notification.Channel, worker.Definition, generation)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-2")
}

// On a settled seed, a write that changes ACME-2's count and one pass send one notice,
// naming the generation stored; ACME-2 marked again with no write that changes any part
// (issue_backlink_mark_issues, as the claim hold and the sweep mark an issue) and one pass over
// that mark send none and write no part row, so every part keeps the generation and counted_at the
// first pass stored, and the pass still counts ACME-2 and acknowledges its mark. A notice is
// proved absent by a later action's effect (testwait, "Proving an absence"): Postgres hands a
// listener the notifications of the transactions it delivers them for in the order those
// transactions committed, so a notification another connection sends after the pass's commit
// reaches the listener after any notice the pass sent.
func TestAPassThatChangesNoPartSendsNoNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the listener: %v", err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen `+BacklinkCountsChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _, _ = listener.Exec(context.Background(), `unlisten *`) }()
	// noticesBefore sends marker from another connection, after the pass's commit, and answers
	// every notification the listener has before it.
	noticesBefore := func(marker string) []string {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, BacklinkCountsChannel, marker); err != nil {
			t.Fatalf("notify %q from another connection: %v", marker, err)
		}
		var notices []string
		for {
			notification, err := listener.Conn().WaitForNotification(testwait.Context(t))
			if err != nil {
				t.Fatalf("wait for the notification %q: %v", marker, err)
			}
			if notification.Payload == marker {
				return notices
			}
			notices = append(notices, notification.Payload)
		}
	}

	before := baseBacklinkCount(t, database.Pool, "ACME-2", nil)
	citeFromTheComment(t, database, seed, "ACME-2")
	requireBacklinkQChanged(t, database, "ACME-2", nil, before)
	if _, err := worker.Pass(ctx); err != nil {
		t.Fatalf("the pass after the write: %v", err)
	}
	stored := storedBacklinkRows(t, database.Pool, "ACME-2", worker.Definition)
	notices := noticesBefore("after the pass that counted the write")
	var notice struct {
		Issue      string `json:"i"`
		Definition string `json:"d"`
		Generation int64  `json:"g"`
	}
	if len(notices) != 1 {
		t.Fatalf("the pass after a write that changed ACME-2's count sent the notices %q, want one", notices)
	}
	if err := json.Unmarshal([]byte(notices[0]), &notice); err != nil {
		t.Fatalf("the notice %q: %v", notices[0], err)
	}
	if notice.Issue != "ACME-2" || notice.Definition != worker.Definition || notice.Generation != stored[""].generation {
		t.Errorf("the pass after the write sent %q, want ACME-2, %s and the generation stored, %d", notices[0], worker.Definition, stored[""].generation)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-2")

	markBacklinkIssue(t, database, "ACME-2")
	pass, err := worker.Pass(ctx)
	if err != nil {
		t.Fatalf("the pass after the mark: %v", err)
	}
	if pass.Counted != 1 || pass.Skipped != 0 {
		t.Errorf("the pass after the mark counted %d issues and skipped %d, want ACME-2 counted", pass.Counted, pass.Skipped)
	}
	if notices := noticesBefore("after the pass that counted no change"); len(notices) != 0 {
		t.Errorf("a pass that changed no part of ACME-2 sent the notices %q, want none", notices)
	}
	if after := storedBacklinkRows(t, database.Pool, "ACME-2", worker.Definition); !maps.EqualFunc(after, stored, backlinkStoredRow.equal) {
		t.Errorf("a pass that changed no part of ACME-2 left its parts %v, want the ones the pass before stored, %v", after, stored)
	}
	var marks int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from issue_backlink_issue_marks where definition_id = $1 and issue_key = 'ACME-2'
	`, worker.Definition).Scan(&marks); err != nil {
		t.Fatalf("read ACME-2's issue marks: %v", err)
	}
	if untaken, _ := backlinkOwed(t, database.Pool, worker.Definition); untaken != 0 || marks != 0 {
		t.Errorf("after a pass that changed no part of ACME-2 the definition has %d raw marks untaken and %d issue marks of ACME-2, want the mark acknowledged", untaken, marks)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-2")
}

// backlinkStoredRow is one part of an issue's stored count with what its pass stored beside it.
type backlinkStoredRow struct {
	count                     int
	generation                int64
	countedAt, firstCountedAt time.Time
}

func (r backlinkStoredRow) String() string {
	return fmt.Sprintf("{count %d, generation %d, counted_at %s, first_counted_at %s}",
		r.count, r.generation, r.countedAt.Format(time.RFC3339Nano), r.firstCountedAt.Format(time.RFC3339Nano))
}

func (r backlinkStoredRow) equal(other backlinkStoredRow) bool {
	return r.count == other.count && r.generation == other.generation &&
		r.countedAt.Equal(other.countedAt) && r.firstCountedAt.Equal(other.firstCountedAt)
}

// storedBacklinkRows is every part definition stores of issue, by part, read through q.
func storedBacklinkRows(t *testing.T, q store.Queryer, issue, definition string) map[string]backlinkStoredRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select part, count, generation, counted_at, first_counted_at from issue_backlink_counts
		where issue_key = $1 and definition_id = $2
	`, issue, definition)
	if err != nil {
		t.Fatalf("read %s's stored parts: %v", issue, err)
	}
	stored := map[string]backlinkStoredRow{}
	var part string
	var row backlinkStoredRow
	if _, err := pgx.ForEachRow(rows, []any{&part, &row.count, &row.generation, &row.countedAt, &row.firstCountedAt}, func() error {
		stored[part] = row
		return nil
	}); err != nil {
		t.Fatalf("read %s's stored parts: %v", issue, err)
	}
	if len(stored) == 0 {
		t.Fatalf("the definition stores no part of %s", issue)
	}
	return stored
}

// TestEventlessReindexKeepsQ holds the writers that append no event (group G of the writers'
// matrix), through G2, refs.ReindexOwed: a comment owed a re-index whose refs cite ACME-5 while
// its text cites ACME-4 is re-indexed with no event; its writes of refs and of the comment's
// blocks leave their marks, and each count is Q once the worker settles.
func TestEventlessReindexKeepsQ(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	var comment string
	var owed Owed
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		comment = createReferenceComment(t, tx, "ACME-1")
		execFixture(t, tx, "write the comment's text", `update comments set body = 'The plan is dispatch://ACME-4.' where id = $1::uuid`, comment)
		execFixture(t, tx, "write a stale mention", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-5', 'mentions')
		`, comment)
		owed = Owed{Queue: BlockGrammarOwed, Kind: "comment", ID: comment}
		if err := tx.QueryRow(ctx, `insert into block_grammar_owed (kind, id) values ('comment', $1::uuid) returning enqueued_at`, comment).Scan(&owed.EnqueuedAt); err != nil {
			t.Fatalf("owe the comment a re-index: %v", err)
		}
	})
	settleBacklinks(t, database, worker)
	stale, cited := baseBacklinkCount(t, database.Pool, "ACME-5", nil), baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	if indexed, err := ReindexOwed(ctx, database.Pool, owed, testOrigins); err != nil || !indexed {
		t.Fatalf("re-index the comment = %v (%v), want it indexed", indexed, err)
	}
	requireBacklinkQChanged(t, database, "ACME-5", nil, stale)
	requireBacklinkQChanged(t, database, "ACME-4", nil, cited)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestRebuildRefsKeepsQ holds H1, refs.RebuildAll, the rebuild-refs command's: it reindexes every
// source with no event and sweeps the orphans, so the seed's comment loses its mention of ACME-3,
// which its text does not hold, and a comment whose text cites ACME-4 gains it; each count is Q
// once the worker settles.
func TestRebuildRefsKeepsQ(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		comment := createReferenceComment(t, tx, "ACME-1")
		execFixture(t, tx, "write a text that cites ACME-4", `update comments set body = 'The plan is dispatch://ACME-4.' where id = $1::uuid`, comment)
	})
	settleBacklinks(t, database, worker)
	mentioned, cited := baseBacklinkCount(t, database.Pool, "ACME-3", nil), baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	if _, err := RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild the references: %v", err)
	}
	requireBacklinkQChanged(t, database, "ACME-3", nil, mentioned)
	requireBacklinkQChanged(t, database, "ACME-4", nil, cited)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestAnItemBlockMovedBetweenKeysMarksBothKeysIssues holds the item blocks' join key, for each
// item kind: a block whose references at its key (item, b1) cite ACME-4 and whose references at
// (item, b9) cite ACME-5 moves to b9 by an update of block_id alone, its node unchanged; the move
// changes both counts, the mark names both keys, and each count is Q once the worker settles.
func TestAnItemBlockMovedBetweenKeysMarksBothKeysIssues(t *testing.T) {
	t.Parallel()
	for _, kind := range itemKinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seed := newBacklinkSeed(t, database)
			tables, err := kind.tables()
			if err != nil {
				t.Fatal(err)
			}
			item := seed.items[kind][1]
			node := itemBlockNodeID(kind, item, "b1")
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				insertItemBlock(t, tx, kind, item, "b1", 0)
				insertItemBlockRef(t, tx, kind, item, "b1", "issue", "ACME-4")
				execFixture(t, tx, "cite ACME-5 at the key b9", `insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b9', $2, 'issue', 'ACME-5', 'mentions')`, item, node)
			})
			worker := newBacklinkWorker(t, database, "definition")
			settleBacklinks(t, database, worker)
			left, reached := baseBacklinkCount(t, database.Pool, "ACME-4", nil), baseBacklinkCount(t, database.Pool, "ACME-5", nil)
			// The guard of the ask's kept count refuses an ask_blocks row whose node_id is not
			// ask/<ask_id>#<block_id>, so an ask's block moves with its node.
			move := ``
			if kind == ItemAsk {
				move = `, node_id = 'ask/' || ask_id || '#b9'`
			}
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				execFixture(t, tx, "move the block to b9", `update `+tables.blocks+` set block_id = 'b9'`+move+` where `+tables.item+` = $1::uuid and block_id = 'b1'`, item)
			})
			requireBacklinkQChanged(t, database, "ACME-4", nil, left)
			requireBacklinkQChanged(t, database, "ACME-5", nil, reached)
			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-4", "ACME-5")
		})
	}
}
