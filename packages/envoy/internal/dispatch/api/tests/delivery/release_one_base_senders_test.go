//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/releaseonepin"
)

type statementLog struct {
	mutex sync.Mutex
	ran   []apitest.SentStatement
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.ran = append(l.ran, apitest.SentStatement{Sql: data.SQL, Args: slices.Clone(data.Args)})
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) reset() {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.ran = nil
}

func (l *statementLog) Statements() []apitest.SentStatement {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	return slices.Clone(l.ran)
}

type releaseOneRows struct {
	direct, broadcastCopy, carried, retried, both string
}

func seedMovedIntent(t *testing.T, rig *testserver.DirectPostRig, post, kind, wait string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the "+kind+" intent of "+post, `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, next_attempt_at)
		values ($1, $2::uuid, $3, 1, null, $4, 0, $5, 'direct', 'steer', false, $2::uuid::text || ':steer', null, now() + $6::interval)`,
		kind, post, "session:"+apitest.DirectSession, "agent:"+apitest.DirectSession, apitest.DirectSession, wait)
}

func seedReleaseOneRows(t *testing.T, rig *testserver.DirectPostRig) releaseOneRows {
	t.Helper()
	rows := releaseOneRows{direct: rig.Post(t, apitest.DirectSession, apitest.DirectText("A release-1 direct post"))}
	created := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, rig.Handler, map[string]any{
		"body": apitest.DirectText("A broadcast"), "delivery": "steer", "session_ids": []string{apitest.DirectSession},
	}, "alice"))
	rows.broadcastCopy = testserver.AwaitBroadcastDeliveries(t, rig.Handler, created.ID).Recipients[0].Message.ID
	waiting := func(what string) string {
		return rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+apitest.DirectSession, apitest.DirectSession, "pending", apitest.DirectText(what))
	}
	rows.carried, rows.retried, rows.both = waiting("A carried post"), waiting("One a base Retry reopened"), waiting("One each build retried")
	seedMovedIntent(t, rig, rows.retried, model.IntentPostMessage, "0")
	seedMovedIntent(t, rig, rows.both, model.IntentPostMessage, "0")
	seedMovedIntent(t, rig, rows.both, model.IntentPostComment, "0")
	return rows
}

// TestABaseSenderTakesNoReleaseOneAttempt: at each place where the pinned base skips the later
// release's rows (releaseonepin.GuardSkips), its own predicate leaves every attempt on the comment
// side, and every attempt and intent that release 1 wrote or that an intent of each build names. What
// it still takes is its own: the message side of a carried post's waiting attempt, and the attempt
// and the intent of its own Retry.
func TestABaseSenderTakesNoReleaseOneAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	rows := seedReleaseOneRows(t, rig)
	posts := []string{rows.direct, rows.broadcastCopy, rows.carried, rows.retried, rows.both}
	owned := map[string][]string{
		"comment_deliveries": {},
		"message_deliveries": {rows.carried, rows.retried},
		"delivery_intents":   {rows.retried},
	}
	post := map[string]string{"comment_deliveries": "comment_id", "message_deliveries": "message_id", "delivery_intents": "post_id"}
	for _, skip := range releaseonepin.GuardSkips {
		t.Run(skip.Site, func(t *testing.T) {
			var taken []string
			if err := rig.Database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(d.`+post[skip.Table]+`::text), '{}') from `+skip.Table+` d
				where d.`+post[skip.Table]+` = any($1::uuid[]) and not (`+skip.Skips+`)`, posts).Scan(&taken); err != nil {
				t.Fatalf("run the base's predicate at %s: %v", skip.Site, err)
			}
			want := slices.Clone(owned[skip.Table])
			slices.Sort(want)
			slices.Sort(taken)
			if !slices.Equal(taken, want) {
				t.Errorf("the base's %s takes %v, want its own rows alone, %v of %+v", skip.Site, taken, want, rows)
			}
		})
	}
}

var messageTables = regexp.MustCompile(`\b(messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys)\b`)

func baseRecordedKeptAttempt(t *testing.T, rig *testserver.DirectPostRig) string {
	t.Helper()
	var post string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, $3) returning id::text`,
		rig.Issue, apitest.DirectText("A post to the role a release-1 Retry sent"), "role:"+apitest.DirectRole).Scan(&post); err != nil {
		t.Fatalf("write a carried post to role %s: %v", apitest.DirectRole, err)
	}
	apitest.SeedExec(t, rig.Database, "the attempt the listener kept for the role", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
		values ($1, 1, 'steer', '', 'queued', 'the-kept-copy')`, post)
	apitest.SeedExec(t, rig.Database, "the base's record of the copy's end", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('the-kept-copy', $1, 'comment', $2)`,
		apitest.DirectRole, post)
	return post
}

// TestReleaseOneTakesWhatEachGuardSkipLeaves: release 1 sends each kind of row that the pinned base
// leaves to it: its own direct post and broadcast copy, and a carried post's attempt that an intent
// of each build names, whose sending its one send ends. Its Retry of a post whose waiting
// attempt a base Retry's intent names opens an attempt beside that one. Its settle of a kept copy's
// end reads the attempt still queued under an end that a base process recorded. And its sweep and
// its relay send no statement that names a message table.
func TestReleaseOneTakesWhatEachGuardSkipLeaves(t *testing.T) {
	t.Parallel()
	log := &statementLog{}
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{Tracer: log})
	rows := seedReleaseOneRows(t, rig)
	for _, left := range []struct {
		what, post string
	}{
		{"its own direct post", rows.direct},
		{"its own broadcast copy", rows.broadcastCopy},
	} {
		t.Run(left.what, func(t *testing.T) {
			var kinds []string
			for _, intent := range testserver.AwaitIntentsSettled(t, rig.Database, left.post) {
				kinds = append(kinds, intent.PostKind)
				if intent.State != model.IntentSent {
					t.Errorf("release 1's relay left the %s intent %q, want it sent", intent.PostKind, intent.State)
				}
			}
			slices.Sort(kinds)
			if want := []string{model.IntentPostComment}; !slices.Equal(kinds, want) {
				t.Errorf("the post holds intents of kinds %v, want %v", kinds, want)
			}
		})
	}
	t.Run("an attempt an intent of each build names", func(t *testing.T) {
		if state := testserver.AwaitAttemptSettled(t, rig.Database, rows.both, "session:"+apitest.DirectSession, 1); state != model.DeliveryStateSent {
			t.Errorf("release 1's relay left the attempt %q, want it sent", state)
		}
		if ended := apitest.StoredText(t, rig.Database, "the end of the attempt's sending",
			`select coalesce(send_outcome, 'none') from comment_deliveries where comment_id = $1`, rows.both); ended != model.IntentSent {
			t.Errorf("the attempt's sending ended with %q, want it sent", ended)
		}
		body := apitest.StoredText(t, rig.Database, "the post's body", `select body from comments where id = $1`, rows.both)
		if sends := rig.Listened.SendsOf(body); len(sends) != 1 {
			t.Errorf("the listener took %v, want one send of the attempt", sends)
		}
	})
	t.Run("a Retry beside the attempt a base Retry waits with", func(t *testing.T) {
		post := rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+apitest.DirectSession, apitest.DirectSession, "pending", apitest.DirectText("A post a base Retry waits with"))
		seedMovedIntent(t, rig, post, model.IntentPostMessage, "1 hour")
		if response := rig.Retry(t, post, "steer", "alice"); response.Code != http.StatusCreated {
			t.Fatalf("release 1's Retry: status=%d body=%s", response.Code, response.Body.String())
		}
		var opened []string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select array_agg(post_kind || ' ' || attempt order by attempt) from delivery_intents where post_id = $1::uuid`, post).Scan(&opened); err != nil {
			t.Fatalf("read the post's intents: %v", err)
		}
		if want := []string{"message 1", "comment 2"}; !slices.Equal(opened, want) {
			t.Errorf("release 1's Retry left the intents %v, want %v: the waiting attempt's and its own", opened, want)
		}
	})
	t.Run("the end of a kept copy", func(t *testing.T) {
		post := baseRecordedKeptAttempt(t, rig)
		var read bool
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from comment_deliveries d where d.comment_id = $1::uuid and `+attempts.KeptCopyEndedSQL("d")+`)`,
			post).Scan(&read); err != nil {
			t.Fatalf("read the kept ends release 1 settles: %v", err)
		}
		if !read {
			t.Errorf("release 1's settle of a kept copy's end reads no queued attempt of %s", post)
		}
	})
	t.Run("the sweep and the relay", func(t *testing.T) {
		log.reset()
		if err := api.ServerSettleOwedDeliveriesForTest(rig.Served, context.Background()); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post the relay sends"))
		for _, statement := range log.Statements() {
			if messageTables.MatchString(statement.Sql) {
				t.Errorf("release 1 sent a statement naming a message table: %s", strings.Join(strings.Fields(statement.Sql), " "))
			}
		}
	})
}
