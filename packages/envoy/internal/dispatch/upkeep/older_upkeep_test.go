package upkeep_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const olderWindow = `select embeddings_enqueue_window('document_block', $1, 'Text only the older release recorded', array['b1'])`

const queueOldItem = `insert into embedding_queue as q (kind, id, text_snapshot, content_hash, covers, project_key, dead, dead_model)
	select kind, id, text_snapshot, content_hash, covers, project_key, dead, dead_model from embeddings where kind = $1 and id = $2
	on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
		covers = excluded.covers, dead = excluded.dead, dead_model = excluded.dead_model`

func queueRemovedWindow(t *testing.T, f *fixture, artifact string) string {
	t.Helper()
	window := artifact + "#b1"
	exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1,
		'[{"suffix":"b1","text":"Text that was removed","covers":["b1"]}]')`, artifact)
	exec(t, f.Pool, `delete from embeddings where kind = 'document_block' and id = $1`, window)
	return window
}

// An activation that went on would leave the item for no release to embed or to count as failed, since
// the switch it writes is permanent and the columns that record the item are then dropped.
func TestAnActivationRefusesWorkThatOnlyTheOlderUpkeepRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind string
		record     func(t *testing.T, f *fixture, id string)
	}{
		{"a waiting window", "document_block", func(t *testing.T, f *fixture, id string) {
			exec(t, f.Pool, olderWindow, id)
		}},
		{"a dead window", "document_block", func(t *testing.T, f *fixture, id string) {
			exec(t, f.Pool, olderWindow, id)
			exec(t, f.Pool, `update embeddings set dead = true, dead_model = 'test-model' where kind = 'document_block' and id = $1`, id)
		}},
		{"a dead window the queue holds as waiting", "document_block", func(t *testing.T, f *fixture, id string) {
			exec(t, f.Pool, olderWindow, id)
			exec(t, f.Pool, queueOldItem, "document_block", id)
			exec(t, f.Pool, `update embeddings set dead = true, dead_model = 'test-model' where kind = 'document_block' and id = $1`, id)
		}},
		{"a newer text of a queued window", "document_block", func(t *testing.T, f *fixture, id string) {
			exec(t, f.Pool, olderWindow, id)
			exec(t, f.Pool, queueOldItem, "document_block", id)
			exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, 'A newer text', array['b1'])`, id)
			exec(t, f.Pool, `update embeddings set embedding = $2::text::vector, embedded_hash = content_hash, model = 'test-model'
				where kind = 'document_block' and id = $1`, id, vector)
		}},
		{"a dead issue", "issue", func(t *testing.T, f *fixture, id string) {
			exec(t, f.Pool, `update embeddings set dead = true, dead_model = 'test-model' where kind = 'issue' and id = $1`, id)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := openFixture(t, false)
			f.api(t)
			issue := f.create(t, "The owner of the older work", "")
			id := issue.Key
			if row.kind != "issue" {
				id = issue.PrimaryArtifactID + "#b1"
			}
			row.record(t, f, id)
			const recorded = `select to_jsonb(e)::text from embeddings e where kind = $1 and id = $2`
			before := textAt(t, f, recorded, row.kind, id)

			w, _ := f.worker(t)
			err := w.Activate(t.Context())
			for _, want := range []string{id, "20261230232000_search_upkeep_switch_functions", "search_upkeep_state.activated_at"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("activation = %v, want a refusal that names %q", err, want)
				}
			}
			if n := number(t, f, `select count(*) from search_upkeep_state where marking or activated_at is not null`); n != 0 {
				t.Fatal("the refused activation left marking on or the state activated")
			}
			gate(t, f, false, true)
			requireNoMarkLeft(t, f)
			if after := textAt(t, f, recorded, row.kind, id); after != before {
				t.Fatalf("the refused activation changed the older record:\nbefore %s\nafter  %s", before, after)
			}

			exec(t, f.Pool, queueOldItem, row.kind, id)
			must(t, w.Activate(t.Context()))
			gate(t, f, true, false)
			drain(t, w, f)
			requireHeadCounts(t, f)
		})
	}
}

// A writer that is open when the activation first checks can still commit work for the older upkeep
// alone. The activation waits for that writer, so its second check finds the work.
func TestTheActivationChecksTheOlderUpkeepAgainBeforeItSwitches(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	window := f.create(t, "The owner of the older work", "").PrimaryArtifactID + "#b1"
	writer := begin(t, f, pgx.ReadCommitted)
	exec(t, writer, olderWindow, window)
	w, _ := f.worker(t)
	activation := async(func() error { return w.Activate(t.Context()) })
	testwait.Eventually(t, "the activation to pass its first check and begin marking for its holder", func() bool {
		return number(t, f, `select count(*) from search_upkeep_state where marking and holder is not null`) == 1
	})
	must(t, writer.Commit(t.Context()))
	if err := testwait.Receive(t, "the activation to answer once the writer committed", activation); err == nil || !strings.Contains(err.Error(), window) {
		t.Fatalf("activation = %v, want a refusal that names %s", err, window)
	}
	gate(t, f, false, true)
	if n := number(t, f, `select count(*) from search_upkeep_switched`); n != 0 {
		t.Fatal("the refused activation wrote the permanent switch")
	}
}

func TestTheCoveragePassQueuesAnIssueOnlyTheOlderUpkeepRecorded(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	edited := f.create(t, "Queued before the edit", "")
	exec(t, f.Pool, queueOldItem, "issue", edited.Key)
	older := registerOlder(t, f)
	w, _ := f.worker(t)
	must(t, w.GateOff(t.Context()))
	f.title(t, edited.Key, "Edited beside the older process")
	created := f.create(t, "Created beside the older process", "")
	olderGone(t, f, older)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	if got := textAt(t, f, `select string_agg(text_snapshot, ',') from embedding_queue where kind = 'issue'`); got != "Queued before the edit" {
		t.Fatalf("the queue holds the issue texts %q before the coverage pass, want the one text from before the edit, or this test proves nothing of the pass", got)
	}

	must(t, embedqueue.Cover(t.Context(), f.embedding(t, embed.NewDev())))
	requireQueue(t, f, edited.Key, "Edited beside the older process")
	requireQueue(t, f, created.Key, "Created beside the older process")
	drain(t, w, f)
	requireHeadCounts(t, f)
}

// Embedding a removed window would make search find a text that no document holds.
func TestTheActivationDropsAQueuedWindowWhoseTextIsGone(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	removed := queueRemovedWindow(t, f, f.create(t, "The owner of a removed window", "").PrimaryArtifactID)
	kept := f.create(t, "The owner of a window with its text", "").PrimaryArtifactID
	exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"b1","text":"Text that stands","covers":["b1"]}]')`, kept)

	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	if got := textAt(t, f, `select string_agg(id, ',' order by id) from embedding_queue where kind = 'document_block'`); got != kept+"#b1" {
		t.Fatalf("the queue holds the windows %q after the activation, want %q alone and not the removed %q", got, kept+"#b1", removed)
	}
	requireHeadCounts(t, f)
}

func TestTheActivationStartsAgainWhileAWriterHoldsARemovedWindow(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"owner lock", "upkeep slot"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := openFixture(t, false)
			f.api(t)
			issue := f.create(t, "The owner of a removed window", "")
			window := queueRemovedWindow(t, f, issue.PrimaryArtifactID)
			writer := begin(t, f, pgx.ReadCommitted)
			if held == "owner lock" {
				must(t, store.LockOwners(ctx, writer, store.IssueOwner(issue.Key)))
			} else {
				storetest.HoldUpkeepSlot(t, writer, "document_block", issue.PrimaryArtifactID)
			}

			w, _ := f.worker(t)
			w.ReadActivityFrom(fmt.Sprintf(`(select pid, datname, usesysid,
					case when pid = %d then 'autovacuum worker' else backend_type end as backend_type
				from pg_catalog.pg_stat_activity)`, txPID(t, writer)))
			err := testwait.Receive(t, "the activation to return while a writer holds the window's "+held, async(func() error { return w.Activate(ctx) }))
			if err == nil || !strings.Contains(err.Error(), held) {
				t.Fatalf("activation = %v, want it to stop at the held %s", err, held)
			}
			gate(t, f, false, true)
			const queued = `select count(*) from embedding_queue where kind = 'document_block' and id = $1`
			if n := number(t, f, queued, window); n != 1 {
				t.Fatalf("the queue holds %d rows of the held window, want its 1", n)
			}

			must(t, writer.Rollback(ctx))
			must(t, w.Activate(ctx))
			gate(t, f, true, false)
			if n := number(t, f, queued, window); n != 0 {
				t.Fatalf("the activation left %d rows of the removed window once it was free, want none", n)
			}
		})
	}
}

// Each refusal deletes the marks that stand, so a mark that goes away shows that another one ran.
func TestARunOfRefusedActivationsWarnsOnce(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	window := f.create(t, "The owner of the older work", "").PrimaryArtifactID + "#b1"
	exec(t, f.Pool, olderWindow, window)
	var output logtest.Buffer
	f.start(t, slog.New(slog.NewTextHandler(&output, nil)))
	logtest.AwaitLogged(t, &output, "the refusal", window)
	for range 2 {
		addMarks(t, f, 1)
		testwait.Eventually(t, "a later refusal to delete the mark", func() bool {
			return number(t, f, ownMarks, upkeep.OwnSources) == 0
		})
	}
	if n := strings.Count(output.String(), "work did not commit"); n != 1 {
		t.Fatalf("three refused activations logged %d warnings, want 1:\n%s", n, output.String())
	}

	exec(t, f.Pool, queueOldItem, "document_block", window)
	testwait.Eventually(t, "the activation once the queue holds the window", func() bool {
		return number(t, f, `select count(*) from search_upkeep_state where activated_at is not null`) == 1
	})
}
