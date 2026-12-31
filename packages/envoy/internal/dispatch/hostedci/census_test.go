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
	id, err := Register(t.Context(), db, caller, censusRequest(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 32 {
		t.Fatalf("the request id %q is not 128 random bits in hex", id)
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
		if _, err := Register(t.Context(), db, caller, CensusRequest{Version: 1, Scope: scope}, morning); !errors.Is(err, ErrScopeRefused) {
			t.Errorf("%s: Register = %v, want ErrScopeRefused", name, err)
		}
	}
	if n := countRows(t, db, "hosted_ci_census_requests"); n != 0 {
		t.Errorf("refused registrations stored %d rows", n)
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
