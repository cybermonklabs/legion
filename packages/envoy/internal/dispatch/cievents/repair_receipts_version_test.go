package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type versionRig struct {
	t                   *testing.T
	pool                *store.Pool
	js                  natsgo.JetStreamContext
	copyEpoch           int64
	receiptSeq          uint64
	published           uint64
	step                *RepairStep
	graphQL, rest       atomic.Int32
	checkRuns           atomic.Int32
	graphQLAt, restList func(context string) string
	refuse              func(http.ResponseWriter) bool
}

func newVersionRig(t *testing.T) *versionRig {
	t.Helper()
	ctx := t.Context()
	rig := &versionRig{t: t, pool: storetest.Open(t).Pool}
	_, url := testnats.Start(t)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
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
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,6,now(),now())`, envoybustest.DispatchCICopiesPosition, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,6,6,now(),now(),'ready')`, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	app := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","statuses":"read","metadata":"read"}}`)
		case r.Method+" "+r.URL.Path == "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","statuses":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method+" "+r.URL.Path == "POST /graphql":
			rig.graphQL.Add(1)
			if rig.refuse != nil && rig.refuse(w) {
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the GraphQL query: %v", err)
			}
			_, _ = w.Write(statusesAnswerOf(askedStatuses(t, body), func(of askedStatus) (any, string) {
				var one struct {
					Data struct {
						Repository struct {
							Object struct{ Status struct{ Context any } }
						}
					}
				}
				if err := json.Unmarshal([]byte(rig.graphQLAt(of.context)), &one); err != nil {
					t.Errorf("decode the fake's status of %s: %v", of.context, err)
				}
				return one.Data.Repository.Object.Status.Context, ""
			}))
		case r.Method+" "+r.URL.Path == "GET /rate_limit":
			reset := time.Now().Add(time.Hour).Unix()
			fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":1,"remaining":12499,"reset":%d}}}`, reset, reset)
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/commits/"+readerSHA+"/statuses":
			rig.rest.Add(1)
			if rig.restList == nil {
				t.Error("the status repair unexpectedly read the REST status list")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, rig.restList(""))
		case strings.HasPrefix(r.Method+" "+r.URL.Path, "GET /repos/octo-org/octo-repo/check-runs/"):
			rig.checkRuns.Add(1)
			id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/octo-org/octo-repo/check-runs/"))
			if err != nil {
				t.Errorf("read of the check run %s: %v", r.URL.Path, err)
			}
			fmt.Fprintf(w, `{"id":%d,"head_sha":%q,"status":"completed"}`, id, headSHA(id))
		default:
			t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, githubapp.WithRateCounter(githubrate.NewCounter()), githubapp.WithLimits(ratelimit.New(rig.pool)))
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, DefaultWaits, nil, metrics.New())
	rig.step.ReadPace = time.Millisecond
	return rig
}

func (rig *versionRig) clockAt(at time.Time) {
	rig.step.Now = func() time.Time { return at }
	rig.step.Publisher.Now = rig.step.Now
}

func (rig *versionRig) newPass() *repairPass { return newRepairPass(time.Now(), time.Minute) }

func (rig *versionRig) read(ctx context.Context, debt receiptDebt) (bool, error) {
	rig.t.Helper()
	p := rig.newPass()
	r := rig.step.installationOf(ctx, p, "octo-org")
	rig.step.settle(p, r, 1)
	return rig.step.readExpiredReceipt(ctx, r, debt, false)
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
	rig.t.Helper()
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":%q,`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`, readerSHA, context, cievidence.CopiesStream, rawSeq, rig.copyEpoch)
	if version {
		payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, created.UTC().Format(time.RFC3339), id)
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
	page, err := rig.step.receiptPage(rig.t.Context(), "octo-org", rig.copyEpoch, 1, 6, lossPosition{}, 100, gitHubLimits{})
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

func (rig *versionRig) loseCopies() {
	rig.t.Helper()
	activatedLongAgo(rig.t, rig.pool)
	ctx, client := rig.t.Context(), rig.step.Publisher.Bus
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
		rig.t.Fatal(err)
	}
	if _, err := rig.js.Publish(cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.status.failure", []byte("receipt")); err != nil {
		rig.t.Fatal(err)
	}
	fetched, err := client.FetchCIFrom(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, 1, 5*time.Second)
	if err != nil || len(fetched) != 1 {
		rig.t.Fatalf("fetch the receipt: %d messages, %v", len(fetched), err)
	}
	if err := fetched[0].Ack(); err != nil {
		rig.t.Fatal(err)
	}
	receipts := testwait.Until(rig.t, "the receipt durable's floor at the receipt", func() (envoybustest.CIConsumerState, bool) {
		state, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		return state, err == nil && state.AckFloorStreamSeq == 1
	})
	stream, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,
		consumer_created,ledger_from,ledger_checked_epoch,ledger_checked_consumer_created,ledger_checked_seq)
		values ($1,0,$2,1,now(),now(),$3,0,$2,$3,1)`, cievidence.ReceiptsDurable, stream.Epoch, receipts.Created); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *versionRig) pass(at time.Time) {
	rig.t.Helper()
	rig.recoverAt(at)
	rig.intake()
}

func (rig *versionRig) recoverAt(at time.Time) {
	rig.t.Helper()
	rig.clockAt(at)
	if err := rig.step.recoverLoss(rig.t.Context(), rig.newPass()); err != nil {
		rig.t.Fatalf("the loss pass at %s: %v", at, err)
	}
}

func (rig *versionRig) wantReads(when string, want int32) {
	rig.t.Helper()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != want || rest != 0 {
		rig.t.Fatalf("%s the repair has sent %d GraphQL and %d REST reads, want %d and 0", when, graphQL, rest, want)
	}
}

func (rig *versionRig) wantOpen(when, delivery string) {
	rig.t.Helper()
	if r := rig.row(delivery); r.answered >= r.raw || r.claimed != 0 || r.checked {
		rig.t.Fatalf("%s the receipt of %s holds %+v, want it unanswered, unclaimed and open to the scan", when, delivery, r)
	}
}

func (rig *versionRig) wantSettled(when string, deliveries ...string) {
	rig.t.Helper()
	for _, delivery := range deliveries {
		if r := rig.row(delivery); r.answered < r.raw {
			rig.t.Fatalf("%s the receipt of %s is unanswered: %+v", when, delivery, r)
		}
	}
}

func (rig *versionRig) wantStatus(when, context, state string, id int64) {
	rig.t.Helper()
	head := readHead(rig.t, rig.pool, testRepo, readerSHA)
	held := statusesOf(head, context)
	if gap, ok := head.Touched(context); ok || len(held) != 1 || held[0].State != cievidence.StatusState(state) || held[0].ID != id {
		rig.t.Fatalf("%s %s reads gap %+v (%t) and statuses %+v, want %s with id %d and no gap", when, context, gap, ok, held, state, id)
	}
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

// A loss repair asks GraphQL for the named context once. sameSecondWait after the receipt's second,
// an answer from that second settles it without naming an id and replaces the held status, whose id
// it lacks. An older answer leaves the receipt open at any age, and the sent read keeps its claim
// across later passes. A context absent from the first REST page still settles on a later GraphQL
// status with one request.
// Mutants: a REST list read before GraphQL (ci/z costs two requests; fails); releasing the claim
// after an older answer (ci/y costs more than one request; fails); an answer of the receipt's second
// settling nothing, or settling it and leaving the held success (ci/x; fails).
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
	rig.clockAt(tie.Add(sameSecondWait))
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
			if _, err := rig.read(ctx, debt); err != nil {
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
		rig.wantSettled("after the read", "tie-x")
		rig.wantStatus("after the read", "ci/x", "failure", 0)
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

// A receipt whose copy the copy stream still retains past the loss range costs no GitHub read: the
// copy intake applies that copy, and only a copy proved gone leaves the receipt to the repair. The
// listener read the copy tail at 5 and receipted delivery late-6 at sequence 6, another listener's
// copy took 6, the loss range was captured through 6, then an unrelated delivery's copy was stored
// at 7 and late-6's copy at 8. While copy 8 is retained the repair reads nothing and claims nothing;
// once copy 8 is gone, the retained copy 7 of another delivery does not hold the receipt back, and
// the repair reads its status once.
// Mutants: no retained-copy check (the repair reads ci/late while copy 8 is retained; fails); the
// check matching any retained copy of the object's kind (copy 7 holds the receipt back; fails).
func TestARetainedCopyPastTheLossRangeCostsNoGitHubRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	created := stamp(60)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(61)) }
	rig.receipt("late-6", "ci/late", 6, created, 701, true)
	// The copy stream denies deleting one message, so late-6's copy is the only one under its
	// subject, and a purge of that subject removes it alone; the unrelated copy 7 is a status copy
	// of the same repository under another conclusion, inside the same retained-copy check.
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
	storeCopy("unrelated-7", "success", 7)
	storeCopy("late-6", "failure", 8)
	debt := rig.debt("late-6").receiptDebt

	if _, err := rig.read(ctx, debt); err != nil {
		t.Fatalf("read the receipt of late-6 while its copy is retained: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 0 {
		t.Fatalf("the repair sent %d GraphQL and %d REST reads for late-6 while the stream retains its copy 8; want none", graphQL, rest)
	}
	if r := rig.row("late-6"); r.claimed != 0 {
		t.Fatalf("the receipt of late-6 was claimed (%+v) while the stream retains its copy 8; want it left to the copy intake", r)
	}

	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{
		Subject: cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.status.failure"}); err != nil {
		t.Fatalf("purge copy 8: %v", err)
	}
	if _, err := rig.read(ctx, debt); err != nil {
		t.Fatalf("read the receipt of late-6 once its copy is gone: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("once copy 8 is gone the repair sent %d GraphQL and %d REST reads for late-6; want one GraphQL read, whatever copy 7 of another delivery holds", graphQL, rest)
	}
	if r := rig.row("late-6"); r.answered < r.raw {
		t.Fatalf("the receipt of late-6 stays unanswered (%+v) after the read of its lost copy's status", r)
	}
}

// A context read claims each receipt of the context that is due within its copy boundary. One of them
// can stay unanswered, but it cannot trigger a second read.
// Mutant: the claim takes the row of the read's own status alone (the newer receipt can be read; fails).
func TestAStatusContextClaimPreventsAnotherReadWithinItsBoundary(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	older, newer, readAt := rig.debt("older"), rig.debt("newer"), stamp(20).Add(sameSecondWait)
	claimed, err := rig.step.claimExpiredReceipt(ctx, older.receiptDebt, 6, readAt, false)
	if err != nil || !claimed {
		t.Fatalf("claim the older status's receipt: %t, %v", claimed, err)
	}
	if r := rig.row("newer"); r.answered >= r.raw {
		t.Fatalf("the claim of status 301's receipt also answered status 302's receipt: %+v", r)
	}
	if claimed, err := rig.step.claimExpiredReceipt(ctx, newer.receiptDebt, 6, readAt, false); err != nil || claimed {
		t.Fatalf("claim another read of ci/z through the same boundary: %t, %v; want false, nil", claimed, err)
	}
}

// The one context answer settles each receipt it proves within the read's copy boundary.
// A receipt from the answer's own second, where the read began less than sameSecondWait after it, of
// another context, or beyond that boundary stays open.
func TestOneStatusContextAnswerSettlesTheVersionsItProves(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(30)) }
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	rig.receipt("tie", "ci/z", 6, stamp(30), 303, true)
	rig.receipt("other-context", "ci/w", 6, stamp(20), 304, true)
	rig.receipt("after-boundary", "ci/z", 7, stamp(20), 305, true)
	rig.clockAt(stamp(30).Add(sameSecondWait - time.Second))

	if _, err := rig.read(t.Context(), rig.debt("older").receiptDebt); err != nil {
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
	if !stale.claimed || !unchanged.claimed || !claimed.claimed {
		t.Fatalf("control: the page reads the receipts of late-ci/s (%t), late-ci/t (%t) and late-ci/u (%t) as open though their siblings' claims cover them",
			stale.claimed, unchanged.claimed, claimed.claimed)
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
	if _, err := rig.read(ctx, rig.debt("lost-101").receiptDebt); err != nil {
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

// A request refused by the pass's budget is never sent and gives back the claim of each receipt that
// it took. A later pass with budget for one request reads the named context and settles them.
// Mutants: a refused request keeps its claim (the later pass skips the receipt; fails); it gives back
// the claim of the read's own receipt alone (the other one stays claimed; fails).
func TestAStatusRepairGivesBackAClaimWhenTheBudgetRefusesTheRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(70)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(71)) }
	rig.receipt("budget", "ci/b", 5, second, 601, true)
	rig.receipt("budget-other", "ci/b", 6, second.Add(-time.Second), 600, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}
	debt := rig.debt("budget").receiptDebt
	for pass := 1; pass <= 3; pass++ {
		sent, err := rig.read(githubreads.WithBudget(ctx, 0), debt)
		if sent || !errors.Is(err, githubreads.ErrBudgetSpent) {
			t.Fatalf("budget refused pass %d: sent %t, error %v; want false and the budget error", pass, sent, err)
		}
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 0 {
			t.Fatalf("after pass %d the repair sent %d GraphQL reads and %d REST status list reads, want none", pass, graphQL, rest)
		}
		for _, delivery := range []string{"budget", "budget-other"} {
			rig.wantOpen(fmt.Sprintf("after pass %d", pass), delivery)
		}
	}
	if _, err := rig.read(githubreads.WithBudget(ctx, 1), debt); err != nil {
		t.Fatalf("read the receipt with budget left: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the pass with budget sent %d GraphQL reads and %d REST status list reads, want one GraphQL read", graphQL, rest)
	}
	rig.wantSettled("after GraphQL named a later status of ci/b", "budget", "budget-other")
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
	if claimed, err := rig.step.claimExpiredReceipt(ctx, rig.debt("own-claim").receiptDebt, 6, time.Now(), false); err != nil || !claimed {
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
	if err := rig.step.recoverLoss(ctx, rig.newPass()); err != nil {
		t.Fatalf("run a loss pass after the roll forward: %v", err)
	}
	if r := rig.row("own-claim"); r.claimed != 6 {
		t.Errorf("the loss pass took back the claim this release made on status 702's receipt (%+v)", r)
	}
	if r := rig.row("earlier-unversioned"); r.claimed != 6 || r.answered != 6 {
		t.Errorf("the loss pass changed the settled unversioned sibling (%+v)", r)
	}
	if _, err := rig.read(ctx, rig.debt("earlier-claim").receiptDebt); err != nil {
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

// Success 101 came and failure 102 of the same second is lost. No loss pass reads the context before
// sameSecondWait has passed since that second, and none claims the receipt. The first pass after it
// sends one GraphQL read, whose answer without an id settles the receipt and replaces the held
// success, and no later pass reads again. A delivery of either status that comes after the answer
// replaces nothing, and the settlement holds for the delivery in every incarnation of the copy stream.
// Mutants: the receipt due at once (a read at two minutes; fails); the wait left out of the answer's
// order (the success stays; fails); a delivery of that second ordered by its id (the success comes
// back; fails).
func TestALostStatusIsReadOnceAnAnswerCanSettleItsSecond(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	second := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", second) }
	success := testStatus{readerSHA, "ci/x", "success", 101, second, botA}
	applyEach(t, rig.pool, success.delivery(t, 4))
	rig.receipt("lost-102", "ci/x", 5, second, 102, true)
	rig.loseCopies()
	for _, age := range []time.Duration{2 * time.Minute, sameSecondWait - time.Second} {
		rig.pass(second.Add(age))
		rig.wantReads(age.String()+" after the second", 0)
		rig.wantOpen(age.String()+" after the second", "lost-102")
	}
	for i := range 4 {
		rig.pass(second.Add(sameSecondWait + time.Duration(i)*5*time.Minute))
		rig.wantReads("after the wait", 1)
		rig.wantSettled("after the wait", "lost-102")
		rig.wantStatus("after the wait", "ci/x", "failure", 0)
	}
	applyEach(t, rig.pool, success.delivery(t, 8))
	rig.wantStatus("after success 101 came again", "ci/x", "failure", 0)
	applyEach(t, rig.pool, testStatus{readerSHA, "ci/x", "failure", 102, second, botA}.delivery(t, 9))
	rig.wantStatus("after failure 102 came", "ci/x", "failure", 0)
	rig.copyEpoch += 7
	rig.receipt("lost-102", "ci/x", 5, second, 102, true)
	rig.wantStatus("after the delivery's receipt into another copy stream", "ci/x", "failure", 0)
}

// Two statuses of one second are lost, and the later one came by two deliveries whose receipts were
// stored a second apart; another receipt of it comes after the answer. One read settles all four, and
// each settlement that it records names the status of its own receipt, which the answer does not.
// Mutants: the settlement asks for the read's own receipt alone (the other one stays unanswered;
// fails); the settlement recorded without the receipt's id (fails).
func TestOneReadSettlesEachReceiptOfASecond(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	second := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", second) }
	rig.receipt("lost-101", "ci/x", 4, second, 101, true)
	rig.receipt("lost-102", "ci/x", 5, second, 102, true)
	rig.receipt("lost-102-redelivered", "ci/x", 6, second, 102, true)
	if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set received_at = $1::timestamptz
		+ case delivery_guid when 'lost-102-redelivered' then interval '1 second' else interval '0' end`, second); err != nil {
		t.Fatal(err)
	}
	rig.loseCopies()
	rig.pass(second.Add(sameSecondWait))
	rig.wantSettled("after the read", "lost-101", "lost-102", "lost-102-redelivered")
	rig.receipt("lost-102-again", "ci/x", 6, second, 102, true)
	rig.pass(second.Add(sameSecondWait + 5*time.Minute))
	rig.wantReads("after both passes", 1)
	rig.wantStatus("after both passes", "ci/x", "failure", 0)
	var settled string
	if err := rig.pool.QueryRow(t.Context(), `select string_agg(delivery_guid || ' ' || coalesce(status_id, 0), ', ' order by delivery_guid)
		from ci_receipt_settlements where status_created_at = $1`, second).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	if want := "lost-101 101, lost-102 102, lost-102-redelivered 102"; settled != want {
		t.Errorf("the settlements name the statuses %q, want %q", settled, want)
	}
}

// The read of one lost status names a later second of the context. It settles the earlier receipt and
// claims nothing for a receipt of that later second, whose own read follows sameSecondWait after it.
// Until then the stored answer is not final for its second: a delivery that names an id replaces it.
// Mutants: the claim covering the receipt that is not due (it is never read; fails); the age counted
// from the receipt that was read (the later second counts as settled, and its delivery replaces
// nothing; fails).
func TestAnAnswerIsFinalForTheSecondItNamesAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		delivered bool
	}{{"its delivery comes", true}, {"its delivery is lost", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newVersionRig(t)
			earlier, later := stamp(50), stamp(50).Add(25*time.Minute)
			rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", later) }
			rig.receipt("lost-101", "ci/x", 4, earlier, 101, true)
			rig.receipt("lost-202", "ci/x", 5, later, 202, true)
			rig.loseCopies()
			rig.pass(earlier.Add(sameSecondWait))
			rig.wantReads("after the first read", 1)
			rig.wantSettled("after the first read", "lost-101")
			rig.wantOpen("after the first read", "lost-202")
			if row.delivered {
				if _, err := rig.pool.Exec(t.Context(), `delete from ci_receipt_debts where delivery_guid = 'lost-202'`); err != nil {
					t.Fatal(err)
				}
				applyEach(t, rig.pool, testStatus{readerSHA, "ci/x", "success", 202, later, botA}.delivery(t, 8))
				rig.wantStatus("after the delivery of the later second", "ci/x", "success", 202)
				return
			}
			rig.pass(later.Add(sameSecondWait - time.Second))
			rig.wantReads("before the later second is settled", 1)
			rig.pass(later.Add(sameSecondWait))
			rig.pass(later.Add(sameSecondWait + 5*time.Minute))
			rig.wantReads("after the later second is settled", 2)
			rig.wantSettled("after the later second is settled", "lost-202")
			rig.wantStatus("after the later second is settled", "ci/x", "failure", 0)
		})
	}
}

// A pending status is lost, and the record holds the context's success of ten minutes later. An
// answer of the context names that later second, so the receipt is due at once and one read settles
// it. A receipt of another context with no later status held waits.
// Mutant: every status receipt waits (no read; fails).
func TestAReceiptBeforeALaterHeldStatusIsDueAtOnce(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	pending, success := stamp(50), stamp(50).Add(10*time.Minute)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", success) }
	applyEach(t, rig.pool, testStatus{readerSHA, "ci/x", "success", 102, success, botA}.delivery(t, 4))
	rig.receipt("lost-101", "ci/x", 5, pending, 101, true)
	rig.receipt("lost-other", "ci/y", 6, pending, 103, true)
	rig.loseCopies()
	for i := range 2 {
		rig.pass(success.Add(time.Duration(i+1) * time.Minute))
	}
	rig.wantReads("while the record holds the later status", 1)
	rig.wantSettled("after the read", "lost-101")
	rig.wantStatus("after the read", "ci/x", "success", 102)
	rig.wantOpen("with no later status held", "lost-other")
}

// A status receipt that is not due yet is the first row of its range, with 90 check runs behind it,
// each of another commit. The passes read the check runs as fast as without it, and the range stays
// open and begins before it. The first pass after it is due reads it, when the range holds no other row.
// Mutants: the scan stopping at a receipt that is not due (no check run is read; fails); such a
// receipt marked as scanned, or the range's place past it (it is never read; fails).
func TestAReceiptThatIsNotDueHoldsNothingBehindIt(t *testing.T) {
	t.Parallel()
	const behind = 90
	rig := newVersionRig(t)
	rig.step.ReadsPerPass = 2 * behind
	second := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", second) }
	rig.receipt("lost-102", "ci/x", 4, second, 102, true)
	if _, err := rig.pool.Exec(t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
		select $1, 1, lpad(to_hex(167772160 + n), 40, '0'), 'check_run', n, '', 0, 'run-' || n, $2, 5, $3, $4 from generate_series(1, $5::int) n`,
		testRepo, rig.copyEpoch, cievidence.CopiesStream, second, behind); err != nil {
		t.Fatal(err)
	}
	rig.loseCopies()
	for i := range 2 {
		rig.recoverAt(second.Add(time.Duration(i+1) * time.Minute))
		rig.finish()
		if got := rig.checkRuns.Load(); got != behind {
			t.Fatalf("after pass %d the repair has read %d check runs, want %d", i+1, got, behind)
		}
		rig.wantReads("before the receipt is due", 0)
		rig.wantOpen("before it is due", "lost-102")
	}
	rig.pass(second.Add(sameSecondWait))
	rig.wantReads("in the first pass after the receipt is due", 1)
	rig.wantSettled("in the first pass after the receipt is due", "lost-102")
	if got := rig.checkRuns.Load(); got != behind {
		t.Fatalf("the repair has read %d check runs, want each of %d once", got, behind)
	}
}

// A status receipt of an earlier listener names no created_at. It is due sameSecondWait after it was
// stored, and its one read settles it. That read leaves to reads of their own a second such receipt,
// which was stored ten minutes after the first, and a third, which is stored after the read.
// Mutants: such a receipt never due (no read; fails); due at once (a read before the wait; fails); one
// read claiming both (the younger one is settled before its time; fails); two such receipts taken for
// one status (the younger one is marked as scanned and never read; fails), also where the second is
// stored (the third takes over the claim and is never read; fails).
func TestAStatusReceiptWithoutACreationTimeCountsFromItsStoring(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	stored := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(40)) }
	rig.receipt("unversioned", "ci/x", 5, time.Time{}, 0, false)
	rig.receipt("younger", "ci/x", 6, time.Time{}, 0, false)
	storedAt := func(delivery string, at time.Time) {
		t.Helper()
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set received_at = $2 where delivery_guid = $1`, delivery, at); err != nil {
			t.Fatal(err)
		}
	}
	storedAt("unversioned", stored)
	storedAt("younger", stored.Add(10*time.Minute))
	rig.loseCopies()
	rig.pass(stored.Add(sameSecondWait - time.Second))
	rig.wantReads("before the wait is over", 0)
	rig.recoverAt(stored.Add(sameSecondWait))
	rig.receipt("after-the-read", "ci/x", 6, time.Time{}, 0, false)
	storedAt("after-the-read", stored.Add(20*time.Minute))
	rig.intake()
	rig.pass(stored.Add(sameSecondWait + 5*time.Minute))
	rig.wantReads("after the wait", 1)
	rig.wantSettled("after the wait", "unversioned")
	rig.wantOpen("before the younger one's wait is over", "younger")
	rig.wantOpen("before its wait is over", "after-the-read")
	rig.pass(stored.Add(10*time.Minute + sameSecondWait))
	rig.wantReads("after the younger one's wait", 2)
	rig.wantSettled("after the younger one's wait", "younger")
	rig.pass(stored.Add(20*time.Minute + sameSecondWait))
	rig.wantReads("after the last one's wait", 3)
	rig.wantSettled("after the last one's wait", "after-the-read")
}

// A Dispatch of an earlier release claims all receipts of a context together, and none names a status.
// Such a receipt that is stored after that claim, for a copy that the claim's read reaches, takes the
// claim over: the loss scan passes a receipt that the claim holds, so only that read's answer can
// settle it.
// Mutant: the claim of an earlier release left alone (the receipt holds no claim; fails).
func TestAReceiptWithoutACreationTimeTakesOverTheClaimOfAnEarlierRelease(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.receipt("claimed", "ci/x", 5, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set claimed_through = 6`); err != nil {
		t.Fatal(err)
	}
	rig.receipt("stored-later", "ci/x", 6, time.Time{}, 0, false)
	if r := rig.row("stored-later"); r.claimed != 6 {
		t.Fatalf("the receipt that is stored after the claim holds %+v, want the claim through 6", r)
	}
}
