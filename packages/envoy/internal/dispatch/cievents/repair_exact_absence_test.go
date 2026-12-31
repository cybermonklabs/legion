package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type exactCIReceipt struct {
	raw, receipt uint64
	id           int64
	guid         string
	owner        string
}

func (r exactCIReceipt) account() string {
	if r.owner == "" {
		return "octo-org"
	}
	return r.owner
}

var exactCIInstallations = map[string]int64{"octo-org": 1, "acme": 2}

type exactCIRepairRig struct {
	pool     *store.Pool
	step     *RepairStep
	js       natsgo.JetStreamContext
	fault    *envoybustest.UnreadableReads
	info     *envoybustest.StreamInfoReplies
	app      *readerRig
	logs     *logtest.Buffer
	epoch    int64
	tail     uint64
	objects  atomic.Int32
	status   atomic.Int32
	receipts []exactCIReceipt
	reset    time.Time
}

func newExactCIRepairRig(t *testing.T, receipts ...exactCIReceipt) *exactCIRepairRig {
	t.Helper()
	if len(receipts) == 0 {
		receipts = []exactCIReceipt{{raw: 4, receipt: 6, id: 91, guid: "exact-target"}}
	}
	pool := storetest.Open(t).Pool
	uri := testnats.URL(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{Replicas: 1})
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := envoybustest.StreamEpoch(stream.Created)
	var raws []Raw
	for _, receipt := range receipts {
		account := receipt.account()
		subject := "notifications.github." + account + ".octo-repo.ci.receipt"
		payload := fmt.Sprintf(`{"repository":{"full_name":"%s/octo-repo","id":%d},"head_sha":%q,"kind":"check_run","object_id":%d,"raw_sequence":%d}`,
			account, exactCIInstallations[account], headSHA(int(receipt.id)), receipt.id, receipt.raw)
		item := contracts.Envelope{Source: "envoy", SourceEventID: receipt.guid, Topic: subject, Payload: payload,
			DedupeKey: contracts.GitHubCIReceiptDedupeKey(receipt.guid)}
		raw := envelopeRaw(t, item, epoch, receipt.receipt)
		raw.Stream = testnatsstream.NotificationsStream
		raws = append(raws, raw)
	}
	last := uint64(9)
	for _, receipt := range receipts {
		last = max(last, receipt.raw, receipt.receipt)
	}
	for seq := uint64(1); seq <= last; seq++ {
		subject, data := "notifications.agent.ses_ci_exact", []byte("stored")
		for _, receipt := range receipts {
			if receipt.raw == seq {
				account := receipt.account()
				subject = contracts.GithubCICopySubject(account, "octo-repo", contracts.GithubCheckRun, "completed")
				data = []byte(fmt.Sprintf(`{"check_run":{"id":%d,"head_sha":%q,"status":"completed"},"repository":{"full_name":"%s/octo-repo","id":%d}}`,
					receipt.id, headSHA(int(receipt.id)), account, exactCIInstallations[account]))
			}
		}
		for _, raw := range raws {
			if raw.StreamSeq == seq {
				subject, data = raw.Subject, raw.Data
			}
		}
		if ack, err := js.Publish(subject, data); err != nil || ack.Sequence != seq {
			t.Fatalf("store sequence %d: %+v, %v", seq, ack, err)
		}
	}
	if err := js.DeleteMsg(testnatsstream.NotificationsStream, 2); err != nil {
		t.Fatal(err)
	}
	for _, result := range applyCommitted(t, pool, NewRegistry(), raws...) {
		if result.Refused != "" || result.Parked != "" || len(result.Applied) != 1 {
			t.Fatalf("apply exact receipt: %+v", result)
		}
	}
	if _, err := pool.Exec(testwait.Context(t), `insert into ci_event_positions
		(durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,1,now(),now())`, envoybustest.DispatchCIDurable, epoch); err != nil {
		t.Fatal(err)
	}
	info := envoybustest.StartStreamInfoReplies(t, uri)
	fault := envoybustest.StartUnreadableReads(t, info.URL())
	client := envoybustest.TestClient(t, fault.URL(), envoybustest.Answered(t)...)
	rig := &exactCIRepairRig{pool: pool, js: js, fault: fault, info: info,
		epoch: epoch, tail: last, logs: &logtest.Buffer{}, receipts: receipts,
		reset: time.Now().Add(time.Hour).Truncate(time.Second)}
	rig.app = newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		var installation int64
		for account, id := range exactCIInstallations {
			if strings.HasPrefix(r.URL.Path, "/repos/"+account+"/octo-repo/") || r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", id) {
				installation = id
			}
		}
		_, id, object := strings.Cut(r.URL.Path, "/octo-repo/check-runs/")
		switch {
		case installation != 0 && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/octo-repo/installation"):
			fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`, installation)
		case installation != 0 && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents_%d","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
				installation, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case installation != 0 && r.Method == http.MethodGet && object:
			rig.objects.Add(1)
			if status := rig.status.Load(); status != 0 {
				w.WriteHeader(int(status))
				fmt.Fprint(w, `{"message":"object read refused"}`)
				return
			}
			number, _ := strconv.Atoi(id)
			fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, id, headSHA(number))
		default:
			t.Errorf("unexpected exact recovery request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, githubapp.WithRateCounter(githubrate.NewCounter()))
	rig.step = NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: rig.app.client, Readers: Readers(), RawStream: testnatsstream.NotificationsStream},
		DefaultWaits, slog.New(slog.NewJSONHandler(rig.logs, nil)), metrics.New())
	return rig
}

func (r *exactCIRepairRig) newPass(t *testing.T) *repairPass {
	t.Helper()
	for account, id := range exactCIInstallations {
		if _, err := r.app.client.RateBucket(id, githubrate.Core, githubrate.Bucket{Used: 1, Limit: 15000, Reset: r.reset}); err != nil {
			t.Fatalf("seed %s's window: %v", account, err)
		}
	}
	return newRepairPass(time.Now(), time.Minute)
}

func (r *exactCIRepairRig) pass(t *testing.T) error {
	t.Helper()
	return r.step.recoverLoss(testwait.Context(t), r.newPass(t))
}

func requireUnresolvedCISequence(t *testing.T, seq uint64, err error) {
	t.Helper()
	if err != nil {
		prefix := fmt.Sprintf("sequence %d remains unresolved:", seq)
		if _, cause, found := strings.Cut(err.Error(), prefix); found {
			cause, _, _ = strings.Cut(cause, "\n")
			if strings.TrimSpace(cause) != "" {
				return
			}
		}
	}
	t.Errorf("unresolved sequence %d has no error naming it and its cause: %v", seq, err)
}

func (r *exactCIRepairRig) requireUntouchedDebt(t *testing.T) {
	t.Helper()
	var claimed, answered, checked int
	if err := r.pool.QueryRow(testwait.Context(t), `select count(*) filter (where claimed_through <> 0),
		count(*) filter (where answered_through <> 0), count(*) filter (where recovery_checked) from ci_receipt_debts`).
		Scan(&claimed, &answered, &checked); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 || answered != 0 || checked != 0 {
		t.Errorf("unproven debts changed: claimed=%d answered=%d recovery_checked=%d", claimed, answered, checked)
	}
	var through, after, receipt int64
	var guid string
	if err := r.pool.QueryRow(testwait.Context(t), `select coalesce(max(through_seq),0), coalesce(max(after_raw),0),
		coalesce(max(after_receipt),0), coalesce(max(after_guid),'') from ci_loss_interior_scan where stream_epoch=$1`, r.epoch).
		Scan(&through, &after, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if through != 0 || after != 0 || receipt != 0 || guid != "" {
		t.Errorf("unproven cursor advanced: through=%d after=%d/%d/%q", through, after, receipt, guid)
	}
}

func (r *exactCIRepairRig) applyRepairAnswers(t *testing.T, want int) {
	t.Helper()
	stream, err := r.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	var answers []Raw
	for seq := r.tail + 1; seq <= stream.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatal(err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if _, err := contracts.DecodeCIRepair([]byte(envelope.Payload)); err != nil {
			t.Fatalf("read published repair answer: %v", err)
		}
		raw := envelopeRaw(t, envelope, r.epoch, seq)
		raw.Stream = testnatsstream.NotificationsStream
		answers = append(answers, raw)
	}
	if len(answers) == 0 {
		t.Fatal("proven removal published no repair answer")
	}
	for _, result := range applyCommitted(t, r.pool, NewRegistry(CheckRunHandler()), answers...) {
		if result.Refused != "" || result.Parked != "" {
			t.Errorf("apply repair answer: %+v", result)
		}
	}
	var answered int
	if err := r.pool.QueryRow(testwait.Context(t), `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	if answered != want {
		t.Errorf("repair answers settled %d debts, want %d", answered, want)
	}
}

func TestCIUnreadableTargetWithUnrelatedHoleDoesNotStartRepair(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	err := rig.pass(t)
	requireUnresolvedCISequence(t, 4, err)
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("unproven copy started GitHub requests: %+v", requests)
	}
	rig.requireUntouchedDebt(t)
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("unreadable pass used %d detailed snapshots, want one", got)
	}
	rig.fault.Heal()
	before := len(rig.fault.Reads())
	if err := rig.pass(t); err != nil {
		t.Errorf("healed copy: %v", err)
	}
	if got := len(rig.fault.Reads()) - before; got != 1 {
		t.Errorf("healed copy made %d exact retries, want one", got)
	}
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("readable copy started GitHub requests: %+v", requests)
	}
	rig.requireUntouchedDebt(t)
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("healed positive GET requested another detailed snapshot: total=%d", got)
	}
}

func TestCIFinalMetadataControlsDebtAndCursor(t *testing.T) {
	t.Parallel()
	for _, row := range envoybustest.ExactAbsenceCases() {
		if row.PresenceOnly {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			rig := newExactCIRepairRig(t)
			rig.fault.Fail(envoybustest.SequenceRead, "", -1)
			rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed {
					return data, nil
				}
				return row.Rewrite(data)
			})
			err := rig.pass(t)
			if row.Absent {
				if err != nil || rig.objects.Load() != 1 {
					t.Errorf("proven removal: object reads=%d, err=%v; want one repair", rig.objects.Load(), err)
				}
				var claimed, answered int
				if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) filter (where claimed_through >= raw_seq),
					count(*) filter (where answered_through >= raw_seq) from ci_receipt_debts`).Scan(&claimed, &answered); err != nil {
					t.Fatal(err)
				}
				if claimed != 1 || answered != 0 {
					t.Errorf("published but unapplied answer: claimed=%d answered=%d, want 1/0", claimed, answered)
				}
				rig.applyRepairAnswers(t, 1)
			} else {
				if err == nil {
					t.Error("unproven metadata returned no unresolved error")
				}
				if requests := rig.app.requests(); len(requests) != 0 {
					t.Errorf("unproven metadata started GitHub requests: %+v", requests)
				}
				rig.requireUntouchedDebt(t)
				requireUnresolvedCISequence(t, 4, err)
				rig.fault.Heal()
				before := len(rig.fault.Reads())
				if err := rig.pass(t); err != nil {
					t.Errorf("healed retry: %v", err)
				}
				if got := len(rig.fault.Reads()) - before; got != 1 {
					t.Errorf("unresolved debt made %d healed retries, want one", got)
				}
			}
			if got := rig.info.Detailed(); got != 1 {
				t.Errorf("candidate pass used %d detailed snapshots, want one", got)
			}
		})
	}
}

func TestCIMultipleCandidatesUseOneFinalSnapshotAndDedupeObject(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t,
		exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "first-copy"},
		exactCIReceipt{raw: 5, receipt: 7, id: 91, guid: "same-object-copy"})
	for _, seq := range []uint64{4, 5} {
		if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, seq); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.pass(t); err != nil {
		t.Error(err)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("two proven copies of one object started %d object reads, want one", got)
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("multiple candidates used %d detailed snapshots, want one", got)
	}
	rig.applyRepairAnswers(t, 2)
	if err := rig.pass(t); err != nil {
		t.Error(err)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("answered debt retried the object: %d reads", got)
	}
}

func TestCIFinalSnapshotFollowsEverySelectedGET(t *testing.T) {
	t.Parallel()
	for _, restored := range []bool{false, true} {
		name := "delete_after_selected_gets"
		if restored {
			name = "restored_unreadable_after_older_deletion"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newExactCIRepairRig(t,
				exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "first-copy"},
				exactCIReceipt{raw: 5, receipt: 7, id: 92, guid: "second-copy"})
			rig.fault.Fail(envoybustest.SequenceRead, "", -1)
			var mu sync.Mutex
			var events []string
			rig.fault.Before(func(read envoybustest.StoredRead) {
				if read.Kind == envoybustest.SequenceRead {
					mu.Lock()
					events = append(events, fmt.Sprintf("get:%d", read.Seq))
					mu.Unlock()
				}
			})
			rig.info.Hooks(func(detailed bool) error {
				if !detailed {
					return nil
				}
				mu.Lock()
				events = append(events, "snapshot")
				mu.Unlock()
				if !restored {
					if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
						return err
					}
					return rig.js.DeleteMsg(testnatsstream.NotificationsStream, 5)
				}
				return nil
			}, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed || !restored {
					return data, nil
				}
				mu.Lock()
				late := slices.Contains(events, "get:5")
				mu.Unlock()
				if late {
					return data, nil
				}
				return (envoybustest.ExactAbsenceCase{Change: func(r map[string]any) {
					s := r["state"].(map[string]any)
					s["messages"], s["num_deleted"], s["deleted"] = 6, 3, []uint64{2, 4, 5}
				}}).Rewrite(data)
			})
			err := rig.pass(t)
			mu.Lock()
			got := slices.Clone(events)
			mu.Unlock()
			if !slices.Equal(got, []string{"get:4", "get:5", "snapshot"}) {
				t.Errorf("proof ordering = %v, want both selected GETs before final snapshot", got)
			}
			if restored {
				if err == nil || len(rig.app.requests()) != 0 {
					t.Errorf("restored unreadable targets: requests=%+v, err=%v; want unknown without GitHub", rig.app.requests(), err)
				}
				rig.requireUntouchedDebt(t)
			} else {
				if err != nil || rig.objects.Load() != 2 {
					t.Errorf("final snapshot after deletion: object reads=%d, err=%v; want two", rig.objects.Load(), err)
				}
				rig.applyRepairAnswers(t, 2)
			}
		})
	}
}

func TestCIReadableCopyDoesNotRequestDetailedSnapshot(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	if err := rig.pass(t); err != nil {
		t.Error(err)
	}
	rig.requireUntouchedDebt(t)
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("readable copy started GitHub requests: %+v", requests)
	}
	if got := rig.info.Detailed(); got != 0 {
		t.Errorf("readable copy used %d detailed snapshots, want zero", got)
	}
}

func TestCIRealInteriorDeletionRepairsAndAnswersDebt(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
		t.Fatal(err)
	}
	if err := rig.pass(t); err != nil {
		t.Error(err)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("genuine deletion started %d object reads, want one", got)
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("genuine deletion used %d detailed snapshots, want one", got)
	}
	rig.applyRepairAnswers(t, 1)
}

func TestCIFailedFinalSnapshotKeepsCursorForRetry(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(testwait.Context(t), `insert into ci_loss_interior_scan
		(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,9,3,3,'previous')`, rig.epoch); err != nil {
		t.Fatal(err)
	}
	rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","state":`), nil
		}
		return data, nil
	})
	if err := rig.pass(t); err == nil {
		t.Error("malformed final snapshot returned no unresolved error")
	}
	var through, raw, receipt int64
	var guid string
	if err := rig.pool.QueryRow(testwait.Context(t), `select through_seq,after_raw,after_receipt,after_guid
		from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&through, &raw, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if through != 9 || raw != 3 || receipt != 3 || guid != "previous" {
		t.Errorf("failed final snapshot moved saved cursor to %d/%d/%d/%q, want 9/3/3/previous", through, raw, receipt, guid)
	}
	var changed int
	if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) from ci_receipt_debts
		where claimed_through <> 0 or answered_through <> 0 or recovery_checked`).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed != 0 || len(rig.app.requests()) != 0 {
		t.Errorf("failed final snapshot changed %d debts and sent %+v", changed, rig.app.requests())
	}
	rig.info.Hooks(nil, nil)
	if err := rig.pass(t); err != nil {
		t.Errorf("retry with complete final snapshot: %v", err)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("retry started %d object reads, want one", got)
	}
	rig.applyRepairAnswers(t, 1)
}

func TestCIUnresolvedPassLogNamesSequenceAndCause(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	ctx := testwait.Context(t)
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Date(2200, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	rig.step.Run(ctx, deadline)
	var failures int
	for line := range strings.SplitSeq(strings.TrimSpace(rig.logs.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != "dispatch ci loss recovery: pass failed" {
			continue
		}
		failures++
		cause, _ := record["error"].(string)
		if record["level"] != "ERROR" || !strings.Contains(cause, "4") {
			t.Errorf("unresolved pass log does not name sequence 4 and its cause: %s", line)
		}
	}
	if failures != 1 {
		t.Errorf("unresolved pass logged %d failures, want one:\n%s", failures, rig.logs.String())
	}
	rig.requireUntouchedDebt(t)
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("unproven pass started GitHub requests: %+v", requests)
	}
}

func TestCIExactProofKeepsReceiptScanBudget(t *testing.T) {
	t.Parallel()
	receipts := make([]exactCIReceipt, 129)
	for i := range receipts {
		receipts[i] = exactCIReceipt{raw: uint64(i + 4), receipt: uint64(i + 133), id: int64(i + 91), guid: fmt.Sprintf("scan-%03d", i)}
	}
	rig := newExactCIRepairRig(t, receipts...)
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	requireUnresolvedCISequence(t, 4, rig.pass(t))
	if reads := rig.fault.Reads(); len(reads) == 0 || len(reads) > 128 {
		t.Errorf("receipt scan exact reads = %+v, want at most 128 selected candidates", reads)
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("bounded receipt scan used %d detailed snapshots, want one", got)
	}
	rig.requireUntouchedDebt(t)
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("unproven bounded scan started GitHub requests: %+v", requests)
	}
}

func TestCIReadableCopiesDoNotSpendRepairRequestAllowance(t *testing.T) {
	t.Parallel()
	const readable, lostID, firstLost = CIRepairReadsPerPass, 91 + CIRepairReadsPerPass, 4 + CIRepairReadsPerPass
	receipts := make([]exactCIReceipt, readable+2)
	for i := range receipts {
		receipts[i] = exactCIReceipt{raw: uint64(i + 4), receipt: uint64(i + 4 + len(receipts)), id: int64(min(i+91, lostID)),
			guid: fmt.Sprintf("readable-budget-%03d", i)}
	}
	rig := newExactCIRepairRig(t, receipts...)
	for _, seq := range []uint64{firstLost, firstLost + 1} {
		if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, seq); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var events []uint64
	rig.fault.Before(func(read envoybustest.StoredRead) {
		if read.Kind == envoybustest.SequenceRead {
			mu.Lock()
			events = append(events, read.Seq)
			mu.Unlock()
		}
	})
	rig.info.Hooks(func(detailed bool) error {
		if detailed {
			mu.Lock()
			events = append(events, 0)
			mu.Unlock()
		}
		return nil
	}, nil)
	if err := rig.pass(t); err != nil {
		t.Errorf("repair after readable copies: %v", err)
	}
	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if len(got) != len(receipts)+1 {
		t.Errorf("proof events = %v, want %d exact GETs followed by one snapshot", got, len(receipts))
	} else {
		for i := range receipts {
			if got[i] != uint64(i+4) {
				t.Errorf("proof event %d = %d, want exact GET %d before the final snapshot", i, got[i], i+4)
			}
		}
		if last := got[len(receipts)]; last != 0 {
			t.Errorf("last proof event = %d, want final snapshot", last)
		}
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("readable-before-deleted pass used %d detailed snapshots, want one", got)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("deleted copies after %d readable objects started %d object reads, want one deduplicated repair", readable, got)
	}
	if requests := rig.app.requests(); len(requests) != 3 ||
		requests[2].path != fmt.Sprintf("/repos/octo-org/octo-repo/check-runs/%d", lostID) {
		t.Errorf("readable-before-deleted pass sent %+v, want credentials and one read of object %d", requests, lostID)
	}
	rig.applyRepairAnswers(t, 2)
}

func TestCIExactProofKeepsCredentialRequestBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unreadable bool
	}{
		{name: "both_deleted"},
		{name: "later_unreadable", unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExactCIRepairRig(t,
				exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "budget-first"},
				exactCIReceipt{raw: 5, receipt: 7, id: 92, guid: "budget-second"})
			for _, seq := range []uint64{4, 5} {
				if seq == 5 && row.unreadable {
					continue
				}
				if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, seq); err != nil {
					t.Fatal(err)
				}
			}
			if row.unreadable {
				rig.fault.Fail(envoybustest.SequenceRead, "", -1)
			}
			rig.step.ReadsPerPass = 2
			err := rig.pass(t)
			if row.unreadable {
				requireUnresolvedCISequence(t, 5, err)
			} else if err != nil {
				t.Errorf("credential-limited repair pass: %v", err)
			}
			if requests := rig.app.requests(); len(requests) != 2 ||
				requests[0].path != "/repos/octo-org/octo-repo/installation" ||
				requests[1].path != "/app/installations/1/access_tokens" {
				t.Errorf("two-request budget sent %+v, want installation lookup and token mint only", requests)
			}
			if got := rig.objects.Load(); got != 0 {
				t.Errorf("credential-exhausted budget started %d object reads, want zero", got)
			}
			var answered, claimed, checked int
			if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) filter (where answered_through <> 0),
				count(*) filter (where claimed_through <> 0), count(*) filter (where recovery_checked)
				from ci_receipt_debts`).Scan(&answered, &claimed, &checked); err != nil {
				t.Fatal(err)
			}
			if answered != 0 || claimed != 0 || checked != 0 {
				t.Errorf("unsent object requests changed debts: claimed=%d answered=%d recovery_checked=%d", claimed, answered, checked)
			}
			if got := rig.info.Detailed(); got != 1 {
				t.Errorf("credential-limited pass used %d detailed snapshots, want one", got)
			}
			if row.unreadable {
				var after int64
				if err := rig.pool.QueryRow(testwait.Context(t), `select coalesce(max(after_raw),0)
					from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after >= 4 {
					t.Errorf("unknown sequence 5 saved cursor after unsent repair 4: after_raw=%d", after)
				}
			} else {
				rig.step.ReadsPerPass = CIRepairReadsPerPass
			}
			before := len(rig.fault.Reads())
			err = rig.pass(t)
			wantObjects := int32(2)
			if row.unreadable {
				wantObjects = 1
				requireUnresolvedCISequence(t, 5, err)
				reads := rig.fault.Reads()[before:]
				if len(reads) != 2 || reads[0].Seq != 4 || reads[1].Seq != 5 || !reads[1].Unread {
					t.Errorf("warm-credential retry reads=%+v, want repair 4 retried while 5 stays unreadable", reads)
				}
				var after, receipt int64
				var guid string
				if err := rig.pool.QueryRow(testwait.Context(t), `select after_raw,after_receipt,after_guid
					from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&after, &receipt, &guid); err != nil {
					t.Fatal(err)
				}
				if after != 4 || receipt != 6 || guid != "budget-first" {
					t.Errorf("successful retry saved cursor %d/%d/%q, want 4/6/budget-first", after, receipt, guid)
				}
			} else if err != nil {
				t.Errorf("retry after credential budget: %v", err)
			}
			if got := rig.objects.Load(); got != wantObjects {
				t.Errorf("budget retry started %d object reads, want %d", got, wantObjects)
			}
			if row.unreadable {
				if requests := rig.app.requests(); len(requests) != 3 ||
					requests[2].path != "/repos/octo-org/octo-repo/check-runs/91" {
					t.Errorf("warm-credential retry sent %+v, want one read of object 91 after the two credential requests", requests)
				}
				rig.applyRepairAnswers(t, 1)
			}
		})
	}
}

func TestCIMixedProgressAdvancesOnlyPastProvenPrefixAndRetriesUnresolved(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t,
		exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "first-deleted"},
		exactCIReceipt{raw: 5, receipt: 7, id: 92, guid: "second-unreadable"},
		exactCIReceipt{raw: 8, receipt: 9, id: 93, guid: "third-deleted"})
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
		t.Fatal(err)
	}
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 8); err != nil {
		t.Fatal(err)
	}
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	requireUnresolvedCISequence(t, 5, rig.pass(t))
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("mixed pass started %d object reads, want only the proven prefix object", got)
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("mixed pass used %d detailed snapshots, want one", got)
	}
	var through, after, receipt int64
	var guid string
	if err := rig.pool.QueryRow(testwait.Context(t), `select through_seq,after_raw,after_receipt,after_guid
		from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&through, &after, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if through != 9 || after != 4 || receipt != 6 || guid != "first-deleted" {
		t.Errorf("mixed cursor saved %d/%d/%d/%q, want 9/4/6/first-deleted", through, after, receipt, guid)
	}
	var claimed int
	if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) from ci_receipt_debts where raw_seq >= 5 and (claimed_through <> 0 or answered_through <> 0)`).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Errorf("unresolved or later debt was claimed or answered: %d", claimed)
	}
	rig.fault.Heal()
	if err := rig.pass(t); err != nil {
		t.Errorf("retry after healing second copy: %v", err)
	}
	if got := rig.objects.Load(); got != 2 {
		t.Errorf("retry started total %d object reads, want 2 (objects 91 and 93 only)", got)
	}
	if got := rig.info.Detailed(); got != 2 {
		t.Errorf("retry pass used total %d detailed snapshots, want two", got)
	}
	if err := rig.pool.QueryRow(testwait.Context(t), `select through_seq,after_raw,after_receipt,after_guid
		from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&through, &after, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if through != 0 || after != 0 || receipt != 0 || guid != "" {
		t.Errorf("finished retry cursor = %d/%d/%d/%q, want reset to zero", through, after, receipt, guid)
	}
	rig.applyRepairAnswers(t, 2)
}

func TestCISentFailedRepairBeforeUnknownKeepsClaimAndProgress(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t,
		exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "sent-first"},
		exactCIReceipt{raw: 5, receipt: 7, id: 92, guid: "unknown-second"})
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
		t.Fatal(err)
	}
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	rig.status.Store(http.StatusForbidden)
	requireUnresolvedCISequence(t, 5, rig.pass(t))
	if requests := rig.app.requests(); len(requests) != 3 ||
		requests[2].path != "/repos/octo-org/octo-repo/check-runs/91" {
		t.Errorf("sent failed repair requests=%+v, want credentials and one object 91 request", requests)
	}
	var claimed, answered, later int
	if err := rig.pool.QueryRow(testwait.Context(t), `select
		count(*) filter (where raw_seq=4 and claimed_through >= raw_seq),
		count(*) filter (where answered_through <> 0),
		count(*) filter (where raw_seq=5 and (claimed_through <> 0 or answered_through <> 0 or recovery_checked))
		from ci_receipt_debts`).Scan(&claimed, &answered, &later); err != nil {
		t.Fatal(err)
	}
	if claimed != 1 || answered != 0 || later != 0 {
		t.Errorf("sent failed repair debts: claimed=%d answered=%d later_changed=%d, want 1/0/0", claimed, answered, later)
	}
	var after, receipt int64
	var guid string
	if err := rig.pool.QueryRow(testwait.Context(t), `select after_raw,after_receipt,after_guid
		from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&after, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if after != 4 || receipt != 6 || guid != "sent-first" {
		t.Errorf("sent failed repair cursor=%d/%d/%q, want 4/6/sent-first", after, receipt, guid)
	}
	requireUnresolvedCISequence(t, 5, rig.pass(t))
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("later unknown repeated a request that reached GitHub: %d object reads", got)
	}
}

func TestCICancelledCollectionDoesNotClaimDebtOrAdvanceCursor(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t,
		exactCIReceipt{raw: 4, receipt: 6, id: 91, guid: "first-readable"},
		exactCIReceipt{raw: 5, receipt: 7, id: 92, guid: "second-cancelled"})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	rig.fault.Before(func(read envoybustest.StoredRead) {
		if read.Kind == envoybustest.SequenceRead && read.Seq == 5 {
			cancel()
		}
	})
	err := rig.step.recoverLoss(ctx, rig.newPass(t))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled collection returned %v, want context cancellation", err)
	}
	requireUnresolvedCISequence(t, 5, err)
	logCtx, logCancel := context.WithCancel(testwait.Context(t))
	defer logCancel()
	rig.fault.Before(func(read envoybustest.StoredRead) {
		if read.Kind == envoybustest.SequenceRead && read.Seq == 5 {
			logCancel()
		}
	})
	deadline, ok := logCtx.Deadline()
	if !ok {
		deadline = time.Date(2200, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	rig.step.Run(logCtx, deadline)
	var failures int
	for line := range strings.SplitSeq(strings.TrimSpace(rig.logs.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != "dispatch ci loss recovery: pass failed" {
			continue
		}
		failures++
		cause, _ := record["error"].(string)
		if record["level"] != "ERROR" || !strings.Contains(cause, "5") || !strings.Contains(cause, context.Canceled.Error()) {
			t.Errorf("cancelled pass log lost sequence 5 or cancellation cause: %s", line)
		}
	}
	if failures != 1 {
		t.Errorf("cancelled pass logged %d failures, want one:\n%s", failures, rig.logs.String())
	}
	rig.requireUntouchedDebt(t)
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("cancelled proof collection started GitHub requests: %+v", requests)
	}
	if got := rig.info.Detailed(); got != 0 {
		t.Errorf("cancelled collection requested %d final snapshots", got)
	}
	rig.fault.Before(nil)
	if err := rig.pass(t); err != nil {
		t.Errorf("uncancelled retry: %v", err)
	}
	if requests := rig.app.requests(); len(requests) != 0 {
		t.Errorf("readable retry started GitHub requests: %+v", requests)
	}
	rig.requireUntouchedDebt(t)
}

func TestCICanonicalAnswerCoversSameObjectWithoutProvingUnreadableCopyAbsent(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t,
		exactCIReceipt{raw: 4, receipt: 5, id: 91, guid: "proven-deleted"},
		exactCIReceipt{raw: 6, receipt: 7, id: 91, guid: "same-object-unreadable"})
	if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, 4); err != nil {
		t.Fatal(err)
	}
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	requireUnresolvedCISequence(t, 6, rig.pass(t))
	if got := rig.objects.Load(); got != 1 {
		t.Fatalf("proven sequence 4 authorized %d canonical reads, want one", got)
	}
	var claimed, answered int
	if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) filter (where claimed_through=9),
		count(*) filter (where answered_through<>0) from ci_receipt_debts`).Scan(&claimed, &answered); err != nil {
		t.Fatal(err)
	}
	if claimed != 2 || answered != 0 {
		t.Errorf("canonical read before answer intake: claimed=%d answered=%d, want 2/0", claimed, answered)
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("same-object pass used %d detailed snapshots, want one", got)
	}
	var through, after, receipt int64
	var guid string
	if err := rig.pool.QueryRow(testwait.Context(t), `select through_seq,after_raw,after_receipt,after_guid
		from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&through, &after, &receipt, &guid); err != nil {
		t.Fatal(err)
	}
	if through != 9 || after != 4 || receipt != 5 || guid != "proven-deleted" {
		t.Errorf("unknown sequence 6 advanced cursor: %d/%d/%d/%q", through, after, receipt, guid)
	}
	unknown := rig.step.Publisher.Bus.ReadSequencePresence(testwait.Context(t), testnatsstream.NotificationsStream, envoybustest.SequenceBinding{Epoch: rig.epoch},
		[]envoybustest.SequenceTarget{{Sequence: 6, ReceiptSequence: 7}})
	if len(unknown) != 1 || unknown[0].Presence != envoybustest.SequenceUnknown || unknown[0].Err == nil {
		t.Fatalf("canonical request relabeled unreadable raw copy: %+v", unknown)
	}
	rig.applyRepairAnswers(t, 2)
	unknown = rig.step.Publisher.Bus.ReadSequencePresence(testwait.Context(t), testnatsstream.NotificationsStream, envoybustest.SequenceBinding{Epoch: rig.epoch},
		[]envoybustest.SequenceTarget{{Sequence: 6, ReceiptSequence: 7}})
	if len(unknown) != 1 || unknown[0].Presence != envoybustest.SequenceUnknown || unknown[0].Err == nil {
		t.Errorf("canonical answer relabeled unreadable raw copy: %+v", unknown)
	}
	if err := rig.pass(t); err != nil {
		t.Errorf("pass after canonical coverage: %v", err)
	}
	if got := rig.objects.Load(); got != 1 {
		t.Errorf("covered same-object debts repeated the canonical request: %d", got)
	}
}
