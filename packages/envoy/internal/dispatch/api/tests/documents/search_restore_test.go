//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	searchmodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func completeUpkeepSwitch(t *testing.T, db *store.Store, documents *docs.Service) {
	t.Helper()
	apitest.ApplySearchUpkeep(t, db)
	var repair docs.WindowMembershipRepair
	storetest.CompleteWindowMembership(t, db, func(ctx context.Context) error {
		_, err := documents.ReconcileWindowMembership(ctx, &repair)
		return err
	})
	var switched bool
	if err := db.Pool.QueryRow(t.Context(), `select search_upkeep_has_switched()`).Scan(&switched); err != nil || !switched {
		t.Fatalf("the activated source records its permanent switch: %t, %v", switched, err)
	}
}

func completeUpkeepRemoval(t *testing.T, db *store.Store, documents *docs.Service) {
	t.Helper()
	completeUpkeepSwitch(t, db, documents)
	retireOlderUpkeep(t, db)
}

func retireOlderUpkeep(t *testing.T, db *store.Store) {
	t.Helper()
	var retired error
	testwait.Until(t, "the older search upkeep to be removed", func() (error, bool) {
		_, retired = db.RetireSearchUpkeep(t.Context())
		return retired, !errors.Is(retired, store.ErrUpkeepRetirementDeferred) && !errors.Is(retired, store.ErrIndexRetirementDeferred)
	})
	if retired != nil {
		t.Fatalf("remove the older search upkeep: %v", retired)
	}
	if standing, err := store.RetiredUpkeepStanding(t.Context(), db.Pool); err != nil || len(standing) != 0 {
		t.Fatalf("after the removal %q of the older search upkeep stand: %v", standing, err)
	}
}

type upkeepSource struct {
	name     string
	open     func(*testing.T) *store.Store
	complete func(*testing.T, *store.Store, *docs.Service)
	lacks    []int
	upgrade  func(*testing.T, *store.Store)
}

func openCurrent(t *testing.T) *store.Store { return storetest.Open(t) }

const (
	upkeepSwitchFunctions           = 20261230232000
	issueBlockerDeliveriesMigration = 20261231222745
)

func openBefore(version int) func(*testing.T) *store.Store {
	return func(t *testing.T) *store.Store {
		t.Helper()
		earlier := storetest.OpenThrough(t, storetest.MigrationBefore(t, version))
		if _, err := storetest.MigrateVersions(t.Context(), earlier, []int{issueBlockerDeliveriesMigration}); err != nil {
			t.Fatalf("add the function that this build's issue answers call: %v", err)
		}
		if _, err := earlier.BuildSearchIndexes(t.Context()); err != nil {
			t.Fatalf("build the search indexes of the schema before %d: %v", version, err)
		}
		return earlier
	}
}

<<<<<<< e5652a2777c3dac7b50789089055249bfac2e463
func openBeforeUpkeepSwitch(t *testing.T) *store.Store {
	t.Helper()
	earlier := storetest.OpenWithout(t, upkeepSwitchFunctions)
	if _, err := earlier.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatalf("build the search indexes of the schema without %d: %v", upkeepSwitchFunctions, err)
=======
func openWithout(lacks []int) func(*testing.T) *store.Store {
	return func(t *testing.T) *store.Store {
		t.Helper()
		earlier := storetest.OpenThrough(t, storetest.MigrationBefore(t, lacks[0]))
		embedded, err := store.EmbeddedMigrations()
		if err != nil {
			t.Fatal(err)
		}
		later := slices.DeleteFunc(storetest.VersionsWithout(embedded, lacks...), func(version int) bool { return version < lacks[0] })
		if _, err := storetest.MigrateVersions(t.Context(), earlier, later); err != nil {
			t.Fatalf("apply every migration above %d but %v: %v", lacks[0], lacks, err)
		}
		if _, err := earlier.BuildSearchIndexes(t.Context()); err != nil {
			t.Fatalf("build the search indexes of the schema without %v: %v", lacks, err)
		}
		return earlier
>>>>>>> 6c8b15dd490049a83a0ca3590daa42c4bd5de522
	}
	return earlier
}

func recordedOf(t *testing.T, db *store.Store, versions []int) []int {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select version from schema_migrations where version = any($1) order by version`, versions)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return recorded
}

func upkeepSources() []upkeepSource {
	return []upkeepSource{
		{name: "expand", open: openCurrent},
		{name: "contract", open: func(t *testing.T) *store.Store {
			db := storetest.Open(t)
			if _, err := db.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
				t.Fatal(err)
			}
			return db
		}},
		{name: "contraction/before", open: openBeforeUpkeepSwitch, lacks: []int{upkeepSwitchFunctions}},
		{name: "contraction/after", open: openCurrent, complete: completeUpkeepSwitch},
		{name: "removal/before", open: openCurrent, complete: completeUpkeepSwitch, upgrade: retireOlderUpkeep},
		{name: "removal/after", open: openCurrent, complete: completeUpkeepRemoval},
	}
}

func (s upkeepSource) serve(t *testing.T, embedder embed.Embedder) (*store.Store, http.Handler) {
	t.Helper()
	db := s.open(t)
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: db, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
	if s.complete != nil {
		s.complete(t, db, testserver.DocumentServiceIn(t, deps.Docs))
	}
	return db, handler
}

func (s upkeepSource) migrateCopy(t *testing.T, restored *store.Store) {
	t.Helper()
	if held := recordedOf(t, restored, s.lacks); len(held) != 0 {
		t.Fatalf("the restored dump records %v, want a source that lacks %v", held, s.lacks)
	}
	if err := restored.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the restored copy: %v", err)
	}
	if applied := recordedOf(t, restored, s.lacks); !slices.Equal(applied, s.lacks) {
		t.Fatalf("the migrated copy records %v, want the migrations %v that its source lacks", applied, s.lacks)
	}
	if s.upgrade != nil {
		s.upgrade(t, restored)
	}
}

func restoreDumpOf(t *testing.T, source *store.Store) *store.Store {
	t.Helper()
	clients := storetest.RequireClients(t, source)
	restored, err := store.Open(t.Context(), clients.Restore(t, clients.Dump(t, source)))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restored.Pool.Close)
	return storetest.WithTestDeadline(t, restored)
}

const waitingWindow, waitingWindowText = "restored#1", "A waiting window"

func enqueueWaitingWindow(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `select embedding_windows_enqueue('document_block', 'restored', $1::jsonb)`,
		`[{"suffix":"1","text":"`+waitingWindowText+`","covers":["b1"]}]`); err != nil {
		t.Fatalf("enqueue the waiting window: %v", err)
	}
}

func queuedItems(t *testing.T, db *store.Store) []string {
	t.Helper()
	var items []string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(kind||'/'||id order by kind,id), '{}')
		from embedding_queue`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	return items
}

func requireWaitingTextsStored(t *testing.T, db *store.Store, issue, issueText string) {
	t.Helper()
	for _, waited := range []struct{ kind, id, text string }{
		{"issue", issue, issueText},
		{"document_block", waitingWindow, waitingWindowText},
	} {
		var stored bool
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select embedded_hash = content_hash
				and content_hash = encode(sha256(convert_to($3, 'UTF8')), 'hex')
			from embeddings where kind = $1 and id = $2 and embedding is not null), false)`,
			waited.kind, waited.id, waited.text).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !stored {
			t.Errorf("the restored database stores no vector of %s/%s's waiting text %q", waited.kind, waited.id, waited.text)
		}
	}
	if left := queuedItems(t, db); len(left) != 0 {
		t.Errorf("the restored queue still holds %v, want it empty", left)
	}
}

func requireOlderTextsWaiting(t *testing.T, db *store.Store, issue, issueText string) {
	t.Helper()
	var texts []string
	if err := db.Pool.QueryRow(t.Context(), `select array_agg(text_snapshot order by kind)
		from embeddings where embedded_hash is distinct from content_hash`).Scan(&texts); err != nil {
		t.Fatal(err)
	}
	if want := []string{waitingWindowText, issueText}; !slices.Equal(texts, want) {
		t.Errorf("the texts that wait in the older upkeep are %q, want those of %s and %s: %q", texts, waitingWindow, issue, want)
	}
}

func TestARestoredDumpServesTheSameReads(t *testing.T) {
	t.Parallel()
	for _, dumped := range upkeepSources() {
		t.Run(dumped.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				apitest.IssueEmbeddingText("First title", "One body."):  apitest.AngledVector(0.97, 2),
				apitest.IssueEmbeddingText("Second title", "Two body."): apitest.AngledVector(0.77, 3),
				"querysuffix": apitest.QueryVector(),
			}}
			source, writer := dumped.serve(t, embedder)
			first := apitest.CreateInteractionIssue(t, writer, "DFST", "First title", "One body.")
			second := apitest.CreateInteractionIssue(t, writer, "DSND", "Second title", "Two body.")
			apitest.ProcessAllPending(t, source, embedder)
			pending := apitest.CreateInteractionIssue(t, writer, "DUMP", "Pending title", "Still waiting.")
			enqueueWaitingWindow(t, source)
			apitest.ApplySearchUpkeep(t, source)
			if _, err := source.Pool.Exec(ctx, `create function public.now() returns timestamptz
				language sql stable as $$select timestamptz '2100-01-01 00:00:00Z'$$`); err != nil {
				t.Fatal(err)
			}
			restored := restoreDumpOf(t, source)
			dumped.migrateCopy(t, restored)
			read := func(db *store.Store) ([]string, searchmodel.SearchCoverage, []string) {
				t.Helper()
				reader := &store.Store{Pool: storetest.Traced(t, db.Pool, nil, map[string]string{
					"search_path": "public, pg_catalog", "enable_indexscan": "off", "enable_bitmapscan": "off",
				})}
				var now time.Time
				if err := reader.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil || now.Year() != 2100 {
					t.Fatalf("coverage clock = %v: %v", now, err)
				}
				handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: reader, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, DocumentClock: clocktest.Held()})
				result := apitest.SearchResponse(t, handler, "q=querysuffix")
				var ranked []string
				for _, hit := range result.Results {
					ranked = append(ranked, hit.ID)
				}
				if result.Degraded != "" {
					t.Fatalf("restored search degraded: %q", result.Degraded)
				}
				return ranked, apitest.SearchCoverageResponse(t, handler), queuedItems(t, db)
			}
			wantRank, wantCoverage, wantQueue := read(source)
			gotRank, gotCoverage, gotQueue := read(restored)
			if !slices.Equal(wantRank, []string{first.Key, second.Key}) || !slices.Equal(gotRank, wantRank) {
				t.Errorf("ranked ids before dump %v, after restore %v; want [%s %s] in both", wantRank, gotRank, first.Key, second.Key)
			}
			if !reflect.DeepEqual(gotCoverage, wantCoverage) || wantCoverage.Kinds.Issue.OldestLackingSeconds == nil ||
				wantCoverage.Kinds.DocumentBlock.OldestLackingSeconds == nil {
				t.Errorf("restored coverage differs: before %+v, after %+v", wantCoverage, gotCoverage)
			}
			waiting := []string{"document_block/" + waitingWindow, "issue/" + pending.Key}
			if !slices.Equal(wantQueue, waiting) || !slices.Equal(gotQueue, wantQueue) {
				t.Errorf("waiting before dump %v, after restore %v, want %v in both", wantQueue, gotQueue, waiting)
			}
			deps, release := apitest.HeldSearchQueue(t, restored, embedder)
			defer release()
			if n, failed, blocked, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil || n != len(waiting) || failed != 0 || blocked {
				t.Errorf("the restored queue stored %d, failed %d, blocked %t: %v; want %d stored", n, failed, blocked, err, len(waiting))
			}
			requireWaitingTextsStored(t, restored, pending.Key, apitest.IssueEmbeddingText("Pending title", "Still waiting."))
		})
	}
}

const beforeSwitchPreparation = 20261230225000

func TestADumpFromBeforeTheSwitchPreparationKeepsItsTextsAndVectors(t *testing.T) {
	t.Parallel()
	for _, activated := range []bool{false, true} {
		t.Run(fmt.Sprintf("activated=%t", activated), func(t *testing.T) {
			t.Parallel()
			source := openBefore(beforeSwitchPreparation)(t)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := source.Pool.Exec(t.Context(), sql, args...); err != nil {
					t.Fatalf("%v\n%s", err, sql)
				}
			}
			const waiting = "OLDD-3"
			exec(`insert into projects (key, name, default_assignee) values ('OLDD', 'An older dump', 'alice')`)
			exec(`insert into issues (key, project_key, number, title, created_by, rank)
				select 'OLDD-' || g, 'OLDD', g, 'An older title ' || g, '{"kind":"user","id":"alice"}', 'A'
				from generate_series(1, 3) g`)
			exec(`select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, waitingWindow, waitingWindowText)
			exec(`update embeddings set embedding = $1::vector, embedded_hash = content_hash, model = $2, embedded_at = now()
				where kind = 'issue' and id <> $3`, embed.Literal(apitest.AngledVector(0.97, 2)), embed.BedrockModel, waiting)
			if activated {
				exec(`insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key, pending_since)
					select kind, id, text_snapshot, content_hash, covers, project_key, pending_since
					from embeddings where embedded_hash is distinct from content_hash`)
				exec(`update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
			}
			exec(`update issues set title = 'A renamed older title' where key = $1`, waiting)
			vectors := func(db *store.Store) []string {
				t.Helper()
				var rows []string
				if err := db.Pool.QueryRow(t.Context(), `select array_agg(concat_ws(' ', id, model, embedded_hash,
						content_hash, embedded_at at time zone 'UTC', embedding, text_snapshot) order by id)
					from embeddings where kind = 'issue' and id <> $1`, waiting).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			want := vectors(source)
			var renamed string
			if err := source.Pool.QueryRow(t.Context(), `select issue_embedding_text(title, issue_embedding_spec(key))
				from issues where key = $1`, waiting).Scan(&renamed); err != nil {
				t.Fatal(err)
			}
			restored := restoreDumpOf(t, source)
			err := restored.Migrate(t.Context())
			if activated {
				if err != nil {
					t.Fatalf("migrate the restored copy: %v", err)
				}
				apitest.ProcessAllPending(t, restored, &apitest.FakeEmbedder{})
				requireWaitingTextsStored(t, restored, waiting, renamed)
			} else {
				if refused := "document_block " + waitingWindow; !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), refused) {
					t.Fatalf("migrate a restored copy whose older upkeep owes a window: %v, want SQLSTATE 55000 and %q", err, refused)
				}
				requireOlderTextsWaiting(t, restored, waiting, renamed)
			}
			if got := vectors(restored); len(want) != 2 || !slices.Equal(got, want) {
				t.Errorf("the restored vectors are %.200q, want the source's %.200q", got, want)
			}
		})
	}
}

func TestARestoreWhoseMarksAreAboveItsTransactionCounterAppliesThem(t *testing.T) {
	t.Parallel()
	for _, dumped := range upkeepSources() {
		t.Run(dumped.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			renamed := apitest.IssueEmbeddingText("Renamed title", "One body.")
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{renamed: apitest.AngledVector(0.77, 3)}}
			source, writer := dumped.serve(t, embedder)
			issue := apitest.CreateInteractionIssue(t, writer, "RCTR", "First title", "One body.")
			apitest.ProcessAllPending(t, source, embedder)
			if _, err := source.Pool.Exec(ctx, `update issues set title = 'Renamed title' where key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			apitest.CreateInteractionIssue(t, writer, "RCTS", "Second title", "Two body.")
			enqueueWaitingWindow(t, source)

			restored := restoreDumpOf(t, source)
			var sources []string
			if err := restored.Pool.QueryRow(ctx, `with raised as (
					update search_upkeep_marks set xid = (pg_current_xact_id()::text::numeric + 1000000 + id)::text::xid8
					where source = any($1) returning source)
				select coalesce(array_agg(distinct source order by source), '{}') from raised`, upkeep.OwnSources).Scan(&sources); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"count", "issue_text", "window"} {
				if !slices.Contains(sources, want) {
					t.Fatalf("the restored database waits with marks of %v, want %q among them", sources, want)
				}
			}
			dumped.migrateCopy(t, restored)

			apitest.ProcessAllPending(t, restored, embedder)
			requireWaitingTextsStored(t, restored, issue.Key, renamed)
		})
	}
}
