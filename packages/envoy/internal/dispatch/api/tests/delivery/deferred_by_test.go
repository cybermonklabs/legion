//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAnAttemptKeptForARoleSaysWhichPathDeferredIt holds that the attempt of a comment's mention and
// of a message for a role that no live session holds says which component keeps the post for the
// role's next holder: deferred_by is "listener" where the listener kept it, and "role_service" where
// the role service stored it (DISPATCH_ROLE_DELIVERY=service). The reads of both API versions and the
// attempt's receipt say it. The control is an attempt that the role service delivered to a holder,
// which names its session and no path.
func TestAnAttemptKeptForARoleSaysWhichPathDeferredIt(t *testing.T) {
	t.Parallel()
	listener, service := newPostRig(t), newRoleSendRig(t)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind+", kept by the listener", func(t *testing.T) {
			post := listener.Seed(t, kind)
			requireRelayed(t, listener.server, post.ID)
			requireDeferredBy(t, listener.handler, listener.database, listener.issue, post, "queued", "listener")
		})
		t.Run(kind+", stored by the role service", func(t *testing.T) {
			post := service.seed(t, kind)
			service.sender.tell(rolesend.Answer{Outcome: rolesend.Stored})
			requireRelayed(t, service.server, post.ID)
			requireDeferredBy(t, service.handler, service.database, service.issue, post, "queued", "role_service")
		})
		t.Run(kind+", delivered by the role service", func(t *testing.T) {
			service.reads.set(holds(roleHolder, "steer"))
			defer service.reads.set(nobodyHolds)
			post := service.seed(t, kind)
			service.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
			requireRelayed(t, service.server, post.ID)
			requireDeferredBy(t, service.handler, service.database, service.issue, post, "sent", "")
		})
	}
}

type deferredAttempt struct {
	State      string  `json:"state"`
	DeferredBy *string `json:"deferred_by"`
}

func requireDeferredBy(t *testing.T, handler http.Handler, database *store.Store, issue string, post listenerwire.DispatchPost, state, want string) {
	t.Helper()
	reads := map[string][]deferredAttempt{}
	if post.Kind == listenerwire.DispatchPostMessage {
		reads["GET /api/v1/messages/{id}"] = apitest.ReadDecoded[struct {
			Message struct {
				Deliveries []deferredAttempt `json:"deliveries"`
			} `json:"message"`
		}](t, handler, "/api/v1/messages/"+post.ID).Message.Deliveries
		reads["GET /api/v2/messages/{id}"] = apitest.ReadDecoded[struct {
			Deliveries []deferredAttempt `json:"deliveries"`
		}](t, handler, "/api/v2/messages/"+post.ID).Deliveries
	} else {
		type listed struct {
			ID         string            `json:"id"`
			Deliveries []deferredAttempt `json:"deliveries"`
		}
		for _, comment := range apitest.ReadDecoded[[]listed](t, handler, "/api/v1/issues/"+issue+"/comments") {
			if comment.ID == post.ID {
				reads["GET /api/v1/issues/{key}/comments"] = comment.Deliveries
			}
		}
		for _, comment := range apitest.ReadDecoded[struct {
			Items []listed `json:"items"`
		}](t, handler, "/api/v2/issues/"+issue+"/comments?limit=200").Items {
			if comment.ID == post.ID {
				reads["GET /api/v2/issues/{key}/comments"] = comment.Deliveries
			}
		}
	}
	reads["the "+post.Kind+".delivery receipt"] = deferredReceipts(t, database, post)
	if len(reads) != 3 {
		t.Fatalf("the %s %s was read %d ways (%v), want both API versions and its receipts", post.Kind, post.ID, len(reads), reads)
	}
	for read, attempts := range reads {
		if len(attempts) != 1 {
			t.Errorf("%s holds %d attempts of the %s, want 1: %+v", read, len(attempts), post.Kind, attempts)
			continue
		}
		got := attempts[0]
		if got.State != state {
			t.Errorf("%s holds the %s's attempt %s, want %s", read, post.Kind, got.State, state)
		}
		switch {
		case want == "" && got.DeferredBy != nil:
			t.Errorf("%s says that %q deferred the %s's attempt, want no deferred_by", read, *got.DeferredBy, post.Kind)
		case want != "" && (got.DeferredBy == nil || *got.DeferredBy != want):
			t.Errorf("%s says deferred_by %s for the %s's attempt, want %q", read, deferredByText(got.DeferredBy), post.Kind, want)
		}
	}
}

func deferredByText(by *string) string {
	if by == nil {
		return "nothing"
	}
	return `"` + *by + `"`
}

func deferredReceipts(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []deferredAttempt {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select payload::text from events where type = $1 and payload ->> $2 = $3 order by id`,
		post.Kind+".delivery", post.Kind+"_id", post.ID)
	if err != nil {
		t.Fatalf("read the receipts of the %s %s: %v", post.Kind, post.ID, err)
	}
	receipts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deferredAttempt, error) {
		var payload string
		if err := row.Scan(&payload); err != nil {
			return deferredAttempt{}, err
		}
		var receipt deferredAttempt
		return receipt, json.Unmarshal([]byte(payload), &receipt)
	})
	if err != nil {
		t.Fatalf("read the receipts of the %s %s: %v", post.Kind, post.ID, err)
	}
	return receipts
}
