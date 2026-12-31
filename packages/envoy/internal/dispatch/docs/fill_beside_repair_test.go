//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newVectorEmbedder answers another vector at every call, so a copy of an earlier vector shows.
type newVectorEmbedder struct{ calls atomic.Uint64 }

func (*newVectorEmbedder) Identity() string { return embed.BedrockModel }
func (*newVectorEmbedder) Limits() embed.Limits {
	limits := new(embed.BedrockClient).Limits()
	limits.BackgroundTokensPerMinute = 1_000_000_000
	return limits
}

func (e *newVectorEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	call := e.calls.Add(1)
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		sum := fnv.New64a()
		_, _ = sum.Write([]byte(text))
		random := rand.New(rand.NewPCG(sum.Sum64(), call))
		vectors[i] = make([]float32, embed.Dimension)
		for at := range vectors[i] {
			vectors[i][at] = float32(random.NormFloat64() / 40)
		}
	}
	return vectors, nil
}

type besideOwner struct{ kind, id, windows, key string }

type besideRig struct {
	database, repairs, fills, embeds, saves, upkeep *store.Store
	repair, save                                    *Service
	log                                             *besideLog
	queue                                           embedqueue.Deps
	owners                                          []besideOwner
}

type besideLog struct {
	mu     sync.Mutex
	counts map[string]int
}

func (l *besideLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *besideLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *besideLog) WithGroup(string) slog.Handler            { return l }
func (l *besideLog) Handle(_ context.Context, record slog.Record) error {
	if record.Level < slog.LevelWarn && !strings.Contains(record.Message, "membership") {
		return nil
	}
	key := record.Message
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "error" {
			key += " [" + stateOf(attr.Value.Any()) + "]"
		}
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts[key]++
	return nil
}

func (l *besideLog) take() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.counts
	l.counts = map[string]int{}
	return taken
}

func stateOf(value any) string {
	err, ok := value.(error)
	if !ok {
		return fmt.Sprint(value)
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code + " " + refused.Message
	}
	return err.Error()
}

func besideStore(t *testing.T, database *store.Store, name string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = "role-" + name
		if early := os.Getenv("BESIDE_DEADLOCK_TIMEOUT"); early != "" {
			config.ConnConfig.RuntimeParams["deadlock_timeout"] = early
		}
	})
}

func besideParagraphs(words string, count int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = fmt.Sprintf("Paragraph %d of %s. %s", i, words, strings.Repeat("The window holds this sentence of the text. ", 18))
	}
	return strings.Join(parts, "\n\n")
}

func besideDocumentText(words string, sections int) string {
	var body strings.Builder
	for section := range sections {
		fmt.Fprintf(&body, "# Section %d of %s\n\nThe text of section %d.\n\n", section, words, section)
	}
	return body.String()
}

func openBeside(t *testing.T, documents, items, issues int) *besideRig {
	t.Helper()
	database, seeding := activeMembershipService(t)
	rig := &besideRig{database: database, log: &besideLog{counts: map[string]int{}}}
	rig.repairs, rig.fills = besideStore(t, database, "repair"), besideStore(t, database, "fill")
	rig.embeds, rig.saves, rig.upkeep = besideStore(t, database, "embedder"), besideStore(t, database, "save"), besideStore(t, database, "upkeep")
	serve := func(on *store.Store, logger *slog.Logger) *Service {
		service := New(Deps{Store: on, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
		testcleanup.Add(t, func() {
			drainToGiveUp(t, service)
			_ = service.Shutdown(testwait.Context(t))
		})
		return service
	}
	rig.repair, rig.save = serve(rig.repairs, slog.New(rig.log)), serve(rig.saves, slog.New(slog.DiscardHandler))
	membershipExec(t, database, `insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`)
	for at := range documents {
		issue := "CORE-1"
		if at%2 == 1 {
			issue = "CORE-2"
		}
		id := createOwedDocument(t, database, seeding, issue, "", fmt.Sprintf("beside-%d", at), besideDocumentText(fmt.Sprintf("document %d", at), 6), "")
		settle(t, database, id)
		rig.owners = append(rig.owners, besideOwner{"document", id, "document_block", id})
	}
	for at := range items {
		for _, item := range []struct{ kind, windows, sql string }{
			{"comment", "comment_block", `insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`},
			{"message", "message_block", `insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`},
			{"ask", "ask_part", `insert into asks (issue_key, author, question, options) values ('CORE-2', '{"kind":"session","id":"asker"}', $1, '[{"label":"eu"}]') returning id::text`},
		} {
			var id string
			if err := database.Pool.QueryRow(t.Context(), item.sql, besideParagraphs(fmt.Sprintf("%s %d", item.kind, at), 4)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			rig.owners = append(rig.owners, besideOwner{item.kind, id, item.windows, item.kind + "/" + id})
		}
	}
	rig.index(t)
	membershipExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'W' || lpad(n::text, 6, '0') from generate_series(10, 9 + $1::int) n`, issues)
	membershipExec(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'issue', i.key, i.title, md5(i.title), md5(i.title),
			(select ('[' || string_agg((random() + 0 * g + 0 * length(i.key))::real::text, ',') || ']')::vector from generate_series(1, 1536) g), $1, now()
		from issues i where i.number >= 10 on conflict (kind, id) do update
			set embedding = excluded.embedding, model = excluded.model, embedded_hash = embeddings.content_hash, embedded_at = now()`, embed.BedrockModel)
	rig.queue = embedqueue.Deps{Store: rig.embeds, Embedder: new(newVectorEmbedder), Holder: uuid.New()}
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, rig.embeds.Pool), embedqueue.HoldName, rig.queue.Holder,
		duty.HoldOptions{TTL: 60 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the embedding queue's hold: %v", err)
	}
	testcleanup.Add(t, func() { _ = hold.Release(context.Background()) })
	rig.embedAll(t)
	counts := map[string]int{}
	rig.each(t, `select kind || ' windows ' || count(*) || ' owners ' || count(distinct split_part(id, '#', 1)) || ' without a vector ' || count(*) filter (where embedding is null)
		from embeddings group by kind`, func(line string) { counts[line]++ })
	t.Logf("TEST fixture %v", slices.Sorted(maps.Keys(counts)))
	return rig
}

func (r *besideRig) each(t *testing.T, sql string, take func(string), args ...any) {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		take(line)
	}
}

func (r *besideRig) number(t *testing.T, sql string, args ...any) (n int64) {
	t.Helper()
	if err := r.database.Pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// index runs the ordinary block index until nothing is owed.
func (r *besideRig) index(t *testing.T) {
	t.Helper()
	r.until(t, "the block index to owe nothing", func() bool {
		if _, err := r.repair.ReconcileBlockIndex(t.Context(), BlockIndexCursors{}, liveAheadDocuments{}); err != nil {
			t.Fatal(err)
		}
		if owed, err := r.repair.owedDocuments(t.Context(), ""); err != nil {
			t.Fatal(err)
		} else if len(owed) != 0 {
			return false
		}
		return r.number(t, `select (select count(*) from document_block_versions where version is null or windows_owed_at is not null)
			+ (select count(*) from comment_block_state where owed_at is not null or windows_owed_at is not null)
			+ (select count(*) from message_block_state where owed_at is not null or windows_owed_at is not null)
			+ (select count(*) from ask_block_state where owed_at is not null or windows_owed_at is not null)`) == 0
	})
}

// until asks holds for up to four minutes, and prints what the embedding queue still holds where it gives up.
func (r *besideRig) until(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if holds() {
			return
		}
	}
	r.each(t, `select 'queued ' || q.kind || ' ' || q.id || ' attempts ' || q.attempt_count || ' dead ' || q.dead || ' next ' || q.next_attempt_at || ' its window ' || coalesce(to_jsonb(e) - 'embedding' - 'text_snapshot', 'null')::text || ' row ' || (to_jsonb(q) - 'text_snapshot')::text
		from embedding_queue q left join embeddings e on e.kind = q.kind and e.id = q.id order by q.kind, q.id limit 6`, func(line string) { t.Logf("TEST stuck: %s", line) })
	t.Fatalf("gave up waiting for %s", what)
}

func (r *besideRig) embedAll(t *testing.T) {
	t.Helper()
	r.until(t, "the embedding queue to be empty", func() bool {
		membershipExec(t, r.database, `update embedding_queue set next_attempt_at = now() where next_attempt_at > now()`)
		if _, failed, _, _, err := embedqueue.ProcessBatch(t.Context(), r.queue); err != nil || failed != 0 {
			t.Fatalf("the embedder: %d failed, %v", failed, err)
		}
		return r.number(t, `select count(*) from embedding_queue where kind <> 'issue'`) == 0
	})
}

// reset sets the fill and the repair back to their first step.
func (r *besideRig) reset(t *testing.T) {
	t.Helper()
	for _, sql := range []string{
		`truncate meaning_vectors`, `truncate meaning_vectors_repeat_queue`, `truncate meaning_vectors_owner_repairs`,
		`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`,
		`truncate embedding_window_membership_owed`,
		`update embedding_window_membership_repair set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default where id`,
	} {
		membershipExec(t, r.database, sql)
	}
}

var besideChanges = []string{"locked", "covers", "removed", "added", "returned text", "changed text", "label"}

// plant makes the windows of owner differ from its source as change names, so that the repair writes them back.
func (r *besideRig) plant(t *testing.T, owner besideOwner, change string) {
	t.Helper()
	const mine = ` where kind = $1 and split_part(id, '#', 1) = $2`
	const first = ` where kind = $1 and id = (select min(id) from embeddings where kind = $1 and split_part(id, '#', 1) = $2)`
	switch change {
	case "covers":
		membershipExec(t, r.database, `update embeddings set covers = array['obsolete']`+mine, owner.windows, owner.key)
	case "removed":
		membershipExec(t, r.database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select kind, $2 || '#planted', 'planted', 'planted', 'planted', model, embedding, now(), array['obsolete'], project_key from embeddings`+first, owner.windows, owner.key)
	case "added":
		membershipExec(t, r.database, `delete from embeddings`+first, owner.windows, owner.key)
	case "returned text":
		membershipExec(t, r.database, `update embeddings set text_snapshot = 'planted text', content_hash = 'planted'`+first, owner.windows, owner.key)
	case "changed text":
		membershipExec(t, r.database, `update embeddings set text_snapshot = 'planted text', content_hash = 'planted', embedded_hash = 'planted'`+first, owner.windows, owner.key)
	case "label":
		membershipExec(t, r.database, `update embeddings set project_key = 'OTHR', covers = array['obsolete']`+first, owner.windows, owner.key)
	}
}

const besideCompare = `
	with source as materialized (
		select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::halfvec(1536) as embedding
		from embeddings e cross join lateral meaning_vectors_owner(e.kind, e.id) o
		where e.embedding is not null and e.model is not null
	)
	select coalesce(s.kind, v.kind) || ': missing ' || count(*) filter (where v.id is null) || ', extra ' || count(*) filter (where s.id is null)
		|| ', other vector ' || count(*) filter (where (s.model, s.embedding) is distinct from (v.model, v.embedding) and s.id is not null and v.id is not null)
		|| ', other owner ' || count(*) filter (where (s.owner_id, s.author_kind) is distinct from (v.owner_id, v.author_kind) and s.id is not null and v.id is not null)
	from source s full join meaning_vectors v on v.project_key = s.project_key and v.kind = s.kind and v.id = s.id
	where v.id is null or s.id is null or (s.model, s.embedding, s.owner_id, s.author_kind) is distinct from (v.model, v.embedding, v.owner_id, v.author_kind)
	group by coalesce(s.kind, v.kind)`

// differences lists each kind whose rows of meaning_vectors are not those of embeddings, read in one statement.
func (r *besideRig) differences(t *testing.T) (lines []string) {
	t.Helper()
	r.each(t, besideCompare, func(line string) { lines = append(lines, line) })
	slices.Sort(lines)
	return lines
}

// differencesOf is differences for the windows of one kind: a fill that begins at a later kind leaves the earlier ones out.
func (r *besideRig) differencesOf(t *testing.T, windows string) (lines []string) {
	t.Helper()
	for _, line := range r.differences(t) {
		if strings.HasPrefix(line, windows+":") {
			lines = append(lines, line)
		}
	}
	return lines
}

// leftovers lists what the repair ought to have written back.
func (r *besideRig) leftovers(t *testing.T) (lines []string) {
	t.Helper()
	r.each(t, `select 'windows left as planted: ' || count(*) from embeddings where covers = array['obsolete'] or id like '%#planted' or content_hash = 'planted' or project_key = 'OTHR' having count(*) > 0
		union all select 'owners owed: ' || count(*) from embedding_window_membership_owed having count(*) > 0`, func(line string) { lines = append(lines, line) })
	return lines
}

const besideLocks = `
	select case when l.locktype = 'advisory' then 'advisory(' || l.objsubid || ')' else coalesce(c.relname, l.locktype) end || ' ' || replace(l.mode, 'Lock', '') || ' x' || count(*)
	from pg_locks l left join pg_class c on c.oid = l.relation and l.locktype = 'relation'
	where l.pid = $1 and l.granted and l.locktype not in ('virtualxid', 'transactionid') and (c.relkind is null or c.relkind in ('r', 'p'))
	  and coalesce(c.relnamespace <> 'pg_catalog'::regnamespace, true)
	group by case when l.locktype = 'advisory' then 'advisory(' || l.objsubid || ')' else coalesce(c.relname, l.locktype) end, l.mode order by 1`

func (r *besideRig) locksOf(t *testing.T, pid uint32) (lines []string) {
	t.Helper()
	r.each(t, besideLocks, func(line string) { lines = append(lines, line) }, pid)
	return lines
}

// lockedRows counts the owner's windows that another transaction holds a row lock on.
func (r *besideRig) lockedRows(t *testing.T, owner besideOwner) int64 {
	t.Helper()
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var all, free int64
	if err := tx.QueryRow(t.Context(), `select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, owner.windows, owner.key).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select count(*) from (select from embeddings where kind = $1 and split_part(id, '#', 1) = $2 for update skip locked) f`, owner.windows, owner.key).Scan(&free); err != nil {
		t.Fatal(err)
	}
	return all - free
}

func (r *besideRig) fillBatch(ctx context.Context, limit int, hold time.Duration) (written int64, done, refused bool, err error) {
	tx, err := r.fills.Pool.Begin(ctx)
	if err != nil {
		return 0, false, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	err = tx.QueryRow(ctx, `select written, done from meaning_vectors_fill_batch($1)`, limit).Scan(&written, &done)
	if state := new(pgconn.PgError); errors.As(err, &state) && state.Code == "55P03" && strings.Contains(state.Message, "a key a writer holds") {
		return 0, false, true, nil
	}
	if err != nil {
		return 0, false, false, err
	}
	if hold > 0 {
		time.Sleep(hold)
	}
	return written, done, false, tx.Commit(ctx)
}

func (r *besideRig) fillToEnd(t *testing.T) {
	t.Helper()
	for {
		_, done, _, err := r.fillBatch(t.Context(), 200, 0)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return
		}
	}
}

func (r *besideRig) owners4(change int) map[string]besideOwner {
	picked, seen := map[string]besideOwner{}, map[string]int{}
	for _, owner := range r.owners {
		if seen[owner.kind] == change {
			picked[owner.kind] = owner
		}
		seen[owner.kind]++
	}
	return picked
}

// TestFillBesideRepairOneOwner holds one side open over an owner and runs the other beside it.
func TestFillBesideRepairOneOwner(t *testing.T) {
	rig := openBeside(t, 2*len(besideChanges), 2*len(besideChanges), 4)
	rig.reset(t)
	ctx := t.Context()
	carries := map[string]bool{"removed": true, "label": true}
	owe := func(owner besideOwner) {
		membershipExec(t, rig.database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2) on conflict do nothing`, owner.kind, owner.id)
	}
	for at, change := range besideChanges {
		for _, kind := range []string{"document", "comment", "message", "ask"} {
			t.Run("the fill is open, then the repair/"+change+"/"+kind, func(t *testing.T) {
				owner := rig.owners4(at)[kind]
				rig.plant(t, owner, change)
				rig.reset(t)
				owe(owner)
				membershipExec(t, rig.database, `update meaning_vectors_fill set kind = $1`, owner.windows)
				fill, err := rig.fills.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer fill.Rollback(context.Background())
				var written int64
				var pid uint32
				if err := fill.QueryRow(ctx, `select written, pg_backend_pid() from meaning_vectors_fill_batch(100000)`).Scan(&written, &pid); err != nil || written == 0 {
					t.Fatalf("the fill copied %d windows: %v", written, err)
				}
				if at == 0 {
					t.Logf("TEST locks of the fill's open batch (%s): %v; row locks on the owner's windows: %d", kind, rig.locksOf(t, pid), rig.lockedRows(t, owner))
				}
				if held := rig.lockedRows(t, owner); held != 0 {
					t.Errorf("the fill holds row locks on %d windows of embeddings, want none", held)
				}
				started := time.Now()
				settled, err := rig.repair.repairWindowOwner(ctx, owner.kind, owner.id)
				took := time.Since(started)
				state := "settled"
				if err != nil {
					state = stateOf(err)
				}
				t.Logf("TEST fill open, repair beside it: %s %s: %s after %d ms", change, kind, state, took.Milliseconds())
				if carries[change] {
					if refused := new(pgconn.PgError); settled || !errors.As(err, &refused) || refused.Code != "55P03" || took < 90*time.Millisecond || took > 2*time.Second {
						t.Errorf("the repair answered %t, %v after %s, want its lock_timeout of 100 ms", settled, err, took)
					}
				} else if err != nil || !settled {
					t.Errorf("the repair answered %t, %v, want it settled beside the open fill", settled, err)
				}
				if err := fill.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if carries[change] {
					if settled, err := rig.repair.repairWindowOwner(ctx, owner.kind, owner.id); err != nil || !settled {
						t.Fatalf("the repair's next try: %t, %v", settled, err)
					}
				}
				rig.fillToEnd(t)
				atCommit := rig.differencesOf(t, owner.windows)
				rig.embedAll(t)
				if after := rig.differencesOf(t, owner.windows); len(atCommit)+len(after) != 0 {
					t.Errorf("meaning_vectors is not embeddings: %v, then %v", atCommit, after)
				}
				if left := rig.leftovers(t); len(left) != 0 {
					t.Errorf("the repair left %v", left)
				}
			})
			t.Run("the repair is open, then the fill/"+change+"/"+kind, func(t *testing.T) {
				owner := rig.owners4(at + len(besideChanges))[kind]
				rig.plant(t, owner, change)
				rig.reset(t)
				owe(owner)
				membershipExec(t, rig.database, `update meaning_vectors_fill set kind = $1`, owner.windows)
				var calls int
				var written int64
				var refused bool
				var filled error
				var took time.Duration
				rig.repair.beforeIndexCheck = func(string) {
					if calls++; calls > 1 {
						return
					}
					if at == 0 || carries[change] || change == "added" {
						var pid uint32
						if err := rig.database.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database() and application_name = 'role-repair' and state like 'idle in transaction%' order by xact_start limit 1`).Scan(&pid); err != nil {
							t.Error(err)
							return
						}
						t.Logf("TEST locks of the repair's open transaction (%s, %s): %v; row locks on the owner's windows: %d", kind, change, rig.locksOf(t, pid), rig.lockedRows(t, owner))
					}
					started := time.Now()
					written, _, refused, filled = rig.fillBatch(ctx, 100000, 0)
					took = time.Since(started)
				}
				settled, err := rig.repair.repairWindowOwner(ctx, owner.kind, owner.id)
				rig.repair.beforeIndexCheck = nil
				if err != nil || !settled || calls == 0 {
					t.Fatalf("the repair answered %t, %v after %d calls of its seam", settled, err, calls)
				}
				t.Logf("TEST repair open, fill beside it: %s %s: wrote %d, refused %t, error %v after %d ms", change, kind, written, refused, filled, took.Milliseconds())
				if filled != nil || refused != carries[change] || !refused && written == 0 {
					t.Errorf("the fill wrote %d, refused %t, %v; want refused %t", written, refused, filled, carries[change])
				}
				rig.fillToEnd(t)
				atCommit := rig.differencesOf(t, owner.windows)
				rig.embedAll(t)
				if after := rig.differencesOf(t, owner.windows); len(atCommit)+len(after) != 0 {
					t.Errorf("meaning_vectors is not embeddings: %v, then %v", atCommit, after)
				}
				if left := rig.leftovers(t); len(left) != 0 {
					t.Errorf("the repair left %v", left)
				}
			})
		}
	}
}

func besideSetting(name string, otherwise int) int {
	if set, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return set
	}
	return otherwise
}

type besideRound struct {
	fillLimit             int
	fillHold, fillPause   time.Duration
	saves, upkeep, graphs bool
}

type besideTally struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *besideTally) add(key string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[key] += n
}

// round plants a change in every owner, runs the fill and the repair with the other writers over them, and answers what
// is left different at the moment both are done, and after the queues are empty.
func (r *besideRig) round(t *testing.T, random *rand.Rand, how besideRound) (tally *besideTally, atEnd, after, left []string) {
	t.Helper()
	planted := map[string]int{}
	for _, owner := range r.owners {
		change := besideChanges[random.IntN(len(besideChanges))]
		planted[change]++
		r.plant(t, owner, change)
	}
	r.reset(t)
	r.log.take()
	tally = &besideTally{counts: map[string]int{}}
	for change, n := range planted {
		tally.add("planted "+change, n)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var others sync.WaitGroup
	beside := func(pause time.Duration, step func()) {
		others.Go(func() {
			for ctx.Err() == nil {
				step()
				time.Sleep(pause)
			}
		})
	}
	failed := func(role string, err error) {
		if err != nil && ctx.Err() == nil {
			tally.add(role+" ["+stateOf(err)+"]", 1)
		}
	}
	beside(2*time.Millisecond, func() {
		rows, err := r.database.Pool.Query(ctx, `
			select a.application_name || ' waits for ' || b.application_name || ' on ' || w.locktype || coalesce(' ' || w.relation::regclass::text, '') || ' ' || w.mode
			from pg_locks w join pg_stat_activity a on a.pid = w.pid cross join lateral unnest(pg_blocking_pids(w.pid)) p(pid) join pg_stat_activity b on b.pid = p.pid
			where not w.granted and a.datname = current_database() and a.application_name like 'role-%'`)
		if err != nil {
			return
		}
		seen, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, line := range seen {
			tally.add("sampled: "+line, 1)
		}
	})
	beside(5*time.Millisecond, func() {
		stored, bad, _, _, err := embedqueue.ProcessBatch(ctx, r.queue)
		failed("embedder", err)
		tally.add("embedder stored", stored)
		tally.add("embedder failed", bad)
	})
	if how.saves {
		var gone sync.Map
		for lane := range 2 {
			random := rand.New(rand.NewPCG(random.Uint64(), uint64(lane)))
			beside(15*time.Millisecond, func() {
				owner := r.owners[random.IntN(len(r.owners))]
				if _, busy := gone.LoadOrStore(owner, true); busy {
					return
				}
				defer gone.Delete(owner)
				failed("save of a "+owner.kind, r.saveOwner(ctx, owner, random))
				tally.add("saves of a "+owner.kind, 1)
			})
		}
	}
	if how.upkeep {
		beside(20*time.Millisecond, func() {
			repaired, err := store.RepairMeaningVectorOwners(ctx, r.upkeep.Pool, 20)
			failed("owner repair", err)
			tally.add("owner repairs", repaired)
			marked, err := store.MarkMeaningVectorRepeats(ctx, r.upkeep.Pool)
			failed("repeat pass", err)
			tally.add("repeat marks", marked)
			_, _, err = store.SweepStaleMeaningVectorCopies(ctx, r.upkeep.Pool)
			failed("stale sweep", err)
			failed("partition pass", r.upkeep.EnsureMeaningVectorPartitions(ctx))
		})
	}
	var filled, repaired atomic.Bool
	if how.graphs {
		beside(50*time.Millisecond, func() {
			built, err := r.upkeep.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
			failed("graph build", err)
			tally.add("graphs built", len(built))
			if len(built) > 0 && !repaired.Load() {
				tally.add("graphs built beside the repair", len(built))
			}
		})
	}
	var both sync.WaitGroup
	started := time.Now()
	both.Go(func() {
		for ctx.Err() == nil {
			hold := time.Duration(0)
			if how.fillHold > 0 {
				hold = rand.N(how.fillHold)
			}
			written, done, refused, err := r.fillBatch(ctx, how.fillLimit, hold)
			failed("fill", err)
			tally.add("fill rows", int(written))
			if refused {
				tally.add("fill refused by a writer's key", 1)
			} else {
				tally.add("fill batches", 1)
			}
			if done {
				filled.Store(true)
				tally.add("fill ms", int(time.Since(started).Milliseconds()))
				return
			}
			time.Sleep(rand.N(how.fillPause + 1))
		}
	})
	both.Go(func() {
		var repair WindowMembershipRepair
		var logged BlockIndexTick
		var cursors BlockIndexCursors
		live := liveAheadDocuments{}
		for ctx.Err() == nil {
			_, cursors = r.repair.blockIndexTick(ctx, cursors, live, &repair, &logged)
			if repair.done {
				repaired.Store(true)
				tally.add("repair ms", int(time.Since(started).Milliseconds()))
				if !filled.Load() {
					tally.add("repair ended before the fill", 1)
				}
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	ended := make(chan struct{})
	go func() { both.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(3 * time.Minute):
		t.Errorf("the fill (done %t) or the repair (done %t) did not end in 3 minutes: %v", filled.Load(), repaired.Load(), r.leftovers(t))
	}
	atEnd = r.differences(t)
	stop()
	both.Wait()
	others.Wait()
	for line, n := range r.log.take() {
		tally.add("log: "+line, n)
	}
	r.index(t)
	r.embedAll(t)
	if left = r.leftovers(t); len(left) != 0 {
		finishMembership(t, r.database, r.repair)
	}
	for range 500 {
		_, err := store.RepairMeaningVectorOwners(t.Context(), r.upkeep.Pool, 50)
		if err != nil {
			t.Fatal(err)
		}
		if r.number(t, `select count(*) from meaning_vectors_owner_repairs`) == 0 {
			break
		}
	}
	return tally, atEnd, r.differences(t), left
}

func (r *besideRig) saveOwner(ctx context.Context, owner besideOwner, random *rand.Rand) error {
	words := fmt.Sprintf("a save %d", random.IntN(1_000_000))
	if owner.kind == "document" {
		if _, err := joinedReplaceText(r.save, owner.id, besideDocumentText(words, 3+random.IntN(5)), model.Actor{Kind: "user", ID: "alice"}); err != nil {
			return err
		}
		if err := joinedWrite(r.save, func(ctx context.Context) error {
			_, err := r.save.SettleVersion(ctx, owner.id, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			return err
		}
		_, err := r.saves.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, owner.id)
		return err
	}
	return pgx.BeginFunc(ctx, r.saves.Pool, func(tx pgx.Tx) error {
		issue, column, table := "CORE-1", "body", owner.kind+"s"
		if owner.kind == "ask" {
			issue, column = "CORE-2", "question"
		}
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update `+table+` set `+column+` = $2 where id = $1::uuid`, owner.id, besideParagraphs(words, 1+random.IntN(6)))
		return err
	})
}

func (r *besideRig) deadlocks(t *testing.T) int64 {
	t.Helper()
	return r.number(t, `select deadlocks from pg_stat_database where datname = current_database()`)
}

func besideLine(tally *besideTally) string {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(tally.counts)) {
		if tally.counts[key] != 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", key, tally.counts[key]))
		}
	}
	return strings.Join(parts, "; ")
}

func besideHow(at int) besideRound {
	how := besideRound{fillLimit: 200, fillHold: 50 * time.Millisecond, fillPause: 200 * time.Millisecond, saves: at%4 != 0, upkeep: at%2 == 1, graphs: at%4 == 3}
	if at%3 == 1 {
		how.fillLimit, how.fillHold, how.fillPause = 20, 20*time.Millisecond, 40*time.Millisecond
	}
	if at%3 == 2 {
		how.fillLimit, how.fillHold, how.fillPause = 200, 300*time.Millisecond, 100*time.Millisecond
	}
	return how
}

// TestFillBesideRepairRounds runs both at once over the same owners, with the embedder, saves and the other writers.
func TestFillBesideRepairRounds(t *testing.T) {
	rig := openBeside(t, besideSetting("BESIDE_DOCUMENTS", 60), besideSetting("BESIDE_ITEMS", 100), 60)
	total := &besideTally{counts: map[string]int{}}
	seed := uint64(besideSetting("BESIDE_SEED", 1))
	rounds := besideSetting("BESIDE_ROUNDS", 24)
	bad := 0
	for at := range rounds {
		how := besideHow(at)
		tally, atEnd, after, left := rig.round(t, rand.New(rand.NewPCG(seed, uint64(at))), how)
		t.Logf("TEST round %d %+v: at the end of both %v; after the queues %v; left by the repair %v; %s", at, how, atEnd, after, left, besideLine(tally))
		if len(atEnd)+len(after)+len(left) != 0 {
			bad++
			t.Errorf("round %d leaves differences", at)
		}
		for key, n := range tally.counts {
			total.add(key, n)
		}
	}
	time.Sleep(1500 * time.Millisecond)
	t.Logf("TEST total of %d rounds, %d with differences, deadlocks counted by PostgreSQL %d: %s", rounds, bad, rig.deadlocks(t), besideLine(total))
	if n := rig.deadlocks(t); n != 0 {
		t.Errorf("PostgreSQL ended %d deadlocks", n)
	}
}

// TestFillBesideRepairGraphBuild keeps the first graph builds waiting on an old snapshot, and runs the repair beside them.
func TestFillBesideRepairGraphBuild(t *testing.T) {
	rig := openBeside(t, 2*len(besideChanges), 2*len(besideChanges), 4)
	rig.reset(t)
	ctx := t.Context()
	rig.fillToEnd(t)
	testwait.Eventually(t, "the project's partition of meaning_vectors to be attached", func() bool {
		if err := rig.upkeep.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
		return rig.number(t, `select count(*) from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'meaning_vectors'::regclass and c.relname = meaning_vectors_partition_name('CORE')`) == 1
	})
	old, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(context.Background())
	var copies int64
	if err := old.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		built []string
		err   error
	}
	ended := make(chan outcome, 1)
	go func() {
		built, err := rig.upkeep.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
		ended <- outcome{built, err}
	}()
	testwait.Eventually(t, "a graph build to wait for the old snapshot", func() bool {
		return rig.number(t, `select count(*) from pg_stat_progress_create_index where phase like 'waiting%' and datname = current_database()`) > 0
	})
	slowest := map[string]time.Duration{}
	for at, change := range besideChanges {
		for kind, owner := range rig.owners4(at) {
			rig.plant(t, owner, change)
			membershipExec(t, rig.database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2) on conflict do nothing`, owner.kind, owner.id)
			started := time.Now()
			if settled, err := rig.repair.repairWindowOwner(ctx, owner.kind, owner.id); err != nil || !settled {
				t.Errorf("the repair of a %s (%s) beside the waiting build: %t, %v", kind, change, settled, err)
			}
			slowest[change] = max(slowest[change], time.Since(started))
		}
	}
	waiting := rig.number(t, `select count(*) from pg_stat_progress_create_index where phase like 'waiting%' and datname = current_database()`)
	t.Logf("TEST graph build: %d copies; the slowest repair of each change beside the build %v; builds still waiting after them %d", copies, slowest, waiting)
	if waiting == 0 {
		t.Error("the build did not wait through the repairs")
	}
	if err := old.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the graph builds to end", ended)
	rig.embedAll(t)
	differences := rig.differences(t)
	t.Logf("TEST graph build: built %v, %v; differences %v", result.built, result.err, differences)
	if result.err != nil || len(result.built) == 0 || len(differences) != 0 {
		t.Error("the graph builds beside the repair failed or left differences")
	}
}

// TestFillBesideRepairRepeatMark follows the mark of a repeated text through a window whose text the repair gives back.
func TestFillBesideRepairRepeatMark(t *testing.T) {
	rig := openBeside(t, 2, 2, 2)
	ctx := t.Context()
	document := createOwedDocument(t, rig.database, rig.save, "CORE-1", "", "repeats", strings.Repeat("# The same section\n\nThe same text.\n\n", 3), "")
	settle(t, rig.database, document)
	var comment string
	same := strings.Repeat("The same sentence of the comment. ", 30)
	if err := rig.database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`,
		same+"\n\n"+same+"\n\n"+same).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	rig.index(t)
	rig.embedAll(t)
	rig.reset(t)
	rig.fillToEnd(t)
	rig.until(t, "the project's partition to be attached", func() bool {
		if err := rig.upkeep.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
		return rig.number(t, `select count(*) from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'meaning_vectors'::regclass and c.relname = meaning_vectors_partition_name('CORE')`) == 1
	})
	if _, err := rig.upkeep.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	pass := func() {
		rig.until(t, "the repeat queue to be empty", func() bool {
			if _, err := store.MarkMeaningVectorRepeats(ctx, rig.upkeep.Pool); err != nil {
				t.Fatal(err)
			}
			return rig.number(t, `select count(*) from meaning_vectors_repeat_queue`) == 0
		})
	}
	wrong := func() (n int64) {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := tx.QueryRow(ctx, `select meaning_vectors_set_repeats('CORE', null, null, null)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	marked := func(windows, key string) int64 {
		return rig.number(t, `select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2 and text_repeat`, windows, key)
	}
	pass()
	for _, owner := range []besideOwner{{"document", document, "document_block", document}, {"comment", comment, "comment_block", "comment/" + comment}} {
		first, wrongFirst := marked(owner.windows, owner.key), wrong()
		rig.plant(t, owner, "returned text")
		pass()
		planted, wrongPlanted := marked(owner.windows, owner.key), wrong()
		membershipExec(t, rig.database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2) on conflict do nothing`, owner.kind, owner.id)
		if settled, err := rig.repair.repairWindowOwner(ctx, owner.kind, owner.id); err != nil || !settled {
			t.Fatalf("the repair: %t, %v", settled, err)
		}
		before, wrongBefore := marked(owner.windows, owner.key), wrong()
		pass()
		after, wrongAfter := marked(owner.windows, owner.key), wrong()
		t.Logf("TEST repeat mark of a %s: marked windows (wrong marks): %d (%d) at the start, %d (%d) with the planted text, %d (%d) after the repair and before the pass, %d (%d) after the pass", owner.kind,
			first, wrongFirst, planted, wrongPlanted, before, wrongBefore, after, wrongAfter)
		if first == 0 || planted >= first || after != first || wrongFirst+wrongPlanted+wrongAfter != 0 || wrongBefore == 0 {
			t.Errorf("the mark of the %s did not follow the repair through the queue", owner.kind)
		}
	}
	if left := rig.differences(t); len(left) != 0 {
		t.Errorf("meaning_vectors is not embeddings: %v", left)
	}
}

// TestFillBesideRepairControls breaks what carries a change, and expects the comparison to show stale rows.
func TestFillBesideRepairControls(t *testing.T) {
	t.Run("without the triggers", func(t *testing.T) {
		rig := openBeside(t, 30, 50, 20)
		stale := 0
		storetest.StopMeaningVectorSync(t, rig.database)
		for at := range 3 {
			tally, atEnd, after, _ := rig.round(t, rand.New(rand.NewPCG(7, uint64(at))), besideRound{fillLimit: 200, fillHold: 50 * time.Millisecond, fillPause: 100 * time.Millisecond})
			t.Logf("TEST control without the triggers, round %d: at the end of both %v; after the queues %v; %s", at, atEnd, after, besideLine(tally))
			stale += len(atEnd) + len(after)
		}
		if stale == 0 {
			t.Error("the comparison shows no stale row without the triggers")
		}
	})
	t.Run("without the owner's key", func(t *testing.T) {
		rig := openBeside(t, 30, 50, 20)
		besideDropKey(t, rig.database)
		stale := 0
		for at := range 6 {
			tally, atEnd, after, _ := rig.round(t, rand.New(rand.NewPCG(9, uint64(at))), besideRound{fillLimit: 200, fillHold: 300 * time.Millisecond, fillPause: 20 * time.Millisecond})
			t.Logf("TEST control without the key, round %d: at the end of both %v; after the queues %v; %s", at, atEnd, after, besideLine(tally))
			stale += len(atEnd) + len(after)
		}
		if stale == 0 {
			t.Error("the comparison shows no stale row without the key")
		}
	})
}

// besideDropKey takes the owner's key out of the triggers' functions, as store's dropSyncKeyLock does.
func besideDropKey(t *testing.T, database *store.Store) {
	t.Helper()
	const key = `perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_kind || '/' || split_part(p_id, '#', 1), 0));`
	definition := func(name string) (text string) {
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure)`, "public."+name).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	copies := definition("meaning_vectors_sync(text, text, text)")
	if !strings.Contains(copies, key) {
		t.Fatal("meaning_vectors_sync does not take the key as this test says")
	}
	membershipExec(t, database, strings.Replace(copies, key, "", 1))
	for _, name := range []string{"meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()"} {
		text := definition(name)
		from := strings.Index(text, "for v_owner in")
		if from < 0 {
			t.Fatalf("%s has no loop over the owners", name)
		}
		to := strings.Index(text[from:], "end loop;")
		membershipExec(t, database, text[:from]+text[from+to+len("end loop;"):])
	}
}

// TestFillBesideRepairCost times each side alone and beside the other, in blocks of the order alone, both, both, alone.
func TestFillBesideRepairCost(t *testing.T) {
	rig := openBeside(t, besideSetting("BESIDE_COST_DOCUMENTS", 300), besideSetting("BESIDE_COST_ITEMS", 700), 200)
	type sample struct {
		owners, refused       int
		repair                time.Duration
		batches, rows, waited int
		fill                  []time.Duration
		wal                   int64
	}
	run := func(change string, withRepair, withFill bool) (s sample) {
		for _, owner := range rig.owners {
			rig.plant(t, owner, change)
		}
		rig.reset(t)
		rig.log.take()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var fill sync.WaitGroup
		if withFill {
			fill.Go(func() {
				for ctx.Err() == nil {
					started := time.Now()
					result, err := rig.fills.FillMeaningVectorsBatch(ctx)
					took := time.Since(started)
					switch {
					case errors.Is(err, store.ErrMeaningVectorsFillPaused):
						s.waited++
					case err != nil:
						if ctx.Err() == nil {
							t.Errorf("the fill: %v", err)
						}
						return
					case result.Done:
						if !withRepair {
							return
						}
						if _, err := rig.fills.Pool.Exec(ctx, `update meaning_vectors_fill set kind = '', id = '', done = false`); err != nil && ctx.Err() == nil {
							t.Error(err)
						}
					case result.Written > 0:
						s.batches++
						s.rows += int(result.Written)
						s.wal += result.WALBytes
						s.fill = append(s.fill, took)
					}
					time.Sleep(3 * took)
				}
			})
		}
		if withRepair {
			var repair WindowMembershipRepair
			started := time.Now()
			for !repair.done {
				if _, err := rig.repair.ReconcileWindowMembership(ctx, &repair); err != nil {
					t.Fatal(err)
				}
			}
			s.repair, s.owners = time.Since(started), len(rig.owners)
			stop()
		}
		fill.Wait()
		for line, n := range rig.log.take() {
			if strings.Contains(line, "left an owner owed") {
				s.refused += n
			}
		}
		rig.embedAll(t)
		return s
	}
	for _, change := range []string{"covers", "removed"} {
		for block := range besideSetting("BESIDE_COST_BLOCKS", 4) {
			for _, both := range []bool{false, true, true, false} {
				if both {
					s := run(change, true, true)
					t.Logf("TEST cost %s block %d both: repair %.2f ms per owner (%d owners, %d refused and tried again); fill batch median %.1f ms, 95th %.1f ms, longest %.1f ms (%d batches, %d refused), %.0f log bytes per row", change, block,
						float64(s.repair.Microseconds())/1000/float64(s.owners), s.owners, s.refused, quantileMS(s.fill, 0.5), quantileMS(s.fill, 0.95), quantileMS(s.fill, 1), s.batches, s.waited, float64(s.wal)/float64(max(s.rows, 1)))
					continue
				}
				alone := run(change, true, false)
				f := run("locked", false, true)
				t.Logf("TEST cost %s block %d alone: repair %.2f ms per owner (%d owners, %d refused); fill batch median %.1f ms, 95th %.1f ms, longest %.1f ms (%d batches, %d refused), %.0f log bytes per row", change, block,
					float64(alone.repair.Microseconds())/1000/float64(alone.owners), alone.owners, alone.refused, quantileMS(f.fill, 0.5), quantileMS(f.fill, 0.95), quantileMS(f.fill, 1), f.batches, f.waited, float64(f.wal)/float64(max(f.rows, 1)))
			}
		}
	}
}

func quantileMS(durations []time.Duration, at float64) float64 {
	if len(durations) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(durations))
	return float64(sorted[int(at*float64(len(sorted)-1))].Microseconds()) / 1000
}
