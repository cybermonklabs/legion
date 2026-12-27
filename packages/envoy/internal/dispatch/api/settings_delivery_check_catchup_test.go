package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type checkCatchUpAnswer struct {
	RequestedAt  *time.Time `json:"requested_at"`
	RereadProved *bool      `json:"reread_proved"`
	EnumeratedAt *time.Time `json:"enumerated_at"`
	Gaps         *int       `json:"gaps"`
	Open         *int       `json:"open"`
	Closed       *int       `json:"closed"`
	Unavailable  *int       `json:"unavailable"`
}

func (a checkCatchUpAnswer) String() string {
	moment := func(at *time.Time) string {
		if at == nil {
			return "null"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	count := func(n *int) string {
		if n == nil {
			return "null"
		}
		return fmt.Sprint(*n)
	}
	reread := "null"
	if a.RereadProved != nil {
		reread = fmt.Sprint(*a.RereadProved)
	}
	return fmt.Sprintf("requested_at %s, reread_proved %s, enumerated_at %s, gaps %s, open %s, closed %s, unavailable %s",
		moment(a.RequestedAt), reread, moment(a.EnumeratedAt), count(a.Gaps), count(a.Open), count(a.Closed), count(a.Unavailable))
}

func deliveryCheckCatchUpOf(t *testing.T, handler http.Handler, prefix string) (json.RawMessage, bool) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, prefix+"/settings/delivery", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s/settings/delivery: status = %d, body = %s", prefix, response.Code, response.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode GET %s/settings/delivery: %v (%s)", prefix, err, response.Body.String())
	}
	raw, present := body["check_catchup"]
	return raw, present
}

func requireCheckCatchUpAnswer(t *testing.T, handler http.Handler, prefix, when string, want checkCatchUpAnswer) {
	t.Helper()
	raw, present := deliveryCheckCatchUpOf(t, handler, prefix)
	if !present {
		t.Fatalf("%s: GET %s/settings/delivery has no check_catchup", when, prefix)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		t.Fatalf("%s: GET %s/settings/delivery answered check_catchup %s, want the newest request: %v", when, prefix, raw, err)
	}
	for _, name := range []string{"requested_at", "reread_proved", "enumerated_at", "gaps", "open", "closed", "unavailable"} {
		if _, held := fields[name]; !held {
			t.Fatalf("%s: GET %s/settings/delivery answered check_catchup %s with no %s", when, prefix, raw, name)
		}
	}
	var got checkCatchUpAnswer
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: decode check_catchup %s: %v", when, raw, err)
	}
	if got.String() != want.String() {
		t.Fatalf("%s: GET %s/settings/delivery answered check_catchup %s, want %s", when, prefix, got, want)
	}
}

func TestGetDeliverySettingsRejectsAZeroPageCatchUpForTheGate(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	pool := database.Pool
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"}, ExcludedRepos: []string{},
	}, model.Actor{Kind: "system", ID: "check-catchup-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into delivery_check_catchups
		(repo, reread_proved, reread_from_run_id, enumerated_at, gaps, open, closed, unavailable)
		values ('acme/widgets', true, 123, now(), 0, 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	raw, present := deliveryCheckCatchUpOf(t, handler, "/api/v1")
	var answer struct {
		Outcome     string `json:"outcome"`
		Open        *int   `json:"open"`
		Unavailable *int   `json:"unavailable"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode catch-up (present %v): %v", present, err)
	}
	if answer.Outcome != "unknown" || answer.Open != nil || answer.Unavailable != nil {
		t.Fatalf("gate answer %s, want outcome unknown and no gap counts", raw)
	}
}

// TestGetDeliverySettingsAnswersTheNewestCheckCatchUpOfTheDeployRepository: GET /api/v1 and
// /api/v2 /settings/delivery answer check_catchup null while no catch-up was requested for the
// deploy repository. After an operator's post-drain reread request (insert into
// delivery_check_catchups (repo, reread_proved, reread_from_run_id) values ('acme/widgets', true, 123)),
// beside an older,
// enumerated request of the same repository and a newer request of another repository, both answer
// the deploy repository's newest request with its requested_at and reread_proved true, and with
// enumerated_at, gaps, open, closed and unavailable null; once a pass has enumerated it they answer
// the stored enumerated_at, gaps and each outcome's count: open, closed and unavailable.
func TestGetDeliverySettingsAnswersTheNewestCheckCatchUpOfTheDeployRepository(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	pool := database.Pool
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"}, ExcludedRepos: []string{},
	}, model.Actor{Kind: "system", ID: "check-catchup-test"}); err != nil {
		t.Fatalf("save the delivery settings: %v", err)
	}
	prefixes := []string{"/api/v1", "/api/v2"}
	for _, prefix := range prefixes {
		raw, present := deliveryCheckCatchUpOf(t, handler, prefix)
		if !present || string(raw) != "null" {
			t.Fatalf("before any request: GET %s/settings/delivery answered check_catchup %s (present %v), want null", prefix, raw, present)
		}
	}

	for _, statement := range []string{
		`insert into delivery_check_catchups (repo, requested_at, enumerated_at, gaps, open, closed, unavailable)
			values ('acme/widgets', now() - interval '1 hour', now() - interval '55 minutes', 2, 0, 2, 0)`,
		`insert into delivery_check_catchups (repo, reread_proved, reread_from_run_id) values ('acme/widgets', true, 123)`,
		`insert into delivery_check_catchups (repo) values ('acme/gadgets')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record a check catch-up request: %v", err)
		}
	}
	var requested time.Time
	if err := pool.QueryRow(ctx, `select max(requested_at) from delivery_check_catchups where repo = 'acme/widgets'`).Scan(&requested); err != nil {
		t.Fatalf("read the operator's request: %v", err)
	}
	reread := true
	for _, prefix := range prefixes {
		requireCheckCatchUpAnswer(t, handler, prefix, "after the operator's request", checkCatchUpAnswer{RequestedAt: &requested, RereadProved: &reread})
	}

	enumerated, gaps, open, closed, unavailable := requested.Add(5*time.Minute), 5, 1, 3, 1
	if _, err := pool.Exec(ctx, `update delivery_check_catchups set enumerated_at = $2, gaps = $3, open = $4, closed = $5, unavailable = $6
		, listing_pages = 1, listing_since = listing_until, listed_through = listing_until,
		  listing_windows = jsonb_build_array(jsonb_build_object('since', listing_until, 'until', listing_until, 'pages', 1)),
		  planted_run_id = 123, planted_run_seen = true
		where repo = 'acme/widgets' and requested_at = $1`, requested, enumerated, gaps, open, closed, unavailable); err != nil {
		t.Fatalf("record the request's enumeration: %v", err)
	}
	for _, prefix := range prefixes {
		requireCheckCatchUpAnswer(t, handler, prefix, "after the enumeration", checkCatchUpAnswer{
			RequestedAt: &requested, RereadProved: &reread, EnumeratedAt: &enumerated,
			Gaps: &gaps, Open: &open, Closed: &closed, Unavailable: &unavailable,
		})
	}
}

// TestGetDeliverySettingsAnswersNoCheckCatchUpOfAnEarlierScope: a request recorded while the
// settings named PR-checks workflow A, with no reread_proved, and finished with 0 gaps, 0 open, 0
// closed and 0 unavailable, is answered while they still name A, with reread_proved false. Once the
// settings name workflow B in the same repository, A's finished request is no evidence for B: GET
// /api/v1 and /api/v2 /settings/delivery answer check_catchup null. A request recorded after that save
// is answered, so the null comes from the scope, not from the reader.
func TestGetDeliverySettingsAnswersNoCheckCatchUpOfAnEarlierScope(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	pool := database.Pool
	settings := delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"}, ExcludedRepos: []string{},
	}
	actor := model.Actor{Kind: "system", ID: "check-catchup-test"}
	if _, err := delivery.PutSettings(ctx, pool, settings, actor); err != nil {
		t.Fatalf("save the delivery settings naming workflow A: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into delivery_check_catchups (repo) values ('acme/widgets')`); err != nil {
		t.Fatalf("record the operator's request for workflow A: %v", err)
	}
	var requested, enumerated time.Time
	if err := pool.QueryRow(ctx, `update delivery_check_catchups
		set enumerated_at = requested_at + interval '5 minutes', gaps = 0, open = 0, closed = 0, unavailable = 0
		, listing_pages = 1, listing_since = listing_until, listed_through = listing_until,
		  listing_windows = jsonb_build_array(jsonb_build_object('since', listing_until, 'until', listing_until, 'pages', 1)),
		  planted_run_id = 123, planted_run_seen = true
		where repo = 'acme/widgets' returning requested_at, enumerated_at`).Scan(&requested, &enumerated); err != nil {
		t.Fatalf("finish workflow A's request: %v", err)
	}
	zero, reread := 0, false
	prefixes := []string{"/api/v1", "/api/v2"}
	for _, prefix := range prefixes {
		requireCheckCatchUpAnswer(t, handler, prefix, "while the settings name workflow A", checkCatchUpAnswer{
			RequestedAt: &requested, RereadProved: &reread, EnumeratedAt: &enumerated, Gaps: &zero, Open: &zero, Closed: &zero, Unavailable: &zero,
		})
	}

	settings.PRChecksWorkflowPath = ".github/workflows/checks-b.yml"
	if _, err := delivery.PutSettings(ctx, pool, settings, actor); err != nil {
		t.Fatalf("save the delivery settings naming workflow B: %v", err)
	}
	for _, prefix := range prefixes {
		raw, present := deliveryCheckCatchUpOf(t, handler, prefix)
		if !present || string(raw) != "null" {
			t.Fatalf("after the settings named workflow B: GET %s/settings/delivery answered check_catchup %s (present %v), want null: workflow A's finished request is no evidence for B",
				prefix, raw, present)
		}
	}

	var next time.Time
	if err := pool.QueryRow(ctx, `insert into delivery_check_catchups (repo) values ('acme/widgets') returning requested_at`).Scan(&next); err != nil {
		t.Fatalf("record the operator's request for workflow B: %v", err)
	}
	for _, prefix := range prefixes {
		requireCheckCatchUpAnswer(t, handler, prefix, "after a request for workflow B", checkCatchUpAnswer{RequestedAt: &next, RereadProved: &reread})
	}
}
