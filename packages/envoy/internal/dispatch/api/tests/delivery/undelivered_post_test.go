//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	servedRole     = "legion-test-planner"
	controllerRole = "legion-test-controller"
	roleHolder     = "s-role-holder"
	keptEnvelope   = "kept-copy-envelope"
	receiptTimeout = "The listener didn't answer within the send window; the message may already have been delivered."
)

func holds(session string, capabilities ...string) http.HandlerFunc {
	held := readAsBeforeSession{title: "Holder", capabilities: capabilities}
	return func(w http.ResponseWriter, r *http.Request) {
		if id, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/"); registry {
			_ = json.NewEncoder(w).Encode(apitest.ReadAsBeforeLiveRow(id, held.title, held.capabilities))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": servedRole, "holder": session, "title": held.title, "capabilities": capabilities,
			"holder_state": envoy.StateLive, "last_seen": apitest.ReadAsBeforeLastSeen,
		})
	}
}

// holdsNoLonger answers that role's holder is session, which is gone.
func holdsNoLonger(session string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": servedRole, "holder": session, "holder_state": envoy.StateGone, "last_seen": apitest.ReadAsBeforeLastSeen,
		})
	}
}

// postRig relays posts to a role that nobody holds and that a daemon answers for, so the listener keeps
// each one. The listener runs during before it answers.
type postRig struct {
	handler     http.Handler
	database    *store.Store
	server      *api.ServerForTest
	issue       string
	listener    string
	during      func()
	publishKeys chan string
}

func newPostRig(t *testing.T) *postRig {
	t.Helper()
	rig := &postRig{publishKeys: make(chan string, 16)}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role ` + servedRole + `","reason":"unclaimed","answering":true}`))
			return
		}
		var body listenerwire.MessageBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the listener publish: %v", err)
		}
		select {
		case rig.publishKeys <- body.IdempotencyKey:
		default:
			t.Error("the listener received more than 16 publish requests")
		}
		if rig.during != nil {
			rig.during()
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": keptEnvelope, "kept": true, "kept_until": apitest.ReadAsBeforeLastSeen,
		})
	}))
	testcleanup.Add(t, listener.Close)
	rig.listener = listener.URL
	var deps core.Deps
	rig.handler, rig.database, deps = testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	rig.server = testserver.DirectServer(deps)
	rig.issue = apitest.CreateInteractionIssue(t, rig.handler, "TEST", "A message for a role", "before").Key
	return rig
}

func (rig *postRig) Seed(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	return testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+servedRole).Post
}

func (rig *postRig) Exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// endKept records that the copy the listener kept of post ended with nobody taking it, as the outbox
// does when it reads the listener's notice before the relay has recorded the send.
func (rig *postRig) endKept(t *testing.T, post listenerwire.DispatchPost, forwardUnconfirmed bool) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Errorf("begin the record of the copy's end: %v", err)
		return
	}
	defer tx.Rollback(t.Context())
	end := store.KeptDeliveryExpiry{EnvelopeID: keptEnvelope, Role: servedRole, PostKind: post.Kind, PostID: post.ID}
	if err := store.RecordKeptDeliveryExpiry(t.Context(), tx, end, forwardUnconfirmed); err != nil {
		t.Errorf("record the end of the copy: %v", err)
		return
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Errorf("commit the end of the copy: %v", err)
	}
}

func (rig *postRig) onDocument(t *testing.T, post listenerwire.DispatchPost) model.Artifact {
	t.Helper()
	document := testserver.CreateProjectDocument(t, rig.handler, "TEST", "Notes "+post.ID, "For the role.\n")
	facts.ExecItems(t, rig.database.Pool, `update comments set issue_key = null, artifact_id = $2 where id = $1`, post.ID, document.ID)
	return document
}

func requireRelayed(t *testing.T, s *api.ServerForTest, post string) {
	t.Helper()
	if err := testserver.RelayOnce(t, s, api.ServerDepsForTest(s).Store, post); err != nil {
		t.Fatalf("relay the intent of %s: %v", post, err)
	}
}

type recordedAttempt struct {
	state, session, failure, envelope, resolveError string
}

func attemptOfPost(t *testing.T, database *store.Store, post listenerwire.DispatchPost, attempt int) recordedAttempt {
	t.Helper()
	read := `
		select state, coalesce(session_id, ''), coalesce(error, ''), coalesce(envelope_id, ''), coalesce(resolve_error, '')
		from comment_deliveries where comment_id = $1 and attempt = $2`
	if post.Kind == listenerwire.DispatchPostMessage {
		read = `
		select state, session_id, coalesce(error, ''), coalesce(envelope_id, ''), ''
		from message_deliveries where message_id = $1 and attempt = $2`
	}
	var row recordedAttempt
	if err := database.Pool.QueryRow(t.Context(), read, post.ID, attempt).
		Scan(&row.state, &row.session, &row.failure, &row.envelope, &row.resolveError); err != nil {
		t.Fatalf("read attempt %d of %s %s: %v", attempt, post.Kind, post.ID, err)
	}
	return row
}

func TestAPostThatIsGoneEndsWithoutAComment(t *testing.T) {
	t.Parallel()
	laterAttempt := func(state string) func(*testing.T, *postRig, listenerwire.DispatchPost, string) {
		return func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, _ string) {
			rig.Exec(t, `
				insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, $2, 2, 'steer', $3)
			`, post.ID, "role:"+servedRole, state)
		}
	}
	for _, row := range []struct {
		name, kind string
		onDocument bool
		change     func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, document string)
		comments   int
	}{
		{"nothing changed, a comment", "comment", false, nil, 1},
		{"nothing changed, a message", "message", false, nil, 1},
		{"nothing changed, a comment on a document", "comment", true, nil, 1},
		{"the comment is deleted", "comment", false, func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, _ string) {
			rig.Exec(t, `update comments set deleted_at = now() where id = $1`, post.ID)
		}, 0},
		{"the message is deleted", "message", false, func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, _ string) {
			rig.Exec(t, `update messages set deleted_at = now() where id = $1`, post.ID)
		}, 0},
		{"an edit took the mention out", "comment", false, func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, _ string) {
			rig.Exec(t, `delete from comment_mentions where comment_id = $1`, post.ID)
		}, 0},
		{"the document is deleted", "comment", true, func(t *testing.T, rig *postRig, _ listenerwire.DispatchPost, document string) {
			rig.Exec(t, `
				insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
				values ($1, now(), '{"kind":"user","id":"alice"}', 1)
			`, document)
		}, 0},
		{"a later attempt is on its way", "comment", false, laterAttempt("pending"), 0},
		{"another attempt is past its window, and nobody sends it", "comment", false, func(t *testing.T, rig *postRig, post listenerwire.DispatchPost, _ string) {
			laterAttempt("pending")(t, rig, post, "")
			rig.Exec(t, `update comment_deliveries set created_at = now() - interval '73 hours' where comment_id = $1 and attempt = 2`, post.ID)
		}, 1},
		{"a later attempt arrived", "comment", false, laterAttempt("sent"), 0},
		{"a later attempt was kept", "comment", false, laterAttempt("queued"), 0},
	} {
		for _, when := range []string{"before the send", "during the send"} {
			t.Run(row.name+", "+when, func(t *testing.T) {
				t.Parallel()
				rig := newPostRig(t)
				post := rig.Seed(t, row.kind)
				document := ""
				if row.onDocument {
					document = rig.onDocument(t, post).ID
				}
				if row.change != nil && when == "before the send" {
					row.change(t, rig, post, document)
				}
				rig.during = func() {
					if row.change != nil && when == "during the send" {
						row.change(t, rig, post, document)
					}
					rig.endKept(t, post, false)
				}
				requireRelayed(t, rig.server, post.ID)
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != row.comments {
					t.Errorf("the end left the undelivered comments %q, want %d", comments, row.comments)
				}
				if intent := testserver.IntentOfPost(t, rig.database, post.ID); intent.State == model.IntentPending {
					t.Errorf("the intent is still pending after its end: %+v", intent)
				}
			})
		}
	}
}

func TestAnUndeliveredPostsCommentSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	keptUntilItsEnd := func(forwardUnconfirmed bool) func(*testing.T, *postRig, listenerwire.DispatchPost) {
		return func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			rig.during = func() { rig.endKept(t, post, forwardUnconfirmed) }
		}
	}
	pastTheLimit := func(tries int, lastError string) func(*testing.T, *postRig, listenerwire.DispatchPost) {
		return func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			rig.Exec(t, `
				update delivery_intents set created_at = now() - interval '73 hours', attempt_count = $2, last_error = nullif($3, '')
				where post_id = $1
			`, post.ID, tries, lastError)
		}
	}
	neverAnswered := func(written, firstTried string) func(*testing.T, *postRig, listenerwire.DispatchPost) {
		return func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			rig.Exec(t, `
				update delivery_intents set created_at = now() - $2::interval, first_tried_at = now() - $3::interval where post_id = $1
			`, post.ID, written, firstTried)
		}
	}
	lostAfterAFailedTry := func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
		rig.Exec(t, `
			update delivery_intents set attempt_count = 1, last_error = 'envoy listener: no answer', first_tried_at = now() where post_id = $1
		`, post.ID)
		rig.Exec(t, `
			create function refuse_the_record() returns trigger language plpgsql as $$ begin raise exception 'the process is gone'; end $$;
			create trigger refuse_the_record before update of state on delivery_intents for each row execute function refuse_the_record()
		`)
		if err := testserver.RelayOnce(t, rig.server, rig.database, post.ID); err == nil || !strings.Contains(err.Error(), "the process is gone") {
			t.Fatalf("the relay that cannot record its send answered %v, want the record's failure", err)
		}
		rig.Exec(t, `drop trigger refuse_the_record on delivery_intents`)
		neverAnswered("75 hours", "73 hours")(t, rig, post)
	}
	const (
		sendAgain = "To deliver it, find the session that should hold this role, and send it the work again."
		lookFirst = rolesend.MayHaveArrivedAdvice
	)
	for _, row := range []struct {
		name      string
		role      string
		arrange   func(*testing.T, *postRig, listenerwire.DispatchPost)
		want      string
		wantState string
	}{
		{name: "kept, and nobody took it", arrange: keptUntilItsEnd(false),
			want: "Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no session took it in time (`expired`). " + sendAgain},
		{name: "kept, and forwarded without an answer", arrange: keptUntilItsEnd(true),
			want: "Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"Envoy did not confirm it, so it may have arrived. " + lookFirst},
		{name: "never tried", arrange: pastTheLimit(0, ""),
			want: "Dispatch did not deliver POST to the role `ROLE`. It was never tried, and Dispatch stopped at STOPPED: " +
				"it could not be sent within 72 hours of its write. " + sendAgain},
		{name: "never tried routine delivery", arrange: func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			if post.Kind == listenerwire.DispatchPostMessage {
				rig.Exec(t, `update message_deliveries set requested_by = '{"kind":"system","id":"dispatch"}' where message_id = $1`, post.ID)
			} else {
				rig.Exec(t, `update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch"}' where comment_id = $1`, post.ID)
			}
			pastTheLimit(0, "")(t, rig, post)
		}, want: "Dispatch did not deliver POST to the role `ROLE`. It was never tried, and Dispatch stopped at STOPPED: " +
			"it could not be sent within 24 hours of its write. " + sendAgain},
		{name: "first tried in its first day, and never answered", arrange: neverAnswered("75 hours", "73 hours"),
			want: "Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no try was answered within 72 hours of its first try. " + lookFirst},
		{name: "a failed try, then one whose record was lost", arrange: lostAfterAFailedTry,
			want: "Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no try was answered within 72 hours of its first try. " + lookFirst},
		{name: "first tried after its first day, and never answered", arrange: neverAnswered("106 hours", "73 hours"),
			want: "Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no try was answered within 72 hours of its first try. " + lookFirst},
		{name: "a controller's first try with no answer beyond the duplicate window", role: controllerRole, arrange: neverAnswered("110 hours", "75 hours"), wantState: model.IntentPending},
		{name: "tried by a build that did not record when", arrange: pastTheLimit(3, "envoy listener: no answer"),
			want: "Dispatch did not deliver POST to the role `ROLE`. The time of its first try is not known, and Dispatch stopped at STOPPED: " +
				"envoy listener: no answer. " + sendAgain},
		{name: "a try that may have arrived, then the limit", arrange: pastTheLimit(3, receiptTimeout),
			want: "Dispatch does not know whether POST reached the role `ROLE`. The time of its first try is not known, and Dispatch stopped at STOPPED: " +
				"Envoy did not confirm it, so it may have arrived. " + lookFirst},
	} {
		for _, place := range []string{"comment", "message", "comment on a document"} {
			t.Run(row.name+", "+place, func(t *testing.T) {
				t.Parallel()
				rig := newPostRig(t)
				kind, _, onDocument := strings.Cut(place, " on ")
				var post listenerwire.DispatchPost
				if row.role != "" {
					post = testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+row.role).Post
				} else {
					post = rig.Seed(t, kind)
				}
				owner, about := rig.issue, "dispatch://"+rig.issue
				if onDocument {
					document := rig.onDocument(t, post)
					owner, about = document.ID, "dispatch://TEST/artifact/"+document.Slug
				}
				row.arrange(t, rig, post)
				before := testserver.IntentOfPost(t, rig.database, post.ID)
				if row.wantState == model.IntentPending {
					if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), before, nil, model.Fence{}); err != nil {
						t.Fatal(err)
					}
				} else {
					requireRelayed(t, rig.server, post.ID)
				}

				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if row.wantState != "" {
					attempt := attemptOfPost(t, rig.database, post, 1)
					if before.FirstTriedAt == nil || intent.FirstTriedAt == nil || !before.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Fatalf("first try changed during recovery: before=%v after=%v", before.FirstTriedAt, intent.FirstTriedAt)
					}
					if intent.State != row.wantState {
						t.Fatalf("intent %s has state %s, want %s", before.DedupeID, intent.State, row.wantState)
					}
					if row.wantState == model.IntentQueued {
						if attempt.state != model.DeliveryStateQueued || intent.SettledAt == nil || len(rig.publishKeys) != 1 {
							t.Fatalf("intent %s was kept with attempt %+v and %d publishes", before.DedupeID, attempt, len(rig.publishKeys))
						}
						if key := <-rig.publishKeys; key != before.DedupeID {
							t.Fatalf("listener kept key %q, want the original %q", key, before.DedupeID)
						}
					} else if attempt.state != model.DeliveryStatePending || intent.SettledAt != nil || len(rig.publishKeys) != 0 {
						t.Fatalf("unconfirmed intent %s after the duplicate window: %+v, attempt %+v, publishes %d",
							before.DedupeID, intent, attempt, len(rig.publishKeys))
					}
					if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
						t.Fatalf("a bare first try wrote an undelivered comment: %q", comments)
					}
					return
				}
				if intent.SettledAt == nil {
					t.Fatalf("the intent is %+v, want it ended", intent)
				}
				minute := func(at *time.Time) string {
					if at == nil {
						return "no time"
					}
					return at.UTC().Format("2006-01-02 15:04 UTC")
				}
				want := owner + ": " + strings.NewReplacer(
					"POST", "the "+kind+" "+about+"/"+kind+"/"+post.ID, "ROLE", servedRole,
					"FIRST", minute(intent.FirstTriedAt), "STOPPED", minute(intent.SettledAt),
				).Replace(row.want)
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 || comments[0] != want {
					t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
				}
			})
		}
	}
}

func TestATryWithoutACauseMayHaveArrived(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	post := rig.Seed(t, listenerwire.DispatchPostComment)
	rig.Exec(t, `update comment_deliveries set session_id = 's-gone' where comment_id = $1`, post.ID)
	rig.Exec(t, `update delivery_intents set first_tried_at = now() where post_id = $1`, post.ID)
	requireRelayed(t, rig.server, post.ID)
	if got := core.DerefForTest(testserver.IntentOfPost(t, rig.database, post.ID).LastError); got != rolesend.UnconfirmedCause {
		t.Errorf("the mention reads %q, want %q", got, rolesend.UnconfirmedCause)
	}
}

func TestTheCommentOnAnUndeliveredPostNamesNoRoleOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range undeliveredRoles() {
			if row.onDocument && kind == listenerwire.DispatchPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				post := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+row.role).Post
				about := "dispatch://" + rig.issue
				if row.onDocument {
					about = "dispatch://TEST/artifact/" + rig.onDocument(t, post).Slug
				}
				var secrets []string
				if row.hidden {
					secrets = []string{row.role}
				}
				rig.requireTold(t, rolesend.End{Role: row.role, Known: row.known, Post: post, Attempts: []int{1}}, strings.NewReplacer(
					"WHAT", "the "+kind+" "+about+"/"+kind+"/"+post.ID, "BEGAN", "It was never tried",
				).Replace(row.want), secrets...)
			})
		}
	}
}

func TestAPostsEndAndItsCommentCommitTogether(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newPostRig(t)
			post := rig.Seed(t, kind)
			rig.Exec(t, `
				create function refuse_the_comment() returns trigger language plpgsql as $$ begin raise exception 'no comment today'; end $$;
				create trigger refuse_the_comment before insert on comments for each row
				when (new.author ->> 'kind' = 'system') execute function refuse_the_comment();
			`)
			rig.endKept(t, post, false)
			if err := testserver.RelayOnce(t, rig.server, rig.database, post.ID); err == nil || !strings.Contains(err.Error(), "no comment today") {
				t.Fatalf("the relay whose comment cannot be written answered %v, want the comment's failure", err)
			}
			intent, attempt := testserver.IntentOfPost(t, rig.database, post.ID), attemptOfPost(t, rig.database, post, 1)
			if intent.State != model.IntentPending || attempt.state != model.DeliveryStatePending {
				t.Fatalf("without its comment the intent is %+v and the attempt %+v, want both still pending", intent, attempt)
			}
			rig.Exec(t, `drop trigger refuse_the_comment on comments`)
			requireRelayed(t, rig.server, post.ID)
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 {
				t.Errorf("the next relay left the undelivered comments %q, want one", comments)
			}
			if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != model.DeliveryStateFailed {
				t.Errorf("the next relay left the attempt %+v, want it failed", attempt)
			}
		})
	}
}

func TestAListenersReceiptTimeoutIsKeptForARolesPost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, database *store.Store, refuses *atomic.Bool, post string)
	}{
		{"the last answer is a refusal", func(_ *testing.T, _ *store.Store, refuses *atomic.Bool, _ string) { refuses.Store(true) }},
		{"the limit ends it", func(t *testing.T, database *store.Store, _ *atomic.Bool, post string) {
			if _, err := database.Pool.Exec(t.Context(), `update delivery_intents set first_tried_at = now() - interval '73 hours' where post_id = $1`, post); err != nil {
				t.Fatalf("put the post's first try back: %v", err)
			}
		}},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				var refuses atomic.Bool
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet:
						holds(roleHolder, "steer")(w, r)
					case refuses.Load():
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"error":"session ` + roleHolder + ` does not advertise steer"}`))
					default:
						_, _ = io.Copy(io.Discard, r.Body)
						<-r.Context().Done()
					}
				}))
				testcleanup.Add(t, listener.Close)
				handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: time.Second})
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A message for a role", "before")
				s := testserver.DirectServer(deps)
				post := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+servedRole).Post
				for core.DerefForTest(testserver.IntentOfPost(t, database, post.ID).LastError) != receiptTimeout {
					requireRelayed(t, s, post.ID)
				}
				row.end(t, database, &refuses, post.ID)
				for testserver.IntentOfPost(t, database, post.ID).State == model.IntentPending {
					requireRelayed(t, s, post.ID)
				}
				want := recordedAttempt{state: "failed", session: roleHolder, failure: receiptTimeout}
				if got := attemptOfPost(t, database, post, 1); got != want {
					t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
	}
}

func TestNoCommentTellsOfAMessageThatALaterReleaseSends(t *testing.T) {
	t.Parallel()
	taken := func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
		laterReleaseTakesTheAttempt(t, rig.database, post.ID)
	}
	for _, row := range []struct {
		name    string
		arrange func(*testing.T, *postRig, listenerwire.DispatchPost)
		state   string
	}{
		{"it takes the attempt before the send", taken, model.DeliveryStatePending},
		{"it takes the attempt during the send", func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			rig.during = func() {
				taken(t, rig, post)
				rig.Exec(t, `update message_deliveries set claimed_at = now() where message_id = $1`, post.ID)
				rig.endKept(t, post, false)
			}
		}, model.DeliveryStatePending},
		{"its Retry is on its way", func(t *testing.T, rig *postRig, post listenerwire.DispatchPost) {
			rig.Exec(t, `update delivery_intents set created_at = now() - interval '73 hours' where post_id = $1`, post.ID)
			rig.Exec(t, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 2, 'steer', '', 'pending')`, post.ID)
			rig.Exec(t, `
				insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
				select 'comment', post_id, target, 2, addressee, reason, delivery, dedupe_id || ':2' from delivery_intents where post_id = $1
			`, post.ID)
		}, model.DeliveryStateFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPostRig(t)
			post := rig.Seed(t, listenerwire.DispatchPostMessage)
			row.arrange(t, rig, post)
			own, err := testserver.ReadDeliveryIntents(t.Context(), rig.database.Pool, `post_id = $1::uuid and post_kind = 'message'`, post.ID)
			if err != nil || len(own) != 1 {
				t.Fatalf("the message's own intents are %+v (%v), want one", own, err)
			}
			if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), own[0], nil, model.Fence{}); err != nil {
				t.Fatalf("relay the message's own intent: %v", err)
			}
			if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != row.state {
				t.Errorf("the relay left the attempt %+v, want it %s", attempt, row.state)
			}
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
				t.Errorf("the relay left the undelivered comments %q, want none: a later release still sends the message", comments)
			}
		})
	}
}
