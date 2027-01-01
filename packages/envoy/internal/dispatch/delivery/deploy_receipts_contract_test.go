//go:build testhooks

package delivery

import (
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var receiptOrderBase = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func receiptOrderPermutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range receiptOrderPermutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

func TestEveryOrderAndEveryRetryOfReceiptsNeverMovesCurrentBack(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	offsets := []time.Duration{0, time.Minute, 2 * time.Minute, 2 * time.Minute, 3 * time.Minute}
	orders := receiptOrderPermutations(len(offsets))
	for n, order := range orders {
		program := fmt.Sprintf("p%d", n)
		ids := map[int]int64{}
		best, bestID := time.Time{}, int64(0)
		post := func(i int, retry bool) {
			deploy := routeDeploy(program, i+1)
			deploy.DeployedAt = receiptOrderBase.Add(offsets[i])
			stored, err := RecordReceiptDeploy(ctx, pool, broker, deploy, receiptOfRun(fmt.Sprintf("k%d", i), 1))
			if err != nil {
				t.Fatalf("order %v, receipt %d: %v", order, i, err)
			}
			if retry && (stored.Status != ReceiptAlreadyStore || stored.Deploy.ID != ids[i]) {
				t.Fatalf("order %v: the retry of %d answered %s row %d, want row %d", order, i, stored.Status, stored.Deploy.ID, ids[i])
			}
			if !retry {
				ids[i] = stored.Deploy.ID
				if deploy.DeployedAt.After(best) {
					best, bestID = deploy.DeployedAt, stored.Deploy.ID
				}
			}
			if got := pointerOf(t, ctx, pool, program); got != bestID {
				t.Fatalf("order %v after receipt %d (retry %t): current is row %d, want %d, the latest completion so far", order, i, retry, got, bestID)
			}
		}
		for _, i := range order {
			post(i, false)
			post(i, true)
		}
		for i := range offsets {
			post(i, true)
		}
		if rows := deployRowsOf(t, ctx, pool, program); rows != len(offsets) {
			t.Fatalf("order %v left %d rows, want %d", order, rows, len(offsets))
		}
	}
}

func TestReceiptsAtOnceLeaveTheLatestCompletionCurrent(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	const receipts = 60
	var jobs []int
	for i := range receipts {
		jobs = append(jobs, i, i)
	}
	rand.New(rand.NewSource(7)).Shuffle(len(jobs), func(a, b int) { jobs[a], jobs[b] = jobs[b], jobs[a] })
	work := make(chan int)
	var writers sync.WaitGroup
	var mu sync.Mutex
	stored := 0
	for range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := range work {
				deploy := routeDeploy("race", i+1)
				deploy.DeployedAt = receiptOrderBase.Add(time.Duration(i) * time.Second)
				answer, err := RecordReceiptDeploy(ctx, pool, broker, deploy, receiptOfRun(fmt.Sprintf("k%d", i), 1))
				mu.Lock()
				if err != nil {
					t.Errorf("receipt %d: %v", i, err)
				} else if answer.Status == ReceiptStored {
					stored++
				}
				mu.Unlock()
			}
		}()
	}
	done := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		var last time.Time
		for {
			select {
			case <-done:
				return
			default:
			}
			deploy, err := CurrentDeployByPointer(ctx, pool, "acme/widgets", "race")
			if err != nil {
				t.Errorf("read the pointer: %v", err)
				return
			}
			if deploy.DeployedAt.Before(last) {
				t.Errorf("current moved back from %s to %s", last, deploy.DeployedAt)
			}
			if deploy.ID != 0 {
				last = deploy.DeployedAt
			}
		}
	}()
	for _, i := range jobs {
		work <- i
	}
	close(work)
	writers.Wait()
	close(done)
	<-watched
	current, err := CurrentDeployByPointer(ctx, pool, "acme/widgets", "race")
	if err != nil {
		t.Fatal(err)
	}
	if want := receiptOrderBase.Add((receipts - 1) * time.Second); !current.DeployedAt.Equal(want) {
		t.Fatalf("current completed at %s, want %s", current.DeployedAt, want)
	}
	if rows := deployRowsOf(t, ctx, pool, "race"); rows != receipts || stored != receipts {
		t.Fatalf("%d rows and %d stored answers, want %d of each", rows, stored, receipts)
	}
}

func TestAReceiptAfterPlainPostsIsComparedWithTheProvedBuild(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	receipt := func(key string, commit int, at time.Time) StoredReceipt {
		t.Helper()
		deploy := routeDeploy("renderer", commit)
		deploy.DeployedAt = at
		stored, err := RecordReceiptDeploy(ctx, pool, broker, deploy, receiptOfRun(key, 1))
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	proved := receipt("proved", 1, receiptOrderBase)
	plain := routeDeploy("renderer", 2)
	plain.DeployedAt = receiptOrderBase.Add(time.Hour)
	history, created, err := RecordDeploy(ctx, pool, broker, plain)
	if err != nil || !created || history.OrderOutcome != string(OrderUnresolved) || pointerOf(t, ctx, pool, "renderer") != proved.Deploy.ID {
		t.Fatalf("the plain post answered %+v, %t, %v, current %d", history, created, err, pointerOf(t, ctx, pool, "renderer"))
	}
	later := receipt("later", 3, receiptOrderBase.Add(30*time.Minute))
	if later.Outcome != OrderCurrent || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID {
		t.Fatalf("a receipt later than the proved build answered %s, current %d", later.Outcome, pointerOf(t, ctx, pool, "renderer"))
	}
	older := receipt("older", 4, receiptOrderBase.Add(10*time.Minute))
	if older.Outcome != OrderSuperseded || pointerOf(t, ctx, pool, "renderer") != later.Deploy.ID {
		t.Fatalf("a receipt earlier than the proved build answered %s, current %d", older.Outcome, pointerOf(t, ctx, pool, "renderer"))
	}
	tied := receipt("tied", 5, receiptOrderBase.Add(30*time.Minute))
	latest, err := CurrentDeployByLatest(ctx, pool, "acme/widgets", "renderer")
	if err != nil || tied.Outcome != OrderSameClock || latest.ID != history.ID || latest.ID == pointerOf(t, ctx, pool, "renderer") {
		t.Fatalf("the old rule names row %d, the pointer %d, %v; want them to differ", latest.ID, pointerOf(t, ctx, pool, "renderer"), err)
	}
}

func TestAnotherWritersRowIsNotAdopted(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	admitReceipts(t, ctx, pool)
	legacy := routeDeploy("renderer", 1)
	legacy.URL = "https://example.test/apply"
	row, _, err := RecordDeploy(ctx, pool, broker, legacy)
	if err != nil {
		t.Fatal(err)
	}
	service := "example-org/deployment/.github/workflows/other.yaml@refs/heads/main"
	for name, change := range map[string]func(*model.Deploy){
		"another writer":  func(d *model.Deploy) { d.RecordedBy.ID = "another-session" },
		"another service": func(d *model.Deploy) { d.RecordedBy.Service = &service },
		"another kind":    func(d *model.Deploy) { d.RecordedBy.Kind = "service" },
		"another commit":  func(d *model.Deploy) { d.Commit = fmt.Sprintf("%040d", 9) },
		"another time":    func(d *model.Deploy) { d.DeployedAt = d.DeployedAt.Add(time.Second) },
		"another program": func(d *model.Deploy) { d.Program = "worker" },
	} {
		post := legacy
		change(&post)
		receipt := receiptOfRun("adopt", 1)
		receipt.Adopts = &row.ID
		answer, err := RecordReceiptDeploy(ctx, pool, broker, post, receipt)
		refused := (*DeployAdoptionRefused)(nil)
		if !errors.As(err, &refused) {
			t.Fatalf("%s: adoption answered %+v, %v; want a refusal", name, answer, err)
		}
	}
	var receipts int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where receipt_run_id is not null`).Scan(&receipts); err != nil || receipts != 0 || deployRowsOf(t, ctx, pool, "renderer") != 1 {
		t.Fatalf("refused adoptions left %d receipts, %v", receipts, err)
	}
	receipt := receiptOfRun("adopt", 1)
	receipt.Adopts = &row.ID
	answer, err := RecordReceiptDeploy(ctx, pool, broker, legacy, receipt)
	if err != nil || answer.Deploy.ID != row.ID || answer.Outcome != OrderCurrent {
		t.Fatalf("the right writer's adoption answered %+v, %v", answer, err)
	}
}

func TestTheSwitchKeepsEveryCurrentRow(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	plant := func(program string, commit int, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
			values ('acme/widgets', $1, $2, $3, 'route', '', '{"kind":"system","id":"old-server"}'::jsonb, now())`,
			program, fmt.Sprintf("%040d", commit), at); err != nil {
			t.Fatal(err)
		}
	}
	plant("same-commit", 1, receiptOrderBase)
	plant("same-commit", 1, receiptOrderBase.Add(time.Hour))
	plant("tied", 1, receiptOrderBase)
	plant("tied", 2, receiptOrderBase)
	plant("late-id", 1, receiptOrderBase.Add(time.Hour))
	plant("late-id", 2, receiptOrderBase)
	for generation := int64(1); generation <= 2; generation++ {
		deploy := routeDeploy("generation", 1)
		deploy.Generation = &generation
		if _, _, err := RecordDeploy(ctx, pool, broker, deploy); err != nil {
			t.Fatal(err)
		}
	}
	seedDeployRun(t, ctx, pool, 100, receiptOrderBase, receiptOrderBase.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	seedDeployRun(t, ctx, pool, 200, receiptOrderBase, receiptOrderBase.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		deploys, err := CurrentDeploys(ctx, pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, d := range deploys {
			out += fmt.Sprintf("%s=%d ", d.Program, d.ID)
		}
		return out
	}
	before := read()
	admitReceipts(t, ctx, pool)
	if after := read(); after != before || before == "" {
		t.Fatalf("current before the switch %s, after it %s", before, after)
	}
}
