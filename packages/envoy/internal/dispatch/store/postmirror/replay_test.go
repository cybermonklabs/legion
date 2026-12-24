package postmirror_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// modelFile is the model this test replays, relative to the repository root.
const modelFile = "packages/envoy/internal/dispatch/store/postmirror/post_mirror.qnt"

// The model's message side and base build, as post_mirror.qnt names them.
const (
	sideMessage = "message"
	sideComment = "comment"
	buildBase   = "base"
)

// postIDs is the uuid each post of the model stands for: p1 a message on an issue, p2 a direct
// message with attempts, d a release-1 direct post with no message side.
var postIDs = map[string]string{
	"p1": "00000000-0000-4000-8000-0000000000a1",
	"p2": "00000000-0000-4000-8000-0000000000a2",
	"d":  "00000000-0000-4000-8000-0000000000a3",
}

// pausePost is a message no action of the model writes, the oldest root the copy of messages
// reads, so the copy's first row is its own: the copy pauses there (model_copy_pause), after its
// statement took its snapshot and before it read any post of the model.
const pausePost = "00000000-0000-4000-8000-0000000000a0"

// pauseKey is the advisory key the paused copy waits on while the test holds it.
const pauseKey = 73730001

// attemptTarget is the target of every attempt of the model, p2's and d's.
const attemptTarget = "session:s1"

const alice = `{"kind":"user","id":"alice"}`

// TestTheMirrorAgreesWithItsModel replays traces of post_mirror.qnt on Postgres, migrated as a
// deployment is while the base serves: through the base, with the base's rows, then through every
// mirror migration of this release, so each copy migration is a step of the trace. Each base write
// is a statement on the message side and each release-1 write one on the comment side, each in a
// transaction of its own build that stays open until the model commits it, so the real triggers
// mirror it; each drain settles a reference queue's mark, each embed scan writes an eligible
// window's vector, each copy step applies its migrations (the copy of messages pausing after its
// snapshot so the model's writes can commit while it runs), and the vector copy runs
// docs.CopyMovedEmbeddings. After every step it compares each side of each post as committed (its
// row, attempts, refs_grammar_owed mark and window) and the mirror's echoes with the model's
// state. The traces must cover a write committed while the copy of messages runs and an embed of
// p1's message window between the copy of messages and the windows' migration (embedBeforePark).
// Production change that fails it: a mirror trigger that misses a write in either direction, a
// windows mirror that carries no vector before the windows' migration, a copy that writes an older
// value over a write that committed while it ran, a settle that leaves the twin's mark, a parked
// window left eligible, or a trigger that mirrors a write the mirror made.
func TestTheMirrorAgreesWithItsModel(t *testing.T) {
	opts := modelreplay.RunOptions{Main: modelFile, Seed: "0x51a7", Traces: 12, Samples: 12, Steps: 60}
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	versions := readVersions(t)
	taken := map[string]int{}
	writtenDuringCopy, embeddedBeforePark := 0, 0
	var tally sync.Mutex
	// Each trace replays on a database of its own, so the traces run side by side and the replay
	// fits the target's 60 s deadline.
	if !t.Run("traces", func(t *testing.T) {
		for _, trace := range traces {
			t.Run(trace.Name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, versions)
				modelreplay.Replay(t, trace, w.step)
				tally.Lock()
				defer tally.Unlock()
				for action, count := range w.taken {
					taken[action] += count
				}
				if w.writtenDuringCopy {
					writtenDuringCopy++
				}
				if w.embeddedBeforePark {
					embeddedBeforePark++
				}
			})
		}
	}) {
		return
	}
	// A replay that never took an action compares none of its SQL.
	for _, action := range []string{"write", "fire", "commit", "drain", "embed", "copyStart", "copyEnd",
		"copyWindows", "copyAttempts", "copyOwed", "copyVectors"} {
		if taken[action] == 0 {
			t.Errorf("no trace of %d took %s: the replay compared none of it", len(traces), action)
		}
	}
	for _, write := range []string{"base edit", "base delete", "base attempt", "base settle", "release1 edit",
		"release1 delete", "release1 attempt", "release1 take", "release1 withdraw"} {
		if taken[write] == 0 {
			t.Errorf("no trace of %d took a %s: the replay compared none of it", len(traces), write)
		}
	}
	if writtenDuringCopy == 0 {
		t.Errorf("no trace of %d committed a write while the copy of messages ran: the replay compared no copy against such a write", len(traces))
	}
	if embeddedBeforePark == 0 {
		t.Errorf("no trace of %d embedded p1's message window after the copy of messages and before the windows' migration: the replay compared no twin the windows' mirror wrote before the park", len(traces))
	}
	t.Logf("%d traces replayed, %d with a write committed during the copy, %d with p1's window embedded before the park; actions taken: %v",
		len(traces), writtenDuringCopy, embeddedBeforePark, taken)
}

// versions are the migrations the replay applies, by the name of their file: the newest before the
// copy, and the copy of each pair the model steps through.
type versions struct {
	beforeCopy, commentsCopy, windowsCopy, attemptsCopy int
}

func readVersions(t *testing.T) versions {
	t.Helper()
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	named := map[string]int{}
	var numbers []int
	for _, entry := range entries {
		base, up := strings.CutSuffix(entry.Name(), ".up.sql")
		digits, name, _ := strings.Cut(base, "_")
		number, err := strconv.Atoi(digits)
		if !up || err != nil {
			continue
		}
		named[name] = number
		numbers = append(numbers, number)
	}
	v := versions{commentsCopy: named["comments_copy"], windowsCopy: named["embeddings_park_and_twin"], attemptsCopy: named["comment_deliveries_copy"]}
	if v.commentsCopy == 0 || v.windowsCopy == 0 || v.attemptsCopy == 0 {
		t.Fatalf("the embedded migrations lack a copy the model steps through: %+v", v)
	}
	for _, number := range numbers {
		if number < v.commentsCopy && number > v.beforeCopy {
			v.beforeCopy = number
		}
	}
	return v
}

// openBeforeTheCopy is a database as a deployment leaves it when its boot reaches the copy: the
// base's rows written on the base's schema (the pause post; p1 on issue MOVED-1, owed by
// refs_grammar_owed, with a pending window; p2 to session s1 with a pending attempt and an embedded
// window), then every migration of this release before the copy, then release 1's direct post d
// with its attempt. It holds the replay's two instruments: model_echo_probe, a row for each entry
// to the mirror (mirror_enter, wrapped) made while the guard is already on, and model_copy_pause,
// which holds the copy of messages at the pause post while the test holds pauseKey.
func openBeforeTheCopy(t *testing.T, v versions) *store.Store {
	t.Helper()
	key := fmt.Sprintf("the post mirror model's database, through %d before the copy", v.beforeCopy)
	return storetest.OpenFrom(t, key, func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		if err := database.MigrateThrough(ctx, storetest.MovedPostsBaseMigration); err != nil {
			return fmt.Errorf("migrate through the base: %w", err)
		}
		if err := execAll(ctx, database.Pool, baseRows()); err != nil {
			return fmt.Errorf("write the base's rows: %w", err)
		}
		if err := database.MigrateThrough(ctx, v.beforeCopy); err != nil {
			return fmt.Errorf("migrate through the mirror: %w", err)
		}
		if err := execAll(ctx, database.Pool, instruments()); err != nil {
			return fmt.Errorf("install the replay's instruments: %w", err)
		}
		return execAll(ctx, database.Pool, releaseOneRows())
	})
}

func baseRows() []string {
	p1, p2 := postIDs["p1"], postIDs["p2"]
	return []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '` + alice + `', 'U0001')`,
		`insert into messages (id, issue_key, author, body, created_at)
			values ('` + pausePost + `', 'MOVED-1', '` + alice + `', 'The copy pauses at this post.', '2000-01-01T00:00:00Z')`,
		`insert into messages (id, issue_key, author, body) values ('` + p1 + `', 'MOVED-1', '` + alice + `', 'body-0')`,
		`insert into messages (id, author, body, target) values ('` + p2 + `', '` + alice + `', 'body-0', '` + attemptTarget + `')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ('` + p2 + `', 1, 'steer', 's1', 'pending', '` + alice + `')`,
		`select embeddings_enqueue_window('message_block', 'message/` + p1 + `#b1', 'The window of p1.', array['b1'])`,
		`select embeddings_enqueue_window('message_block', 'message/` + p2 + `#b1', 'The window of p2.', array['b1'])`,
		`update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = 'base-model',
			embedded_hash = content_hash, embedded_at = clock_timestamp()
			where kind = 'message_block' and id = 'message/` + p2 + `#b1'`,
	}
}

func instruments() []string {
	return []string{
		`create table model_echo_probe (xact xid8 not null default pg_current_xact_id())`,
		`alter function mirror_enter() rename to model_mirror_enter`,
		`create function mirror_enter() returns text language plpgsql as $$
		declare
		  v_saved text := model_mirror_enter();
		begin
		  if v_saved = 'on' then
		    insert into model_echo_probe default values;
		  end if;
		  return v_saved;
		end $$`,
		// The pause waits with no lock_timeout of its own: the copy's 500 ms would end it while the
		// test writes; the function's setting ends with its call, so the copy's own bound stands.
		`create function model_copy_pause() returns trigger language plpgsql set lock_timeout = 0 as $$
		begin
		  if new.id = '` + pausePost + `' and current_setting('dispatch.mirroring', true) = 'on' then
		    perform pg_advisory_xact_lock(` + strconv.Itoa(pauseKey) + `);
		  end if;
		  return new;
		end $$`,
		`create trigger model_copy_pause before insert or update on comments
			for each row execute function model_copy_pause()`,
	}
}

func releaseOneRows() []string {
	d := postIDs["d"]
	return []string{
		`insert into comments (id, author, body, direct_session_id) values ('` + d + `', '` + alice + `', 'body-0', 's1')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, requested_by)
			values ('` + d + `', '` + attemptTarget + `', 1, 'steer', 's1', 'env-d-1', 'sent', '` + alice + `')`,
	}
}

func execAll(ctx context.Context, pool *store.Pool, statements []string) error {
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// world is one trace's database and the transactions the model holds open: each build's writer
// connection and its open transaction, the copy of messages while it runs, and the actions taken.
type world struct {
	t                 *testing.T
	ctx               context.Context
	database          *store.Store
	versions          versions
	writers           map[string]*pgx.Conn
	open              map[string]pgx.Tx
	holder            *pgx.Conn
	copying           chan error
	prev              modelreplay.State
	taken             map[string]int
	writtenDuringCopy bool
	// embeddedBeforePark is the model's embedBeforePark witness reached: p1's comment and its
	// window's vector stand after the copy of messages and before the windows' migration.
	embeddedBeforePark bool
}

func newWorld(t *testing.T, v versions) *world {
	t.Helper()
	ctx := context.Background()
	w := &world{t: t, ctx: ctx, database: openBeforeTheCopy(t, v), versions: v,
		writers: map[string]*pgx.Conn{}, open: map[string]pgx.Tx{}, taken: map[string]int{}}
	connect := func(what string) *pgx.Conn {
		conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect %s: %v", what, err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	for _, build := range []string{buildBase, "release1"} {
		w.writers[build] = connect("the " + build + " writer")
	}
	w.holder = connect("the holder of the copy's pause")
	// A trace that fails mid-step leaves the copy of messages paused, and it may wait on an open
	// writer's row: both are let go before the connections close.
	t.Cleanup(func() {
		for _, tx := range w.open {
			_ = tx.Rollback(context.Background())
		}
		if w.copying != nil {
			_, _ = w.holder.Exec(context.Background(), `select pg_advisory_unlock_all()`)
			<-w.copying
		}
	})
	return w
}

// step applies the action the model took to the database, then compares what the database
// committed with the model's state after it.
func (w *world) step(state modelreplay.State) error {
	w.taken[state.Action]++
	var err error
	switch state.Action {
	case "init":
	case "write":
		err = w.write(state)
	case "fire":
		_, err = pickString(state, "firing")
	case "commit":
		err = w.commit(state)
	case "drain":
		err = w.drain(state)
	case "embed":
		err = w.embed(state)
	case "copyStart":
		err = w.copyStart()
	case "copyEnd":
		err = w.copyEnd()
	case "copyWindows":
		err = w.migrate("the park and twins of the pending windows", w.versions.windowsCopy)
	case "copyAttempts":
		err = w.migrate("the copy of attempts", w.versions.attemptsCopy)
	case "copyOwed":
		err = w.migrateAll()
	case "copyVectors":
		err = w.copyVectors()
	default:
		err = fmt.Errorf("unrecognized post mirror action %q", state.Action)
	}
	if err != nil {
		return err
	}
	if copies, ok := state.Vars["copies"].(modelreplay.Map); ok {
		if during, ok := state.Vars["duringCopy"].(modelreplay.Set); ok && len(during) > 0 && mapString(copies, "rows") == "done" {
			w.writtenDuringCopy = true
		}
		if mapString(copies, "rows") == "done" && mapString(copies, "windows") == "waiting" {
			sides, err := modelSides(state)
			if err != nil {
				return err
			}
			if p1 := sides[sideKey{"p1", sideComment}]; p1.Row.Stands && p1.Window.Vector {
				w.embeddedBeforePark = true
			}
		}
	}
	if err := w.compare(state); err != nil {
		return err
	}
	w.prev = state
	return nil
}

// write opens the build's transaction and sends its one statement, as the base writes the message
// side and release 1 the comment side; the triggers mirror it in that transaction.
func (w *world) write(state modelreplay.State) error {
	build, err := pickString(state, "writer")
	if err != nil {
		return err
	}
	post, err := pickString(state, "post")
	if err != nil {
		return err
	}
	kind, err := pickString(state, "kind")
	if err != nil {
		return err
	}
	attempt, err := pickInt(state, "attempt")
	if err != nil {
		return err
	}
	body, err := varInt(w.prev, "nextBody")
	if err != nil {
		return err
	}
	w.taken[build+" "+kind]++
	statement, args, err := writeStatement(build, kind, postIDs[post], attempt, body)
	if err != nil {
		return err
	}
	if w.open[build] != nil {
		return fmt.Errorf("the model writes in %s's transaction while it is open", build)
	}
	tx, err := w.writers[build].Begin(w.ctx)
	if err != nil {
		return fmt.Errorf("begin %s's transaction: %w", build, err)
	}
	w.open[build] = tx
	// A write the model takes beside another open transaction must not wait on it: Postgres
	// serializes what the model runs side by side, and this bound names it instead of hanging.
	if _, err := tx.Exec(w.ctx, `set local lock_timeout = '10s'`); err != nil {
		return fmt.Errorf("bound %s's lock waits: %w", build, err)
	}
	tag, err := tx.Exec(w.ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s %s of %s refused: %w", build, kind, post, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%s %s of %s wrote %d rows, want 1", build, kind, post, tag.RowsAffected())
	}
	return nil
}

// writeStatement is the statement of one write: the base's on messages and message_deliveries,
// release 1's on comments and comment_deliveries.
func writeStatement(build, kind, id string, attempt, body int) (string, []any, error) {
	table, deliveries, key := "comments", "comment_deliveries", "comment_id = $1 and target = '"+attemptTarget+"'"
	if build == buildBase {
		table, deliveries, key = "messages", "message_deliveries", "message_id = $1"
	}
	switch kind {
	case "edit":
		return `update ` + table + ` set body = $2, edited_at = now() where id = $1`, []any{id, "body-" + strconv.Itoa(body)}, nil
	case "delete":
		return `update ` + table + ` set body = '', deleted_at = now(), deleted_by = author where id = $1`, []any{id}, nil
	case "attempt":
		if build == buildBase {
			return `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, $2, 'steer', 's1', 'pending', '` + alice + `')`, []any{id, attempt}, nil
		}
		return `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
			values ($1, '` + attemptTarget + `', $2, 'steer', 's1', 'pending', '` + alice + `')`, []any{id, attempt}, nil
	case "settle":
		return `update ` + deliveries + ` set state = 'sent', envelope_id = 'env-' || $2::int where ` + key + ` and attempt = $2::int`,
			[]any{id, attempt}, nil
	case "take":
		return `update ` + deliveries + ` set accepted_at = now(), accepted_as = 'user_turn' where ` + key + ` and attempt = $2`,
			[]any{id, attempt}, nil
	case "withdraw":
		return `update ` + deliveries + ` set withdrawn_at = now() where ` + key + ` and attempt = $2`, []any{id, attempt}, nil
	}
	return "", nil, fmt.Errorf("unrecognized write %q", kind)
}

// commit commits the build's open transaction.
func (w *world) commit(state modelreplay.State) error {
	build, err := pickString(state, "committer")
	if err != nil {
		return err
	}
	tx := w.open[build]
	if tx == nil {
		return fmt.Errorf("the model commits %s's transaction, which is not open", build)
	}
	delete(w.open, build)
	if err := tx.Commit(w.ctx); err != nil {
		return fmt.Errorf("commit %s's transaction: %w", build, err)
	}
	return nil
}

// drain claims the post's refs_grammar_owed mark on one side, as a drain claims its batch (`for
// update skip locked`), and settles it, the delete whose trigger settles the twin.
func (w *world) drain(state modelreplay.State) error {
	build, err := pickString(state, "drainer")
	if err != nil {
		return err
	}
	post, err := pickString(state, "drained")
	if err != nil {
		return err
	}
	side, err := pickString(state, "drainSide")
	if err != nil {
		return err
	}
	return w.inTransaction(build+"'s drain of "+post+"'s "+side+" mark", func(tx pgx.Tx) error {
		tag, err := tx.Exec(w.ctx, `
			delete from refs_grammar_owed where (kind, id) in (
				select kind, id from refs_grammar_owed where kind = $1 and id = $2 for update skip locked)`, side, postIDs[post])
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("claimed %d marks, want the 1 the model claims", tag.RowsAffected())
		}
		return nil
	})
}

// embed writes the vector of the post's window on one side, as a scan writes a row it claimed due
// and pending; a row that is parked or holds its vector is no claim.
func (w *world) embed(state modelreplay.State) error {
	build, err := pickString(state, "embedder")
	if err != nil {
		return err
	}
	post, err := pickString(state, "embedded")
	if err != nil {
		return err
	}
	side, err := pickString(state, "embedSide")
	if err != nil {
		return err
	}
	return w.inTransaction(build+"'s embed of "+post+"'s "+side+" window", func(tx pgx.Tx) error {
		tag, err := tx.Exec(w.ctx, `
			update embeddings set embedding = array_fill(0.25::real, array[1536])::vector, model = 'replay-model',
			       embedded_hash = content_hash, embedded_at = clock_timestamp(), attempt_count = 0
			where kind = $1 and id = $2 and embedded_hash is distinct from content_hash and not dead and next_attempt_at <= now()`,
			side+"_block", windowID(side, post))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("claimed %d windows, want the 1 the model finds eligible", tag.RowsAffected())
		}
		return nil
	})
}

func (w *world) inTransaction(what string, write func(pgx.Tx) error) error {
	tx, err := w.database.Pool.Begin(w.ctx)
	if err != nil {
		return fmt.Errorf("%s: begin: %w", what, err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if _, err := tx.Exec(w.ctx, `set local lock_timeout = '10s'`); err != nil {
		return fmt.Errorf("%s: bound its lock waits: %w", what, err)
	}
	if err := write(tx); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(w.ctx); err != nil {
		return fmt.Errorf("%s: commit: %w", what, err)
	}
	return nil
}

// copyStart starts the copy of messages and waits until it holds at the pause post: its statement
// has its snapshot and has read no post of the model.
func (w *world) copyStart() error {
	if _, err := w.holder.Exec(w.ctx, `select pg_advisory_lock($1)`, pauseKey); err != nil {
		return fmt.Errorf("hold the copy's pause: %w", err)
	}
	w.copying = make(chan error, 1)
	go func(done chan<- error) { done <- w.database.MigrateThrough(w.ctx, w.versions.commentsCopy) }(w.copying)
	paused := testwait.Until(w.t, "the copy of messages to hold at its pause", func() (string, bool) {
		if len(w.copying) > 0 {
			return "ended", true
		}
		var waiting bool
		err := w.database.Pool.QueryRow(w.ctx, `
			select exists (select from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = $1 and objsubid = 1)`,
			pauseKey).Scan(&waiting)
		return "paused", err == nil && waiting
	})
	if paused == "ended" {
		return fmt.Errorf("the copy of messages ended before its pause: %v", <-w.copying)
	}
	return nil
}

// copyEnd lets the copy of messages go on from its pause and waits for its commit.
func (w *world) copyEnd() error {
	if w.copying == nil {
		return errors.New("the model ends a copy of messages that is not running")
	}
	if _, err := w.holder.Exec(w.ctx, `select pg_advisory_unlock($1)`, pauseKey); err != nil {
		return fmt.Errorf("release the copy's pause: %w", err)
	}
	err := testwait.Receive(w.t, "the copy of messages to commit", w.copying)
	w.copying = nil
	if err != nil {
		return fmt.Errorf("apply the copy of messages: %w", err)
	}
	return nil
}

func (w *world) migrate(what string, version int) error {
	if err := w.database.MigrateThrough(w.ctx, version); err != nil {
		return fmt.Errorf("apply %s (through %d): %w", what, version, err)
	}
	return nil
}

func (w *world) migrateAll() error {
	if err := w.database.Migrate(w.ctx); err != nil {
		return fmt.Errorf("apply the copy of the owed marks and the rest of the release's migrations: %w", err)
	}
	return nil
}

// copyVectors runs release 1's vector copy until it answers done.
func (w *world) copyVectors() error {
	for range 50 {
		done, err := docs.CopyMovedEmbeddings(w.ctx, w.database.Pool)
		if err != nil {
			return fmt.Errorf("copy the moved windows' vectors: %w", err)
		}
		if done {
			return nil
		}
	}
	return errors.New("the vector copy answered not done 50 times")
}

func windowID(side, post string) string { return side + "/" + postIDs[post] + "#b1" }

// The state of one side of one post, as the model's Side holds it.
type (
	rowState struct {
		Stands, Deleted bool
		Body            int
	}
	windowState struct{ Stands, Vector, Parked bool }
	sideState   struct {
		Row      rowState
		Attempts map[int]string
		Owed     bool
		Window   windowState
	}
	sideKey struct{ Post, Side string }
)

// compare reads each side of each post as committed and the echo probe's rows, and fails where
// either differs from the model's state.
func (w *world) compare(state modelreplay.State) error {
	model, err := modelSides(state)
	if err != nil {
		return err
	}
	var differences []string
	for _, key := range slices.SortedFunc(maps.Keys(model), func(a, b sideKey) int {
		return strings.Compare(a.Post+a.Side, b.Post+b.Side)
	}) {
		got, err := w.readSide(key)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, model[key]) {
			differences = append(differences, fmt.Sprintf("%s %s side: Postgres %+v, model %+v", key.Post, key.Side, got, model[key]))
		}
	}
	echoes, err := varInt(state, "echoes")
	if err != nil {
		return err
	}
	var probed int
	if err := w.database.Pool.QueryRow(w.ctx, `select count(*) from model_echo_probe`).Scan(&probed); err != nil {
		return fmt.Errorf("read the echo probe: %w", err)
	}
	if probed != echoes {
		differences = append(differences, fmt.Sprintf("the mirror was entered under its own guard %d times, model %d", probed, echoes))
	}
	if len(differences) > 0 {
		return errors.New(strings.Join(differences, "\n"))
	}
	return nil
}

func (w *world) readSide(key sideKey) (sideState, error) {
	id := postIDs[key.Post]
	table, deliveries, owner := "comments", "comment_deliveries", "comment_id = $1 and target = '"+attemptTarget+"'"
	if key.Side == sideMessage {
		table, deliveries, owner = "messages", "message_deliveries", "message_id = $1"
	}
	s := sideState{Attempts: map[int]string{}}
	var body string
	err := w.database.Pool.QueryRow(w.ctx, `select body, deleted_at is not null from `+table+` where id = $1`, id).Scan(&body, &s.Row.Deleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return s, fmt.Errorf("read %s's %s row: %w", key.Post, key.Side, err)
	default:
		s.Row.Stands = true
		if s.Row.Body, err = bodyVersion(body, s.Row.Deleted); err != nil {
			return s, fmt.Errorf("%s's %s row: %w", key.Post, key.Side, err)
		}
	}
	rows, err := w.database.Pool.Query(w.ctx, `
		select attempt, case when withdrawn_at is not null then 'withdrawn' when accepted_at is not null then 'taken' else state end
		from `+deliveries+` where `+owner, id)
	if err != nil {
		return s, fmt.Errorf("read %s's %s attempts: %w", key.Post, key.Side, err)
	}
	for rows.Next() {
		var attempt int
		var status string
		if err := rows.Scan(&attempt, &status); err != nil {
			rows.Close()
			return s, fmt.Errorf("read %s's %s attempts: %w", key.Post, key.Side, err)
		}
		s.Attempts[attempt] = status
	}
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("read %s's %s attempts: %w", key.Post, key.Side, err)
	}
	if err := w.database.Pool.QueryRow(w.ctx, `select exists (select from refs_grammar_owed where kind = $1 and id = $2)`,
		key.Side, id).Scan(&s.Owed); err != nil {
		return s, fmt.Errorf("read %s's %s mark: %w", key.Post, key.Side, err)
	}
	err = w.database.Pool.QueryRow(w.ctx, `
		select embedded_hash is not distinct from content_hash, next_attempt_at = '9999-12-31 00:00:00+00'::timestamptz
		from embeddings where kind = $1 and id = $2`, key.Side+"_block", windowID(key.Side, key.Post)).Scan(&s.Window.Vector, &s.Window.Parked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return s, fmt.Errorf("read %s's %s window: %w", key.Post, key.Side, err)
	default:
		s.Window.Stands = true
	}
	return s, nil
}

// bodyVersion is the model's body of a row's text: n for "body-n", -1 for a deleted row's "".
func bodyVersion(body string, deleted bool) (int, error) {
	if deleted && body == "" {
		return -1, nil
	}
	version, ok := strings.CutPrefix(body, "body-")
	if !ok {
		return 0, fmt.Errorf("body %q is no body the model writes", body)
	}
	return strconv.Atoi(version)
}

// modelSides decodes the model's db: each (post, side) and its Side record.
func modelSides(state modelreplay.State) (map[sideKey]sideState, error) {
	db, ok := state.Vars["db"].(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an ITF map for db, got %v", state.Vars["db"])
	}
	sides := map[sideKey]sideState{}
	for _, entry := range db {
		tuple, ok := entry.Key.(modelreplay.Tuple)
		if !ok || len(tuple) != 2 {
			return nil, fmt.Errorf("expected a (post, side) key in db, got %v", entry.Key)
		}
		post, postOK := tuple[0].(string)
		side, sideOK := tuple[1].(string)
		record, recordOK := entry.Value.(modelreplay.Record)
		if !postOK || !sideOK || !recordOK || postIDs[post] == "" {
			return nil, fmt.Errorf("unrecognized db entry %v", entry)
		}
		decoded, err := decodeSide(record)
		if err != nil {
			return nil, fmt.Errorf("db %s %s: %w", post, side, err)
		}
		sides[sideKey{post, side}] = decoded
	}
	return sides, nil
}

func decodeSide(record modelreplay.Record) (sideState, error) {
	s := sideState{Attempts: map[int]string{}}
	row, ok := record["row"].(modelreplay.Record)
	if !ok {
		return s, fmt.Errorf("expected a row record, got %v", record["row"])
	}
	window, ok := record["window"].(modelreplay.Record)
	if !ok {
		return s, fmt.Errorf("expected a window record, got %v", record["window"])
	}
	attempts, ok := record["attempts"].(modelreplay.Map)
	if !ok {
		return s, fmt.Errorf("expected an attempts map, got %v", record["attempts"])
	}
	var err error
	bools := []struct {
		from  modelreplay.Record
		field string
		into  *bool
	}{
		{row, "stands", &s.Row.Stands}, {row, "deleted", &s.Row.Deleted}, {record, "owed", &s.Owed},
		{window, "stands", &s.Window.Stands}, {window, "vector", &s.Window.Vector}, {window, "parked", &s.Window.Parked},
	}
	for _, b := range bools {
		value, ok := b.from[b.field].(bool)
		if !ok {
			return s, fmt.Errorf("expected a bool %s, got %v", b.field, b.from[b.field])
		}
		*b.into = value
	}
	if s.Row.Body, err = toInt(row["body"]); err != nil {
		return s, fmt.Errorf("body: %w", err)
	}
	if !s.Row.Stands {
		s.Row = rowState{}
	}
	for _, entry := range attempts {
		attempt, err := toInt(entry.Key)
		if err != nil {
			return s, fmt.Errorf("attempt number: %w", err)
		}
		status, ok := entry.Value.(string)
		if !ok {
			return s, fmt.Errorf("expected an attempt state, got %v", entry.Value)
		}
		s.Attempts[attempt] = status
	}
	if !s.Window.Stands {
		s.Window = windowState{}
	}
	return s, nil
}

func pickString(state modelreplay.State, name string) (string, error) {
	pick, ok := state.NondetPicks[name].(modelreplay.Variant)
	value, isString := pick.Value.(string)
	if !ok || pick.Tag != "Some" || !isString {
		return "", fmt.Errorf("expected a string in nondeterministic pick %s, got %v", name, state.NondetPicks[name])
	}
	return value, nil
}

func pickInt(state modelreplay.State, name string) (int, error) {
	pick, ok := state.NondetPicks[name].(modelreplay.Variant)
	if !ok || pick.Tag != "Some" {
		return 0, fmt.Errorf("expected an integer in nondeterministic pick %s, got %v", name, state.NondetPicks[name])
	}
	return toInt(pick.Value)
}

func varInt(state modelreplay.State, name string) (int, error) {
	value, err := toInt(state.Vars[name])
	if err != nil {
		return 0, fmt.Errorf("state variable %s: %w", name, err)
	}
	return value, nil
}

func toInt(value modelreplay.Value) (int, error) {
	number, ok := value.(*big.Int)
	if !ok || !number.IsInt64() {
		return 0, fmt.Errorf("expected an integer, got %v", value)
	}
	return int(number.Int64()), nil
}

func mapString(m modelreplay.Map, key string) string {
	for _, entry := range m {
		if entry.Key == key {
			value, _ := entry.Value.(string)
			return value
		}
	}
	return ""
}
