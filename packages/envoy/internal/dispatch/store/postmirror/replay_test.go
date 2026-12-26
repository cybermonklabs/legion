package postmirror_test

import (
	"context"
	"errors"
	"fmt"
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

const modelFile = "packages/envoy/internal/dispatch/store/postmirror/post_mirror.qnt"

const (
	sideMessage = "message"
	sideComment = "comment"
	buildBase   = "base"
)

var postIDs = map[string]string{
	"p1": "00000000-0000-4000-8000-0000000000a1",
	"p2": "00000000-0000-4000-8000-0000000000a2",
	"d":  "00000000-0000-4000-8000-0000000000a3",
}

const pausePost = "00000000-0000-4000-8000-0000000000a0"

const pauseKey = 73730001

const attemptTarget = "session:s1"
const secondAttemptTarget = "role:reviewer"

const alice = `{"kind":"user","id":"alice"}`

// TestTheMirrorAgreesWithItsModel replays traces of post_mirror.qnt on Postgres, migrated as a
// deployment is while the base serves: through the base, with the base's rows, then through every
// migration of this release, before the copy (store.CopyMovedPosts), whose steps are steps of the
// trace. Each base write is a statement on the message side and each release-1 write one on the
// comment side, each in a transaction of its own build that stays open until the model commits
// it, so the real triggers mirror it; each drain settles a reference queue's mark, each embed scan
// writes an eligible window's vector, each copy action runs the copy in committed batches through
// its steps (the copy of messages pausing in its batch's read, after its snapshot, so the model's
// writes can commit while it runs), and the vector copy runs docs.CopyMovedEmbeddings.
// It compares each side's physical attempt identity and payload after every step and retains the
// allocator's returned addresses independently, so matching wrong twins cannot agree with it.
func TestTheMirrorAgreesWithItsModel(t *testing.T) {
	opts := modelreplay.RunOptions{Main: modelFile, Seed: "0x51a7", Traces: 12, Samples: 12, Steps: 60}
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	taken := map[string]int{}
	writtenDuringCopy, embeddedBeforePark := 0, 0
	var tally sync.Mutex
	if !t.Run("traces", func(t *testing.T) {
		for _, trace := range traces {
			t.Run(trace.Name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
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
	for _, action := range []string{"write", "fire", "commit", "drain", "embed", "copyStart", "copyEnd",
		"copyWindows", "copyAttempts", "copyOwed", "copyVectors", "route"} {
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
		t.Errorf("no trace of %d embedded p1's message window after the copy of messages and before the park-and-twin step: the replay compared no twin the windows' mirror wrote before the park", len(traces))
	}
	if taken["unequal target-local address"] == 0 {
		t.Errorf("no trace of %d retained a moved post's second target at local attempt 1 with a different legacy alias", len(traces))
	}
	for _, transition := range []string{"mention removed", "role session changed", "mentions restored"} {
		if taken[transition] == 0 {
			t.Errorf("no trace of %d took %s", len(traces), transition)
		}
	}
	t.Logf("%d traces replayed, %d with a write committed during the copy, %d with p1's window embedded before the park; actions taken: %v",
		len(traces), writtenDuringCopy, embeddedBeforePark, taken)
}

func openBeforeTheCopy(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "the post mirror model's database, before the copy", func(databaseURL string) error {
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
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("apply this release's migrations: %w", err)
		}
		if err := execAll(ctx, database.Pool, instruments()); err != nil {
			return fmt.Errorf("install the replay's instruments: %w", err)
		}
		return writeReleaseOneRows(ctx, database.Pool)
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
		`create table model_returned_addresses (post uuid not null, alias integer not null, target text not null, number integer not null,
			primary key (post, alias))`,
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
		`alter function mirror_thread_head(uuid) rename to model_mirror_thread_head`,
		`create function mirror_thread_head(p_message uuid) returns uuid language plpgsql set lock_timeout = 0 as $$
		begin
		  if p_message = '` + pausePost + `' and current_setting('dispatch.mirroring', true) = 'on' then
		    perform pg_advisory_xact_lock(` + strconv.Itoa(pauseKey) + `);
		  end if;
		  return public.model_mirror_thread_head(p_message);
		end $$`,
	}
}

// writeReleaseOneRows writes d, a post that release 1 wrote before the copy, with its attempt.
func writeReleaseOneRows(ctx context.Context, pool *store.Pool) error {
	d := postIDs["d"]
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin release 1's rows: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if active, err := store.EnterPostAttemptWrite(ctx, tx, []string{d}); err != nil || !active {
		return fmt.Errorf("enter release 1's attempt: active %t, %v", active, err)
	}
	for _, statement := range []string{
		`insert into comments (id, author, body, direct_session_id) values ('` + d + `', '` + alice + `', 'body-0', 's1')`,
		`with reserved as materialized (
		   select post_attempt, comment_attempt from public.reserve_post_attempt('` + d + `', '` + attemptTarget + `')
		 ), returned as (
		   insert into model_returned_addresses (post, alias, target, number)
		   select '` + d + `', post_attempt, '` + attemptTarget + `', comment_attempt from reserved
		   returning alias, target, number
		 )
		 insert into comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, envelope_id, state, requested_by)
		 select '` + d + `', target, number, alias, 'steer', 's1', 'env-d-1', 'sent', '` + alice + `' from returned`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return tx.Commit(ctx)
}

func execAll(ctx context.Context, pool *store.Pool, statements []string) error {
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

type world struct {
	t                  *testing.T
	ctx                context.Context
	database           *store.Store
	writers            map[string]*pgx.Conn
	open               map[string]pgx.Tx
	holder             *pgx.Conn
	copying            chan error
	prev               modelreplay.State
	taken              map[string]int
	writtenDuringCopy  bool
	embeddedBeforePark bool
	returned           map[attemptKey]attemptAddress
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	w := &world{t: t, ctx: ctx, database: openBeforeTheCopy(t),
		writers: map[string]*pgx.Conn{}, open: map[string]pgx.Tx{}, taken: map[string]int{},
		returned: map[attemptKey]attemptAddress{
			{"p2", 1}: {attemptTarget, 1},
		}}
	var alias int
	var address attemptAddress
	if err := w.database.Pool.QueryRow(ctx, `select alias, target, number from model_returned_addresses where post = $1`, postIDs["d"]).
		Scan(&alias, &address.Target, &address.Number); err != nil {
		t.Fatalf("read the seed allocator's returned address: %v", err)
	}
	w.returned[attemptKey{"d", alias}] = address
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
		err = w.copyThrough("the park and twins of the pending windows", store.MovedPostsCopyWindows)
	case "copyAttempts":
		err = w.copyThrough("the copy of attempts", store.MovedPostsCopyAttempts)
	case "copyOwed":
		err = w.copyThrough("the copy of the owed marks and the rest of the copy", "")
	case "copyVectors":
		err = w.copyVectors()
	case "route":
		err = w.route()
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
	target, err := pickString(state, "target")
	if err != nil {
		return err
	}
	body, err := varInt(w.prev, "nextBody")
	if err != nil {
		return err
	}
	w.taken[build+" "+kind]++
	address := w.returned[attemptKey{post, attempt}]
	statement, args, err := writeStatement(build, kind, postIDs[post], attempt, address, body)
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
	if _, err := tx.Exec(w.ctx, `set local lock_timeout = '10s'`); err != nil {
		return fmt.Errorf("bound %s's lock waits: %w", build, err)
	}
	var opened []string
	if kind == "attempt" {
		opened = []string{postIDs[post]}
	}
	if active, err := store.EnterPostAttemptWrite(w.ctx, tx, opened); err != nil || !active {
		return fmt.Errorf("enter the %s %s of %s: active %t, %v", build, kind, post, active, err)
	}
	if kind == "attempt" {
		if build == buildBase {
			if _, err := tx.Exec(w.ctx, `do $$
				declare v_saved text := public.mirror_enter();
				begin
				  perform public.mirror_carry_message('`+postIDs[post]+`');
				  perform public.mirror_leave(v_saved);
				end $$`); err != nil {
				return fmt.Errorf("carry %s before the base's attempt: %w", post, err)
			}
		}
		var alias, local int
		if err := tx.QueryRow(w.ctx, `select post_attempt, comment_attempt from public.reserve_post_attempt($1, $2)`,
			postIDs[post], target).Scan(&alias, &local); err != nil {
			return fmt.Errorf("reserve %s's %s address: %w", build, post, err)
		}
		if alias != attempt {
			return fmt.Errorf("%s reserved legacy alias %d, model %d", post, alias, attempt)
		}
		address = attemptAddress{target, local}
		key := attemptKey{post, alias}
		if previous, exists := w.returned[key]; exists {
			return fmt.Errorf("allocator reused returned address %v: %v, new %v", key, previous, address)
		}
		w.returned[key] = address
		statement, args = insertAttemptStatement(build, postIDs[post], alias, address)
		if local == 1 {
			if _, err := tx.Exec(w.ctx, `insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, $2, 'steer', 's1') on conflict (comment_id, target) do nothing`, postIDs[post], target); err != nil {
				return fmt.Errorf("write %s's new literal mention: %w", post, err)
			}
		}
		if post == "p2" && target == secondAttemptTarget && local == 1 && alias != local {
			w.taken["unequal target-local address"]++
		}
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

func writeStatement(build, kind, id string, attempt int, address attemptAddress, body int) (string, []any, error) {
	table, deliveries := "comments", "comment_deliveries"
	key, args := "comment_id = $1 and target = $2 and attempt = $3", []any{id, address.Target, address.Number}
	if build == buildBase {
		table, deliveries = "messages", "message_deliveries"
		key, args = "message_id = $1 and attempt = $2", []any{id, attempt}
	}
	switch kind {
	case "edit":
		return `update ` + table + ` set body = $2, edited_at = now() where id = $1`, []any{id, "body-" + strconv.Itoa(body)}, nil
	case "delete":
		return `update ` + table + ` set body = '', deleted_at = now(), deleted_by = author where id = $1`, []any{id}, nil
	case "attempt":
		return "", nil, nil
	case "settle":
		return `update ` + deliveries + ` set state = 'sent', envelope_id = 'env-' || attempt::text where ` + key, args, nil
	case "take":
		return `update ` + deliveries + ` set accepted_at = now(), accepted_as = 'user_turn' where ` + key, args, nil
	case "withdraw":
		return `update ` + deliveries + ` set withdrawn_at = now() where ` + key, args, nil
	}
	return "", nil, fmt.Errorf("unrecognized write %q", kind)
}

func insertAttemptStatement(build, id string, alias int, address attemptAddress) (string, []any) {
	if build == buildBase {
		return `insert into message_deliveries
			(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, requested_by)
			values ($1, $2, $3, $4, 'steer', 's1', 'pending', '` + alice + `')`,
			[]any{id, alias, address.Target, address.Number}
	}
	return `insert into comment_deliveries
		(comment_id, post_attempt, target, attempt, delivery, session_id, state, requested_by)
		values ($1, $2, $3, $4, 'steer', 's1', 'pending', '` + alice + `')`,
		[]any{id, alias, address.Target, address.Number}
}

func (w *world) route() error {
	phase, err := varInt(w.prev, "routePhase")
	if err != nil {
		return err
	}
	err = w.inTransaction("the moved post's mention and session transition", func(tx pgx.Tx) error {
		id := postIDs["p2"]
		switch phase {
		case 0:
			tag, err := tx.Exec(w.ctx, `delete from comment_mentions where comment_id = $1 and target = $2`, id, secondAttemptTarget)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("removed %d literal mentions, want 1", tag.RowsAffected())
			}
		case 1:
			if _, err := tx.Exec(w.ctx, `update comment_deliveries set session_id = 's2' where comment_id = $1 and target = $2`,
				id, secondAttemptTarget); err != nil {
				return err
			}
		case 2:
			if _, err := tx.Exec(w.ctx, `insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, $2, 'steer', 's2')`, id, secondAttemptTarget); err != nil {
				return err
			}
			if _, err := tx.Exec(w.ctx, `update comment_deliveries set session_id = 's2' where comment_id = $1`, id); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unrecognized routing phase %d", phase)
		}
		return nil
	})
	if err == nil {
		w.taken[[]string{"mention removed", "role session changed", "mentions restored"}[phase]]++
	}
	return err
}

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

func (w *world) copyStart() error {
	if _, err := w.holder.Exec(w.ctx, `select pg_advisory_lock($1)`, pauseKey); err != nil {
		return fmt.Errorf("hold the copy's pause: %w", err)
	}
	w.copying = make(chan error, 1)
	go func(done chan<- error) {
		_, err := store.CopyMovedPosts(w.ctx, w.database.Pool, store.MovedPostsCopy{
			StopAt: store.MovedPostsCopyStop{Step: store.MovedPostsCopyMessages},
		})
		done <- err
	}(w.copying)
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
		return fmt.Errorf("run the copy of messages: %w", err)
	}
	return nil
}

func (w *world) copyThrough(what string, step store.MovedPostsCopyStep) error {
	if _, err := store.CopyMovedPosts(w.ctx, w.database.Pool, store.MovedPostsCopy{StopAt: store.MovedPostsCopyStop{Step: step}}); err != nil {
		return fmt.Errorf("run %s: %w", what, err)
	}
	if step == "" {
		if err := store.MarkMovedPostsCopyDone(w.ctx, w.database.Pool); err != nil {
			return fmt.Errorf("run %s: %w", what, err)
		}
	}
	return nil
}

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

type (
	rowState struct {
		Stands, Deleted bool
		Body            int
	}
	windowState struct{ Stands, Vector, Parked bool }
	sideState   struct {
		Row      rowState
		Attempts map[int]attemptState
		Owed     bool
		Window   windowState
	}
	attemptAddress struct {
		Target string
		Number int
	}
	attemptState struct {
		Address  attemptAddress
		Assigned bool
		State    string
		Session  string
	}
	attemptKey struct {
		Post  string
		Alias int
	}
	sideKey struct{ Post, Side string }
)

func (w *world) compare(state modelreplay.State) error {
	model, err := modelSides(state)
	if err != nil {
		return err
	}
	var differences []string
	actual := map[sideKey]sideState{}
	for _, key := range slices.SortedFunc(maps.Keys(model), func(a, b sideKey) int {
		return strings.Compare(a.Post+a.Side, b.Post+b.Side)
	}) {
		got, err := w.readSide(key)
		if err != nil {
			return err
		}
		actual[key] = got
		if !reflect.DeepEqual(got, model[key]) {
			differences = append(differences, fmt.Sprintf("%s %s side: Postgres %+v, model %+v", key.Post, key.Side, got, model[key]))
		}
		for alias, attempt := range got.Attempts {
			if original, ok := w.returned[attemptKey{key.Post, alias}]; !ok || attempt.Address != original {
				differences = append(differences, fmt.Sprintf("%s %s alias %d address %v differs from originating returned address %v",
					key.Post, key.Side, alias, attempt.Address, original))
			}
		}
	}
	for post := range postIDs {
		message, comment := actual[sideKey{post, sideMessage}], actual[sideKey{post, sideComment}]
		if !message.Row.Stands {
			continue
		}
		for alias, attempt := range message.Attempts {
			if !attempt.Assigned {
				continue
			}
			if twin, exists := comment.Attempts[alias]; !exists || twin != attempt {
				differences = append(differences, fmt.Sprintf("%s legacy attempt %d has no exact physical comment twin: message %+v, comment %+v",
					post, alias, attempt, twin))
			}
		}
		for alias, attempt := range comment.Attempts {
			if twin, exists := message.Attempts[alias]; !exists || twin != attempt {
				differences = append(differences, fmt.Sprintf("%s comment address %v alias %d has no exact physical message witness: comment %+v, message %+v",
					post, attempt.Address, alias, attempt, twin))
			}
		}
	}
	origins, err := modelOrigins(state)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(w.returned, origins) {
		differences = append(differences, fmt.Sprintf("returned allocator addresses: Postgres %v, model %v", w.returned, origins))
	}
	phase, err := varInt(state, "routePhase")
	if err != nil {
		return err
	}
	wantMention := false
	for _, attempt := range actual[sideKey{"p2", sideComment}].Attempts {
		wantMention = wantMention || attempt.Address.Target == secondAttemptTarget
	}
	wantMention = wantMention && (phase == 0 || phase == 3)
	var mentionSession string
	err = w.database.Pool.QueryRow(w.ctx, `select coalesce(resolved_session_id, '') from comment_mentions
		where comment_id = $1 and target = $2`, postIDs["p2"], secondAttemptTarget).Scan(&mentionSession)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if wantMention {
			differences = append(differences, "p2 has no current literal role mention")
		}
	case err != nil:
		return fmt.Errorf("read p2's literal role mention: %w", err)
	default:
		wantSession := "s1"
		if phase == 3 {
			wantSession = "s2"
		}
		if !wantMention || mentionSession != wantSession {
			differences = append(differences, fmt.Sprintf("p2 literal role mention session %q, wanted present=%t session=%q",
				mentionSession, wantMention, wantSession))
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
	table, deliveries, owner := "comments", "comment_deliveries", "comment_id = $1"
	identity := "post_attempt, target, attempt, post_attempt is not null"
	if key.Side == sideMessage {
		table, deliveries, owner = "messages", "message_deliveries", "message_id = $1"
		identity = "attempt, coalesce(comment_target, ''), coalesce(comment_attempt, 0), comment_target is not null or comment_attempt is not null"
	}
	s := sideState{Attempts: map[int]attemptState{}}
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
		select `+identity+`, case when withdrawn_at is not null then 'withdrawn' when accepted_at is not null then 'taken' else state end,
		       coalesce(session_id, '')
		from `+deliveries+` where `+owner, id)
	if err != nil {
		return s, fmt.Errorf("read %s's %s attempts: %w", key.Post, key.Side, err)
	}
	for rows.Next() {
		var alias *int
		var attempt attemptState
		if err := rows.Scan(&alias, &attempt.Address.Target, &attempt.Address.Number, &attempt.Assigned, &attempt.State, &attempt.Session); err != nil {
			rows.Close()
			return s, fmt.Errorf("read %s's %s attempts: %w", key.Post, key.Side, err)
		}
		if alias == nil {
			rows.Close()
			return s, fmt.Errorf("%s's %s attempt has no legacy alias: %+v", key.Post, key.Side, attempt)
		}
		if !attempt.Assigned {
			origin, ok := w.returned[attemptKey{key.Post, *alias}]
			if !ok || key.Side != sideMessage {
				rows.Close()
				return s, fmt.Errorf("%s's %s unassigned attempt %d has no original evidence", key.Post, key.Side, *alias)
			}
			attempt.Address = origin
		}
		if _, exists := s.Attempts[*alias]; exists {
			rows.Close()
			return s, fmt.Errorf("%s's %s repeats legacy alias %d", key.Post, key.Side, *alias)
		}
		s.Attempts[*alias] = attempt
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
	s := sideState{Attempts: map[int]attemptState{}}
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
		fields, ok := entry.Value.(modelreplay.Record)
		if !ok {
			return s, fmt.Errorf("expected an attempt record, got %v", entry.Value)
		}
		address, err := decodeAddress(fields["address"])
		if err != nil {
			return s, err
		}
		assigned, assignedOK := fields["assigned"].(bool)
		status, statusOK := fields["state"].(string)
		session, sessionOK := fields["session"].(string)
		if !assignedOK || !statusOK || !sessionOK {
			return s, fmt.Errorf("invalid attempt record %v", fields)
		}
		s.Attempts[attempt] = attemptState{address, assigned, status, session}
	}
	if !s.Window.Stands {
		s.Window = windowState{}
	}
	return s, nil
}

func decodeAddress(value modelreplay.Value) (attemptAddress, error) {
	record, ok := value.(modelreplay.Record)
	if !ok {
		return attemptAddress{}, fmt.Errorf("expected an address record, got %v", value)
	}
	target, ok := record["target"].(string)
	if !ok {
		return attemptAddress{}, fmt.Errorf("expected a literal target, got %v", record["target"])
	}
	number, err := toInt(record["number"])
	return attemptAddress{target, number}, err
}

func modelOrigins(state modelreplay.State) (map[attemptKey]attemptAddress, error) {
	entries, ok := state.Vars["origins"].(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an origins map, got %v", state.Vars["origins"])
	}
	origins := map[attemptKey]attemptAddress{}
	for _, entry := range entries {
		tuple, ok := entry.Key.(modelreplay.Tuple)
		if !ok || len(tuple) != 2 {
			return nil, fmt.Errorf("expected a (post, alias) key, got %v", entry.Key)
		}
		post, ok := tuple[0].(string)
		if !ok {
			return nil, fmt.Errorf("expected an origin post, got %v", tuple[0])
		}
		alias, err := toInt(tuple[1])
		if err != nil {
			return nil, err
		}
		address, err := decodeAddress(entry.Value)
		if err != nil {
			return nil, err
		}
		origins[attemptKey{post, alias}] = address
	}
	return origins, nil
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
