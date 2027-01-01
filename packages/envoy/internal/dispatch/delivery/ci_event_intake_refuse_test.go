package delivery

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnOlderDeliveryCopiedOntoTheLaneIsRefusedAsADuplicate(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	item := ciEnvelope(contracts.GithubCheckRun, "delivery-older", checkRunBody(970, "failure"))
	r.start()
	r.startRepairLane()
	older := r.publish(item)
	r.awaitAckFloor(older)
	r.awaitRepairFloor(r.publish(runRepair(970, "success", time.Now().UTC().Truncate(time.Microsecond), r.streamEpoch(), older)))
	before := r.readRun(970)
	if before.conclusion != "success" || before.unresolved {
		t.Fatalf("after the delivery and read: %+v; want resolved success", before)
	}
	copied := r.publishWithID(item, "different-message-id")
	r.awaitAckFloor(copied)
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "1" {
		t.Errorf("duplicate count = %q, want 1", got)
	}
	after := r.readRun(970)
	if after.conclusion != "success" || after.unresolved || after.streamSeq != before.streamSeq || after.delivery != before.delivery {
		t.Errorf("after duplicate: %+v; want unchanged %+v", after, before)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("parked rows = %d, want none", parked)
	}
}

// During a rolling deploy one GitHub delivery can reach a listener of the build before, which stores
// its copy under the old id (the copy's private store key, a colon and the subject), and a listener
// of this build, which stores it under the 22-character id. The copy stream keeps both, and Dispatch
// applies the delivery once in either order: it refuses the second copy as a duplicate, parks
// nothing, and its repair step owes GitHub no read for either receipt. Mutant: this listener storing
// the old id (the stream keeps one copy; fails in both orders).
func TestADeliveryCopiedUnderTheOldAndTheCompactIDIsAppliedOnce(t *testing.T) {
	t.Parallel()
	// The ids are literals, made outside this code with Python's hmac module under the heard rig's
	// secret, fixture-only (openssl dgst -sha256 -hmac gives the same digests):
	// python3 -c 'import base64,hashlib,hmac,sys; k="ci-webhook."+hmac.new(b"fixture-only", ("envoy-ci-publish-id\0github-ci."+sys.argv[1]).encode(), hashlib.sha256).hexdigest(); print(k+":"+sys.argv[2]); print(base64.urlsafe_b64encode(hmac.new(k.encode(), ("envoy-ci-copy-id\0"+sys.argv[2]).encode(), hashlib.sha256).digest()[:16]).rstrip(b"=").decode())' <delivery> <subject>
	const delivery = "44444444-4444-4444-8444-444444444444"
	const subject = "envoy.ci.copies.octo-org.octo-repo.check_run.completed"
	const oldID = "ci-webhook.d3e119585724fff2e0ac5e930c7fdf16e8d62fbaea0e777e955967c7d7dbafc1:" + subject
	const compactID = "eD_4K7Gst6ENbaDpzKvhPA"
	if got := ciCopySubjectOf(contracts.GithubCheckRun, "completed"); got != subject {
		t.Fatalf("the heard check run is copied onto %s; the literal ids name %s", got, subject)
	}
	for n, oldFirst := range []bool{true, false} {
		name := "compact copy first"
		if oldFirst {
			name = "old copy first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHeardRig(t)
			sha, at := repairSHA(134+n), time.Now().UTC().Truncate(time.Second)
			run, suite := int64(71040+n), int64(70040+n)
			r.openHead(134+n, sha)
			ctx, cancel := context.WithCancel(t.Context())
			ended, err := StartDedicatedCIIntake(ctx, func(name string) (*envoybustest.Client, error) {
				return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
			}, r.pool, storetest.RawLeases(t, r.pool), r.metrics, CIWindow{})
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			t.Cleanup(func() { cancel(); ended() })
			body := withSuiteCreated(
				runSeed{id: run, suite: suite, app: actionsAppID, sha: sha, status: "completed", conclusion: "success", at: at}.delivery("completed"), suite, at)
			// oldListener stores what the listener of the build before this id stores
			// (webhook/ci_copy.go there): a receipt_first receipt that names a lower bound of the copy's
			// sequence, the copy under its old id, and a receipt that names the sequence the broker
			// acknowledged. Receipts carry no Nats-Msg-Id.
			oldListener := func() {
				t.Helper()
				item := ciEnvelope(contracts.GithubCheckRun, delivery, body)
				input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: delivery}
				if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
					t.Fatal(err)
				}
				receipt := func(name string, build func(contracts.GithubEnvelopeInput, uint64, int64) (contracts.Envelope, error), sequence uint64) {
					t.Helper()
					input.EventID, input.TraceID = "event-"+name+"-"+delivery, "trace-"+name+"-"+delivery
					made, err := build(input, sequence, r.copyEpoch())
					if err != nil {
						t.Fatal(err)
					}
					dispatchReceipt := contracts.GitHubCIReceiptForDispatch(item, made)
					data, err := json.Marshal(dispatchReceipt)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := r.js.Publish(dispatchReceipt.Topic, data); err != nil {
						t.Fatalf("store the old listener's %s receipt: %v", name, err)
					}
				}
				receipt("first", contracts.GitHubCIReceiptFirstForCopy, r.lastSequence(cievidence.CopiesStream)+1)
				receipt("accepted", contracts.GitHubCIAcceptedCopy, r.publishWithID(item, oldID))
			}
			if oldFirst {
				oldListener()
			}
			r.hear(contracts.GithubCheckRun, delivery, body, http.StatusOK)
			if !oldFirst {
				oldListener()
			}
			// The suite's completion and its workflow run make the head whole, so the repair step owes
			// GitHub a read only for a copy Dispatch did not apply.
			r.hear(contracts.GithubCheckSuite, "suite-completed", withSuiteCreated(
				suiteSeed{id: suite, app: actionsAppID, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusOK)
			r.hear(contracts.GithubWorkflowRun, "workflow-run-completed",
				attemptSeed{run: run, suite: suite, attempt: 1, sha: sha, status: "completed", conclusion: "success", started: at, updated: at}.delivery("completed"), http.StatusOK)
			r.awaitCopiesAndReceipts()
			var ids []string
			for seq := uint64(1); seq <= r.lastSequence(cievidence.CopiesStream); seq++ {
				msg, err := r.js.GetMsg(cievidence.CopiesStream, seq)
				if err != nil {
					t.Fatalf("read copy %d: %v", seq, err)
				}
				if msg.Subject == subject {
					ids = append(ids, msg.Header.Get(natsgo.MsgIdHdr))
				}
			}
			want := []string{compactID, oldID}
			if oldFirst {
				want = []string{oldID, compactID}
			}
			if !slices.Equal(ids, want) {
				t.Errorf("the copy stream holds the check run's delivery under the ids %q; want %q", ids, want)
			}
			if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "1" {
				t.Errorf("duplicate count = %q, want 1: the second copy refused", got)
			}
			// The repair step is the only reader of GitHub here: it reads for each receipt whose copy
			// Dispatch did not apply (TestARefusedDeliveryWhoseCopyIsLostIsReadFromGitHubByItsReceipt).
			r.runRepair()
			r.runRepair()
			if got := r.paths(); len(got) != 0 {
				t.Errorf("the repair step read GitHub with %q, want no read: each receipt's delivery was applied", got)
			}
			if parked := r.parkedCount(""); parked != 0 {
				t.Errorf("parked rows = %d, want none", parked)
			}
			requireWholeWithRun(t, r.head(sha), run)
		})
	}
}

// The listener's write fences share the copy stream, and dispatch-ci's filter, with the copies. The
// copy intake acknowledges each fence and refuses, parks and applies none, while a message under
// another subject outside the copy subjects is still refused and counted (the control). Mutant:
// Decode without the fence case (each fence is counted as refused for its subject; fails).
func TestTheCopyIntakeAcknowledgesTheListenersWriteFencesQuietly(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(133), time.Now().UTC().Truncate(time.Second)
	const suite = 70030
	r.openHead(133, sha)
	ctx, cancel := context.WithCancel(t.Context())
	ended, err := StartDedicatedCIIntake(ctx, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
	}, r.pool, storetest.RawLeases(t, r.pool), r.metrics, CIWindow{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); ended() })
	r.hear(contracts.GithubCheckSuite, "fenced-suite", withSuiteCreated(
		suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusOK)
	last := r.lastSequence(cievidence.CopiesStream)
	fences := 0
	for seq := uint64(1); seq <= last; seq++ {
		if msg, err := r.js.GetMsg(cievidence.CopiesStream, seq); err == nil && strings.HasPrefix(msg.Subject, cievidence.CopiesFenceSubjectPrefix) {
			fences++
		}
	}
	if fences == 0 {
		t.Fatalf("the copy stream holds no write fence among its %d messages; the test needs the listener's fence", last)
	}
	r.awaitCopiesAndReceipts()
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="subject"`); got != "" && got != "0" {
		t.Errorf("the intake refused %s messages for their subject among %d fences, want none", got, fences)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("parked rows = %d, want none", parked)
	}
	if _, err := r.js.Publish(cievidence.CopiesSubjectPrefix+"outside", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, r.lastSequence(cievidence.CopiesStream))
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="subject"`); got != "1" {
		t.Errorf("the message outside the copy subjects was refused %q times for its subject, want 1", got)
	}
}
