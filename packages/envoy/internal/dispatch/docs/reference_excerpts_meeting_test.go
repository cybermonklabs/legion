package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheExcerptReconciliationMeetsANewVersionOfAFileAtTheFile: a document names two blocks of one file of a conversation,
// so the record of its excerpts and a new version of the file write the same two references.
func TestTheExcerptReconciliationMeetsANewVersionOfAFileAtTheFile(t *testing.T) {
	t.Parallel()
	for name, meet := range map[string]func(lockstep.Meeting, testing.TB, context.Context, *store.Store){
		"the record first":      lockstep.Meeting.WriteFirst,
		"the new version first": lockstep.Meeting.ChangeFirst,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, service := blockIndexService(t)
			file, newVersion := lockstep.ConversationFile(t, ctx, database)
			document := createOwedDocument(t, database, service, "CORE-1", "", "cites-a-file", "Cites a file.\n", "")
			settle(t, database, document)
			if _, err := database.Pool.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id) values
					('artifact', $1, 'block', $2 || '#one'), ('artifact', $1, 'block', $2 || '#two')
			`, document, file); err != nil {
				t.Fatalf("store two references without an excerpt: %v", err)
			}
			meet(lockstep.Meeting{
				Links:    "refs",
				Link:     `select 1 from refs where from_kind = 'artifact' and from_id = $1 and to_id = $2 for update`,
				LinkArgs: []any{document, file + "#two"},
				Write: func(ctx context.Context) error {
					outcome, err := service.recordReconciledExcerpts(ctx, refs.ExcerptDrift{FromID: document, Version: 1}, nil, nil, pmdoc.ServedSchema())
					if err == nil && outcome != excerptRecorded {
						err = fmt.Errorf("the record of the document's excerpts answered %d, want it recorded", outcome)
					}
					return err
				},
				Change: newVersion,
			}, t, ctx, database)
		})
	}
}
