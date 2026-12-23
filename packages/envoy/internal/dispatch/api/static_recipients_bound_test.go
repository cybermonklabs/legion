package api

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Route validation has no length bound. A session's update notifies nobody, so only
// the person's comment exercises the route arm for an oversized stored address.
func TestAPersonsCommentOnAnIssueWhoseRouteIsPastTheAddressBoundCommits(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), where the test server's broker warns.
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A route past the bound", "A spec")
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	commentOn := func(route string) int64 {
		t.Helper()
		if patched := sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": route, "actor": sessionActor(),
		}); patched.Code != http.StatusOK {
			t.Fatalf("a session routes the issue: status=%d body=%s", patched.Code, patched.Body.String())
		}
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Who reads this?",
		}, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("a person's comment on the issue: status=%d body=%s, with the errors %.2000q",
				commented.Code, strings.TrimSpace(commented.Body.String()), logs.Lines("level=ERROR"))
		}
		return boundEventOf(t, database, "comment.created", decodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID)
	}

	route := "session:" + randText(3000)
	event := commentOn(route)
	if reasons := recordedReasons(t, database, event); slices.Contains(reasons, model.RecipientReasonRoute) {
		t.Errorf("the comment's event records rows of the reasons %v, want no row of its route", reasons)
	}
	requireNoAddresseePastTheBound(t, database)
	warnings := logs.Lines("level=WARN")
	for _, attribute := range []string{"event_id=" + strconv.FormatInt(event, 10), "issue=" + issue.Key, "route=" + route} {
		if !strings.Contains(warnings, attribute) {
			t.Errorf("the warnings %.300q do not hold %.300s", warnings, attribute)
		}
	}

	if reasons := recordedReasons(t, database, commentOn("session:"+randText(model.MaxAddressBytes))); !slices.Contains(reasons, model.RecipientReasonRoute) {
		t.Errorf("routed to a session of %d bytes, the comment's event records rows of the reasons %v, want its route's",
			model.MaxAddressBytes, reasons)
	}
}

// text.MaxTargetBytes exceeds model.MaxAddressBytes, so a valid answer can name an unrecordable role.
func TestAnAnswerNamingARolePastTheAddressBoundRecordsNoRowOfIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "An answer party past the bound", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	role := randText(1500)
	answerWithText(t, handler, ask.ID, "Ship it. [@Long](dispatch://role/"+role+") confirms.", nil)
	if recorded := answeredParties(t, database, ask.ID); len(recorded) != 1 || !slices.Equal(recorded[0].targets, []string{"role:" + role}) {
		t.Fatalf("the answer records the parties %.300v, want the role it names past the bound", recorded)
	}
	event := boundEventOf(t, database, "ask.answered", ask.ID)
	if reasons := recordedReasons(t, database, event); slices.Contains(reasons, model.RecipientReasonAnswerParty) {
		t.Errorf("the answer's event records rows of the reasons %v, want no row of its party", reasons)
	}
	requireNoAddresseePastTheBound(t, database)
}

func boundEventOf(t *testing.T, database *store.Store, eventType, id string) int64 {
	t.Helper()
	var event int64
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select e.id, exists (select 1 from event_recipients_written w where w.event_id = e.id)
		from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id).Scan(&event, &marked); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	if !marked {
		t.Fatalf("the %s event %d holds no mark, want the write's", eventType, event)
	}
	return event
}

func recordedReasons(t *testing.T, database *store.Store, event int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select reason from event_recipients where event_id = $1 order by place`, event)
	if err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatalf("read a row of event %d: %v", event, err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	return reasons
}

func requireNoAddresseePastTheBound(t *testing.T, database *store.Store) {
	t.Helper()
	var long int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from event_recipients where octet_length(addressee) > $1`, model.MaxAddressBytes).Scan(&long); err != nil {
		t.Fatalf("count the addressees past the bound: %v", err)
	}
	if long != 0 {
		t.Errorf("event_recipients holds %d row(s) whose addressee is past the %d-byte bound, want none", long, model.MaxAddressBytes)
	}
}
