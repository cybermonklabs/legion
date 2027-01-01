//go:build storerelease

package storeaudit_test

import (
	"debug/buildinfo"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/processhub"
)

const (
	serverSetting      = "STOREAUDIT_NATS_SERVER"
	releaseHubs        = 4
	releaseRunsOfAHub  = 16
	releaseWindow      = 75 * time.Second
	releaseStartWindow = 120 * time.Second
)

type turn struct {
	place   int
	process process
	run     run
}

func releaseBinaries(t testing.TB) processhub.Binaries {
	t.Helper()
	server := os.Getenv(serverSetting)
	if server == "" {
		t.Fatalf("%s names no nats-server: give the path of the build that the release's hub runs", serverSetting)
	}
	build, err := buildinfo.ReadFile(server)
	if err != nil {
		t.Fatalf("read the build of %s=%s: %v", serverSetting, server, err)
	}
	printJSON(t, "storeaudit server", map[string]string{"path": server, "sha256": sha256Of(t, server), "build": build.String()})
	binaries := processhub.FindBinaries(t, moduleRoot)
	binaries.Server = server
	return binaries
}

func onProductionsBuild(p process) process {
	p.buildTags, p.settings = "", maps.Clone(p.settings)
	maps.DeleteFunc(p.settings, func(setting, _ string) bool {
		_, period := testPeriods[setting]
		return period
	})
	return p
}

func releaseCheck(t *testing.T, name string) {
	binaries := releaseBinaries(t)
	p := processNamed(t, name)
	whole, production := grantOf(t, p), onProductionsBuild(p)
	runs := []turn{
		{process: p, run: run{hub: hubFull, grant: whole, starts: 2, window: releaseWindow}},
		{process: production, run: run{hub: hubStart, grant: whole, starts: 2, window: releaseStartWindow}},
		{process: p, run: run{hub: hubStart, grant: less(whole, reducedGrantStores), starts: 2, window: releaseStartWindow}},
	}
	if p.makes != "" {
		runs = append(runs, turn{process: p, run: run{hub: hubFull, grant: whole, unset: true, starts: 2, window: releaseWindow}})
	}
	if p.buildTags != "" {
		production.floor, production.success = 0, nil
		runs = append(runs, turn{process: production, run: run{hub: hubFull, grant: whole, starts: 2, window: releaseWindow}})
	}
	first := make(chan turn, len(runs))
	for i, r := range runs {
		r.place = i
		first <- r
	}
	close(first)
	missing := make(chan turn, releaseHubs*releaseRunsOfAHub)
	var mu sync.Mutex
	outcomes := map[int]outcome{}
	judge := func(t testing.TB, c *cluster, r turn) {
		if r.place == 0 {
			defer close(missing)
		}
		if r.run.hub == hubStart {
			c.fillStart(t)
		} else {
			c.fillFull(t, r.process)
		}
		if r.run.lacks != "" {
			c.remove(t, r.run.lacks)
		}
		got := c.judge(t, r.process, r.run)
		mu.Lock()
		defer mu.Unlock()
		outcomes[r.place] = got
		if r.place > 0 {
			return
		}
		for i, store := range got.counted() {
			missing <- turn{len(runs) + i, p, run{hub: hubMissing, lacks: store, grant: whole, starts: 1, window: releaseWindow}}
		}
	}
	t.Run("hubs", func(t *testing.T) {
		for i := range releaseHubs {
			t.Run(strconv.Itoa(i+1), func(t *testing.T) {
				t.Parallel()
				accounts := startHub(t, binaries, releaseRunsOfAHub)
				for _, queue := range []chan turn{first, missing} {
					for len(accounts) > 0 {
						r, waiting := <-queue
						if !waiting {
							break
						}
						judge(t, accounts[0], r)
						accounts = accounts[1:]
					}
				}
			})
		}
	})
	if left := len(first) + len(missing); left > 0 || len(outcomes) == 0 {
		t.Errorf("%d runs of %s ended with an outcome and %d never started", len(outcomes), name, left)
	}
	if p.buildTags != "" {
		full, watched := outcomes[0]
		shipped, ran := outcomes[len(runs)-1]
		if watched && ran {
			for _, problem := range hiddenStores(full.record, shipped.record) {
				t.Errorf("%s, %s: %s", name, shipped.label(), problem)
				shipped.Problems = append(shipped.Problems, problem)
			}
			outcomes[len(runs)-1] = shipped
		}
	}
	var ordered []outcome
	for _, place := range slices.Sorted(maps.Keys(outcomes)) {
		ordered = append(ordered, outcomes[place])
	}
	printOutcomes(t, p, ordered)
}

func TestPrintTheTreesGrants(t *testing.T) {
	for _, p := range processes() {
		printJSON(t, "storeaudit grant "+p.machineID, grantOf(t, p))
	}
}

func TestReleaseCheckOfTheWebhookListener(t *testing.T) { releaseCheck(t, webhookListener) }

func TestReleaseCheckOfTheListenerBesideDispatch(t *testing.T) { releaseCheck(t, dispatchListener) }

func TestReleaseCheckOfTheListenerBesideDispatchWithConsumerCalls(t *testing.T) {
	releaseCheck(t, dispatchListenerConsumerCalls)
}

func TestReleaseCheckOfDispatchsWorker(t *testing.T) { releaseCheck(t, dispatchWorker) }

func TestReleaseCheckOfDispatchsAPI(t *testing.T) { releaseCheck(t, dispatchAPI) }
