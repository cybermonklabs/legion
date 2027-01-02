package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// outageCopyEpoch is the copy stream incarnation the outage's receipts name.
const outageCopyEpoch int64 = 700

// requestCounts counts every request a client sends to GitHub, whatever its answer (a 304 too), by
// the credential that signs it (the App's JWT, the installation's token) and the API (REST, GraphQL).
type requestCounts struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *requestCounts) RoundTrip(r *http.Request) (*http.Response, error) {
	credential := "none"
	switch authorization := r.Header.Get("Authorization"); {
	case strings.Contains(authorization, "read-token"):
		credential = "installation"
	case authorization != "":
		credential = "app"
	}
	api := "rest"
	if strings.HasSuffix(r.URL.Path, "/graphql") {
		api = "graphql"
	}
	c.mu.Lock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[credential+" "+api]++
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

// take is the counts since the last take.
func (c *requestCounts) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := c.counts
	c.counts = nil
	return counts
}

// outageHeads are the heads of the outage, each with its own run of ci.yaml.
type outageHeads struct {
	shas     []string
	runs     map[string]int64
	shaOfRun map[int64]string
}

func newOutageHeads(n int) outageHeads {
	heads := outageHeads{runs: map[string]int64{}, shaOfRun: map[int64]string{}}
	for i := range n {
		sha, run := fmt.Sprintf("%040x", 0xc0de00+i), int64(41+i)
		heads.shas = append(heads.shas, sha)
		heads.runs[sha], heads.shaOfRun[run] = run, sha
	}
	return heads
}

// gitHub is GitHub for the heads' own CI: each head's runs listing names its run's attempt 2, a success,
// and that attempt's jobs hold one passing job ci. Every request is counted (requestCounts).
func (h outageHeads) gitHub(t *testing.T, counts *requestCounts) mergebotgithub.Reads {
	t.Helper()
	client := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/")
		if path == "workflows/ci.yaml/runs" {
			sha := r.URL.Query().Get("head_sha")
			run, ok := h.runs[sha]
			if !ok || r.URL.Query().Get("event") != "pull_request" {
				t.Errorf("listed %s", r.URL)
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":%d,"run_attempt":2,"head_sha":%q,"event":"pull_request",`+
				`"path":".github/workflows/ci.yaml","head_branch":"feature","status":"completed","conclusion":"success",`+
				`"created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:20:00Z","updated_at":"2026-12-07T09:30:00Z"}]}`, run, sha)
			return
		}
		if rest, ok := strings.CutPrefix(path, "runs/"); ok {
			if id, jobs, ok := strings.Cut(rest, "/attempts/2/jobs"); ok && jobs == "" {
				run, _ := strconv.ParseInt(id, 10, 64)
				if sha, ok := h.shaOfRun[run]; ok {
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":%q,"head_sha":%q,"run_attempt":2,"status":"completed","conclusion":"success",`+
						`"check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/%d","steps":[{"name":"Set up job","status":"completed","conclusion":"success"}]}]}`,
						mergebot.CICheck, sha, run*100)
					return
				}
			}
		}
		t.Errorf("unexpected read %s", r.URL)
		w.WriteHeader(http.StatusNotFound)
	}, githubapp.WithHTTPClient(&http.Client{Transport: counts}))
	return mergebotgithub.New(client)
}

// store is a database that holds each head's two attempts whole under a lane that serves, and the
// merge bot's reads of it, as cmd/dispatch/merge_bot.go reads the stored runs.
func (h outageHeads) store(t *testing.T, counts *requestCounts) (*store.Pool, mergebotgithub.Reads) {
	t.Helper()
	pool := storetest.Open(t).Pool
	for i, sha := range h.shas {
		storeWholeRuns(t, pool, sha, h.runs[sha], i == 0)
	}
	return pool, h.gitHub(t, counts).WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
		return cievents.WorkflowRunsAt(ctx, pool, repo, sha, mergebotgithub.CIWorkflow, event)
	})
}

// receiptOf builds a listener receipt's message as the receipt intake reads it.
type receiptOf func(contracts.GithubEnvelopeInput, uint64, int64) (contracts.Envelope, error)

// workflowRunReceipt is the receipt that made builds of the delivery of run's attempt 2 at sha, naming rawSeq in
// the copy stream of outageCopyEpoch, as the receipt stream holds it at receiptSeq.
func workflowRunReceipt(t *testing.T, sha string, run int64, delivery string, made receiptOf, rawSeq, receiptSeq uint64) cievents.Raw {
	t.Helper()
	body := fmt.Sprintf(`{"action":"completed","workflow_run":{"id":%d,"run_attempt":2,"head_sha":%q,"name":"ci","event":"pull_request",`+
		`"status":"completed","conclusion":"success"},"repository":{"id":11,"name":"widgets","full_name":%q,"owner":{"login":"acme"}}}`, run, sha, repo)
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: delivery, EventID: delivery, TraceID: delivery}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("the workflow run delivery has no copy")
	}
	copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic)
	item, err := made(input, rawSeq, outageCopyEpoch)
	if err != nil {
		t.Fatal(err)
	}
	receipt := contracts.GitHubCIReceiptForDispatch(copied, item)
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return cievents.Raw{Subject: receipt.Topic, Data: data, Stream: cievidence.ReceiptsStream, StreamEpoch: 900, StreamSeq: receiptSeq,
		PublishedAt: time.Now().UTC()}
}

// applyReceipts commits raws as the receipt intake's batch does: it applies them, and marks the heads
// they changed owed, which raises each one's evidence generation (cievents.MarkOwed).
func applyReceipts(t *testing.T, pool *store.Pool, raws []cievents.Raw) {
	t.Helper()
	if len(raws) == 0 {
		return
	}
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.NewRegistry(), raws)
	if err != nil {
		t.Fatalf("apply the receipts: %v", err)
	}
	var applied []cievents.Applied
	for i, result := range results {
		if result.Err != nil || result.Refused != "" || result.Parked != "" {
			t.Fatalf("receipt %d: refused %q, parked %q: %v", i, result.Refused, result.Parked, result.Err)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// In an outage of the copy stream, every copy publish fails: the listener stores a first receipt, the
// copy is refused, and the redelivery stores another first receipt and fails the same way; main stores
// nothing. A first receipt alone holds nothing (main publishes its receipt only after the broker
// accepts the copy), so the merge bot's OwnCI of each of N heads on each of P passes answers as main
// does, and sends at most main's requests for each head by each credential (REST and GraphQL, every
// answer counted), after the first attempt and after the redelivery.
// Controls: no first receipt holds its context (the hold check reads the record); on the first pass
// main reads each head's jobs (the counter sees each head's requests).
// Mutants: the view holds a first receipt (a listing for each head on each ask while the first
// receipts stand; fails).
func TestACopyOutageSendsNoMoreOwnCIRequestsThanMainAtAnyHeadOrPass(t *testing.T) {
	t.Parallel()
	const passes = 3
	heads := newOutageHeads(4)
	var headCounts, mainCounts requestCounts
	headPool, headReads := heads.store(t, &headCounts)
	_, mainReads := heads.store(t, &mainCounts)
	var receiptSeq uint64
	next := func() uint64 { receiptSeq++; return receiptSeq }
	// ask asks OwnCI of each head in both arms and compares their requests at each head: the head arm
	// sends no request more than main by any credential and API.
	ask := func(pass int, step string) {
		t.Helper()
		for _, sha := range heads.shas {
			got, want := headReads.OwnCI(t.Context(), repo, 7, sha, "main"), mainReads.OwnCI(t.Context(), repo, 7, sha, "main")
			if !reflect.DeepEqual(got, want) || want != (mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: heads.runs[sha]}) {
				t.Errorf("pass %d, %s: OwnCI of %s answered %+v, main %+v", pass, step, sha[34:], got, want)
			}
			sent, mains := headCounts.take(), mainCounts.take()
			if pass == 1 && step == "while the first receipts stand" && mains["installation rest"] < 1 {
				t.Errorf("control: on the first ask main sent %d installation reads for %s, want at least its jobs read", mains["installation rest"], sha[34:])
			}
			keys := map[string]int{}
			maps.Copy(keys, mains)
			maps.Copy(keys, sent)
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				if sent[key] > mains[key] {
					t.Errorf("pass %d, %s: OwnCI of %s sent %s requests %d, main %d", pass, step, sha[34:], key, sent[key], mains[key])
				}
			}
		}
	}
	for pass := 1; pass <= passes; pass++ {
		var firsts, redelivered []cievents.Raw
		for i, sha := range heads.shas {
			delivery := fmt.Sprintf("outage-%d-%d", pass, i)
			bound := uint64(1000*pass + i)
			firsts = append(firsts, workflowRunReceipt(t, sha, heads.runs[sha], delivery, contracts.GitHubCIReceiptFirstForCopy, bound, next()))
			redelivered = append(redelivered, workflowRunReceipt(t, sha, heads.runs[sha], delivery, contracts.GitHubCIReceiptFirstForCopy, bound+100, next()))
		}
		applyReceipts(t, headPool, firsts)
		for _, sha := range heads.shas {
			if heldByAReceipt(t, headPool, sha) {
				t.Errorf("pass %d: the first receipt at %s holds a context; main's record holds no receipt there", pass, sha[34:])
			}
		}
		ask(pass, "while the first receipts stand")
		ask(pass, "asked again while the first receipts stand")
		applyReceipts(t, headPool, redelivered)
		for _, sha := range heads.shas {
			if heldByAReceipt(t, headPool, sha) {
				t.Errorf("pass %d: after the redelivery's first receipt, %s holds a context for a receipt; main's record holds none", pass, sha[34:])
			}
		}
		ask(pass, "after the redelivery's first receipts")
	}
}

// The control of the copy outage: where the broker accepts each copy and the copy
// intake has not applied it, the listener's receipt of the accepted copy stands where main's one receipt
// stands, and both hold the stored runs. So OwnCI lists each of N heads from GitHub on each of P passes in
// both arms, with the same requests by each credential and the same answers.
// Control: main lists each head on each pass (the counter sees each listing).
// Mutant: the receipt of an accepted copy holds nothing (the head arm lists nothing; fails).
func TestACopyIntakeOutageListsEachHeadOnEachPassAsMainDoes(t *testing.T) {
	t.Parallel()
	const passes = 3
	heads := newOutageHeads(4)
	var headCounts, mainCounts requestCounts
	headPool, headReads := heads.store(t, &headCounts)
	mainPool, mainReads := heads.store(t, &mainCounts)
	var receiptSeq uint64
	next := func() uint64 { receiptSeq++; return receiptSeq }
	var headReceipts, mainReceipts []cievents.Raw
	for i, sha := range heads.shas {
		delivery, bound, accepted := fmt.Sprintf("accepted-%d", i), uint64(100+i), uint64(200+i)
		headReceipts = append(headReceipts,
			workflowRunReceipt(t, sha, heads.runs[sha], delivery, contracts.GitHubCIReceiptFirstForCopy, bound, next()),
			workflowRunReceipt(t, sha, heads.runs[sha], delivery, contracts.GitHubCIAcceptedCopy, accepted, next()))
		mainReceipts = append(mainReceipts, workflowRunReceipt(t, sha, heads.runs[sha], delivery, contracts.GitHubCIReceiptForCopy, accepted, next()))
	}
	applyReceipts(t, headPool, headReceipts)
	applyReceipts(t, mainPool, mainReceipts)
	for pass := 1; pass <= passes; pass++ {
		for _, sha := range heads.shas {
			got, want := headReads.OwnCI(t.Context(), repo, 7, sha, "main"), mainReads.OwnCI(t.Context(), repo, 7, sha, "main")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("pass %d: OwnCI of %s answered %+v, main %+v", pass, sha[34:], got, want)
			}
		}
		got, want := headCounts.take(), mainCounts.take()
		if !maps.Equal(got, want) {
			t.Errorf("pass %d: requests %v, main %v", pass, got, want)
		}
		if listings := want["installation rest"]; listings < len(heads.shas) {
			t.Errorf("control: pass %d: main sent %d installation reads, want at least a listing of each of %d heads", pass, listings, len(heads.shas))
		}
	}
}
