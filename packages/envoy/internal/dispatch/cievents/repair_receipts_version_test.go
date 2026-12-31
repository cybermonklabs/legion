package cievents

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

type versionRig struct {
	t                   *testing.T
	pool                *store.Pool
	js                  natsgo.JetStreamContext
	copyEpoch           int64
	receiptEpoch        int64
	receiptSeq          uint64
	published           uint64
	step                *RepairStep
	app                 *readerRig
	auth                lossAuthority
	relays              map[string]*testnats.UnansweredRelay
	graphQL, rest       atomic.Int32
	githubRequests      atomic.Int32
	graphQLAt, restList func(context string) string
}

func newVersionRig(t *testing.T) *versionRig {
	t.Helper()
	return newVersionRigAs(t, false)
}

func newVersionRigAs(t *testing.T, dispatchGrant bool) *versionRig {
	t.Helper()
	return newVersionRigCounting(t, dispatchGrant)
}

func newVersionRigCounting(t *testing.T, dispatchGrant bool, counted ...string) *versionRig {
	t.Helper()
	ctx := t.Context()
	rig := &versionRig{t: t, pool: storetest.Open(t).Pool, relays: map[string]*testnats.UnansweredRelay{}}
	var uri, seed string
	var admin *natsgo.Conn
	if dispatchGrant {
		var public string
		seed, public = testnats.User(t)
		grant := natsgrant.FamilyDeny(natsgrant.Dispatch("version-rig-dispatch", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}})
		uri = server.URL()
		admin = testnats.Connect(t, server.AdminURL)
		t.Cleanup(admin.Close)
	} else {
		_, uri = testnats.Start(t)
	}
	if len(counted) != 0 && !dispatchGrant {
		t.Fatal("a counting rig needs the admin user, so that the rig's own requests pass no relay")
	}
	through := uri
	for _, subject := range counted {
		relay := testnats.StartUnansweredRelayOn(t, through, subject)
		rig.relays[subject], through = relay, relay.URL()
	}
	client := envoybustest.TestClient(t, through, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly(seed)))...)
	if admin == nil {
		admin = client.Connection()
	}
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := envoybustest.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 6; seq++ {
		if ack, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status.success", []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	info, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	rig.copyEpoch = info.Epoch
	receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	rig.receiptEpoch = receipts.Epoch
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,6,now(),now())`, envoybustest.DispatchCICopiesPosition, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	if err := rig.pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values ($1,1,6,6,now(),now(),'ready',6,now(),now(),$2,'ready')
		returning id, earliest_at, request_earliest_at`, rig.copyEpoch, rig.receiptEpoch).
		Scan(&rig.auth.id, &rig.auth.earliest, &rig.auth.requestEarliest); err != nil {
		t.Fatal(err)
	}
	rig.app = newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		rig.githubRequests.Add(1)
		switch {
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"statuses":"read","metadata":"read"}}`)
		case r.Method+" "+r.URL.Path == "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"statuses":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method+" "+r.URL.Path == "POST /graphql":
			rig.graphQL.Add(1)
			var query struct {
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Errorf("decode the GraphQL query: %v", err)
			}
			fmt.Fprint(w, rig.graphQLAt(fmt.Sprint(query.Variables["context"])))
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/commits/"+readerSHA+"/statuses":
			rig.rest.Add(1)
			if rig.restList == nil {
				t.Error("the status repair unexpectedly read the REST status list")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, rig.restList(""))
		default:
			t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: client, GitHub: rig.app.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	return rig
}

func (rig *versionRig) copies() bus.NotificationStreamState {
	rig.t.Helper()
	info, err := rig.step.Publisher.Bus.CIStreamInfo(rig.t.Context(), cievidence.CopiesStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	return info
}

func statusContextAt(context, state string, created time.Time) string {
	return fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":%q,`+
		`"description":null,"targetUrl":null,"createdAt":%q}}}}}}`, context, strings.ToUpper(state), created.UTC().Format(time.RFC3339))
}

func restStatus(id int64, context, state string, created time.Time) map[string]any {
	return map[string]any{"id": id, "context": context, "state": state, "created_at": created.UTC().Format(time.RFC3339),
		"description": nil, "target_url": nil}
}

func (rig *versionRig) receipt(delivery, context string, rawSeq uint64, created time.Time, id int64, version bool) {
	rig.storeReceipt(delivery, context, rawSeq, created, id, version, true)
}

func (rig *versionRig) storeReceipt(delivery, context string, rawSeq uint64, created time.Time, id int64, version, accepted bool) {
	rig.t.Helper()
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":%q,`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`, readerSHA, context, cievidence.CopiesStream, rawSeq, rig.copyEpoch)
	if version {
		payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, created.UTC().Format(time.RFC3339), id)
	}
	if accepted {
		payload += `,"copy_accepted":true`
	}
	rig.receiptSeq++
	raw := envelopeRaw(rig.t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload + "}",
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, rig.copyEpoch+1, rig.receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	if r := applyCommitted(rig.t, rig.pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
		rig.t.Fatalf("apply the receipt of %s: %+v", delivery, r)
	}
}

func (rig *versionRig) debt(delivery string) lossReceipt {
	rig.t.Helper()
	page, err := rig.step.receiptPage(rig.t.Context(), rig.copyEpoch, 1, 8, lossPosition{}, 100)
	if err != nil {
		rig.t.Fatal(err)
	}
	for _, r := range page {
		if r.delivery == delivery {
			return r
		}
	}
	rig.t.Fatalf("the loss scan holds no receipt of %s", delivery)
	return lossReceipt{}
}

type versionRow struct {
	raw, claimed, answered int64
	checked                bool
}

func (rig *versionRig) row(delivery string) versionRow {
	rig.t.Helper()
	var r versionRow
	if err := rig.pool.QueryRow(rig.t.Context(), `select raw_seq, claimed_through, answered_through, recovery_checked
		from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&r.raw, &r.claimed, &r.answered, &r.checked); err != nil {
		rig.t.Fatalf("read the receipt row of %s: %v", delivery, err)
	}
	return r
}

func (rig *versionRig) drain() []Raw {
	rig.t.Helper()
	var raws []Raw
	for {
		answer, err := rig.js.GetMsg(testnatsstream.NotificationsStream, rig.published+1)
		if err != nil {
			return raws
		}
		rig.published++
		var envelope contracts.Envelope
		if err := json.Unmarshal(answer.Data, &envelope); err != nil {
			rig.t.Fatal(err)
		}
		raw := envelopeRaw(rig.t, envelope, rig.copyEpoch+100, rig.published)
		raw.Stream = testnatsstream.NotificationsStream
		raws = append(raws, raw)
	}
}

func (rig *versionRig) finish() {
	rig.t.Helper()
	ctx := rig.t.Context()
	for _, raw := range rig.drain() {
		decoded, err := Decode(raw)
		if err != nil {
			rig.t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			return finishReceipt(ctx, tx, decoded, []Applied{{Repo: testRepo, SHA: readerSHA}})
		}); err != nil {
			rig.t.Fatal(err)
		}
	}
}

func (rig *versionRig) intake() {
	rig.t.Helper()
	for _, raw := range rig.drain() {
		if r := applyCommitted(rig.t, rig.pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
			rig.t.Fatalf("apply the repair's answer: %+v", r)
		}
	}
}

// A loss repair asks GraphQL for the named context once. An answer from the receipt's own second
// lacks the numeric status ID needed to settle it. An older answer also leaves the receipt open.
// Both sent reads keep their claims across later passes. A context absent from the first REST page
// still settles on a later GraphQL status with one request.
// Mutants: a REST list read before GraphQL (ci/z costs two requests; fails); releasing the claim
// after an older answer (ci/y costs more than one request; fails); settling a same-second receipt
// on an ID-less answer (ci/x reads as covered before the backfill; fails).
func TestTheLossRepairReadsEachStatusContextOnce(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	tie := stamp(50)
	rig.graphQLAt = func(context string) string {
		if context == "ci/y" {
			return statusContextAt(context, "success", stamp(49))
		}
		return statusContextAt(context, "failure", tie)
	}
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{
			restStatus(102, "ci/x", "failure", tie), restStatus(101, "ci/x", "success", tie),
			restStatus(201, "ci/y", "success", tie),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	activatedLongAgo(t, rig.pool)
	insertPullRequest(t, rig.pool, 1, readerSHA, "open")
	held := testStatus{readerSHA, "ci/x", "success", 101, tie, botA}
	applyEach(t, rig.pool, held.delivery(t, 4))
	insertLaneGap(t, rig.pool, stamp(51))
	if gap, ok := readHead(t, rig.pool, testRepo, readerSHA).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Fatalf("control: ci/x before repair reads gap %+v (%t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	rig.step.Publisher.Now = func() time.Time { return stamp(52) }
	rig.receipt("tie-x", "ci/x", 5, tie, 102, true)
	rig.receipt("tie-y", "ci/y", 6, tie, 202, true)
	rig.receipt("off-page-z", "ci/z", 6, stamp(40), 301, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}

	read := func(t *testing.T, delivery string, passes int) {
		t.Helper()
		debt := rig.debt(delivery).receiptDebt
		for pass := 1; pass <= passes; pass++ {
			if _, err := rig.step.readExpiredReceipt(ctx, debt, false, rig.auth, rig.copies()); err != nil {
				t.Fatalf("pass %d of the repair of %s: %v", pass, delivery, err)
			}
			rig.intake()
		}
	}
	t.Run("same second", func(t *testing.T) {
		read(t, "tie-x", 4)
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
			t.Errorf("ci/x sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("tie-x"); r.answered >= r.raw || r.claimed < r.raw {
			t.Errorf("ci/x holds %+v, want a claimed and unanswered receipt of status 102", r)
		}
		if gap, ok := readHead(t, rig.pool, testRepo, readerSHA).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
			t.Errorf("ci/x reads gap %+v (%t), want %s", gap, ok, GapStatusBeforeLaneGap)
		}
	})

	t.Run("older answer", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "tie-y", 4)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL+rest != 1 {
			t.Errorf("ci/y sent %d GraphQL and %d REST reads across four passes, want one read total", graphQL, rest)
		}
		if r := rig.row("tie-y"); r.answered >= r.raw || r.claimed < r.raw {
			t.Errorf("ci/y holds %+v, want a claimed and unanswered receipt of status 202", r)
		}
	})

	t.Run("off-page context", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "off-page-z", 1)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL != 1 || rest != 0 {
			t.Errorf("ci/z sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("off-page-z"); r.answered < r.raw {
			t.Errorf("GraphQL naming a later status of ci/z left the receipt of status 301 unanswered: %+v", r)
		}
	})
}

// A receipt whose copy is still retained waits for the committed copy position, under Dispatch's
// own NATS grant, with no GitHub request and no STREAM.INFO or CONSUMER.INFO of the copy stream.
// Mutants: a STREAM.INFO or CONSUMER.INFO per receipt; no wait; the wait taken from each pass's
// snapshot; a read of the retained copies.
func TestARetainedCopyPastTheLossRangeCostsNoGitHubRead(t *testing.T) {
	t.Parallel()
	streamInfo := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
	floorRead := "$JS.API.CONSUMER.INFO." + cievidence.CopiesStream + "." + envoybustest.DispatchCIDurable
	rig := newVersionRigCounting(t, true, streamInfo, floorRead)
	ctx := t.Context()
	created := stamp(60)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(61)) }
	rig.storeReceipt("late-6", "ci/late", 6, created, 701, true, false)
	storeCopy := func(delivery, conclusion string, want uint64) {
		t.Helper()
		data, err := json.Marshal(contracts.Envelope{Source: "github", SourceEventID: delivery, Payload: "{}",
			Topic: contracts.GithubCICopySubject("octo-org", "octo-repo", "status", conclusion), DedupeKey: contracts.GithubCICopyDedupeKey(delivery)})
		if err != nil {
			t.Fatal(err)
		}
		if ack, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status."+conclusion, data); err != nil || ack.Sequence != want {
			t.Fatalf("store the copy of %s at %d: %v, %v", delivery, want, ack, err)
		}
	}
	storeCopy("late-6", "failure", 7)
	rig.receipt("late-6", "ci/late", 7, created, 701, true)
	storeCopy("late-6", "failure", 8)
	rig.receipt("late-6", "ci/late", 8, created, 701, true)
	storeCopy("unrelated-9", "success", 9)
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
		t.Fatalf("purge the prefix through the first accepted copy: %v", err)
	}
	var authority lossAuthority
	if err := rig.pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values ($1,7,7,9,now(),now(),'ready',9,now(),now(),$2,'ready')
		returning id, earliest_at, request_earliest_at`, rig.copyEpoch, rig.receiptEpoch).
		Scan(&authority.id, &authority.earliest, &authority.requestEarliest); err != nil {
		t.Fatal(err)
	}
	waitOf := func() int64 {
		t.Helper()
		var wait int64
		if err := rig.pool.QueryRow(ctx, `select copy_wait_through from ci_receipt_debts where delivery_guid = 'late-6'`).Scan(&wait); err != nil {
			t.Fatal(err)
		}
		return wait
	}
	pass := func(what string) (infos, floors int) {
		t.Helper()
		copies := rig.copies()
		infosBefore, floorsBefore := rig.relays[streamInfo].Sent(), rig.relays[floorRead].Sent()
		if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("late-6").receiptDebt, false, authority, copies); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		infos, floors = rig.relays[streamInfo].Sent()-infosBefore, rig.relays[floorRead].Sent()-floorsBefore
		rig.finish()
		return infos, floors
	}

	if infos, floors := pass("read the receipt of late-6 while its copy 8 waits"); infos != 0 || floors != 0 {
		t.Fatalf("the wait for late-6's copy sent %d STREAM.INFO and %d CONSUMER.INFO requests of the copy stream; want none, as main", infos, floors)
	}
	if requests := rig.githubRequests.Load(); requests != 0 {
		t.Fatalf("the repair sent %d GitHub requests for late-6 while the intake has not committed its copy 8; want none", requests)
	}
	if r := rig.row("late-6"); r.claimed != 0 {
		t.Fatalf("the receipt of late-6 was claimed (%+v) while its copy 8 waits; want it left to the copy intake", r)
	}
	if wait := waitOf(); wait != 9 {
		t.Fatalf("the receipt of late-6 keeps the copy wait %d; want 9, the copy stream's last sequence at the first pass", wait)
	}

	storeCopy("later-10", "success", 10)
	if _, err := rig.pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 9 where durable = $1 and stream_epoch = $2`,
		envoybustest.DispatchCICopiesPosition, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	if infos, floors := pass("read the receipt of late-6 once the committed position reaches its copy wait"); infos != 1 || floors != 0 {
		t.Fatalf("the read of late-6 sent %d STREAM.INFO and %d CONSUMER.INFO requests of the copy stream; want the read's own STREAM.INFO alone, as main", infos, floors)
	}
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("once the position reached 9 the repair sent %d GraphQL and %d REST reads for late-6; want one GraphQL read while copy 10 still waits", graphQL, rest)
	}
	if r := rig.row("late-6"); r.answered < r.raw {
		t.Fatalf("the receipt of late-6 stays unanswered (%+v) after the read of its lost copy's status", r)
	}
}

func TestAFailedCopyPublishCostsNoGitHubReadAfterAnUnrelatedLoss(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(61)) }
	rig.storeReceipt("publish-failed", "ci/retry", 6, stamp(60), 701, true, false)
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
		t.Fatal(err)
	}
	page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 1, 6, lossPosition{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	pass, err := rig.step.processLossReceipts(ctx, page, 1, make(map[lanerepair.Object]bool), 0, rig.auth, rig.copies())
	if err != nil || pass.started != 0 || rig.githubRequests.Load() != 0 {
		t.Fatalf("a never-stored delivery started %d repairs and made %d GitHub requests, want zero: %v", pass.started, rig.githubRequests.Load(), err)
	}
	if r := rig.row("publish-failed"); r.claimed != 0 {
		t.Errorf("the receipt for a never-stored copy was claimed: %+v", r)
	}
}

func TestAnUnacceptedReceiptCannotStarveAnotherDeliveryOfItsContext(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(61)) }
	rig.storeReceipt("publish-failed", "ci/retry", 5, stamp(50), 700, true, false)
	rig.receipt("publish-accepted", "ci/retry", 6, stamp(60), 701, true)
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
		t.Fatal(err)
	}
	page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 1, 6, lossPosition{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.step.processLossReceipts(ctx, page, 1, make(map[lanerepair.Object]bool), 0, rig.auth, rig.copies()); err != nil {
		t.Fatal(err)
	}
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the accepted delivery cost %d GraphQL and %d REST requests, want one GraphQL request", graphQL, rest)
	}
}

// A context read claims its receipt through the copy boundary. Another receipt of the same
// context within that boundary can stay unanswered, but it cannot trigger a second read.
// Mutant: the claim guard checks for a prior claim by status ID (the newer receipt can be read; fails).
func TestAStatusContextClaimPreventsAnotherReadWithinItsBoundary(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	older := rig.debt("older")
	claimed, err := rig.step.claimExpiredReceipt(ctx, older.receiptDebt, 6, false, rig.auth)
	if err != nil || !claimed {
		t.Fatalf("claim the older status's receipt: %t, %v", claimed, err)
	}
	if r := rig.row("newer"); r.answered >= r.raw {
		t.Fatalf("the claim of status 301's receipt also answered status 302's receipt: %+v", r)
	}
	newer := rig.debt("newer")
	if claimed, err := rig.step.claimExpiredReceipt(ctx, newer.receiptDebt, 6, false, rig.auth); err != nil || claimed {
		t.Fatalf("claim another read of ci/z through the same boundary: %t, %v; want false, nil", claimed, err)
	}
	rig.receipt("after-boundary", "ci/z", 7, stamp(30), 303, true)
	page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 5, 7, lossPosition{}, lossReceiptScanLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || page[0].delivery != "newer" || !page[0].skippable ||
		page[1].delivery != "after-boundary" || page[1].skippable {
		t.Fatalf("scope through copy 7 returned %+v, want the blocked version at copy 6 and eligible debt at copy 7", page)
	}
}

func TestAStatusReceiptPastAPriorClaimIsTheOnlyReadInThePage(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("claimed-4", "ci/z", 4, stamp(10), 401, true)
	rig.receipt("inside-5", "ci/z", 5, stamp(20), 402, true)
	rig.receipt("outside-6", "ci/z", 6, stamp(30), 403, true)
	prior := laneRepairInsert(t, rig.pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values ($1,4,5,5,$2,$2,'ready',5,$2,$2,$3,'ready') returning id`, rig.copyEpoch, rig.auth.earliest, rig.receiptEpoch)
	if claimed, err := rig.step.claimExpiredReceipt(ctx, rig.debt("claimed-4").receiptDebt, 5, false,
		lossAuthority{id: prior, earliest: rig.auth.earliest, requestEarliest: rig.auth.requestEarliest}); err != nil || !claimed {
		t.Fatalf("record the first sent claim through copy 5: %t, %v", claimed, err)
	}
	if err := rig.js.PurgeStream(cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(40)) }
	page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 4, 6, lossPosition{}, 2)
	if err != nil || len(page) != 2 || page[0].delivery != "inside-5" || page[1].delivery != "outside-6" {
		t.Fatalf("the page is %+v (%v); want the blocked and eligible receipts in order", page, err)
	}
	if _, err := rig.step.processLossReceipts(githubreads.WithBudget(ctx, CIRepairReadsPerPass), page, 1,
		make(map[lanerepair.Object]bool), 0, rig.auth, rig.copies()); err != nil {
		t.Fatal(err)
	}
	if graphQL, total := rig.graphQL.Load(), len(rig.app.requests()); graphQL != 1 || total != 3 {
		t.Errorf("one eligible status receipt sent %d GraphQL and %d total HTTP requests; want 1 GraphQL and 3 total", graphQL, total)
	}
	if inside, outside := rig.row("inside-5"), rig.row("outside-6"); inside.claimed != 0 || outside.claimed != 6 {
		t.Errorf("receipts after the scan: inside %+v, outside %+v; want only the later receipt claimed", inside, outside)
	}
}

// The one context answer settles each receipt it proves within the read's copy boundary.
// A receipt from the answer's own second, another context, or beyond that boundary stays open.
func TestOneStatusContextAnswerSettlesTheVersionsItProves(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(30)) }
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	rig.receipt("tie", "ci/z", 6, stamp(30), 303, true)
	rig.receipt("other-context", "ci/w", 6, stamp(20), 304, true)
	rig.receipt("after-boundary", "ci/z", 7, stamp(20), 305, true)

	if _, err := rig.step.readExpiredReceipt(t.Context(), rig.debt("older").receiptDebt, false, rig.auth, rig.copies()); err != nil {
		t.Fatalf("read ci/z: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Errorf("the repair sent %d GraphQL and %d REST reads for ci/z, want one GraphQL read", graphQL, rest)
	}
	for _, delivery := range []string{"older", "newer"} {
		if r := rig.row(delivery); r.answered < r.raw {
			t.Errorf("one answer proving %s left its receipt unanswered: %+v", delivery, r)
		}
	}
	for _, delivery := range []string{"tie", "other-context", "after-boundary"} {
		if r := rig.row(delivery); r.answered >= r.raw {
			t.Errorf("the answer settled %s without evidence: %+v", delivery, r)
		}
	}
}

// A Dispatch of the release before this one settles a dedicated receipt on any answer that holds
// its object, whatever status the answer shows. A receipt row that names a status version moves its
// answer only in a transaction of this release, so after a roll back past it the older repair
// leaves such a row unanswered, while it still settles a row that names none.
// Mutant: the guard on the receipt rows dropped (the older release's settle answers the versioned
// row; fails).
func TestAnEarlierReleasesSettleLeavesAVersionedReceiptUnanswered(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("versioned", "ci/v", 5, stamp(30), 401, true)
	rig.receipt("unversioned", "ci/u", 5, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid in ('versioned', 'unversioned')`); err != nil {
		t.Fatal(err)
	}
	for _, statusContext := range []string{"ci/v", "ci/u"} {
		if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
			where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
				and ((raw_stream = $9 and $10) or
					(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
						where durable = $13 and worker = 0 and stream_epoch = $7)))`,
			testRepo, readerSHA, contracts.GithubStatusKind, 0, statusContext, 0, rig.copyEpoch, 6,
			testnatsstream.NotificationsStream, false, cievidence.CopiesStream, true, envoybustest.DispatchCICopiesPosition); err != nil {
			t.Fatalf("run the earlier release's settle of %s: %v", statusContext, err)
		}
	}
	if r := rig.row("unversioned"); r.answered != 6 {
		t.Fatalf("control: the earlier release's settle left the receipt that names no status version at %+v, want answered through 6", r)
	}
	if r := rig.row("versioned"); r.answered != 0 {
		t.Fatalf("the earlier release's settle answered the receipt of status 401 through %d; want it unanswered", r.answered)
	}
}

// A receipt that names the status version where the delivery's row named none opens the row's
// debt again: it gives back a claim and an answer an earlier read took, opens the row to the loss
// scan again though the scan had passed it, and keeps the lowest copy sequence any receipt named.
// Mutants: the scan's mark kept (the row stays out of the loss scan; fails); the lower bound of the
// receipt that names the version dropped while the row was claimed (the row keeps copy 6; fails).
func TestALearnedStatusVersionOpensTheDebtToTheLossScanAgain(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("learned", "ci/w", 6, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6, recovery_checked = true where delivery_guid = 'learned'`); err != nil {
		t.Fatal(err)
	}
	rig.receipt("learned", "ci/w", 4, stamp(40), 501, true)
	if r := rig.row("learned"); r.raw != 4 || r.claimed != 0 || r.checked {
		t.Fatalf("after a receipt naming status 501 and copy 4 the row holds copy %d, claim %d, scanned %t; want copy 4, no claim, open to the scan", r.raw, r.claimed, r.checked)
	}
}

// A loss page reads a receipt row as skippable by the state it saw, as when a sibling receipt of
// the same object and status version holds a claim through the row's copy. A receipt that names the
// row's status version after that page opens the row's debt again, so the page's skip must not mark
// the row scanned: the row it judged has changed, and every later loss page would pass it. A repair
// that claims the row after the page changes it too.
// Mutants: the skip written by the delivery's key alone (the opened row is marked scanned; fails);
// the skip not conditioned on the version (late-ci/s marked scanned; fails); the skip not conditioned
// on the row's sequence, claim and answer (late-ci/u marked scanned; fails).
func TestAStaleSkipLeavesADebtAReceiptOpenedAfterThePage(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	for _, statusContext := range []string{"ci/s", "ci/t", "ci/u"} {
		rig.receipt("sibling-"+statusContext, statusContext, 5, time.Time{}, 0, false)
		rig.receipt("late-"+statusContext, statusContext, 5, time.Time{}, 0, false)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid like 'sibling-%'`); err != nil {
		t.Fatal(err)
	}
	stale, unchanged, claimed := rig.debt("late-ci/s"), rig.debt("late-ci/t"), rig.debt("late-ci/u")
	if !stale.skippable || !unchanged.skippable || !claimed.skippable {
		t.Fatalf("control: the page reads the receipts of late-ci/s (%t), late-ci/t (%t) and late-ci/u (%t) as open though their siblings' claims cover them",
			stale.skippable, unchanged.skippable, claimed.skippable)
	}
	rig.receipt("late-ci/s", "ci/s", 5, stamp(40), 601, true)
	if err := rig.step.skipLossReceipt(ctx, stale.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/s"); r.checked {
		t.Errorf("the page's skip marked the receipt of late-ci/s scanned after a receipt naming status 601 opened its debt again (%+v)", r)
	}
	// A repair claims late-ci/u after the page read it open: a skip marking it scanned would keep it
	// out of every later scan once that claim is given back.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid = 'late-ci/u'`); err != nil {
		t.Fatal(err)
	}
	if err := rig.step.skipLossReceipt(ctx, claimed.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/u"); r.checked {
		t.Errorf("the page's skip marked the receipt of late-ci/u scanned after a repair claimed it (%+v)", r)
	}
	if err := rig.step.skipLossReceipt(ctx, unchanged.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/t"); !r.checked {
		t.Errorf("control: the page's skip left the unchanged receipt of late-ci/t open to the scan (%+v)", r)
	}
}

// The record holds success 102 and a marker of the context's failure 103 of the same second.
// GraphQL names a status older than 102 but newer than the lost receipt 101, so its answer settles
// the receipt and keeps the marker. A later delivery of the failure clears the marker.
// Mutant: the marker cleared before the answer is ordered against the held status (the held
// success reads whole after the repair and after the older delivery; fails).
func TestAStatusOlderThanTheHeldOneLeavesTheContextsMarker(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "pending", stamp(49)) }
	rig.receipt("lost-101", "ci/n", 3, stamp(48), 101, true)
	atCopy := func(msg Message) Message {
		msg.StreamEpoch = rig.copyEpoch
		return msg
	}
	held := testStatus{readerSHA, "ci/n", "success", 102, second, nil}
	applyEach(t, rig.pool, atCopy(held.delivery(t, 4)), atCopy(statusMarker(t, readerSHA, "ci/n", 5)))
	marked := func() bool {
		t.Helper()
		head := readHead(t, rig.pool, testRepo, readerSHA)
		gap, ok := head.Touched("ci/n")
		return ok && gap.Reason == GapBodyOmitted && len(statusesOf(head, "ci/n")) == 0
	}
	if !marked() {
		t.Fatal("control: the marker of failure 103 does not withhold the held success")
	}
	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("lost-101").receiptDebt, false, rig.auth, rig.copies()); err != nil {
		t.Fatalf("read the receipt of status 101: %v", err)
	}
	rig.intake()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the repair sent %d GraphQL reads and %d REST status list reads, want one GraphQL read", graphQL, rest)
	}
	if r := rig.row("lost-101"); r.answered < r.raw {
		t.Fatalf("control: GraphQL naming a later status left receipt 101 unanswered (%+v)", r)
	}
	if !marked() {
		t.Error("an older answer of ci/n cleared the marker of a failure after the held success")
	}
	applyEach(t, rig.pool, atCopy(testStatus{readerSHA, "ci/n", "pending", 101, stamp(48), nil}.delivery(t, 7)))
	if !marked() {
		t.Errorf("a delivery of status 101, older than the held success 102, cleared the marker of the failure after it")
	}
	failure := testStatus{readerSHA, "ci/n", "failure", 103, second, nil}
	applyEach(t, rig.pool, atCopy(failure.delivery(t, 8)))
	head := readHead(t, rig.pool, testRepo, readerSHA)
	if marked() || !reflect.DeepEqual(statusesOf(head, "ci/n"), []cievidence.Status{failure.served()}) {
		t.Errorf("control: a delivery of the failure 103 left the marker (%t) and statuses %+v; want cleared and %+v",
			marked(), statusesOf(head, "ci/n"), failure.served())
	}
}

// A request refused by the pass's budget is never sent and gives its claim back. A later pass
// with budget for one request reads the named context and settles its receipt.
// Mutant: a refused request keeps its claim (the later pass skips the receipt; fails).
func TestAStatusRepairGivesBackAClaimWhenTheBudgetRefusesTheRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(70)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(71)) }
	rig.receipt("budget", "ci/b", 5, second, 601, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}
	debt := rig.debt("budget").receiptDebt
	for pass := 1; pass <= 3; pass++ {
		sent, err := rig.step.readExpiredReceipt(githubreads.WithBudget(ctx, 0), debt, false, rig.auth, rig.copies())
		if sent || !errors.Is(err, githubreads.ErrBudgetSpent) {
			t.Fatalf("budget refused pass %d: sent %t, error %v; want false and the budget error", pass, sent, err)
		}
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 0 {
			t.Fatalf("after pass %d the repair sent %d GraphQL reads and %d REST status list reads, want none", pass, graphQL, rest)
		}
		if r := rig.row("budget"); r.claimed != 0 || r.answered >= r.raw {
			t.Fatalf("after pass %d the receipt holds %+v; want no claim and no answer", pass, r)
		}
	}
	if _, err := rig.step.readExpiredReceipt(githubreads.WithBudget(ctx, 1), debt, false, rig.auth, rig.copies()); err != nil {
		t.Fatalf("read the receipt with budget left: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the pass with budget sent %d GraphQL reads and %d REST status list reads, want one GraphQL read", graphQL, rest)
	}
	if r := rig.row("budget"); r.answered < r.raw {
		t.Fatalf("GraphQL naming a later status of ci/b left the receipt of status 601 unanswered (%+v)", r)
	}
}

// A Dispatch of the release before this one claims a status receipt under its own rule, and its
// answer cannot settle a receipt that names a status version, so its claim would keep the receipt out
// of every later loss scan. After the roll forward the loss pass takes back each claim of a versioned
// receipt that this release did not make, and a read of this release answers the receipt. An older
// claim on an unversioned sibling stays without blocking that read. A version-aware claim stays too.
// Mutants: no claim taken back (the loss scan holds no receipt of status 701; fails); every claim
// taken back (the claim this release made on status 702's receipt is dropped; fails); any old claim
// blocks every version (the unversioned sibling blocks the read of status 701; fails).
func TestAnEarlierReleasesClaimOnAVersionedReceiptIsTakenBackAfterTheRollForward(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(81)) }
	rig.receipt("earlier-claim", "ci/e", 5, stamp(80), 701, true)
	rig.receipt("earlier-unversioned", "ci/e", 6, time.Time{}, 0, false)
	rig.receipt("own-claim", "ci/o", 5, stamp(80), 702, true)
	if claimed, err := rig.step.claimExpiredReceipt(ctx, rig.debt("own-claim").receiptDebt, 6, false, rig.auth); err != nil || !claimed {
		t.Fatalf("claim the receipt of status 702 under this release: %t, %v", claimed, err)
	}
	tag, err := rig.pool.Exec(ctx, `update ci_receipt_debts d set claimed_through = $9
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4
			and d.context = $5 and d.attempt = $6 and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and d.raw_stream = $14
			and exists (select 1 from ci_event_positions p where p.durable = $13 and p.worker = 0 and p.stream_epoch = $7)
			and ($11 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $7 and l.phase = 'ready'
				and $8 between l.first_seq and l.last_seq))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = $1
				and (prior.kind <> 'status' or prior.head_sha = $2) and prior.kind = $3 and prior.object_id = $4
				and prior.context = $5 and prior.attempt = $6 and prior.stream_epoch = $7
				and prior.raw_stream = $14
				and prior.claimed_through > 0 and prior.claimed_through >= $8)
			and not exists (select 1 from ci_event_parked p where p.delivery = $10 and p.kind = $3 and p.reason = 'no_handler')
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				($1, $2, $3, $4, $5, $6, $7)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq
				and u.raw_stream = $14
				and (not $11 or (u.receipt_seq = $12 and u.receipt_seq > u.raw_seq)))`,
		testRepo, readerSHA, contracts.GithubStatusKind, 0, "ci/e", 0, rig.copyEpoch, int64(5), int64(6), "earlier-claim", false,
		int64(0), envoybustest.DispatchCICopiesPosition, cievidence.CopiesStream)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("run the earlier release's claim of both ci/e receipts: %v, %v", tag, err)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`,
		testRepo, readerSHA, contracts.GithubStatusKind, 0, "ci/e", 0, rig.copyEpoch, 6,
		testnatsstream.NotificationsStream, false, cievidence.CopiesStream, true, envoybustest.DispatchCICopiesPosition); err != nil {
		t.Fatalf("run the earlier release's settle of status 701's receipt: %v", err)
	}
	if r := rig.row("earlier-claim"); r.claimed != 6 || r.answered != 0 {
		t.Fatalf("control: after the earlier release's claim and settle the receipt of status 701 holds %+v, want claimed through 6 and unanswered", r)
	}
	if r := rig.row("earlier-unversioned"); r.claimed != 6 || r.answered != 6 {
		t.Fatalf("control: the earlier release must claim and settle the unversioned sibling (%+v)", r)
	}
	if err := rig.step.recoverLoss(githubreads.WithBudget(ctx, rig.step.readsPerPass())); err != nil {
		t.Fatalf("run a loss pass after the roll forward: %v", err)
	}
	if r := rig.row("own-claim"); r.claimed != 6 {
		t.Errorf("the loss pass took back the claim this release made on status 702's receipt (%+v)", r)
	}
	if r := rig.row("earlier-unversioned"); r.claimed != 6 || r.answered != 6 {
		t.Errorf("the loss pass changed the settled unversioned sibling (%+v)", r)
	}
	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("earlier-claim").receiptDebt, false, rig.auth, rig.copies()); err != nil {
		t.Fatalf("read the receipt of status 701 after the roll forward: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the repair sent %d GraphQL reads and %d REST status list reads after the roll forward, want one GraphQL read", graphQL, rest)
	}
	if r := rig.row("earlier-claim"); r.answered < r.raw {
		t.Fatalf("after the roll forward the read of status 701's context left its receipt unanswered (%+v)", r)
	}
}

func TestAnAppliedStatusAnswerKeepsTheGreatestProvedVersion(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	rig := versionRig{t: t, pool: pool, copyEpoch: testEpoch}
	const name = "ci/proof"
	rig.receipt("legacy", name, 5, time.Time{}, 0, false)
	rig.receipt("versioned", name, 5, stamp(10), 101, true)
	held := testStatus{readerSHA, name, "success", 900, stamp(30), botA}
	applyEach(t, pool, held.delivery(t, 4))

	for i, tc := range []struct {
		name         string
		observedAt   int
		observedID   *int64
		context      string
		status       int
		boundary     uint64
		wantBoundary int64
		wantAt       *time.Time
		wantID       *int64
	}{
		{"request failed", 30, new(int64(100)), name, http.StatusBadGateway, 6, 0, nil, nil},
		{"context absent", 30, new(int64(100)), "ci/other", http.StatusOK, 6, 0, nil, nil},
		{"ID absent at held second", 30, nil, name, http.StatusOK, 6, 6, new(stamp(30)), nil},
		{"same second gains ID", 30, new(int64(202)), name, http.StatusOK, 7, 7, new(stamp(30)), new(int64(202))},
		{"boundary does not advance", 30, new(int64(250)), name, http.StatusOK, 7, 7, new(stamp(30)), new(int64(202))},
		{"older despite larger ID", 25, new(int64(999)), name, http.StatusOK, 8, 8, new(stamp(30)), new(int64(202))},
		{"lower ID at same second", 30, new(int64(201)), name, http.StatusOK, 9, 9, new(stamp(30)), new(int64(202))},
		{"late answer has no ID", 30, nil, name, http.StatusOK, 10, 10, new(stamp(30)), new(int64(202))},
		{"higher ID at same second", 30, new(int64(203)), name, http.StatusOK, 11, 11, new(stamp(30)), new(int64(203))},
		{"newer second without ID", 40, nil, name, http.StatusOK, 12, 12, new(stamp(40)), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := testStatus{readerSHA, tc.context, "failure", 0, stamp(tc.observedAt), nil}.rest()
			observed.ID = tc.observedID
			readAt := stamp(100 + i)
			raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
				Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: name, HeadSHA: readerSHA,
				Reason: contracts.RepairColdStart, Boundary: tc.boundary, BoundaryEpoch: rig.copyEpoch,
				ReadAt: readAt, BackfillStartedAt: readAt, Status: tc.status, Phase: contracts.RepairPhaseObject,
				Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{observed}),
			}), rig.copyEpoch+100, uint64(100+i))
			raw.Stream = testnatsstream.NotificationsStream
			if r := applyCommitted(t, pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
				t.Fatalf("apply the status answer: %+v", r)
			}
			for _, delivery := range []string{"versioned", "legacy"} {
				var boundary int64
				var createdAt *time.Time
				var id *int64
				if err := pool.QueryRow(ctx, `select answered_through, answered_status_created_at, answered_status_id
					from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&boundary, &createdAt, &id); err != nil {
					t.Fatalf("read the proof for %s: %v", delivery, err)
				}
				if boundary != tc.wantBoundary {
					t.Fatalf("%s answered through %d, want %d", delivery, boundary, tc.wantBoundary)
				}
				if !sameInstant(createdAt, tc.wantAt) || !reflect.DeepEqual(id, tc.wantID) {
					t.Errorf("%s proof = (%v, %v), want (%v, %v)", delivery, createdAt, id, tc.wantAt, tc.wantID)
				}
			}
		})
	}
}

// A status receipt whose claim is refused, because a versioned claim of its context already reaches
// it, must not take its context's place from a later lost status in the same pass.
// Mutant: the page skips only a claim of the same version (the later status stays unread).
func TestARefusedClaimLeavesALaterStatusOfItsContextToTheSamePass(t *testing.T) {
	for _, withTie := range []bool{false, true} {
		t.Run(fmt.Sprintf("a status of the same second before it %t", withTie), func(t *testing.T) {
			rig := newVersionRig(t)
			ctx := t.Context()
			rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(50)) }
			rig.receipt("first", "ci/x", 5, stamp(50), 101, true)
			if withTie {
				rig.receipt("tie", "ci/x", 6, stamp(50), 102, true)
			}
			if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("first").receiptDebt, false, rig.auth, rig.copies()); err != nil {
				t.Fatal(err)
			}
			rig.finish()
			if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status.failure", []byte("copy")); err != nil {
				t.Fatal(err)
			}
			rig.receipt("later", "ci/x", 7, stamp(55), 103, true)
			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
				t.Fatal(err)
			}
			copies := rig.copies()
			if copies.FirstSeq != 8 || copies.LastSeq != 7 {
				t.Fatalf("copy stream after the purge: first=%d last=%d, want 8 and 7", copies.FirstSeq, copies.LastSeq)
			}
			if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery
				set last_seq = $1, retained_through = $1, request_retained_through = $1 where id = $2`,
				int64(copies.LastSeq), rig.auth.id); err != nil {
				t.Fatal(err)
			}
			rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(56)) }
			for i := 1; i <= 4; i++ {
				page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 1, 7, lossPosition{}, 100)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.step.processLossReceipts(ctx, page, 10, make(map[lanerepair.Object]bool), 0, rig.auth, rig.copies()); err != nil {
					t.Fatal(err)
				}
				rig.finish()
			}
			if r := rig.row("later"); r.answered < r.raw || rig.graphQL.Load() != 2 {
				t.Errorf("after four passes the later status is %+v with %d reads in all; want it answered by the second read", r, rig.graphQL.Load())
			}
		})
	}
}

// A receipt that names a status version, stored at a new stream epoch, must open its delivery again
// when the delivery's answered row at the old epoch named no version.
// Mutant: any answered row at another epoch drops the receipt.
func TestAVersionLearntAfterAReplacementReopensTheDelivery(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		t.Run(fmt.Sprintf("the earlier receipt versioned %t", versioned), func(t *testing.T) {
			rig := newVersionRig(t)
			ctx := t.Context()
			rig.receipt("again", "ci/x", 5, stamp(50), 602, versioned)
			if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6, answered_through = 6 where delivery_guid = 'again' and not $1`, versioned); err != nil {
				t.Fatal(err)
			}
			first := rig.copyEpoch
			rig.copyEpoch += 1000
			rig.receipt("again", "ci/x", 1, stamp(50), 602, true)
			var rows int
			if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where delivery_guid = 'again' and stream_epoch > $1`, first).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Errorf("the redelivery's receipt at the new epoch has %d rows, want 1", rows)
			}
		})
	}
}
