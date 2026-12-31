package upkeep_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type joinedTally struct {
	mu     sync.Mutex
	done   map[string]int
	failed map[string]int
	lost   map[string]int
	times  []time.Duration
	starts []time.Time
}

func newJoinedTally() *joinedTally {
	return &joinedTally{done: map[string]int{}, failed: map[string]int{}, lost: map[string]int{}}
}

func (j *joinedTally) add(what string, took time.Duration, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if took > 0 {
		j.times, j.starts = append(j.times, took), append(j.starts, time.Now().Add(-took))
	}
	if err == nil {
		j.done[what]++
		return
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "40P01" || strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock") {
		j.lost[what]++
		if pg != nil {
			j.failed[what+" detail: "+strings.Join(strings.Fields(pg.Detail+" | "+pg.Where), " ")]++
		}
	}
	text := what + ": " + err.Error()
	j.failed[text[:min(len(text), 260)]]++
}

func (j *joinedTally) String() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	spread := ""
	if len(j.times) > 0 {
		sorted := slices.Clone(j.times)
		slices.Sort(sorted)
		at := func(q float64) time.Duration {
			return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))].Round(time.Millisecond)
		}
		spread = fmt.Sprintf(" times=%d p50=%s p95=%s p99=%s max=%s", len(sorted), at(0.5), at(0.95), at(0.99), sorted[len(sorted)-1].Round(time.Millisecond))
	}
	return fmt.Sprintf("done %v, lost to a deadlock %v, failed %v%s", j.done, j.lost, j.failed, spread)
}

var (
	joinedFill   func(context.Context, *store.Store) (string, error)
	joinedKeep   string
	joinedParent func(*testing.T, *fixture) joinedWorker
	joinedRepair joinedRepairHook
)

type joinedRepairHook struct {
	fill   func(*testing.T, *fixture, []model.Issue)
	start  func(*testing.T, *fixture) (step func(context.Context) (string, error), report func())
	cost   func(*testing.T, *fixture) func(time.Duration)
	blocks func(*testing.T, *fixture, func(context.Context) (string, error)) (seconds int, step func(context.Context) (string, error), begin func(context.Context), report func(*joinedTally))
}

type joinedWorker interface {
	ReconcileBatchSize(n int)
	MarkBatchSize(n int)
	Activate(ctx context.Context) error
	Batch(ctx context.Context) (bool, error)
	GateOff(ctx context.Context) error
	AfterPendingBatch(fn func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error)
}

func keysOf(issues []model.Issue) []string {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys
}

const joinedUnkeyed = `set local session_replication_role = replica`

var joinedTables = []struct{ name, key, unkey, keyed string }{
	{"comments", "id", "project_key = null", "project_key is not null"},
	{"artifact_versions", "id", "project_key = null, owner = null", "project_key is not null or owner is not null"},
	{"artifacts", "id", "subject_project = null, owner = null", "subject_project is not null or owner is not null"},
	{"embeddings", "ctid", "subject_project = null, owner = null, target_project_keys = null", "subject_project is not null or owner is not null"},
}

const lostTexts = `select e.kind, e.id, e.content_hash, e.embedded_hash is null as never_stored, e.pending_since
from embeddings e
where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
  and not e.dead and e.embedded_hash is distinct from e.content_hash
  and not exists (select from embedding_queue q where q.kind = e.kind and q.id = e.id)
  and not (e.kind = 'issue' and exists (select from search_upkeep_marks m where m.source = 'issue_text' and m.key = e.id))
order by e.pending_since
limit 1000`

var joinedRepeats func(*testing.T, *fixture) (func(context.Context) (string, error), func())

func TestZZProbeJoined(t *testing.T) {
	seconds := 300
	if n, err := strconv.Atoi(os.Getenv("JOINED_SECONDS")); err == nil {
		seconds = n
	}
	for _, run := range []struct {
		name, mode string
		fewSlots   bool
		backlog    int
		slower     int
	}{
		{"switch-four-slots-one-saver", "switch", true, 0, 1},
		{"batch-four-slots-one-saver", "batch", true, 0, 1},
		{"switch-real-slots-three-savers", "switch", false, 1500, 1},
		{"switch-real-slots-low-rate", "switch", false, 1500, 15},
		{"batch-real-slots-three-savers", "batch", false, 0, 1},
		{"owed-row-kept", "batch", false, 0, 1},
		{"repair-hot", "batch", false, 0, 1},
		{"lost-count", "batch", false, 0, 1},
		{"cost-1-without", "batch", false, 0, 1},
		{"cost-2-with", "batch", false, 0, 1},
		{"cost-3-without", "batch", false, 0, 1},
		{"cost-4-with", "batch", false, 0, 1},
		{"cost-blocks-with", "batch", false, 0, 1},
		{"pair-1-parent", "switch", false, 1500, 1},
		{"pair-2-repair", "switch", false, 1500, 1},
		{"pair-3-parent", "switch", false, 1500, 1},
		{"pair-4-repair", "switch", false, 1500, 1},
		{"speed-1-parent", "switch", false, 1500, 1},
		{"speed-2-repair", "switch", false, 1500, 1},
		{"speed-3-repair", "switch", false, 1500, 1},
		{"speed-4-parent", "switch", false, 1500, 1},
		{"speed-5-repair", "switch", false, 1500, 1},
		{"speed-6-parent", "switch", false, 1500, 1},
		{"speed-7-parent", "switch", false, 1500, 1},
		{"speed-8-repair", "switch", false, 1500, 1},
	} {
		mode := run.mode
		t.Run(run.name, func(t *testing.T) {
			seconds, speed := seconds, strings.HasPrefix(run.name, "speed-")
			if speed {
				seconds = min(seconds, 90)
			}
			if (speed || strings.HasPrefix(run.name, "pair-")) && joinedParent == nil {
				t.Skip("this commit does not hold the parent's version")
			}
			cost, repairing := strings.HasPrefix(run.name, "cost-"), run.name == "repair-hot" || strings.HasSuffix(run.name, "-with")
			if (cost || repairing) && joinedRepair.start == nil {
				t.Skip("this commit does not hold the repair")
			}
			if cost {
				seconds = min(seconds, 150)
			}
			if run.name == "lost-count" {
				seconds = min(seconds, 120)
			}
			f := openFixture(t, false)
			if run.fewSlots {
				exec(t, f.Pool, `create or replace function public.search_upkeep_slot(p_kind text, p_owner text) returns int
					language sql immutable strict parallel safe return pg_catalog.hashtext(p_kind || ':' || p_owner) & 3`)
			}
			var turn sync.Mutex
			dev := embed.NewDev()
			f.api(t, func(input *api.DepsInput) { input.Embedder = dev })
			var issues []model.Issue
			for i := range 12 {
				issues = append(issues, f.create(t, fmt.Sprintf("Issue %d", i), "First text of the document.\n\n## Part\n\nSecond text of the document."))
			}
			post := func(issue model.Issue, words string) (string, error) {
				rec := <-f.asyncRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": words})
				if rec.Code >= 300 {
					return "", fmt.Errorf("%d %.200s", rec.Code, rec.Body.String())
				}
				var comment model.Comment
				if err := json.Unmarshal(rec.Body.Bytes(), &comment); err != nil {
					return "", err
				}
				return comment.ID, nil
			}
			var standing []string
			for i := range 48 {
				id, err := post(issues[i%len(issues)], fmt.Sprintf("Standing comment %d.\n\nIts second paragraph.", i))
				must(t, err)
				standing = append(standing, id)
			}
			unkey := func(ctx context.Context, one bool) (int64, error) {
				var changed int64
				for _, table := range joinedTables {
					if one && table.name == joinedKeep {
						continue
					}
					err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(ctx, joinedUnkeyed); err != nil {
							return err
						}
						where := table.keyed
						if one {
							where = fmt.Sprintf("%[1]s = (select %[1]s from %[2]s where %[3]s order by random() limit 1 for update skip locked)", table.key, table.name, table.keyed)
						}
						tag, err := tx.Exec(ctx, "/* the test takes the keys away */ update "+table.name+" set "+table.unkey+" where "+where)
						changed += tag.RowsAffected()
						return err
					})
					if err != nil {
						return changed, fmt.Errorf("take the keys of %s away: %w", table.name, err)
					}
				}
				return changed, nil
			}
			var w joinedWorker
			if strings.HasSuffix(run.name, "-parent") {
				w = joinedParent(t, f)
			} else {
				w, _ = f.worker(t)
			}
			t.Logf("RESULT %s runs the worker %T", t.Name(), w)
			if run.fewSlots {
				w.ReconcileBatchSize(3)
				w.MarkBatchSize(3)
			}
			leases := storetest.RawLeases(t, f.Pool)
			id := uuid.New()
			hold, err := duty.TryHold(t.Context(), leases, embedqueue.HoldName, id, duty.HoldOptions{TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second})
			must(t, err)
			if hold == nil {
				t.Fatal("the embedder's hold was not available")
			}
			t.Cleanup(func() { _ = hold.Release(context.Background()) })
			must(t, w.Activate(t.Context()))
			if run.backlog > 0 {
				exec(t, f.Pool, `insert into comments (issue_key, author, body) select ($1::text[])[1 + n % $2::int], '{"kind":"user","id":"alice"}', 'Waiting comment ' || n || '.' || chr(10) || chr(10) || 'Its second paragraph.' from generate_series(1, $3::int) n`, keysOf(issues), len(issues), run.backlog)
			}
			if cost {
				joinedRepair.fill(t, f, issues)
			}
			for pass := range 4000 {
				tick, err := f.documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
				must(t, err)
				if pass >= 6 && tick.Windows == 0 && tick.ItemBlocks == 0 {
					break
				}
			}
			for more := cost; more; {
				var err error
				more, err = w.Batch(t.Context())
				must(t, err)
				succeeded, _, _, _, err := embedqueue.ProcessBatch(t.Context(), embedqueue.Deps{Store: f.Store, Embedder: dev, Holder: id, Leases: leases})
				must(t, err)
				more = more || succeeded > 0
			}
			unkeyed := int64(0)
			if !cost {
				unkeyed, err = unkey(t.Context(), false)
				must(t, err)
			}
			t.Logf("RESULT %s: %d stored rows start without keys", t.Name(), unkeyed)
			exec(t, f.Pool, `select pg_stat_force_next_flush()`)
			before := number(t, f, `select deadlocks from pg_stat_database where datname = current_database()`)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var group sync.WaitGroup
			var ended []time.Duration
			began := time.Now()
			var stoppedAt time.Time
			running := false
			var still sync.RWMutex
			missed, queued := []int{}, []int{}
			var firstPass []string
			var firstWait, lastPage, paused time.Duration
			pages := 0
			saves, worker, embedder, windows, keys := newJoinedTally(), newJoinedTally(), newJoinedTally(), newJoinedTally(), newJoinedTally()
			loop := func(tally *joinedTally, pause func(int) time.Duration, step func(int) (string, error)) {
				group.Go(func() {
					for i := 0; ctx.Err() == nil; i++ {
						select {
						case <-ctx.Done():
							return
						case <-time.After(pause(i) * time.Duration(map[bool]int{true: run.slower, false: 1}[tally == saves])):
						}
						if tally == saves && run.fewSlots {
							turn.Lock()
						}
						if tally != worker {
							still.RLock()
						}
						begun := time.Now()
						what, err := step(i)
						if tally != worker {
							still.RUnlock()
						}
						if tally == saves && run.fewSlots {
							turn.Unlock()
						}
						if ctx.Err() != nil {
							return
						}
						took := time.Duration(0)
						if tally == saves {
							took = time.Since(begun)
						}
						tally.add(what, took, err)
					}
				})
			}
			brief := func(int) time.Duration { return time.Millisecond }
			workerPause, embedderPause, windowsPause := brief, func(int) time.Duration { return 5 * time.Millisecond }, func(int) time.Duration { return 40 * time.Millisecond }
			if cost {
				workerPause, embedderPause, windowsPause = func(int) time.Duration { return 50 * time.Millisecond }, func(int) time.Duration { return 100 * time.Millisecond }, func(int) time.Duration { return 2 * time.Second }
			}
			repairs := newJoinedTally()
			repeats, reportRepeats := newJoinedTally(), func() {}
			if joinedRepeats != nil && !cost {
				step, report := joinedRepeats(t, f)
				reportRepeats = report
				loop(repeats, func(int) time.Duration { return 200 * time.Millisecond }, func(int) (string, error) { return step(ctx) })
			}
			beginBlocks, reportBlocks := func(context.Context) {}, func(*joinedTally) {}
			if repairing {
				step, report := joinedRepair.start(t, f)
				defer report()
				if strings.HasPrefix(run.name, "cost-blocks") {
					seconds, step, beginBlocks, reportBlocks = joinedRepair.blocks(t, f, step)
				}
				repairPause := brief
				if cost {
					repairPause = func(int) time.Duration { return 2600 * time.Millisecond }
				}
				loop(repairs, repairPause, func(int) (string, error) { return step(ctx) })
			}
			costEnded := func(time.Duration) {}
			if cost {
				costEnded = joinedRepair.cost(t, f)
			}
			if mode == "switch" {
				w.AfterPendingBatch(func(context.Context, pgtype.Timestamptz, string, string) error {
					worker.add("page of a switch-on", 0, nil)
					pages++
					lastPage = time.Since(began)
					if pages == 1 {
						firstWait = lastPage
					}
					return nil
				})
				if page, ok := any(w).(interface{ MetHeldPage(fn func()) }); ok {
					page.MetHeldPage(func() { worker.add("wait of a second", 0, nil) })
				}
				if held, ok := any(w).(interface{ BeforeHeldRetry(fn func()) }); ok {
					held.BeforeHeldRetry(func() { worker.add("wait of a second", 0, nil) })
				}
				defer func() {
					t.Logf("RESULT %s switch-ons that ended: %v; the last one had run %s when the load stopped, still running: %t", t.Name(), ended, stoppedAt.Sub(began).Round(time.Millisecond), running)
					t.Logf("RESULT %s first pass of each ended switch-on, its first and last page after the start: %s; the last one, not ended: %d pages, last after %s", t.Name(), strings.Join(firstPass, "; "), pages, lastPage.Round(time.Millisecond))
					t.Logf("RESULT %s the program itself held the saves still for %s in all", t.Name(), paused.Round(time.Millisecond))
					total := 0
					for _, n := range missed {
						total += n
					}
					t.Logf("RESULT %s after each ended switch-on: waiting items missing from the queue %v, in the queue %v", t.Name(), missed, queued)
					if total != 0 {
						t.Errorf("%d waiting items were not in the queue after a switch-on ended", total)
					}
				}()
				loop(worker, brief, func(int) (string, error) {
					began, running, pages, firstWait, lastPage = time.Now(), true, 0, 0, 0
					on := w.Activate(ctx)
					if on == nil {
						firstPass = append(firstPass, fmt.Sprintf("%d pages, %s to %s", pages, firstWait.Round(time.Millisecond), lastPage.Round(time.Millisecond)))
						ended = append(ended, time.Since(began).Round(time.Millisecond))
						running = false
					}
					stopped := time.Now()
					still.Lock()
					defer func() {
						paused += time.Since(stopped)
						still.Unlock()
					}()
					if on == nil {
						for more := true; more; {
							var err error
							if more, err = w.Batch(ctx); err != nil {
								return "batch after a switch-on", err
							}
						}
						var missing, inQueue int
						if err := f.Pool.QueryRow(ctx, `select count(*) filter (where q.id is null), count(q.id) from embeddings e
							left join embedding_queue q on (q.kind, q.id, q.content_hash) = (e.kind, e.id, e.content_hash)
							where e.embedded_hash is distinct from e.content_hash and not e.dead`).Scan(&missing, &inQueue); err != nil {
							return "count after a switch-on", err
						}
						missed, queued = append(missed, missing), append(queued, inQueue)
					}
					if err := w.GateOff(ctx); err != nil {
						return "gate off", err
					}
					if _, err := f.Pool.Exec(ctx, `/* the test switches off */ update search_upkeep_state set marking = false, activated_at = null, older_seen_at = null, ages_filled_at = null, ages_cursor = null where id`); err != nil {
						return "the test switches off", err
					}
					if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(ctx, joinedUnkeyed); err != nil {
							return err
						}
						_, err := tx.Exec(ctx, `/* the test empties the queue */ delete from embedding_queue`)
						return err
					}); err != nil {
						return "the test empties the queue", err
					}
					return "switch-on", on
				})
			} else {
				loop(worker, workerPause, func(int) (string, error) {
					progressed, err := w.Batch(ctx)
					if !progressed && err == nil {
						return "empty batch", nil
					}
					return "batch", err
				})
			}
			loop(embedder, embedderPause, func(int) (string, error) {
				succeeded, failed, _, _, err := embedqueue.ProcessBatch(ctx, embedqueue.Deps{Store: f.Store, Embedder: dev, Holder: id, Leases: leases})
				if succeeded > 0 {
					return "batch with vectors", err
				}
				if failed > 0 {
					return "batch with refusals", err
				}
				return "empty batch", err
			})
			loop(windows, windowsPause, func(int) (string, error) {
				tick, err := f.documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
				if tick.Windows > 0 {
					return "pass with windows", err
				}
				return "empty pass", err
			})
			if !cost {
				loop(keys, func(int) time.Duration { return 25 * time.Millisecond }, func(int) (string, error) {
					_, err := unkey(ctx, true)
					return "four rows without keys again", err
				})
			}
			fill := newJoinedTally()
			if joinedFill != nil {
				loop(fill, brief, func(int) (string, error) { return joinedFill(ctx, f.Store) })
			}
			for writer := range 2 {
				loop(saves, func(i int) time.Duration { return time.Duration(10+i*37%90) * time.Millisecond }, func(i int) (string, error) {
					issue, other := issues[(i+writer*5)%len(issues)], issues[(i*5+1+writer*3)%len(issues)]
					what := "both titles"
					err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
						owners := []store.Owner{store.IssueOwner(issue.Key), store.IssueOwner(other.Key)}
						if i%3 == 1 {
							owners = append(owners, store.ArtifactOwner(issue.PrimaryArtifactID))
						}
						if err := store.LockOwners(ctx, tx, owners...); err != nil {
							return err
						}
						if i%3 == 0 {
							for _, key := range []string{issue.Key, other.Key} {
								if _, err := tx.Exec(ctx, `/* save */ update issues set title = $2 where key = $1`, key, fmt.Sprintf("Both %d %d", writer, i)); err != nil {
									return err
								}
							}
							return nil
						}
						if i%3 == 1 {
							what = "a version and another issue's title"
							if _, err := tx.Exec(ctx, `/* save */ insert into artifact_versions (artifact_id, number, markdown, authors)
								select $1::uuid, max(number) + 1, $2, '[]' from artifact_versions where artifact_id = $1::uuid`, issue.PrimaryArtifactID, fmt.Sprintf("Spec %d %d", writer, i)); err != nil {
								return err
							}
							if run.name == "owed-row-kept" || cost || repairing {
								_, err := tx.Exec(ctx, `/* save */ update issues set title = $2 where key = $1`, other.Key, fmt.Sprintf("Other %d %d", writer, i))
								return err
							}
							if _, err := tx.Exec(ctx, `/* save, as refs.queueSettleSourceOwed */ delete from refs_grammar_owed where kind = 'artifact' and id = $1::uuid`, issue.PrimaryArtifactID); err != nil {
								return err
							}
							_, err := tx.Exec(ctx, `/* save */ update issues set title = $2 where key = $1`, other.Key, fmt.Sprintf("Other %d %d", writer, i))
							return err
						}
						what = "two comments of two issues"
						for _, key := range []string{issue.Key, other.Key} {
							if _, err := tx.Exec(ctx, `/* save */ insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)`, key, fmt.Sprintf("Pair %d %d.\n\nSecond paragraph.", writer, i)); err != nil {
								return err
							}
						}
						return nil
					})
					return what, err
				})
			}
			var mine []string
			swapped := map[string]bool{}
			loop(saves, func(i int) time.Duration { return time.Duration(5+i*13%40) * time.Millisecond }, func(i int) (string, error) {
				issue := issues[(i*7+2)%len(issues)]
				answer := func(rec int, body string) error {
					if rec >= 300 {
						return fmt.Errorf("%d %.200s", rec, body)
					}
					return nil
				}
				switch i % 5 {
				case 0:
					rec := <-f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": fmt.Sprintf("Title %d", i)})
					return "API title", answer(rec.Code, rec.Body.String())
				case 1:
					now, then := "Second", "Other"
					if swapped[issue.Key] {
						now, then = then, now
					}
					rec := <-f.asyncRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": []map[string]string{
						{"op": "replace", "find": now + " text of the document", "with": then + " text of the document"},
						{"op": "insert", "after": "end", "markdown": fmt.Sprintf("Line %d of the load.\n", i)}}})
					if rec.Code < 300 {
						swapped[issue.Key] = !swapped[issue.Key]
					}
					return "API edit", answer(rec.Code, rec.Body.String())
				case 2:
					rec := <-f.asyncRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{"summary": fmt.Sprintf("Checkpoint %d", i)})
					return "API version", answer(rec.Code, rec.Body.String())
				case 3:
					id, err := post(issue, fmt.Sprintf("Comment %d.\n\nIts second paragraph.", i))
					if err == nil {
						mine = append(mine, id)
					}
					return "API comment", err
				default:
					doomed := ""
					if i%2 == 0 && len(standing) > 0 {
						doomed, standing = standing[0], standing[1:]
					} else if len(mine) > 8 {
						doomed, mine = mine[0], mine[1:]
					} else {
						return "nothing to delete", nil
					}
					rec := <-f.asyncRequest(t, http.MethodDelete, "/api/v1/comments/"+doomed, nil)
					return "API soft delete of a comment", answer(rec.Code, rec.Body.String())
				}
			})
			beginBlocks(ctx)
			lost := func(ctx context.Context) (map[string]bool, error) {
				rows, err := f.Pool.Query(ctx, `select kind || ' ' || id || ' ' || content_hash from (`+lostTexts+`) found`)
				if err != nil {
					return nil, err
				}
				names, err := pgx.CollectRows(rows, pgx.RowTo[string])
				found := map[string]bool{}
				for _, name := range names {
					found[name] = true
				}
				return found, err
			}
			samples, withRows, repeated := 0, 0, map[string]bool{}
			var waiting, marks int
			if run.name == "lost-count" {
				group.Go(func() {
					before := map[string]bool{}
					for ctx.Err() == nil {
						time.Sleep(time.Second)
						now, err := lost(ctx)
						if err != nil {
							if ctx.Err() == nil {
								t.Errorf("LOST the count failed: %v", err)
							}
							return
						}
						var queue, unapplied int
						if f.Pool.QueryRow(ctx, `select (select count(*) from embedding_queue where not dead), (select count(*) from search_upkeep_marks where source = 'issue_text')`).Scan(&queue, &unapplied) == nil {
							waiting, marks = max(waiting, queue), max(marks, unapplied)
						}
						samples++
						if len(now) > 0 {
							withRows++
						}
						for name := range now {
							if before[name] {
								repeated[name] = true
							}
						}
						before = now
					}
				})
			}
			time.Sleep(time.Duration(seconds) * time.Second)
			stoppedAt = time.Now()
			costEnded(stoppedAt.Sub(began))
			cancel()
			group.Wait()
			if run.name == "lost-count" {
				t.Logf("LOST under load: %d samples, %d of them with a row, %d rows found in two samples one after the other %v; at most %d waiting rows and %d unapplied issue marks at a sample", samples, withRows, len(repeated), repeated, waiting, marks)
				for more := true; more; {
					var err error
					more, err = w.Batch(t.Context())
					must(t, err)
					succeeded, _, _, _, err := embedqueue.ProcessBatch(t.Context(), embedqueue.Deps{Store: f.Store, Embedder: dev, Holder: id, Leases: leases})
					must(t, err)
					more = more || succeeded > 0
				}
				rest, err := lost(t.Context())
				must(t, err)
				t.Logf("LOST at rest: %d rows %v; %d rows of embeddings, %d waiting", len(rest), rest, number(t, f, `select count(*) from embeddings`), number(t, f, `select count(*) from embedding_queue`))
				exec(t, f.Pool, `update issues set title = 'A title whose queue row the test takes away' where key = $1`, issues[0].Key)
				marked, err := lost(t.Context())
				must(t, err)
				_, err = w.Batch(t.Context())
				must(t, err)
				queued, err := lost(t.Context())
				must(t, err)
				exec(t, f.Pool, `delete from embedding_queue where kind = 'issue' and id = $1`, issues[0].Key)
				taken, err := lost(t.Context())
				must(t, err)
				comment, err := post(issues[1], "A comment whose waiting window the test takes out of the queue.")
				must(t, err)
				for range 20 {
					_, err := f.documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
					must(t, err)
				}
				waits := number(t, f, `select count(*) from embedding_queue where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/`+comment+`'`)
				before, err := lost(t.Context())
				must(t, err)
				exec(t, f.Pool, `delete from embedding_queue where kind = 'comment_block' and split_part(id, '#', 1) = $1`, "comment/"+comment)
				both, err := lost(t.Context())
				must(t, err)
				t.Logf("LOST control, issue: with its mark unapplied %v; with its queue row %v; without that row %v", marked, queued, taken)
				t.Logf("LOST control, window of comment %s: %d rows wait in the queue and the count finds %v; without them %v", comment, waits, before, both)
				if len(repeated)+len(rest)+len(marked)+len(queued) != 0 || len(taken) != 1 || waits != 1 || len(before) != 1 || len(both) != 2 {
					t.Errorf("LOST the count is not 0 in a healthy database, or did not find both lost texts")
				}
			}
			exec(t, f.Pool, `select pg_stat_force_next_flush()`)
			time.Sleep(time.Second)
			t.Logf("RESULT %s saves: %s", t.Name(), saves)
			reportBlocks(saves)
			t.Logf("RESULT %s upkeep worker: %s", t.Name(), worker)
			t.Logf("RESULT %s embedder: %s", t.Name(), embedder)
			t.Logf("RESULT %s window pass: %s", t.Name(), windows)
			t.Logf("RESULT %s rows made keyless again: %s", t.Name(), keys)
			t.Logf("RESULT %s repair: %s", t.Name(), repairs)
			t.Logf("RESULT %s maintenance of the copies: %s", t.Name(), repeats)
			reportRepeats()
			t.Logf("RESULT %s key fill: started %t, %s", t.Name(), joinedFill != nil, fill)
			if joinedFill != nil {
				var progress string
				must(t, f.Pool.QueryRow(t.Context(), `select count(*) filter (where done_at is not null) || ' of ' || count(*) || ' steps ended; rows filled in this round: ' ||
					coalesce(string_agg(table_name || ' ' || filled, ', ' order by table_name) filter (where table_name in ('comments', 'artifact_versions', 'artifacts', 'embeddings')), 'none') from key_fills`).Scan(&progress))
				t.Logf("RESULT %s key fill's round when the load stopped: %s", t.Name(), progress)
			}
			t.Logf("RESULT %s: documents that wait for a new reading of their references: %d", t.Name(), number(t, f, `select count(*) from refs_grammar_owed where kind = 'artifact'`))
			t.Logf("RESULT %s: server deadlocks %d; soft-deleted comments %d, vectors %d, rows without keys now: comments %d, versions %d, documents %d, vectors %d", t.Name(),
				number(t, f, `select deadlocks from pg_stat_database where datname = current_database()`)-before,
				number(t, f, `select count(*) from comments where body = ''`), number(t, f, `select count(*) from embeddings where embedding is not null`),
				number(t, f, `select count(*) from comments where project_key is null`), number(t, f, `select count(*) from artifact_versions where project_key is null and owner is null`),
				number(t, f, `select count(*) from artifacts where subject_project is null and owner is null`), number(t, f, `select count(*) from embeddings where subject_project is null and owner is null`))
			if worker.done["page of a switch-on"]+worker.done["batch"] < 30 || mode == "batch" && embedder.done["batch with vectors"] < 10 || windows.done["pass with windows"] < 10 || run.slower == 1 && saves.done["API soft delete of a comment"] < 5 {
				t.Errorf("one part of the load hardly ran: this run proves little")
			}
		})
	}
}
