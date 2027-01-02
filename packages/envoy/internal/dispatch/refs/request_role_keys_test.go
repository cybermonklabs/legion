//go:build testhooks

package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestTheReadsThatWorkOutAKeyKeepTheirIndexesUnderRowPolicies sends each read that works out the key of a row as the tables'
// owner and as the role of requests. Both get the same answer, and the second loses no index.
func TestTheReadsThatWorkOutAKeyKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	pool := fixture.database.Pool
	var ask, comment, document, refKey, run string
	if err := pool.QueryRow(t.Context(), `select (select min(id::text) from asks), (select min(id::text) from comments),
		(select id::text from artifacts where ref_key = 'ACME-1/attached-md'), 'ACME-1/attached-md'`).Scan(&ask, &comment, &document, &refKey); err != nil {
		t.Fatalf("name the rows to read: %v", err)
	}
	reader := referencedByBob
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		run, _ = seedShortCardReplayRun(t, t.Context(), tx, reader.who)
		_, err := tx.Exec(t.Context(), `
			with edited as (update comments set edited_at = now() where id::text = $2),
			mentioned as (insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $3, 'artifact', $4, 'mentions'))
			insert into going_request_sources (request_id, kind, item_id) values ($5, 'ask', $1), ($5, 'comment', $2), ($5, 'document', $3)`,
			ask, comment, document, refKey, run)
		return err
	}); err != nil {
		t.Fatalf("seed a correction, a mention and a short answer: %v", err)
	}
	who := reader.actor()
	writer := who
	writer.Credential = &model.Credential{Scopes: []string{model.ScopePerson}}
	prefixes := []ShortID{{Kind: "ask", Prefix: ask[:8]}, {Kind: "comment", Prefix: comment[:8]}, {Kind: "artifact", Prefix: document[:8]}}
	marked := map[ItemKind][]string{ItemComment: {comment, "no id"}, ItemMessage: {comment}}
	pointers := []pmdoc.BlockPointer{{Target: text.Ref{Kind: "block", IssueKey: "ACME-1", ID: "attached-md", Block: "b1"}}}

	reads := map[string]func(ctx context.Context, q *store.Pool) (any, error){
		"the items that short ids name": func(ctx context.Context, q *store.Pool) (any, error) {
			whole, _, err := ResolvePrefixes(ctx, q, &who, reader.viewer, prefixes)
			return whole, err
		},
		"the corrected posts of events": func(ctx context.Context, q *store.Pool) (any, error) {
			return ReadEventPostMarks(ctx, q, marked)
		},
		"what a document mentions": func(ctx context.Context, q *store.Pool) (any, error) {
			return Outgoing(ctx, q, who, document)
		},
		"the source of a copied question": func(ctx context.Context, q *store.Pool) (any, error) {
			return copiedQuestions(ctx, q, reader.viewer, &who, QuestionMapMeta{
				document: document, pendingCopies: []pendingCopy{{ask: ask, blocks: []string{"b1"}}}, Questions: map[string]text.Ref{},
			})
		},
		"the sources of a short answer": func(ctx context.Context, q *store.Pool) (any, error) {
			return ShortCardSourcesReadable(ctx, q, reader.viewer, run)
		},
		"the blocks that a server's write points at": func(ctx context.Context, q *store.Pool) (any, error) {
			_, targets, err := BlockTargets(ctx, q, document, DocumentAddress{RefKey: "ACME-3/other-md", IssueKey: "ACME-3"}, nil, pointers, who)
			return targets, err
		},
		"the blocks that a person's write points at": func(ctx context.Context, q *store.Pool) (any, error) {
			_, targets, err := BlockTargets(ctx, q, document, DocumentAddress{RefKey: "ACME-3/other-md", IssueKey: "ACME-3"}, nil, pointers, writer)
			return targets, err
		},
	}
	request := storetest.Request(t, fixture.database)
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	asRequest := store.WithViewer(judged, store.Viewer{Person: reader.viewer.Person, Sees: reader.viewer.Sees, Open: reader.viewer.Open})
	for name, read := range reads {
		want, err := read(t.Context(), pool)
		if err != nil {
			t.Fatalf("read %s as the owner: %v", name, err)
		}
		if answer := reflect.ValueOf(want); (answer.Kind() == reflect.Map || answer.Kind() == reflect.Slice) && answer.Len() == 0 || want == any(false) {
			t.Errorf("%s: %v, want an answer", name, want)
		}
		got, err := read(asRequest, request.Pool)
		if err != nil {
			t.Fatalf("read %s as the role of requests: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %+v, want the owner's answer, %+v", name, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
