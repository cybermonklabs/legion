package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func censusCaller(t *testing.T, runID string) Caller {
	t.Helper()
	grants, err := ParseGrants(grantsJSON(t, exampleGrant()))
	if err != nil {
		t.Fatal(err)
	}
	return Caller{Grant: grants[0], Repository: exampleRepo, RepositoryID: "2000001", RunID: runID, RunAttempt: "1"}
}

func censusRequest() CensusRequest {
	return CensusRequest{Version: 1, Scope: exampleScope}
}

func register(t *testing.T, db DB, caller Caller, now time.Time) string {
	t.Helper()
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	created, err := Register(t.Context(), db, caller, id, censusRequest(), now)
	if err != nil || !created {
		t.Fatalf("Register = %v, %v, want the request recorded", created, err)
	}
	return id
}

func read(t *testing.T, db DB, caller Caller, id string, now time.Time) Answer {
	t.Helper()
	answer, err := ReadRequest(t.Context(), db, caller, id, now)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestTheFirstReadElectsAProducerAndBindsTheScopesRecentRequests(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b, c := censusCaller(t, "30000001"), censusCaller(t, "30000002"), censusCaller(t, "30000003")
	old := register(t, db, c, morning.Add(-3*time.Minute))
	first := register(t, db, a, morning.Add(-90*time.Second))
	second := register(t, db, b, morning.Add(-10*time.Second))

	elected := read(t, db, a, first, morning)
	if elected.State != StateProduce || elected.CensusID == "" {
		t.Fatalf("the first read = %+v, want produce", elected)
	}
	if got, want := slices.Sorted(slices.Values(elected.RequestIDs)), slices.Sorted(slices.Values([]string{first, second})); !slices.Equal(got, want) {
		t.Errorf("the census binds %v, want the two requests of the last two minutes %v", got, want)
	}
	if again := read(t, db, a, first, morning.Add(time.Second)); again.State != StateProduce || again.CensusID != elected.CensusID {
		t.Errorf("the producer's second read = %+v, want produce of the same census", again)
	}
	if follower := read(t, db, b, second, morning.Add(time.Second)); follower.State != StatePending || follower.CensusID != elected.CensusID {
		t.Errorf("the follower's read = %+v, want pending on %s", follower, elected.CensusID)
	}
	if stale := read(t, db, c, old, morning.Add(time.Second)); stale.State != StateUnavailable || stale.Reason != ReasonStaleRegistration {
		t.Errorf("the read of a request registered three minutes before = %+v, want unavailable stale_registration", stale)
	}
}

func TestTheProducerReadsTheMembersInTheOrderTheyRegistered(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	callers := []Caller{censusCaller(t, "30000001"), censusCaller(t, "30000002"), censusCaller(t, "30000003"), censusCaller(t, "30000004")}
	last := register(t, db, callers[0], morning.Add(-10*time.Second))
	tied := []string{register(t, db, callers[1], morning.Add(-time.Minute)), register(t, db, callers[2], morning.Add(-time.Minute))}
	slices.Sort(tied)
	first := register(t, db, callers[3], morning.Add(-90*time.Second))
	want := slices.Concat([]string{first}, tied, []string{last})
	elected := read(t, db, callers[0], last, morning)
	if elected.State != StateProduce || !slices.Equal(elected.RequestIDs, want) {
		t.Fatalf("the election = %+v, want produce of %v: by registration time, then by id", elected, want)
	}
	if again := read(t, db, callers[0], last, morning.Add(time.Second)); !slices.Equal(again.RequestIDs, want) {
		t.Errorf("the producer's second read lists %v, want %v", again.RequestIDs, want)
	}
}

type requestGoneAtBegin struct {
	DB
	id string
}

func (d requestGoneAtBegin) Begin(ctx context.Context) (pgx.Tx, error) {
	if _, err := d.DB.Exec(ctx, `delete from hosted_ci_census_requests where id = $1`, d.id); err != nil {
		return nil, err
	}
	return d.DB.Begin(ctx)
}

func TestARequestGoneBeforeItsLockedReadIsNotFound(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a := censusCaller(t, "30000001")
	id := register(t, db, a, morning)
	if _, err := ReadRequest(t.Context(), requestGoneAtBegin{DB: db, id: id}, a, id, morning); !errors.Is(err, ErrRequestNotFound) {
		t.Errorf("ReadRequest of a request gone before its locked read = %v, want ErrRequestNotFound", err)
	}
	if n := countRows(t, db, "hosted_ci_censuses"); n != 0 {
		t.Errorf("the read of a request that is gone made %d censuses, want none", n)
	}
}

func TestARequestRegisteredWhileACensusIsOpenWaitsAndIsElectedAfterIt(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b := censusCaller(t, "30000001"), censusCaller(t, "30000002")
	first := register(t, db, a, morning)
	elected := read(t, db, a, first, morning)
	late := register(t, db, b, morning.Add(10*time.Second))
	if waiting := read(t, db, b, late, morning.Add(11*time.Second)); waiting.State != StatePending || waiting.CensusID != elected.CensusID {
		t.Fatalf("a late request's read while the census is open = %+v, want pending on the open census", waiting)
	}
	if _, err := PublishReceipt(t.Context(), db, a, elected.CensusID, first, receiptBytes(t, exampleReceipt(elected.CensusID, first)), morning.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if answer := read(t, db, b, late, morning.Add(21*time.Second)); answer.State != StateProduce || answer.CensusID == elected.CensusID || !slices.Equal(answer.RequestIDs, []string{late}) {
		t.Fatalf("the late request's read after the census = %+v, want it elected producer of a new census of itself", answer)
	}
	var lateBound string
	if err := db.QueryRow(t.Context(), `select census_id from hosted_ci_census_requests where id = $1`, first).Scan(&lateBound); err != nil || lateBound != elected.CensusID {
		t.Errorf("the first request's census is %q (%v), want it unchanged %s", lateBound, err, elected.CensusID)
	}
}

func TestEveryMemberReadsTheCompleteReceipt(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b := censusCaller(t, "30000001"), censusCaller(t, "30000002")
	first := register(t, db, a, morning)
	second := register(t, db, b, morning.Add(time.Second))
	elected := read(t, db, a, first, morning.Add(2*time.Second))
	body := receiptBytes(t, exampleReceipt(elected.CensusID, second, first))
	created, err := PublishReceipt(t.Context(), db, a, elected.CensusID, first, body, morning.Add(30*time.Second))
	if err != nil || !created {
		t.Fatalf("PublishReceipt = %v, %v, want the first publication", created, err)
	}
	for caller, id := range map[*Caller]string{&a: first, &b: second} {
		answer := read(t, db, *caller, id, morning.Add(10*time.Minute))
		if answer.State != StateComplete {
			t.Fatalf("a member's read = %+v, want complete", answer)
		}
		var receipt, want any
		if err := json.Unmarshal(answer.Receipt, &receipt); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		gotJSON, _ := json.Marshal(receipt)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("a member reads the receipt %s, want %s", gotJSON, wantJSON)
		}
	}
}

func TestOnlyTheRegisteringIdentityReadsARequest(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a := censusCaller(t, "30000001")
	id := register(t, db, a, morning)
	for name, other := range map[string]Caller{
		"another run":     censusCaller(t, "30000002"),
		"another attempt": func() Caller { c := censusCaller(t, "30000001"); c.RunAttempt = "2"; return c }(),
		"another grant":   func() Caller { c := censusCaller(t, "30000001"); c.Grant.Name = "runbook"; return c }(),
		"another repository": func() Caller {
			c := censusCaller(t, "30000001")
			c.RepositoryID = "2000002"
			return c
		}(),
	} {
		if _, err := ReadRequest(t.Context(), db, other, id, morning); !errors.Is(err, ErrRequestNotFound) {
			t.Errorf("%s: ReadRequest = %v, want ErrRequestNotFound", name, err)
		}
	}
	if _, err := ReadRequest(t.Context(), db, a, "00000000000000000000000000000000", morning); !errors.Is(err, ErrRequestNotFound) {
		t.Errorf("ReadRequest of an unknown id = %v, want ErrRequestNotFound", err)
	}
	if answer := read(t, db, a, id, morning); answer.State != StateProduce {
		t.Errorf("control: the registering identity's read = %+v, want produce", answer)
	}
}

func TestACensusPastItsDeadlineIsExpired(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b := censusCaller(t, "30000001"), censusCaller(t, "30000002")
	first := register(t, db, a, morning)
	second := register(t, db, b, morning)
	elected := read(t, db, a, first, morning)
	after := morning.Add(CensusWindow + time.Second)
	for caller, id := range map[*Caller]string{&a: first, &b: second} {
		if answer := read(t, db, *caller, id, after); answer.State != StateUnavailable || answer.Reason != ReasonExpired {
			t.Errorf("a read after the deadline = %+v, want unavailable expired", answer)
		}
	}
	if _, err := PublishReceipt(t.Context(), db, a, elected.CensusID, first, receiptBytes(t, exampleReceipt(elected.CensusID, first, second)), after); !errors.Is(err, ErrCensusExpired) {
		t.Errorf("PublishReceipt after the deadline = %v, want ErrCensusExpired", err)
	}
}

func TestPublishReceiptAnswersEachCaseInOrder(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b := censusCaller(t, "30000001"), censusCaller(t, "30000002")
	first := register(t, db, a, morning)
	second := register(t, db, b, morning)
	elected := read(t, db, a, first, morning)
	receipt := exampleReceipt(elected.CensusID, first, second)
	body := receiptBytes(t, receipt)
	ctx, now := t.Context(), morning.Add(time.Minute)

	if _, err := PublishReceipt(ctx, db, a, "00000000000000000000000000000000", first, body, now); !errors.Is(err, ErrCensusNotFound) {
		t.Errorf("an unknown census: %v, want ErrCensusNotFound", err)
	}
	if _, err := PublishReceipt(ctx, db, b, elected.CensusID, second, body, now); !errors.Is(err, ErrNotProducer) {
		t.Errorf("a member that is not the producer: %v, want ErrNotProducer", err)
	}
	if _, err := PublishReceipt(ctx, db, b, elected.CensusID, first, body, now); !errors.Is(err, ErrNotProducer) {
		t.Errorf("another identity naming the producer's request: %v, want ErrNotProducer", err)
	}
	broken := exampleReceipt(elected.CensusID, first)
	var refusal *ReceiptError
	if _, err := PublishReceipt(ctx, db, a, elected.CensusID, first, receiptBytes(t, broken), now); !errors.As(err, &refusal) {
		t.Errorf("a receipt without a member: %v, want a *ReceiptError", err)
	}
	created, err := PublishReceipt(ctx, db, a, elected.CensusID, first, body, now)
	if err != nil || !created {
		t.Fatalf("the first publication = %v, %v, want created", created, err)
	}
	var reordered map[string]any
	if err := json.Unmarshal(body, &reordered); err != nil {
		t.Fatal(err)
	}
	replay, err := json.MarshalIndent(reordered, "", "   ")
	if err != nil {
		t.Fatal(err)
	}
	if created, err := PublishReceipt(ctx, db, a, elected.CensusID, first, replay, now.Add(time.Second)); err != nil || created {
		t.Errorf("an identical replay = %v, %v, want accepted and not created", created, err)
	}
	receipt["finished_at"] = "2026-12-30T10:00:04Z"
	if _, err := PublishReceipt(ctx, db, a, elected.CensusID, first, receiptBytes(t, receipt), now.Add(2*time.Second)); !errors.Is(err, ErrReceiptConflict) {
		t.Errorf("a different body: %v, want ErrReceiptConflict", err)
	}
	if _, err := PublishReceipt(ctx, db, a, elected.CensusID, first, body, morning.Add(time.Hour)); err != nil {
		t.Errorf("an identical replay after the deadline = %v, want accepted", err)
	}
}

func TestRegisterRefusesAScopeOutsideTheGrantsCensusList(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	caller := censusCaller(t, "30000001")
	for name, scope := range map[string]Scope{
		"another workflow":   {Repository: exampleRepo, Workflow: ".github/workflows/runbook.yaml", Branch: "main", Event: "workflow_dispatch"},
		"another repository": {Repository: "example-org/other-repo", Workflow: ".github/workflows/envoy.yaml", Branch: "main", Event: "workflow_dispatch"},
	} {
		if _, err := Register(t.Context(), db, caller, "0123456789abcdef0123456789abcdef", CensusRequest{Version: 1, Scope: scope}, morning); !errors.Is(err, ErrScopeRefused) {
			t.Errorf("%s: Register = %v, want ErrScopeRefused", name, err)
		}
	}
	if n := countRows(t, db, "hosted_ci_census_requests"); n != 0 {
		t.Errorf("refused registrations stored %d rows", n)
	}
}

// The job draws its census request's id, so the same call again must count once: it records nothing
// more and answers the same request. The id names no request of another scope or of another identity,
// and an id of another form is refused.
func TestRegisterUnderTheSameIDCountsOnce(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a := censusCaller(t, "30000001")
	id := register(t, db, a, morning)
	if created, err := Register(t.Context(), db, a, id, censusRequest(), morning.Add(time.Second)); err != nil || created {
		t.Errorf("the same registration again = %v, %v, want accepted and not recorded", created, err)
	}
	if n := countRows(t, db, "hosted_ci_census_requests"); n != 1 {
		t.Errorf("two registrations under one id stored %d rows, want 1", n)
	}
	other := censusRequest()
	other.Scope.Workflow = ".github/workflows/runbook.yaml"
	var refusal *InputError
	if _, err := Register(t.Context(), db, a, id, censusRequest(), morning); err != nil {
		t.Errorf("control: the same scope again = %v, want accepted", err)
	}
	a.Grant.Census = append(a.Grant.Census, CensusScope{Repository: exampleRepo, Workflow: other.Scope.Workflow})
	if _, err := Register(t.Context(), db, a, id, other, morning); !errors.As(err, &refusal) {
		t.Errorf("the id again for another scope = %v, want an *InputError", err)
	}
	if _, err := Register(t.Context(), db, censusCaller(t, "30000002"), id, censusRequest(), morning); !errors.Is(err, ErrRequestNotFound) {
		t.Errorf("another identity under the id = %v, want ErrRequestNotFound", err)
	}
	for _, malformed := range []string{"", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef", "0123456789abcdef0123456789abcdeg"} {
		if _, err := Register(t.Context(), db, a, malformed, censusRequest(), morning); !errors.As(err, &refusal) {
			t.Errorf("the id %q = %v, want an *InputError", malformed, err)
		}
	}
	if n := countRows(t, db, "hosted_ci_census_requests"); n != 1 {
		t.Errorf("the refused registrations left %d rows, want the first one alone", n)
	}
}

// Put opens a request and answers its state, the same call again answers it again, and with the
// receipt the producer publishes it once: a request bound to no census, another member, or another
// identity publishes nothing, and the same receipt again is accepted and not recorded.
func TestPutOpensReadsAndClosesACensus(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	a, b := censusCaller(t, "30000001"), censusCaller(t, "30000002")
	first, second := "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	ctx := t.Context()
	if _, _, err := Put(ctx, db, b, second, CensusRequest{Version: 1, Scope: exampleScope, Receipt: json.RawMessage(`{}`)}, morning); !errors.Is(err, ErrRequestNotFound) {
		t.Errorf("a receipt under an id no request holds = %v, want ErrRequestNotFound", err)
	}
	var refusal *InputError
	if _, _, err := Put(ctx, db, b, "0123456789ABCDEF0123456789ABCDEF", CensusRequest{Version: 1, Scope: exampleScope, Receipt: json.RawMessage(`{}`)}, morning); !errors.As(err, &refusal) {
		t.Errorf("a receipt under an id of another form = %v, want an *InputError", err)
	}
	uncounted := CensusRequest{Version: 1, Scope: exampleScope, Receipt: json.RawMessage(`{}`)}
	uncounted.Scope.Workflow = ".github/workflows/runbook.yaml"
	if _, _, err := Put(ctx, db, b, second, uncounted, morning); !errors.Is(err, ErrScopeRefused) {
		t.Errorf("a receipt of a scope the grant does not count = %v, want ErrScopeRefused", err)
	}
	if created, err := Register(ctx, db, b, second, censusRequest(), morning); err != nil || !created {
		t.Fatalf("Register = %v, %v", created, err)
	}
	if _, _, err := Put(ctx, db, b, second, CensusRequest{Version: 1, Scope: exampleScope, Receipt: json.RawMessage(`{}`)}, morning); !errors.Is(err, ErrNotProducer) {
		t.Errorf("a receipt of a request bound to no census = %v, want ErrNotProducer", err)
	}
	opened, created, err := Put(ctx, db, a, first, censusRequest(), morning.Add(time.Second))
	if err != nil || !created || opened.State != StateProduce || !slices.Equal(slices.Sorted(slices.Values(opened.RequestIDs)), []string{first, second}) {
		t.Fatalf("the first open = %+v, %v, %v, want produce of both requests, recorded", opened, created, err)
	}
	if again, created, err := Put(ctx, db, a, first, censusRequest(), morning.Add(2*time.Second)); err != nil || created || again.State != StateProduce || again.CensusID != opened.CensusID {
		t.Errorf("the same open again = %+v, %v, %v, want produce of the same census, not recorded", again, created, err)
	}
	body := receiptBytes(t, exampleReceipt(opened.CensusID, opened.RequestIDs...))
	closing := CensusRequest{Version: 1, Scope: exampleScope, Receipt: body}
	if _, _, err := Put(ctx, db, b, second, closing, morning.Add(3*time.Second)); !errors.Is(err, ErrNotProducer) {
		t.Errorf("the follower's receipt = %v, want ErrNotProducer", err)
	}
	if _, _, err := Put(ctx, db, b, first, closing, morning.Add(3*time.Second)); !errors.Is(err, ErrRequestNotFound) {
		t.Errorf("another identity under the producer's id = %v, want ErrRequestNotFound", err)
	}
	for _, publish := range []struct {
		name    string
		created bool
	}{{"the first receipt", true}, {"the same receipt again", false}} {
		closed, created, err := Put(ctx, db, a, first, closing, morning.Add(4*time.Second))
		if err != nil || created != publish.created || closed.State != StateComplete || closed.CensusID != opened.CensusID || len(closed.Receipt) == 0 {
			t.Errorf("%s = %+v, %v, %v, want complete, recorded %t", publish.name, closed, created, err, publish.created)
		}
	}
	if follower, created, err := Put(ctx, db, b, second, censusRequest(), morning.Add(5*time.Second)); err != nil || created || follower.State != StateComplete {
		t.Errorf("the follower's open after the receipt = %+v, %v, %v, want complete, not recorded", follower, created, err)
	}
	null := CensusRequest{Version: 1, Scope: exampleScope, Receipt: json.RawMessage(" null ")}
	if follower, created, err := Put(ctx, db, b, second, null, morning.Add(6*time.Second)); err != nil || created || follower.State != StateComplete {
		t.Errorf("the follower's open with a null receipt = %+v, %v, %v, want an open: complete, not recorded", follower, created, err)
	}
}

func TestCensusRequestCheckRefusesEachMalformedRequest(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*CensusRequest){
		"version 2":             func(r *CensusRequest) { r.Version = 2 },
		"another branch":        func(r *CensusRequest) { r.Scope.Branch = "release" },
		"another event":         func(r *CensusRequest) { r.Scope.Event = "push" },
		"no repository":         func(r *CensusRequest) { r.Scope.Repository = "" },
		"a workflow not a file": func(r *CensusRequest) { r.Scope.Workflow = "envoy" },
	} {
		request := censusRequest()
		change(&request)
		var refusal *InputError
		if err := request.Check(); !errors.As(err, &refusal) {
			t.Errorf("%s: Check = %v, want an *InputError", name, err)
		}
	}
	if err := censusRequest().Check(); err != nil {
		t.Errorf("control: Check = %v", err)
	}
}
