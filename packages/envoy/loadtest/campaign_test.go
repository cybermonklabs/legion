package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testShapeTable is the seven candidate shapes of the campaign, three shared and four alone, each
// case's ladder and the fleet, as the operator's table gives them. Each shape's disk limits differ,
// so that a judge given another shape's tells.
func testShapeTable() map[string]any {
	limits := 0
	withLimits := func(m map[string]any) map[string]any {
		limits++
		m["read_limit_iops"], m["read_limit_mibps"] = 60000+limits, 1200+limits
		m["write_limit_iops"], m["write_limit_mibps"] = 30000+limits, 600+limits
		m["disk_limits_source"] = "https://docs.cloud.google.com/sql/docs/postgres/storage-options-overview"
		return m
	}
	pdSSD := func(name, c, tier string) map[string]any {
		return withLimits(map[string]any{"name": name, "case": c, "layout": "A", "copy": "prepared", "tier": tier, "edition": "ENTERPRISE",
			"disk_type": "PD_SSD", "storage_gb": 6426, "scope": "graphs", "dispatch_env": map[string]any{}, "restarts": []any{"restart"}})
	}
	n4 := pdSSD("n4-48", "alone", "db-custom-N4-48-393216")
	n4["copy"], n4["disk_type"], n4["iops"], n4["throughput_mibps"] = "derived", "HYPERDISK_BALANCED", 70000, 1200
	n4["derive"] = map[string]any{"tier": "db-custom-N4-48-393216", "disk_type": "HYPERDISK_BALANCED", "iops": 70000, "throughput_mibps": 1200}
	inrow := pdSSD("n4-48-inrow", "alone", "db-custom-N4-48-393216")
	inrow["layout"], inrow["copy"], inrow["disk_type"], inrow["iops"], inrow["throughput_mibps"] = "A'", "aprime", "HYPERDISK_BALANCED", 70000, 1200
	cache := pdSSD("ep-32-cache", "alone", "db-perf-optimized-N-32")
	cache["edition"], cache["data_cache_gb"], cache["scope"] = "ENTERPRISE_PLUS", 1500, "rerank"
	// ep-32-cache's judged line is its first step, a stop and start in rerank scope, past 60 minutes;
	// its warm rerank and default-scope restarts after it end at 60 minutes, unjudged.
	cache["restarts"] = []any{"stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank", "restart", "restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs"}
	return map[string]any{
		"shapes": []any{
			pdSSD("prod-32", "shared", "db-custom-32-212992"), pdSSD("large-48", "shared", "db-custom-48-319488"),
			pdSSD("alone-32", "alone", "db-custom-32-212992"), n4, inrow, cache, pdSSD("shared-64", "shared", "db-custom-64-425984"),
		},
		"ladders":            map[string]any{"shared": []any{"db-custom-96-638976"}, "alone": []any{"db-custom-64-425984", "db-custom-96-638976"}},
		"ladder_disk_limits": map[string]any{"db-custom-64-425984": withLimits(map[string]any{}), "db-custom-96-638976": withLimits(map[string]any{})},
		"fleet": map[string]any{"name": "sized", "args": []any{"--layout", "split", "--api-replicas", "4"}, "places": 6,
			"larger": map[string]any{"name": "larger", "args": []any{"--layout", "split", "--api-replicas", "6"}, "places": 4}},
	}
}

func writeShapeTable(t *testing.T, dir string, table map[string]any) string {
	t.Helper()
	b, err := json.Marshal(table)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "table.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// tableShapeOf is shape i of table, for a test to change in place.
func testTableShapeAt(table map[string]any, i int) map[string]any {
	return table["shapes"].([]any)[i].(map[string]any)
}

func TestShapeTableReadsEachShapeAndEachCasesLadder(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Shapes) != 7 {
		t.Fatalf("read %d shapes, want 7", len(table.Shapes))
	}
	cache, ok := table.shape("ep-32-cache")
	if !ok || cache.DataCacheGB != 1500 || cache.Scope != "rerank" || len(cache.Restarts) != 3 || cache.Case != shapeAlone {
		t.Fatalf("ep-32-cache read as %+v (found %v), want an alone shape with its data cache, scope and three prewarm steps", cache, ok)
	}
	n4, _ := table.shape("n4-48")
	if n4.Derive == nil || n4.Derive.DiskType != "HYPERDISK_BALANCED" || n4.IOPS != 70000 {
		t.Fatalf("n4-48 read as %+v, want its derive onto Hyperdisk and its IOPS", n4)
	}
	// One tier is a shape of each case: the case's base shape at the tier, named after the case.
	for _, want := range []struct {
		c          shapeCase
		tier, name string
		base       string
	}{{shapeShared, "db-custom-96-638976", "shared-96", "prod-32"}, {shapeAlone, "db-custom-64-425984", "alone-64", "alone-32"}, {shapeAlone, "db-custom-96-638976", "alone-96", "alone-32"}} {
		ladder, err := table.ladderShape(want.c, want.tier)
		base, _ := table.shape(want.base)
		if err != nil || ladder.Name != want.name || ladder.Tier != want.tier || ladder.Case != want.c || ladder.Copy != tableCopyPrepared ||
			ladder.DiskType != "PD_SSD" || ladder.ReadLimitIOPS != table.LadderDiskLimits[want.tier].ReadLimitIOPS || ladder.ReadLimitIOPS == base.ReadLimitIOPS {
			t.Errorf("the %s ladder's %s read as %+v (%v), want %s's shape at the tier with the tier's own disk limits, named %s", want.c, want.tier, ladder, err, want.base, want.name)
		}
		if found, ok := table.ladderRun(want.name); !ok || found.Tier != want.tier {
			t.Errorf("the ladder run %s read as %+v (%v)", want.name, found, ok)
		}
	}
	if table.Fleet.Larger == nil || table.Fleet.Larger.Places != 4 {
		t.Fatalf("the fleet read as %+v, want its larger fleet of 4 places", table.Fleet)
	}
}

func TestShapeTableRefusesAMissingFieldOrAnUnknownValueByName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		names  []string
	}{
		{"a missing scope", func(m map[string]any) { delete(testTableShapeAt(m, 1), "scope") }, []string{"large-48", "scope"}},
		{"a missing tier", func(m map[string]any) { delete(testTableShapeAt(m, 0), "tier") }, []string{"prod-32", "tier"}},
		{"an unknown case", func(m map[string]any) { testTableShapeAt(m, 2)["case"] = "together" }, []string{"alone-32", "case", "together"}},
		{"an unknown copy", func(m map[string]any) { testTableShapeAt(m, 0)["copy"] = "fresh" }, []string{"prod-32", "copy", "fresh"}},
		{"an unknown restart", func(m map[string]any) { testTableShapeAt(m, 5)["restarts"] = []any{"reboot"} }, []string{"ep-32-cache", "reboot"}},
		{"a restart setting the session count", func(m map[string]any) {
			testTableShapeAt(m, 0)["restarts"] = []any{"restart:DISPATCH_MEANING_PREWARM_SESSIONS=4"}
		}, []string{"prod-32", "DISPATCH_MEANING_PREWARM_SESSIONS"}},
		{"an unknown field", func(m map[string]any) { testTableShapeAt(m, 3)["throughput_mbps"] = 1200 }, []string{"n4-48", "throughput_mbps"}},
		{"Hyperdisk with no IOPS", func(m map[string]any) { delete(testTableShapeAt(m, 4), "iops") }, []string{"n4-48-inrow", "iops"}},
		{"a derived copy with no derive", func(m map[string]any) { delete(testTableShapeAt(m, 3), "derive") }, []string{"n4-48", "derive"}},
		{"an unknown ladder tier", func(m map[string]any) { m["ladders"].(map[string]any)["alone"] = []any{"db-huge-1"} }, []string{"alone", "ladder", "db-huge-1"}},
		{"a case with no ladder", func(m map[string]any) { delete(m["ladders"].(map[string]any), "shared") }, []string{"shared", "ladder"}},
		{"a ladder of a case no shape has", func(m map[string]any) { m["ladders"].(map[string]any)["together"] = []any{} }, []string{"together"}},
		{"the one ladder of before", func(m map[string]any) { m["ladder"] = []any{"db-custom-96-638976"} }, []string{"ladder"}},
		{"a ladder tier named as a shape", func(m map[string]any) { testTableShapeAt(m, 6)["name"] = "shared-96" }, []string{"shared-96"}},
		{"a layout of neither A nor A'", func(m map[string]any) { testTableShapeAt(m, 5)["layout"] = "B" }, []string{"ep-32-cache", "layout", "B"}},
		{"a fleet with no larger one", func(m map[string]any) { delete(m["fleet"].(map[string]any), "larger") }, []string{"fleet", "larger"}},
		{"a missing write limit", func(m map[string]any) { delete(testTableShapeAt(m, 0), "write_limit_mibps") }, []string{"prod-32", "write_limit_mibps"}},
		{"a ladder tier with no disk limits", func(m map[string]any) {
			delete(m["ladder_disk_limits"].(map[string]any), "db-custom-96-638976")
		}, []string{"ladder_disk_limits", "db-custom-96-638976"}},
		{"a fleet flag that is not the fleet's", func(m map[string]any) {
			m["fleet"].(map[string]any)["args"] = []any{"--dispatch-image", "example.invalid/x@sha256:00"}
		}, []string{"fleet", "--dispatch-image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := testShapeTable()
			tc.change(table)
			_, err := readShapeTable(writeShapeTable(t, t.TempDir(), table))
			if err == nil {
				t.Fatalf("the table with %s was read", tc.name)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %s", err, name)
				}
			}
		})
	}
}

// testCampaignSnapshot is the snapshot of the dump the test campaigns run on.
var testCampaignSnapshot = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

// testStepOneRate is the read rate each fake run's step-1 prewarm measured, in bytes a second.
const testStepOneRate = 3e9

// testHubGrowth is the events stream's growth an hour at the ten-times rate the fake runs measure.
const testHubGrowth = 20 << 30

var testDigest = "@sha256:" + strings.Repeat("0", 64)

// testMeasure is an ungated reading of a judge's report.
func testMeasure(id string, value float64) measure {
	return measure{ID: id, Value: &value, State: measurePass}
}

// testCampaignPrices are the regional list prices a month the fake shape-price gives each tier.
var testCampaignPrices = map[string]float64{
	"db-custom-32-212992": 4000, "db-custom-48-319488": 6000, "db-custom-N4-48-393216": 7000, "db-perf-optimized-N-32": 8000,
	"db-custom-64-425984": 9000, "db-custom-96-638976": 12000, "db-custom-N4-80-655360": 10000,
}

// fakeCampaignClock is the campaign's clock: each poll's sleep moves it on.
type fakeCampaignClock struct{ at time.Time }

func (c *fakeCampaignClock) now() time.Time { return c.at }

func (c *fakeCampaignClock) sleep(ctx context.Context, d time.Duration) error {
	c.at = c.at.Add(d)
	return ctx.Err()
}

// errFakeCampaignCrash is the campaign's pod replaced right after a create the namespace took.
var errFakeCampaignCrash = errors.New("the issue pod was replaced")

// fakeCampaignCluster is the namespace. A Job runs for polls reads of its status (one fewer where
// "fast", twenty times as many where "slow") and then ends as outcomes give its shape and kind's
// attempt ("pass" where none is given); its files are what cluster.sh's Job writes to its log for
// its args, a copy frozen frozenBefore[COPY] before its end (a minute where none is given). A run
// with --pause-after-measured waits after its measured step, its status reads not moving it on,
// until it is resumed or its --pause-max passes. Its ResourceQuota holds storage bytes (none where
// 0) and claims (none where 0), other claims holding otherUsed: a made Job's hub claims count from
// its first status read to its end (a run's three of --hub-claim-bytes in whole GiB, a copy's three
// of 20 GiB). It fails the test where a Job is made with no record of it in the campaign's state,
// where one run is made twice, or where the Jobs under way could claim past the quota.
type fakeCampaignCluster struct {
	t        *testing.T
	state    string
	clock    *fakeCampaignClock
	polls    int
	outcomes map[string][]string
	attempts map[string]int
	jobs     map[string]*fakeCampaignJob
	creates  []string
	runs     map[string]string
	disks    map[string]string
	crashAt  int
	// crashWhen, where given, replaces the pod at the first create whose state it holds for.
	crashWhen func(*campaignState) bool
	// atOnce is the most shape Jobs made and not yet ended at one time, in each wave; peak in all, and
	// peakLarger while a run of the larger fleet runs.
	atOnce           map[string]int
	peak, peakLarger int
	// yields are the steps each run was told to end early, steps the prewarm step a runner is in where
	// not its first, and resumes when each run was resumed after its measured step.
	yields       map[string]string
	fixRooms     map[string]string
	steps        map[string]string
	resumes      map[string]time.Time
	frozenBefore map[string]time.Duration
	storage      float64
	claims       float64
	otherUsed    float64
}

type fakeCampaignJob struct {
	args      []string
	role      string
	shape     string
	kind      shapeRunKind
	outcome   string
	reads     int
	createdAt time.Time
	ended     bool
	endedAt   time.Time
	pausedAt  time.Time
	resumed   bool
}

func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// claim is the storage and the claims Job j's hub holds while it runs.
func (j *fakeCampaignJob) claim() (float64, int) {
	switch {
	case j.role == campaignRoleShape && argAfter(j.args, "--hub-claim-bytes") != "":
		n, _ := strconv.ParseFloat(argAfter(j.args, "--hub-claim-bytes"), 64)
		return 3 * math.Ceil(n/(1<<30)) * (1 << 30), 3
	case j.role == campaignRoleShape || j.role == campaignRolePrepare || j.role == campaignRoleDerive:
		return 3 * 20 << 30, 3
	}
	return 0, 0
}

// measured is whether run j's measured step ended: at its first status read, or, where it
// "measures-late", at its eighth, after a host's two attempts at a check; a Job that fails never does.
func (j *fakeCampaignJob) measured() bool {
	return j.reads >= map[bool]int{true: 8, false: 1}[j.outcome == "measures-late"] && j.outcome != "slow" && j.outcome != "job-fails"
}

// paused is whether run j waits after its measured step, its --pause-max not passed.
func (f *fakeCampaignCluster) paused(j *fakeCampaignJob) bool {
	if !slices.Contains(j.args, "--pause-after-measured") || !j.measured() || j.resumed || j.ended {
		return false
	}
	if j.pausedAt.IsZero() {
		j.pausedAt = f.clock.now()
	}
	most, err := time.ParseDuration(argAfter(j.args, "--pause-max"))
	if err != nil {
		f.t.Errorf("a run pauses with --pause-max %q: %v", argAfter(j.args, "--pause-max"), err)
	}
	if f.clock.now().Sub(j.pausedAt) >= most {
		j.resumed = true
		return false
	}
	return true
}

func (f *fakeCampaignCluster) Create(_ context.Context, name string, args []string) error {
	if _, ok := f.jobs[name]; ok {
		return fmt.Errorf("jobs.batch %q already exists", name)
	}
	st, err := readCampaignState(f.state)
	if err != nil {
		f.t.Fatalf("the campaign made the Job %s with no state: %v", name, err)
	}
	if st.Estimate == nil && !st.Config.RecallOnly {
		f.t.Errorf("the campaign made the Job %s before it posted its instance-hours and their price", name)
	}
	i := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name })
	if i < 0 {
		f.t.Errorf("the campaign made the Job %s before its state recorded it", name)
		return nil
	}
	rec := st.Jobs[i]
	if rec.Role == campaignRoleRecall {
		if why := fakeRecallRefusal(args); why != "" {
			f.t.Errorf("cluster.sh recall refuses %v: %s", args, why)
			return errors.New(why)
		}
	}
	var key []string
	for k := 0; k < len(args); k++ {
		if args[k] == "--instance-part" || args[k] == "--delete-after" {
			k++
			continue
		}
		key = append(key, args[k])
	}
	run := strings.Join(key, " ")
	if other, ok := f.runs[run]; ok && rec.Role != campaignRoleRecall {
		f.t.Errorf("the run of the Job %s was made again as the Job %s", other, name)
	}
	f.runs[run] = name
	j := &fakeCampaignJob{args: slices.Clone(args), role: rec.Role, shape: rec.Shape, kind: rec.Kind, outcome: "pass", createdAt: f.clock.now()}
	who := rec.Shape + "/" + string(rec.Kind)
	switch rec.Role {
	case campaignRolePrepare, campaignRoleDerive:
		who = rec.Copy
	case campaignRoleRecall:
		who = rec.Role + "/" + rec.Copy
	}
	if n := f.attempts[who]; n < len(f.outcomes[who]) {
		j.outcome = f.outcomes[who][n]
	}
	f.attempts[who]++
	f.jobs[name] = j
	held := f.otherUsed
	for _, other := range f.jobs {
		if b, _ := other.claim(); !other.ended {
			held += b
		}
	}
	if f.storage > 0 && held > f.storage {
		f.t.Errorf("with the Job %s made, the Jobs under way may claim %.0f bytes beside the other claims, past the quota's %.0f", name, held, f.storage)
	}
	if rec.Role == campaignRoleShape {
		wave, running, larger := 0, 0, false
		for _, other := range f.jobs {
			if other.role == campaignRoleShape && !other.ended {
				running++
				larger = larger || argAfter(other.args, "--api-replicas") == "6"
				if argAfter(other.args, "--wave") == argAfter(args, "--wave") {
					wave++
				}
			}
		}
		f.atOnce[argAfter(args, "--wave")] = max(f.atOnce[argAfter(args, "--wave")], wave)
		f.peak = max(f.peak, running)
		if larger {
			f.peakLarger = max(f.peakLarger, running)
		}
	}
	f.creates = append(f.creates, name)
	if len(f.creates) == f.crashAt || (f.crashWhen != nil && f.crashWhen(st)) {
		f.crashWhen = nil
		return errFakeCampaignCrash
	}
	return nil
}

func (f *fakeCampaignCluster) Status(_ context.Context, name string) (campaignJobStatus, error) {
	j, ok := f.jobs[name]
	if !ok {
		return campaignJobStatus{State: jobAbsent}, nil
	}
	polls := map[string]int{"fast": f.polls - 1, "slow": 20 * f.polls, "measures-late": 8 + f.polls, "last-ends-after-measured": 40 * f.polls}[j.outcome]
	if polls == 0 {
		polls = f.polls
	}
	paused := f.paused(j)
	switch {
	case j.ended:
	case paused && j.outcome == "ends-paused":
		j.ended, j.endedAt = true, f.clock.now()
	case paused:
		return campaignJobStatus{State: jobRunning}, nil
	case j.reads < polls:
		j.reads++
		return campaignJobStatus{State: jobRunning}, nil
	default:
		j.ended, j.endedAt = true, f.clock.now()
	}
	if j.outcome == "job-fails" || j.outcome == "ends-paused" || strings.HasSuffix(j.outcome, "ends-after-measured") {
		return campaignJobStatus{State: jobFailed, Reason: "BackoffLimitExceeded: Job has reached the specified backoff limit"}, nil
	}
	return campaignJobStatus{State: jobSucceeded}, nil
}

// Yield records the step a run was told to end early, the prewarm step its runner is in: its shape's
// in steps where given there ("" for none), else its first; none before its measured step ended or
// while it pauses after it.
func (f *fakeCampaignCluster) Yield(_ context.Context, name string) (string, error) {
	j, ok := f.jobs[name]
	if !ok || j.ended {
		f.t.Errorf("the campaign told the Job %s, not running, to end its step", name)
		return "", nil
	}
	first, _, _ := strings.Cut(argAfter(j.args, "--prewarm"), ":")
	step, given := f.steps[j.shape]
	if !given {
		step = "prewarm-" + first
	}
	if first == "" || step == "" || !j.measured() || f.paused(j) {
		return "", nil
	}
	f.yields[name] = step
	return step, nil
}

// FixRoom records the step a run was told to end for a named fix's room, as Yield records its own.
func (f *fakeCampaignCluster) FixRoom(ctx context.Context, name string) (string, error) {
	step, err := f.Yield(ctx, name)
	if step != "" {
		delete(f.yields, name)
		f.fixRooms[name] = step
	}
	return step, err
}

func (f *fakeCampaignCluster) Paused(_ context.Context, name string) (bool, error) {
	return f.paused(f.jobs[name]), nil
}

func (f *fakeCampaignCluster) Resume(_ context.Context, name string) error {
	if !f.paused(f.jobs[name]) {
		f.t.Errorf("the campaign resumed the run %s, which was not paused", name)
	}
	f.jobs[name].resumed, f.resumes[name] = true, f.clock.now()
	return nil
}

// Room answers the ResourceQuota's storage and claims less the other claims and every Job's hub
// claims made so far, and the claims of each Job of runs.
func (f *fakeCampaignCluster) Room(_ context.Context, runs []string) (campaignRoom, error) {
	room := campaignRoom{From: "the ResourceQuota example-quota", Bound: map[string]campaignClaims{}}
	used, count := f.otherUsed, 0
	for name, j := range f.jobs {
		if j.reads == 0 || j.ended {
			continue
		}
		b, n := j.claim()
		used, count = used+b, count+n
		if slices.Contains(runs, name) {
			room.Bound[name] = campaignClaims{Bytes: b, Count: n}
		}
	}
	if f.storage > 0 {
		free := f.storage - used
		room.Storage = &free
	}
	if f.claims > 0 {
		free := f.claims - float64(count)
		room.Claims = &free
	}
	return room, nil
}

// testHubStreams is the hub store the fake runs measure: the revisions stream, which discards new
// messages at its limit, and the events stream, which discards old ones, and the hub's
// max_file_store.
func testHubStreams(growth float64) map[string]any {
	return map[string]any{"streams": []any{
		map[string]any{"stream": "revisions", "replicas": 3, "growth_bytes_per_hour": growth / 10, "max_bytes": 10 << 30, "discard": "new"},
		map[string]any{"stream": "events", "replicas": 3, "growth_bytes_per_hour": growth, "max_bytes": -1, "discard": "old"},
	}, "max_file_store": 2 << 40}
}

func (f *fakeCampaignCluster) Fetch(_ context.Context, name string, _, _ time.Time, dir string) error {
	j := f.jobs[name]
	if j.outcome == "job-fails" {
		return nil
	}
	write := func(file string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), b, 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	a := j.args
	inst := "example-scratch-" + argAfter(a, "--instance-part") + "-a1b2c3"
	st, err := readCampaignState(f.state)
	if err != nil {
		return err
	}
	snapshot := st.Dumps[st.Jobs[slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name })].Dump-1].Snapshot
	switch a[0] {
	case campaignRolePrepare:
		// cluster.sh prepare marks and guards every restore with the files and prefixes it is given.
		for _, flag := range []string{"--mark-sql", "--guard-sql", "--neighbour-prefix", "--instance-prefix"} {
			if v := argAfter(a, flag); v == "" || strings.HasPrefix(v, "--") {
				f.t.Errorf("the prepare %s takes no %s: %v", name, flag, a)
			}
		}
		f.disks[inst] = argAfter(a, "--storage-type")
		write(shapeInstanceFile, map[string]any{"name": inst, "tier": argAfter(a, "--tier"), "edition": argAfter(a, "--edition"),
			"dataDiskType": argAfter(a, "--storage-type"), "dataDiskSizeGb": argAfter(a, "--storage-gb"), "zone": "example-zone-b", "address": "10.1.0.6"})
		frozen := cmp.Or(f.frozenBefore[st.Jobs[slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name })].Copy], time.Minute)
		before := map[bool]string{true: "passed", false: "refused"}[j.outcome == "guard-open"]
		write("prepare.json", map[string]any{"snapshot": snapshot, "instance": map[string]any{"name": inst},
			"guard_before": before, "guard_after": "passed", "mark": map[string]any{"sha256": strings.Repeat("b", 64), "instance": inst},
			"frozen_at": f.clock.now().Add(-frozen), "steps": []any{map[string]any{"step": "restore", "started_at": j.createdAt, "ended_at": f.clock.now()}}})
		write("copy.json", map[string]any{"multiple": 10})
	case campaignRoleDerive:
		f.disks[inst] = argAfter(a, "--storage-type")
		write(shapeInstanceFile, map[string]any{"name": inst, "tier": argAfter(a, "--tier"), "dataDiskType": argAfter(a, "--storage-type"), "zone": "example-zone-b"})
		write("derive.json", map[string]any{"dump_snapshot": snapshot, "finished_at": f.clock.now(),
			"disk_type": argAfter(a, "--storage-type"), "shapes": strings.Split(argAfter(a, "--shapes"), ","),
			"steps": []any{map[string]any{"step": "checkpoint", "started_at": j.createdAt, "ended_at": f.clock.now()}}})
	case campaignRoleShape:
		// A run's measured step ends once a status read saw it under way (a slow one's at its end):
		// its files come then, run-measured.json last; the rest come at its end.
		if !j.ended && !j.measured() {
			return nil
		}
		instance := map[string]any{"name": inst, "tier": argAfter(a, "--tier"), "edition": argAfter(a, "--edition"),
			"dataDiskType": f.disks[argAfter(a, "--prepared")], "dataDiskSizeGb": argAfter(a, "--storage-gb"),
			"dataCacheEnabled": slices.Contains(a, "--data-cache"), "zone": "example-zone-b", "address": "10.1.0.7", "secret": "example-login"}
		if iops := argAfter(a, "--iops"); iops != "" {
			instance["dataDiskProvisionedIops"], instance["dataDiskProvisionedThroughput"] = iops, argAfter(a, "--throughput")
		}
		write(shapeInstanceFile, instance)
		env := map[string]string{}
		for k, v := range a {
			if v == "--dispatch-env" {
				name, value, _ := strings.Cut(a[k+1], "=")
				env[name] = value
			}
		}
		wave, _ := strconv.Atoi(argAfter(a, "--wave"))
		var replayStart any = j.createdAt.Add(30 * time.Minute)
		if j.outcome == "late" {
			replayStart = nil
			write(shapeGraphsWarmFile, map[string]any{"walkable_at": nil, "gave_up": shapeGraphsWaitLate,
				"graphs": []any{map[string]any{"graph": "meaning_vectors_p_big_hnsw", "large": true, "walkable": false, "why": "residency below the bound"}}})
		} else {
			write(shapeGraphsWarmFile, map[string]any{"walkable_at": j.createdAt.Add(20 * time.Minute), "seconds_from_start": 1200, "graphs": []any{}})
			write(judgeInputFile, map[string]any{})
		}
		if argAfter(a, "--run-kind") != string(shapeKindControl) {
			write(campaignPrewarmRateFile, map[string]any{"rate_bytes_per_s": testStepOneRate})
		}
		if slices.Contains(a, "--neighbour-profile") {
			write(shapeNeighbourFile, map[string]any{"sent_share": 1.0})
		}
		if j.outcome == "no-growth" {
			write(campaignHubStoreFile, map[string]any{"streams": []any{}})
		} else {
			write(campaignHubStoreFile, testHubStreams(testHubGrowth))
		}
		rec := map[string]any{"dump_snapshot": snapshot, "copy": argAfter(a, "--prepared"), "wave": wave,
			"kind": argAfter(a, "--run-kind"), "replay_start": replayStart}
		write(campaignMeasuredFile, rec)
		if !j.ended || j.outcome == "ends-paused" || strings.HasSuffix(j.outcome, "ends-after-measured") {
			return nil
		}
		claim := map[string]any{"basis": "every_byte_sent", "bytes": 21474836480, "claim_gi": 20}
		if n := argAfter(a, "--hub-claim-bytes"); n != "" {
			claim = map[string]any{"basis": "hub_claim_bytes", "bytes": n, "claim_gi": 0}
		}
		write(shapeRecordFile, map[string]any{"dispatch_env": env, "hub_claim": claim})
		write("verbs.json", []any{})
		write(shapeRunRecordFile, rec)
		for _, item := range strings.Split(argAfter(a, "--prewarm"), ",") {
			if kind, _, _ := strings.Cut(item, ":"); kind == "restart" || kind == "stop" {
				write("prewarm-"+kind+".json", map[string]any{})
			}
		}
		write("related-checks.json", map[string]any{})
	case campaignRoleRecall:
		if j.outcome == "recall-absent" {
			return nil
		}
		rec := fakeRecallRecord(j.outcome, a)
		rec["instance"], rec["started_at"], rec["ended_at"], rec["took_s"] = argAfter(a, "--instance"), j.createdAt, f.clock.now(), f.clock.now().Sub(j.createdAt).Seconds()
		write(campaignRecallFile, rec)
	}
	return nil
}

// fakeRecallRefusal is why cluster.sh recall refuses args, "" where it takes them.
func fakeRecallRefusal(args []string) string {
	binary, command := argAfter(args, "--check-binary"), argAfter(args, "--command-file")
	file := func(path string) bool { _, err := os.Stat(path); return err == nil }
	switch {
	case !regexpClusterSeconds.MatchString(argAfter(args, "--deadline")):
		return "--deadline D is required, a whole number of s, m or h"
	case !campaignFullCommit(argAfter(args, "--check-commit")):
		return "--check-commit SHA is required, 40 hex characters"
	case (binary == "") == (command == ""):
		return "one of --check-binary FILE and --command-file FILE is required"
	case binary != "" && (!file(binary) || slices.Contains(args, "--check-input")):
		return "--check-binary is a file, and reads no --check-input beside it"
	case command != "" && !file(command):
		return "--command-file is not a file"
	}
	dsn := cmp.Or(argAfter(args, "--check-dsn-env"), "DATABASE_URL")
	for k := range len(args) - 1 {
		switch name, _, ok := strings.Cut(args[k+1], "="); {
		case args[k] == "--check-input" && !file(args[k+1]):
			return "--check-input " + args[k+1] + " is not a file"
		case args[k] == "--check-env" && (!ok || name == dsn):
			return "--check-env " + args[k+1] + " is not NAME=VALUE apart from the DSN's name"
		}
	}
	return ""
}

var regexpClusterSeconds = regexp.MustCompile(`^[1-9][0-9]*[smh]$`)

// fakeRecallRecord is the recall.json cluster.sh recall writes for a check run with args that ends
// as outcome gives: the check's real lines (its doc's section 4), an M line naming the head, main and
// multiple it was given, a K line for each kind's two forms at the depths passed (1000 where none
// is), its V line and its wrapper's E line, read as recall_outcome reads them. "recall-none" exits 2
// with no V line, "recall-cut" is cut at its deadline, "recall-other-head" names another head in its
// M line, "recall-other-depths" walks at depths other than those passed,
// "recall-walked-without-graph" walks a slice of documents without its graph and
// "recall-unknown-verdict" prints a verdict word the check has none of. An exit 3 refuses the cap
// as the check names it (cap to psql, CB_RECALL_CAP to the Go test) before any read
// ("recall-input-fault") or after the M line ("recall-refused-after-m"), or in the other check's form
// of it, which this one was not passed ("recall-refused-unpassed"); "recall-error-stop" is psql's own
// stop on an error before any read, and "recall-error-after-readings" its stop once its readings
// began, with no refusal. refused_input is the name on a REFUSED|input| line wherever it is.
func fakeRecallRecord(outcome string, args []string) map[string]any {
	binary := slices.Contains(args, "--check-binary")
	refusal := map[bool]string{true: "REFUSED|input|" + campaignGoTestEnv + "CAP", false: "REFUSED|input|cap"}
	env, depths := map[string]string{}, map[string]float64{}
	var argv []string
	for k := range len(args) - 1 {
		switch args[k] {
		case "--check-env":
			name, v, _ := strings.Cut(args[k+1], "=")
			env[name] = v
		case "--check-arg":
			argv = append(argv, args[k+1])
		}
	}
	for k := range len(argv) - 1 {
		name, v, _ := strings.Cut(argv[k+1], "=")
		if n, err := strconv.ParseFloat(v, 64); argv[k] == "-v" && err == nil && slices.Contains(campaignDepthNames(), name) {
			depths[name] = n
		}
	}
	head := env["HEAD_SHA"]
	if outcome == "recall-other-head" {
		head = strings.Repeat("f", 40)
	}
	verdict := cmp.Or(map[string]string{"recall-miss": "miss", "recall-no_proof": "no_proof", "recall-" + shapeRecallControlNeverFalls: "no_proof",
		"recall-invalid": "invalid", "recall-walked-without-graph": "invalid", "recall-unknown-verdict": "maybe"}[outcome], "pass")
	lines := []string{fmt.Sprintf("M|head|%s|main|%s|multiple|%s", head, env["MAIN_SHA"], env["COPY_MULTIPLE"])}
	var readings []any
	for _, kind := range campaignDepthKinds {
		for _, form := range []string{"every", "one"} {
			l, d := cmp.Or(depths[kind+"_l"], 1000), cmp.Or(depths[kind+"_d"], 1000)
			if form == "one" {
				l, d = cmp.Or(depths[kind+"_one"], 1000), cmp.Or(depths[kind+"_one"], 1000)
			}
			if outcome == "recall-other-depths" {
				l++
			}
			walked, mean := 0, 0.995
			if outcome == "recall-walked-without-graph" && kind == "document" {
				walked = 1
			}
			if verdict == "miss" && kind == "comment" {
				mean = 0.97
			}
			lines = append(lines, fmt.Sprintf("K|%s|none|%s|%g|%g|100|0|4|0|%d|0|4|0|20|20|%g|0.95|halving_1|%g|%g|40|0.90|0.80|%s",
				kind, form, l, d, walked, mean, l/2, d/2, map[bool]string{true: "miss", false: "pass"}[mean < 0.99]))
			readings = append(readings, map[string]any{"kind": kind, "case": "none", "form": form, "l": l, "d": d, "ef_search": 100,
				"walked_without_graph": walked, "graphs_not_as_specified": 0, "queries": 20, "mean": mean, "lowest": 0.95})
		}
	}
	lines = append(lines, "V|"+verdict, "E|wall_seconds|2700|exit|0")
	var exit any = 0
	reason := ""
	switch outcome {
	case "recall-input-fault":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{refusal[binary], "E|wall_seconds|1|exit|3"}, []any{}
	case "recall-refused-after-m":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{lines[0], refusal[binary], "E|wall_seconds|60|exit|3"}, []any{}
	case "recall-refused-unpassed":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{refusal[!binary], "E|wall_seconds|1|exit|3"}, []any{}
	case "recall-error-stop":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{`psql:meaning-recall-check.sql:40: ERROR:  relation "copy_scratch.marker" does not exist`, "E|wall_seconds|1|exit|3"}, []any{}
	case "recall-error-after-readings":
		exit, reason, verdict = 3, "the check exited 3", ""
		lines, readings = append(slices.Clone(lines[:3]), `psql:meaning-recall-check.sql:212: ERROR:  canceling statement due to statement timeout`, "E|wall_seconds|900|exit|3"), readings[:2]
	case "recall-none":
		exit, reason = 2, "the check exited 2"
		lines, readings = []string{"psql: error: connection to server failed", "E|wall_seconds|2|exit|2"}, []any{}
	case "recall-cut":
		exit, reason = nil, "the Job was cut at its deadline"
		lines, readings, verdict = lines[:3], readings[:2], ""
	case "recall-other-head":
		reason = "its M line is not the run the check was given: head " + head + " where " + env["HEAD_SHA"] + " was given"
	case "recall-other-depths":
		reason = "readings at depths other than those passed"
	case "recall-unknown-verdict":
		reason = `the verdict "maybe" is none of pass, miss, no_proof and invalid`
	}
	var refused any
	for _, l := range lines {
		if name, ok := strings.CutPrefix(l, "REFUSED|input|"); ok && refused == nil {
			refused = name
		}
	}
	rec := map[string]any{"check": map[string]any{"kind": map[bool]string{true: "binary", false: "psql"}[binary],
		"sha256": strings.Repeat("a", 64), "server_commit": argAfter(args, "--check-commit")},
		"exit_status": exit, "depths_passed": depths, "readings": readings, "controls": []any{}, "errors": []any{}, "unparsed": []any{},
		"post": lines, "output_tail": lines, "reason": nil, "verdict": nil, "outcome": map[string]string{"pass": shapeRecallPass, "miss": shapeRecallMiss,
			"no_proof": shapeRecallControlNeverFalls, "invalid": shapeRecallInvalid}[verdict],
		"refused_input": refused}
	if verdict != "" && exit != nil {
		rec["verdict"] = verdict
	}
	if reason != "" {
		rec["outcome"], rec["reason"] = shapeRecallNoResult, reason
	}
	return rec
}

// fakeCampaignTools are the issue pod's commands: judge, neighbour-cpu and shape-price give what
// the runs' outcomes and testCampaignPrices say, and shapes-report and campaign-plan are loadgen's,
// each shapes-report's and campaign-plan's args kept in reports and plans; the store migrations
// that name related_checks are migrations, at every commit; each build of the check's Go test is
// kept in builds, its binary a file naming its commits and architecture, and one whose test files
// come from a commit unbuildable names, into another commit's tree, does not build; the Go test's
// own files at a commit are testFiles', else testRecallTestFiles.
type fakeCampaignTools struct {
	cluster  *fakeCampaignCluster
	help     string
	unruled  []string
	catalogs int
	// depths are each head commit's depth constant.
	depths     map[string]int64
	reports    [][]string
	plans      [][]string
	migrations map[string]string
	// judged are the runs judged, each with the time it was.
	judged      map[string]time.Time
	builds      [][]string
	testFiles   map[string]map[string]string
	unbuildable map[string]bool
}

// testRecallTestFiles are the Go test's own files at a commit that changed none of them.
var testRecallTestFiles = map[string]string{campaignRecallTestFiles[0]: "func TestMeaningRecallCheck(t *testing.T) {}\n",
	campaignRecallTestFiles[1] + "queries.json": "[]\n"}

func (f *fakeCampaignTools) BuildRecallTest(_ context.Context, repo, server, from string, files []string, pkg, goarch, lock, out string) error {
	f.builds = append(f.builds, []string{repo, server, from, strings.Join(files, ","), pkg, goarch, lock, out})
	if f.unbuildable[from] && from != server {
		return fmt.Errorf("go test -c: %s's test files from %s do not build: undefined: meaningVectorWalkDepthV2", server, from)
	}
	return os.WriteFile(out, []byte("test binary of "+pkg+" at "+server+" with its test from "+from+" for "+goarch+"\n"), 0o755)
}

func (f *fakeCampaignTools) RecallTestFiles(_ context.Context, repo, commit string, paths []string) (map[string]string, error) {
	files, ok := f.testFiles[commit]
	if !ok {
		files = testRecallTestFiles
	}
	out := map[string]string{}
	for _, p := range paths {
		n := len(out)
		for name, text := range files {
			if name == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(name, p)) {
				sum := sha256.Sum256([]byte(text))
				out[name] = hex.EncodeToString(sum[:])
			}
		}
		if len(out) == n {
			return nil, fmt.Errorf("%s names no file at %s in %s", p, commit, repo)
		}
	}
	return out, nil
}

func (f *fakeCampaignTools) StoreMigrations(_ context.Context, repo, commit string) (map[string]string, error) {
	if repo == "" || commit == "" {
		f.cluster.t.Errorf("the store migrations of %q in %q, not of the head's commit in -repo", commit, repo)
	}
	return f.migrations, nil
}

func (f *fakeCampaignTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	write := func(path string, v any) (int, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return 0, err
		}
		return 0, os.WriteFile(path, b, 0o644)
	}
	switch args[0] {
	case "judge":
		// The judge holds a run to its own shape's disk limits, and only the head's build to the
		// named changes.
		st, err := readCampaignState(f.cluster.state)
		if err != nil {
			return 0, err
		}
		table, err := readShapeTable(st.Config.Table)
		if err != nil {
			return 0, err
		}
		job := st.Jobs[slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == argAfter(args, "-job") })]
		f.judged[job.Name] = f.cluster.clock.now()
		shape, err := (&campaign{table: table}).shapeOf(job.Shape)
		if err != nil {
			return 0, err
		}
		named := ""
		if job.Kind != shapeKindControl {
			named = st.Config.NamedChanges
		}
		for flag, want := range map[string]float64{"-read-limit-iops": shape.ReadLimitIOPS, "-read-limit-mibps": shape.ReadLimitMiBps,
			"-write-limit-iops": shape.WriteLimitIOPS, "-write-limit-mibps": shape.WriteLimitMiBps} {
			if got, _ := strconv.ParseFloat(argAfter(args, flag), 64); got != want {
				f.cluster.t.Errorf("judge of %s's %s run took %s %q, not its shape's %g", job.Shape, job.Kind, flag, argAfter(args, flag), want)
			}
		}
		if got := argAfter(args, "-named-changes"); got != named {
			f.cluster.t.Errorf("judge of %s's %s run took -named-changes %q, want %q", job.Shape, job.Kind, got, named)
		}
		lines := passingLines()
		switch f.cluster.jobs[argAfter(args, "-job")].outcome {
		case "fail":
			lines = withLine(lines, gatedLine(measureDBCPUP95, measureFail))
		case "void-cpu":
			lines = append(lines, voidLine("void.dispatch.dispatch-a.cpu_p95", measureFail))
		}
		lines = append(lines, testMeasure(measureDiskTenfoldGiB, 6999.2), testMeasure(measureDiskReadIOPS+".max_1m", 50000),
			testMeasure(measureDiskWriteIOPS+".max_1m", 10000), testMeasure(measureDiskReadBytes+".max_1m", 600<<20),
			testMeasure(measureDiskWriteBytes+".max_1m", 100<<20))
		// The judge reads the build the run served: the dump's head, or the base on its control.
		commit := st.Dumps[job.Dump-1].ServerCommit
		if job.Kind == shapeKindControl {
			commit = testBaseCommit
		}
		return write(filepath.Join(argAfter(args, "-step"), reportFile), report{Schema: reportSchema, Run: reportRun{ServerCommit: commit}, Measures: lines})
	case "neighbour-schema":
		if argAfter(args, "-profile") == "" || argAfter(args, "-repo") == "" || argAfter(args, "-schema-at") == "" {
			f.cluster.t.Errorf("neighbour-schema %v reads no profile, repository or release", args)
		}
		return write(argAfter(args, "-out"), map[string]any{"sets": []any{}})
	case "neighbour-cpu":
		return write(argAfter(args, "-out"), map[string]any{})
	case "shape-price":
		// shape-price prices from the SKU list the campaign stored, and refuses any other.
		st, err := readCampaignState(f.cluster.state)
		if err != nil {
			return 0, err
		}
		if _, statErr := os.Stat(argAfter(args, "-catalog")); st.Catalog == nil || argAfter(args, "-catalog") != st.Catalog.File || statErr != nil {
			f.cluster.t.Errorf("shape-price %v does not price from the campaign's stored catalog", args)
			return 2, nil
		}
		// The alone case's neighbours' own instance, priced from the calibration's tier and its profile.
		price := 250.0
		if tier := argAfter(args, "-neighbour-tier"); tier != "" &&
			(tier != st.Config.NeighbourTier || argAfter(args, "-neighbour-profile") != st.Config.NeighbourProfile || slices.Contains(args, "-group")) {
			f.cluster.t.Errorf("shape-price %v does not price the campaign's neighbour tier with its profile", args)
			return 2, nil
		}
		if in := argAfter(args, "-instance"); in != "" {
			var inst struct {
				Tier     string `json:"tier"`
				DiskType string `json:"dataDiskType"`
				Settings struct {
					Tier string `json:"tier"`
				} `json:"settings"`
			}
			b, err := os.ReadFile(in)
			if err != nil {
				return 0, err
			}
			if err := json.Unmarshal(b, &inst); err != nil {
				return 0, err
			}
			price = testCampaignPrices[inst.Tier+inst.Settings.Tier]
			// A run is priced at its judged disk at ten times, and on Hyperdisk at its peak too.
			if inst.Tier != "" {
				peak := []string{argAfter(args, "-peak-iops"), argAfter(args, "-peak-mibps")}
				want := []string{"", ""}
				if inst.DiskType == tableDiskHyperdisk {
					want = []string{"60000", "700"}
				}
				if argAfter(args, "-disk-gb") != "7000" || !slices.Equal(peak, want) {
					f.cluster.t.Errorf("shape-price %v prices a run at other than its readings' disk and peak", args)
				}
			}
		}
		return write(argAfter(args, "-out"), map[string]any{"monthly_usd": map[string]any{
			"zonal": map[string]any{"total": price / 2}, "regional": map[string]any{"total": price}}})
	case "shapes-report":
		f.reports = append(f.reports, slices.Clone(args))
	case "campaign-plan":
		f.plans = append(f.plans, slices.Clone(args))
	}
	return podCampaignTools{}.Loadgen(ctx, args)
}

func (f *fakeCampaignTools) HarnessHelp(context.Context, string) (string, error) { return f.help, nil }

// testBaseCommit is the main commit the head's build merged; testOlderMainCommit an older main
// commit, an ancestor of the head's that is not its merge base.
const (
	testBaseCommit      = "5b1f0c2a9d3e4f6a7b8c9d0e1f2a3b4c5d6e7f80"
	testOlderMainCommit = "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"
)

func (f *fakeCampaignTools) MergeBase(_ context.Context, repo, commit string) (string, error) {
	if repo == "" || commit == "" {
		f.cluster.t.Errorf("git merge-base of %q in %q, not of the head's commit in -repo", commit, repo)
	}
	return testBaseCommit, nil
}

// ImageDigest answers the registry's image of every commit.
func (f *fakeCampaignTools) ImageDigest(_ context.Context, image, tag string) (string, error) {
	return image + "-" + tag + testDigest, nil
}

func (f *fakeCampaignTools) UnruledTables(context.Context, string) ([]string, error) {
	return f.unruled, nil
}

// testMeaningBounds is meaning-bounds' output at the head's commit: the bounds, one of each
// comparison, then the record.
const testMeaningBounds = "-bound ask_part>10000 -bound issue>=5100\n{\"commit\": \"0123456789abcdef\", \"bounds\": {\"ask_part\": {\"bound\": 10000, \"large_when\": \">\"}, \"issue\": {\"bound\": 5100, \"large_when\": \">=\"}}}\n"

// MeaningBounds answers testMeaningBounds' bounds at every commit, with each named constant at the
// commit's depth.
func (f *fakeCampaignTools) MeaningBounds(_ context.Context, _, _, commit string, constants []string) (string, error) {
	values := map[string]any{}
	for _, name := range constants {
		values[name] = map[string]any{"value": f.depths[commit], "decl": "var", "file": "packages/envoy/internal/dispatch/api/search.go", "symbol": name}
	}
	first, rest, _ := strings.Cut(testMeaningBounds, "\n")
	var rec map[string]any
	if err := json.Unmarshal([]byte(rest), &rec); err != nil {
		return "", err
	}
	rec["commit"], rec["constants"] = commit, values
	b, err := json.Marshal(rec)
	return first + "\n" + string(b) + "\n", err
}

// ListInstances answers one scratch instance left behind.
func (f *fakeCampaignTools) ListInstances(_ context.Context, _, prefix string) ([]json.RawMessage, error) {
	return []json.RawMessage{json.RawMessage(`{"name": "` + prefix + `left-behind"}`)}, nil
}

func (f *fakeCampaignTools) MemoryMax(context.Context, string, string, time.Time, time.Time) (float64, bool, error) {
	return 150 << 30, true, nil
}

// Catalog writes an empty SKU list as cluster.sh catalog would, and counts each fetch.
func (f *fakeCampaignTools) Catalog(_ context.Context, _, namespace, image, out string) error {
	if namespace != "example-namespace" || image != "example.invalid/loadtest"+testDigest {
		f.cluster.t.Errorf("cluster.sh catalog ran in namespace %q with image %q, not the campaign's", namespace, image)
	}
	f.catalogs++
	b, err := json.Marshal(map[string]any{"fetched_at": f.cluster.clock.now(), "skus": []any{}})
	if err != nil {
		return err
	}
	return os.WriteFile(out, b, 0o644)
}

// testCampaign is one campaign's inputs, its namespace and its commands, run as loadgen campaign.
type testCampaign struct {
	t       *testing.T
	state   string
	clock   *fakeCampaignClock
	cluster *fakeCampaignCluster
	tools   *fakeCampaignTools
	start   []string
	out     bytes.Buffer
}

func newTestCampaign(t *testing.T, outcomes map[string][]string) *testCampaign {
	t.Helper()
	root := t.TempDir()
	file := func(name string, v any) string {
		path := filepath.Join(root, name)
		b, ok := v.([]byte)
		if !ok {
			var err error
			if b, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	at := testCampaignSnapshot.Add(time.Hour)
	evidence := strings.Join(append(searchAnswers(at, 2, ""), searchAnswers(at, 1, markGraphCold)...), "\n")
	tc := &testCampaign{t: t, state: filepath.Join(root, "state"), clock: &fakeCampaignClock{at: at}}
	tc.cluster = &fakeCampaignCluster{t: t, state: tc.state, clock: tc.clock, polls: 2, outcomes: outcomes, attempts: map[string]int{},
		jobs: map[string]*fakeCampaignJob{}, runs: map[string]string{}, disks: map[string]string{}, atOnce: map[string]int{}, yields: map[string]string{},
		steps: map[string]string{}, resumes: map[string]time.Time{}, storage: 100 << 40, fixRooms: map[string]string{}}
	tc.tools = &fakeCampaignTools{cluster: tc.cluster, help: "usage: loadgen stub-embed\n\n  -query-delays string\n    \tproduction's query-embedding times\n",
		depths: map[string]int64{"0123456789abcdef": 3000}, judged: map[string]time.Time{}, migrations: map[string]string{
			campaignMigrations + "/20261222000000_related_checks_legs.up.sql": "ALTER TABLE related_checks ADD COLUMN cross_project_ms integer, " +
				"ADD COLUMN cross_project_dropped boolean NOT NULL DEFAULT false, ADD COLUMN cross_project_drop_reason text;\n"},
		testFiles: map[string]map[string]string{}, unbuildable: map[string]bool{}}
	tc.start = []string{"-state", tc.state, "-table", writeShapeTable(t, root, testShapeTable()),
		"-dump-bucket", "example-dumps", "-dump-prefix", "dumps/2026-12-20T06:00:00Z/", "-dump-snapshot", testCampaignSnapshot.Format(time.RFC3339),
		"-project", "example-project", "-prod-instance", "example-production", "-prod-address", "10.0.0.9",
		"-instance-prefix", "example-scratch-", "-tool-configmap", "example-tool", "-tool-key", "tool.py", "-namespace", "example-namespace",
		"-cluster-sh", filepath.Join(root, "cluster.sh"), "-image", "example.invalid/loadtest" + testDigest,
		"-dispatch-image", "example.invalid/envoy-head" + testDigest, "-base-commit", testBaseCommit,
		"-up-args", file("up-args.json", []string{"--listener-image", "example.invalid/listener" + testDigest}),
		"-replay-args", file("replay-args.json", []string{"--mix", "/example/mix.json", "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak"}),
		"-prepare-args", file("prepare-args.json", []string{"--private-projects", "none"}),
		"-aprime-sql", file("aprime.sql", []byte("select 1;\n")), "-neighbour-profile", file("profile.json", map[string]any{}),
		"-neighbour-tier", file("neighbour-cpu.json", map[string]any{"tier": map[string]any{"name": "db-custom-8-32768"}}),
		"-copy-tier", "db-custom-96-638976", "-hyperdisk-copy-tier", "db-custom-N4-80-655360",
		"-copy-time", "2h", "-clone", "10m", "-warmup", "30m", "-window", "1h", "-scope-bytes", "3.6e12", "-cold-read-rate", "2e9",
		"-prewarm-duration", "20m", "-prewarm-at", "5m", "-harness-loadgen", filepath.Join(root, "loadgen"),
		"-degraded-mark-evidence", file("request-lines.log", []byte(evidence)), "-rules-seed-dsn-file", file("seed.dsn", []byte("postgres://example.invalid/seed\n")),
		"-named-changes", file("named-changes.json", []any{}), "-server-commit", "0123456789abcdef", "-repo", root,
		"-neighbour-schema-args", file("neighbour-schema-args.json", []string{"-schema-at", "0123456789abcdef"}),
		"-recall-command", file("meaning-recall-check.sh", []byte("psql -X -f meaning-recall-check.sql \"$COPY_DSN\"\n")),
		"-recall-input", file("meaning-recall-check.sql", []byte("select 1;\n")), "-recall-input", file("meaning-recall-worker.sql", []byte("select 2;\n")),
		"-recall-source", "dispatch://example/artifact/meaning-recall-check-sh@v1", "-recall-commit", testRecallCommit, "-recall-time", "20m",
		"-neighbour-prefix", "example_neighbour_", "-mark-sql", file("mark-0a.sql", []byte("select 'mark';\n")), "-mark-source", "dispatch://example/artifact/mark@v1",
		"-guard-sql", file("guard-g1.sql", []byte("select 'guard';\n")), "-guard-source", "dispatch://example/artifact/guard@v1",
		"-poll", "10m", "-hub-growth", file("hub-growth.json", testHubStreams(testHubGrowth))}
	for _, name := range campaignCheckNames() {
		tc.start = append(tc.start, "-depth-constant", name+"=api."+name)
	}
	files, err := psqlRecallFiles(argAfter(tc.start, "-recall-command"), checkArgs(tc.start, "-recall-input"))
	if err != nil {
		t.Fatal(err)
	}
	tc.start = append(tc.start, "-recall-dry-run", testDryRunProof(t, root, &campaignRecallVersion{Files: files, Time: campaignDuration(20 * time.Minute)}, false))
	return tc
}

// testDryRunProof writes into dir a dry run's dry-run-check.json for the check version v, the Go
// test's where goTest, with every input a campaign of it passes, and gives its path.
func testDryRunProof(t *testing.T, dir string, v *campaignRecallVersion, goTest bool) string {
	t.Helper()
	b, err := json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(goTest, v), RecallTime: v.Time, Record: "recall-record.json"})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, campaignDryRunCheckFile), b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, campaignDryRunCheckFile)
}

// testGoTestServer is the full server commit a Go test campaign runs at, and testGoTestName its test.
const (
	testGoTestServer = "0123456789abcdef0123456789abcdef01234567"
	testGoTestName   = "TestMeaningRecallCheck"
)

// newTestGoTestCampaign is newTestCampaign's campaign with the Go test in place of the psql
// reference, at testGoTestServer, for arm64 under a build lock of its own, started with a dry run's
// record of the test's own files at dryRunAt.
func newTestGoTestCampaign(t *testing.T, outcomes map[string][]string, dryRunAt string) *testCampaign {
	t.Helper()
	tc := newTestCampaign(t, outcomes)
	tc.tools.depths[testGoTestServer] = 3000
	tc.start = dropFlags(tc.start, "-recall-command", "-recall-input", "-recall-source", "-recall-commit", "-recall-dry-run")
	tc.start[slices.Index(tc.start, "-server-commit")+1] = testGoTestServer
	files, err := tc.tools.RecallTestFiles(context.Background(), "", dryRunAt, campaignRecallTestFiles)
	if err != nil {
		t.Fatal(err)
	}
	tc.start = append(tc.start, "-recall-test-package", "github.com/sjawhar/envoy/internal/dispatch/api", "-recall-test-run", testGoTestName,
		"-recall-goarch", "arm64", "-recall-build-lock", filepath.Join(t.TempDir(), "build.lock"),
		"-recall-test-switch", "dispatch://example/comment/go-test-replaces-the-command",
		"-recall-dry-run", testDryRunProof(t, t.TempDir(), &campaignRecallVersion{Files: files, Time: campaignDuration(20 * time.Minute)}, true))
	return tc
}

// testRecallCommit is the commit the check's psql reference came from.
const testRecallCommit = "7302730273027302730273027302730273027302"

// testCampaignBound is the wall time a test campaign's run of the command may take: one that spins
// without ending its dump fails by it instead of hanging, its polls and shapes-report calls refused.
const testCampaignBound = time.Minute

func (tc *testCampaign) run(args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	return campaignCommand(ctx, args, campaignDeps{out: &tc.out, tools: tc.tools, now: tc.clock.now, sleep: tc.clock.sleep,
		kube: func(campaignConfig) campaignCluster { return tc.cluster }})
}

// table is the shape table the campaign keeps in its state.
func (tc *testCampaign) table() shapeTable {
	tc.t.Helper()
	table, err := readShapeTable(tc.stateNow().Config.Table)
	if err != nil {
		tc.t.Fatal(err)
	}
	return table
}

func (tc *testCampaign) stateNow() *campaignState {
	tc.t.Helper()
	st, err := readCampaignState(tc.state)
	if err != nil {
		tc.t.Fatal(err)
	}
	return st
}

// shapeJobs are the state's shape Jobs as SHAPE/KIND, in the order they were recorded, of one wave
// of dump 1, or of every wave where wave is 0.
func shapeJobs(st *campaignState, wave int) []string {
	var out []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && (wave == 0 || j.Wave == wave) {
			out = append(out, j.Shape+"/"+string(j.Kind))
		}
	}
	return out
}

func jobOfState(st *campaignState, shape string, kind shapeRunKind) *campaignJob {
	for _, j := range st.Jobs {
		if j.Shape == shape && j.Kind == kind {
			return j
		}
	}
	return nil
}

func TestCampaignRunsTheFirstRunsThenTheSecondRunsWithTheirControlsAndNamesAShape(t *testing.T) {
	// The move to Hyperdisk ends a poll before wave 1's first runs: n4-48's run, whose copy was not
	// ready at the wave's start, then waits for a place.
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"fast"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Fatalf("the campaign's outcome is %+v, want prod-32 named; it printed:\n%s", st.Outcome, &tc.out)
	}
	first := shapeJobs(st, 1)
	slices.Sort(first)
	if want := []string{"alone-32/first", "ep-32-cache/first", "large-48/first", "n4-48-inrow/first", "n4-48/first", "prod-32/first", "shared-64/first"}; !slices.Equal(first, want) {
		t.Errorf("wave 1 ran %v, want both cases' first runs %v", first, want)
	}
	var wave1 []*campaignJob
	for _, name := range tc.cluster.creates {
		if j := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name }); j >= 0 && st.Jobs[j].Role == campaignRoleShape && st.Jobs[j].Wave == 1 {
			wave1 = append(wave1, st.Jobs[j])
		}
	}
	// No place waits on a copy: prod-32, last of the runs whose copy is ready, goes at once, and
	// n4-48's run is made once its copy is ready and a place frees.
	if last := wave1[len(wave1)-1]; last.Shape != "n4-48" || last.Kind != shapeKindFirst || len(wave1) != 7 ||
		!slices.ContainsFunc(wave1[:6], func(j *campaignJob) bool { return j.Shape == "prod-32" }) {
		t.Errorf("wave 1's seventh run is %s's %s run, want n4-48's first, its copy ready after the wave's start, and prod-32's among the six at once", last.Shape, last.Kind)
	}
	if b, err := os.ReadFile(st.AloneExtra); err != nil || !strings.Contains(string(b), "monthly_usd") {
		t.Errorf("the campaign priced no neighbours' instance for the alone case (%q): %v %s", st.AloneExtra, err, b)
	}
	// A shape's later runs are planned at the rate its step-1 prewarm read, the first at the dry run's.
	if j := jobOfState(st, "prod-32", shapeKindFirst); j.PlannedPrewarmS != 1800 {
		t.Errorf("prod-32's first run is planned at %g s, want 1,800, its scope at the dry run's rate", j.PlannedPrewarmS)
	}
	// Each shape's first prewarm step is its judged line, past 60 minutes: ep-32-cache's stop and
	// start in rerank scope. Every run's hub claims are its store's, sized from the dry run's growth.
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		past := []string{argAfter(args, "--prewarm-past-60"), argAfter(args, "--prewarm-past-60-size"), argAfter(args, "--prewarm-scope-bytes")}
		want := []string{"", "", ""}
		if j.Kind.firstSteps() {
			want = []string{map[bool]string{true: "stop", false: "restart"}[j.Shape == "ep-32-cache"], "", "3600000000000"}
		}
		if !slices.Equal(past, want) {
			t.Errorf("%s's %s run takes --prewarm-past-60, --prewarm-past-60-size and --prewarm-scope-bytes %q, want %q", j.Shape, j.Kind, past, want)
		}
		if j.Store == nil || argAfter(args, "--hub-claim-bytes") != strconv.FormatInt(j.Store.ClaimBytes, 10) || j.Store.Cut {
			t.Errorf("%s's %s run takes --hub-claim-bytes %q, want its full store's claim %+v", j.Shape, j.Kind, argAfter(args, "--hub-claim-bytes"), j.Store)
		}
	}
	// A prewarm step ends for each run that waits for a place: n4-48's first run.
	if len(tc.cluster.yields) == 0 {
		t.Errorf("no run was told to end its prewarm step, though n4-48's first run waited for a place")
	}
	for name, step := range tc.cluster.yields {
		if j := jobOfName(st, name); j.Yielded != step || step != "prewarm-"+argAfter(tc.cluster.jobs[name].args, "--prewarm-past-60") {
			t.Errorf("the run %s was told to end its step %s, and records %q, want its step past 60 minutes", name, step, j.Yielded)
		}
	}
	if j := jobOfState(st, "prod-32", shapeKindSecond); j.PlannedPrewarmS != 1200 {
		t.Errorf("prod-32's second run is planned at %g s, want 1,200, its scope at the rate its first run read", j.PlannedPrewarmS)
	}
	if tc.cluster.atOnce["1"] != 6 || len(first) != 7 {
		t.Errorf("wave 1 ran %d of its %d runs at once, want six and the seventh once a place freed", tc.cluster.atOnce["1"], len(first))
	}
	var second []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && (j.Kind == shapeKindSecond || j.Kind.control()) {
			second = append(second, j.Shape+"/"+string(j.Kind))
		}
	}
	slices.Sort(second)
	if want := []string{"alone-32/control", "alone-32/control-delay", "alone-32/second", "prod-32/control", "prod-32/control-delay", "prod-32/second"}; !slices.Equal(second, want) {
		t.Errorf("the campaign ran %v after the first runs, want each case's cheapest passing shape's second run, each with its two controls: %v", second, want)
	}
	if all := shapeJobs(st, 0); len(all) != 13 {
		t.Errorf("the campaign ran %v, want the first runs and the second runs with their controls alone", all)
	}
	// The decision that makes the second runs is taken once the first runs ended their measured step,
	// their later steps going on; each run is still followed to its end, and the campaign's outcome
	// waits for every run's end.
	i := slices.IndexFunc(st.Decisions, func(x campaignDecision) bool {
		return slices.ContainsFunc(x.Runs, func(r campaignPlannedRun) bool { return r.Kind == shapeKindSecond })
	})
	later := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		if !j.Measured || j.State != jobSucceeded || !j.Fetched {
			t.Errorf("the run %s is %s (measured %t, read %t), want measured and then followed to its end", j.Name, j.State, j.Measured, j.Fetched)
		}
		if ended := tc.cluster.jobs[j.Name].endedAt; i >= 0 && j.Kind == shapeKindFirst && ended.After(st.Decisions[i].At) {
			later++
		}
		if last := st.Decisions[len(st.Decisions)-1]; last.Ends == nil || tc.cluster.jobs[j.Name].endedAt.After(last.At) {
			t.Errorf("the campaign's last decision %+v came before the run %s ended", last, j.Name)
		}
	}
	if i < 0 || later == 0 {
		t.Errorf("the decisions %+v made no second run before a first run ended, want them once the first runs' measured steps ended", st.Decisions)
	}
	for _, j := range st.Jobs {
		args := tc.cluster.jobs[j.Name].args
		switch shape, _ := (&campaign{table: tc.table()}).shapeOf(j.Shape); {
		case j.Role == campaignRoleShape && slices.Contains(args, "--drop-neighbours") != (shape.Case == shapeAlone):
			t.Errorf("%s's %s run, of the %s case, takes --drop-neighbours %t", j.Shape, j.Kind, shape.Case, slices.Contains(args, "--drop-neighbours"))
		case j.Role == campaignRolePrepare && slices.Contains(args, "--neighbour-profile") != (j.Copy == tableCopyPrepared):
			t.Errorf("the copy %s's prepare takes --neighbour-profile %t, want it on the prepared copy alone", j.Copy, slices.Contains(args, "--neighbour-profile"))
		}
		if b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile)); j.Role == campaignRoleShape && j.State == jobSucceeded &&
			(err != nil || !strings.Contains(string(b), map[bool]string{true: `"layout": "A'"`, false: `"layout": "A"`}[j.Shape == "n4-48-inrow"])) {
			t.Errorf("%s's run.json holds no layout of its shape: %v %s", j.Shape, err, b)
		}
	}
	prepares := 0
	for _, name := range tc.cluster.creates[:2] {
		if tc.cluster.jobs[name].args[0] == campaignRolePrepare {
			prepares++
		}
	}
	if prepares != 2 || tc.cluster.jobs[tc.cluster.creates[2]].args[0] != campaignRoleDerive {
		t.Errorf("the campaign made %v first, want both restores at once and then the move to Hyperdisk", tc.cluster.creates[:3])
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		// cluster.sh takes a duration of one unit, so each the campaign gives is whole seconds.
		for flag, want := range map[string]string{"--warmup": "1800s", "--duration": "3600s", "--prewarm-duration": "1200s", "--prewarm-at": "300s", "--headroom-duration": "900s"} {
			if got := argAfter(args, flag); slices.Contains(args, flag) && got != want {
				t.Errorf("%s's %s run takes %s %q, want %q", j.Shape, j.Kind, flag, got, want)
			}
		}
		if !slices.Contains(args, "--warmup") || (j.Kind == shapeKindFirst && (!slices.Contains(args, "--prewarm-at") || !slices.Contains(args, "--headroom-duration"))) {
			t.Errorf("%s's %s run takes no --warmup, or as a first run no --prewarm-at or --headroom-duration: %v", j.Shape, j.Kind, args)
		}
		steps := slices.Contains(args, "--headroom") || slices.Contains(args, "--prewarm")
		switch {
		case j.Kind == shapeKindFirst && !slices.Contains(args, "--prewarm"):
			t.Errorf("%s's first run takes no restarts: %v", j.Shape, args)
		case j.Kind == shapeKindFirst && !slices.Contains(args, "--headroom"):
			t.Errorf("%s's first run takes no headroom steps though the plan keeps them: %v", j.Shape, args)
		case j.Kind != shapeKindFirst && steps:
			t.Errorf("%s's %s run takes the headroom or restart steps of a first run: %v", j.Shape, j.Kind, args)
		case j.Kind == shapeKindControl && (!slices.Contains(args, "--base-build") ||
			argAfter(args, "--dispatch-image") != "ghcr.io/cybermonklabs/legion/envoy-"+testBaseCommit+testDigest):
			t.Errorf("%s's control is not the base's build: %v", j.Shape, args)
		case j.Kind == shapeKindControlDelay && argAfter(args, "--fault-delay") != "GET /api/v1/search=2s":
			t.Errorf("%s's delay control holds no 2 s delay on search: %v", j.Shape, args)
		}
		// Every test shape's read limits are about 60,000 IOPS and 1,200 MiB/s, a quarter of
		// which holds 3 sessions at either scope.
		if j.Kind.firstSteps() {
			records := []string{"restart:DISPATCH_MEANING_PREWARM_SESSIONS=3"}
			wantScopes := []string{"graphs"}
			if j.Shape == "ep-32-cache" {
				records = []string{"stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3", "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3",
					"restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs,DISPATCH_MEANING_PREWARM_SESSIONS=3"}
				wantScopes = []string{tableScopeRerank, tableScopeRerank, "graphs"}
			}
			want := strings.Join(records, ",")
			var restarts, scopes []string
			for _, s := range j.PrewarmSessions {
				if s.Sessions != 3 || s.SessionMiBps != 87.67 || s.ProbeMs != 2 {
					t.Errorf("%s's restart %s records %+v, want 3 sessions from 87.67 MiB/s and 2 ms", j.Shape, s.Restart, s)
				}
				restarts, scopes = append(restarts, s.Restart), append(scopes, s.Scope)
			}
			if argAfter(args, "--prewarm") != want || !slices.Equal(restarts, records) || !slices.Equal(scopes, wantScopes) {
				t.Errorf("%s's first run takes --prewarm %q with the records %+v, want %q at the scopes %v", j.Shape, argAfter(args, "--prewarm"), j.PrewarmSessions, want, wantScopes)
			}
			// A first run's step 4 is planned at the dry run's 2 GB/s scaled by its 3 sessions over step 1's 8.
			if b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile)); err != nil || !strings.Contains(string(b), `"prewarm_sessions"`) ||
				!strings.Contains(string(b), `"rate_bytes_per_s": 750000000`) || !strings.Contains(string(b), `"hub_store"`) {
				t.Errorf("%s's run.json holds no prewarm sessions, no step 4 planned at 750,000,000 B/s, or no hub store: %v %s", j.Shape, err, b)
			}
		} else if j.PrewarmSessions != nil {
			t.Errorf("%s's %s run records prewarm sessions %+v, though it takes no restart", j.Shape, j.Kind, j.PrewarmSessions)
		}
		if j.Kind == shapeKindControl {
			var rec struct {
				BaseCommit    string `json:"base_commit"`
				BaseMergeBase string `json:"base_merge_base"`
			}
			b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile))
			if err == nil {
				err = json.Unmarshal(b, &rec)
			}
			if err != nil || rec.BaseCommit != testBaseCommit || rec.BaseMergeBase != testBaseCommit {
				t.Errorf("%s's control records the base %+v (%v), want the base commit and the merge base %s", j.Shape, rec, err, testBaseCommit)
			}
		}
		var bounds []string
		for k, a := range args {
			if a == "--graph-bound" {
				bounds = append(bounds, args[k+1])
			}
		}
		want := []string{"ask_part>10000", "issue>=5100"}
		if j.Kind == shapeKindControl {
			want = nil
		}
		if !slices.Equal(bounds, want) {
			t.Errorf("%s's %s run takes the graph bounds %v, want %v", j.Shape, j.Kind, bounds, want)
		}
	}
	if d := st.Dumps[0]; !slices.Equal(d.Bounds, []string{"ask_part>10000", "issue>=5100"}) || !json.Valid(d.BoundsRecord) {
		t.Errorf("the dump keeps the bounds %v and the record %s, want meaning-bounds'", d.Bounds, d.BoundsRecord)
	}
	for _, cp := range st.Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Job].args
		if slices.Contains(args, "--neighbour-profile") && (st.NeighbourSchema == "" || argAfter(args, "--neighbour-schema") != st.NeighbourSchema) {
			t.Errorf("the copy %s makes the neighbour databases with no --neighbour-schema of the campaign's: %v", cp.Key, args)
		}
		if len(cp.StepMemory) == 0 || cp.StepMemory[0].MaxBytes == nil {
			t.Errorf("the copy %s keeps no highest memory of its steps: %+v", cp.Key, cp.StepMemory)
		}
	}
	// Each copy's recall check ran once, on the clone of the copy's first run at the head's build to
	// pause after its measured step, resumed once the check ended; no run kept its clone, and the
	// base's control never paused.
	for _, cp := range st.Dumps[0].Copies {
		rc := cp.Recall
		if rc == nil || rc.Passed == nil || !*rc.Passed || len(rc.Attempts) != 1 || rc.ServerCommit != "0123456789abcdef" || rc.Depths["issue_l"] != 3000 || len(rc.Depths) != 22 {
			t.Errorf("the copy %s's recall check is %+v, want one that passed on the head's commit at its depth", cp.Key, rc)
			continue
		}
		a := rc.Attempts[0]
		host, recall := tc.cluster.jobs[a.Host], tc.cluster.jobs[a.Job]
		switch {
		case host == nil || recall == nil:
			t.Errorf("the copy %s's recall check made the Jobs %+v", cp.Key, a)
		case !slices.Contains(host.args, "--pause-after-measured") || !(parseTestDuration(argAfter(host.args, "--pause-max")) >= 2*(20+30)*time.Minute+15*time.Minute) || argAfter(host.args, "--prepared") != cp.Instance:
			t.Errorf("the copy %s's recall host %s does not pause on its clone of the copy for two attempts of the check's 20 minutes and half an hour, and their start: %v", cp.Key, a.Host, host.args)
		case recall.args[0] != campaignRoleRecall || argAfter(recall.args, "--instance") != a.Instance || argAfter(recall.args, "--command-file") != st.Config.RecallCommand ||
			argAfter(recall.args, "--instance-file") != filepath.Join(jobOfName(st, a.Host).Dir, shapeInstanceFile):
			t.Errorf("the copy %s's recall Job %v does not run the command on the host's clone %s and its instance line", cp.Key, recall.args, a.Instance)
		case len(a.Job) > 30 || jobOfName(st, a.Job).Host != a.Host:
			t.Errorf("the copy %s's recall Job %s is over 30 characters or does not record its host %s", cp.Key, a.Job, a.Host)
		case host.ended && !host.endedAt.After(recall.endedAt) || tc.cluster.resumes[a.Host].Before(recall.endedAt):
			t.Errorf("the copy %s's host %s was resumed at %s or ended at %s, before its check ended at %s", cp.Key, a.Host, tc.cluster.resumes[a.Host], host.endedAt, recall.endedAt)
		}
		// The host's verdict, and those of the copy's runs that ended their measured step beside it, are
		// taken once the check ends, before the host is resumed into its later steps.
		for _, j := range st.Jobs {
			if serving, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape); j.Role == campaignRoleShape && serving.Key == cp.Key &&
				j.Kind != shapeKindControl && tc.cluster.jobs[j.Name].createdAt.Equal(host.createdAt) && tc.tools.judged[j.Name].After(tc.cluster.resumes[a.Host]) {
				t.Errorf("the copy %s's run %s was judged at %s, after its host %s was resumed at %s", cp.Key, j.Name, tc.tools.judged[j.Name], a.Host, tc.cluster.resumes[a.Host])
			}
		}
		if b, err := os.ReadFile(rc.File); err != nil || !strings.Contains(string(b), `"server_commit": "0123456789abcdef"`) {
			t.Errorf("the copy %s's -recall record lacks the server commit: %v %s", cp.Key, err, b)
		}
	}
	// A run keeps its clone exactly where it pauses for its copy's check, the base's control never,
	// and with every check passed each kept clone is deleted once its run ended.
	for _, j := range st.Jobs {
		args := tc.cluster.jobs[j.Name].args
		if j.Role != campaignRoleShape {
			continue
		}
		if slices.Contains(args, "--keep-instance") != slices.Contains(args, "--pause-after-measured") || (j.Kind == shapeKindControl && slices.Contains(args, "--pause-after-measured")) {
			t.Errorf("the run %s keeps its clone apart from its pause, or pauses as the base's control: %v", j.Name, args)
		}
		if !slices.Contains(args, "--keep-instance") {
			continue
		}
		inst, _ := readCampaignInstance(j.Dir)
		i := slices.IndexFunc(st.Jobs, func(o *campaignJob) bool { return o.Role == campaignRoleDelete && o.Host == j.Name })
		if i < 0 || st.Jobs[i].Args[len(st.Jobs[i].Args)-1] != inst.Name || st.Jobs[i].Args[0] != "instance" ||
			tc.cluster.jobs[st.Jobs[i].Name].createdAt.Before(tc.cluster.jobs[j.Name].endedAt) {
			t.Errorf("the run %s's kept clone %s was not deleted once the run ended: %v", j.Name, inst.Name, st.Jobs)
		}
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, "instances-after.json")); err != nil || !strings.Contains(string(b), "example-scratch-left-behind") {
		t.Errorf("the campaign did not list the scratch instances once it ended: %v %s", err, b)
	}
	for _, refused := range []string{"-bound issue=5100\n{}", "-bound issue>=5100\nnot json", "-bound issue>1 -bound issue>=2\n{}",
		"-bound issue_part>1\n{}", "-bound ask_part>1,issue>2\n{}", "\n{}"} {
		if bounds, _, err := parseMeaningBounds(refused); err == nil {
			t.Errorf("meaning-bounds' output %q was read as %v", refused, bounds)
		}
	}
	for _, name := range []string{campaignResultFile, campaignPostDatabase, campaignPostStorage, campaignEstimateFile} {
		if _, err := os.Stat(filepath.Join(tc.state, name)); err != nil {
			t.Errorf("the campaign wrote no %s: %v", name, err)
		}
	}
}

// A missed recall check ends its dump; the next dump runs only at a new head, and only at one whose
// depth is higher than the missed commit's.
func TestCampaignEndsTheDumpOnAMissedRecallCheckAndTakesUpOnlyAHigherHead(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	d := st.Dumps[0]
	if !d.RecallMissed || !strings.Contains(d.Done, "recall check missed on server commit 0123456789abcdef (copy prepared)") || st.Outcome != nil {
		t.Fatalf("dump 1 ended %q (recall missed %t), outcome %+v, want it ended by the prepared copy's missed check", d.Done, d.RecallMissed, st.Outcome)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	next := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + snapshot.Format(time.RFC3339) + "/",
		"-dump-snapshot", snapshot.Format(time.RFC3339)}
	const head = "fedcba9876543210"
	newHead := append(slices.Clone(next), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
	for _, refused := range []struct {
		name  string
		depth int64
		args  []string
		names string
	}{
		{"the next dump at the missed head", 0, next, "-server-commit"},
		{"a new head at the missed depth", 3000, newHead, "raises no depth"},
		{"a new head at a lower depth", 2000, newHead, "lowers the depth ask_d (api.ask_d)"},
		{"a new head on the dump that missed", 4000, append(slices.Clone(newHead[:3]), newHead[9:]...), "only on the next dump"},
	} {
		tc.tools.depths[head] = refused.depth
		if err := tc.run(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("%s: -resume ended with %v, want a refusal naming %s", refused.name, err, refused.names)
		}
		if after := tc.stateNow(); len(after.Dumps) != 1 || after.Config.ServerCommit != "0123456789abcdef" {
			t.Errorf("%s: the refused -resume left %d dumps at server commit %s", refused.name, len(after.Dumps), after.Config.ServerCommit)
		}
	}
	tc.tools.depths[head] = 4000
	err := tc.run(newHead...)
	st = tc.stateNow()
	if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head || st.Config.DispatchImage != "example.invalid/envoy-next"+testDigest {
		t.Fatalf("-resume at a higher head ended with %v and the dumps %+v, config %+v; it printed:\n%s", err, st.Dumps, st.Config, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		if rc := cp.Recall; rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head || rc.Depths["issue_l"] != 4000 {
			t.Errorf("dump 2's copy %s's recall check is %+v, want one that passed on %s at depth 4000", cp.Key, cp.Recall, head)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the campaign at the new head ended with %v and the outcome %+v, want prod-32 named; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}

// A wave's runs match campaign-plan's, which come in its own order: each run campaign-plan's of its
// shape and kind.
func TestCampaignMatchesAWavesRunsToCampaignPlansByShapeAndKind(t *testing.T) {
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	planned := []campaignPlanReadRun{{Name: "alone-32", Kind: shapeKindControlDelay}, {Name: "alone-32", Kind: shapeKindSecond},
		{Name: "alone-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindSecond},
		{Name: "prod-32", Kind: shapeKindControlDelay}}
	at, err := planIndex(runs, planned)
	if want := []int{4, 3, 5, 1, 2, 0}; err != nil || !slices.Equal(at, want) {
		t.Errorf("the runs match campaign-plan's %v (%v), want %v", at, err, want)
	}
	if _, err := planIndex(append(slices.Clone(runs), campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst}), planned); err == nil {
		t.Error("a wave with a run campaign-plan did not plan was matched")
	}
}

// A run's planned prewarm is the copy's bytes in its scope over the read rate of its shape's last
// step-1 prewarm, a cut one included, never the base's control's, else over the dry run's.
func TestCampaignPlansAPrewarmAsTheScopesBytesOverTheLastStepOneRate(t *testing.T) {
	root := t.TempDir()
	c := &campaign{dir: root, st: &campaignState{Config: campaignConfig{
		ScopeBytes: campaignPerShape{All: 3.6e12, Named: map[string]float64{"ep-32-cache": 1.8e12}}, ColdReadRate: campaignPerShape{All: 2e9}}}}
	if a, b := c.plannedPrewarm("prod-32"), c.plannedPrewarm("ep-32-cache"); a != 30*time.Minute || b != 15*time.Minute {
		t.Errorf("with no run, prod-32 and ep-32-cache are planned at %v and %v, want 30m0s and 15m0s at the dry run's rate", a, b)
	}
	for i, run := range []struct {
		kind    shapeRunKind
		fetched bool
		rate    float64
	}{{shapeKindFirst, true, 4e9}, {shapeKindRerun, true, 1e9}, {shapeKindControl, true, 9e9}, {shapeKindSecond, false, 8e9}} {
		j := &campaignJob{Name: fmt.Sprintf("r%d", i), Role: campaignRoleShape, Shape: "prod-32", Kind: run.kind, Fetched: run.fetched,
			Dir: filepath.Join(root, fmt.Sprintf("r%d", i))}
		c.st.Jobs = append(c.st.Jobs, j)
		// The rerun's wait was cut at the dump's 24 hours; its prewarm still read at its rate.
		if err := os.MkdirAll(j.Dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeIndentedJSON(filepath.Join(j.Dir, campaignPrewarmRateFile), map[string]any{"rate_bytes_per_s": run.rate}); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.plannedPrewarm("prod-32"); got != time.Hour {
		t.Errorf("prod-32 is planned at %v, want 1h0m0s, its scope at the cut rerun's 1e9 bytes a second", got)
	}
}

// A case a held shape leaves with nothing to name waits for the architect once the other case is
// decided, and the held shape's runs stop, its failed control's run again included.
func TestCampaignWaitsForTheArchitectOnABlockedCaseAndRunsNoHeldShape(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{Jobs: []*campaignJob{
		{Name: "r1", Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindControl, State: jobFailed, Failure: "BackoffLimitExceeded"}}}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shape := map[string]any{"name": s.Name}
		if s.Name == "prod-32" {
			shape["stopped"], shape["held"] = "held: late on two dumps in a row", true
		}
		shapes = append(shapes, shape)
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "cases": []any{
		map[string]any{"case": shapeShared, "blocked": "prod-32 is held, and no other shared shape can be named"},
		map[string]any{"case": shapeAlone, "named": "alone-32"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, done := c.decide(&rep, &campaignDump{Index: 1}, false)
	if len(runs) != 0 || done != "" || outcome == nil || !strings.Contains(outcome.Stopped, "the shared case is blocked: prod-32 is held") ||
		!strings.Contains(outcome.Stopped, "the alone case names alone-32") || !strings.Contains(outcome.Stopped, "waits for the architect") {
		t.Fatalf("the decision is runs %v, done %q, outcome %+v, want a wait for the architect naming the blocked case and the decided one", runs, done, outcome)
	}
}

// A held shape the database's architect ruled first leads the next dump's owed runs, every owed run
// ahead of the rest; -held-ruling takes SHAPE=RULING:REFERENCE alone.
func TestCampaignPutsAHeldShapeRuledFirstAheadOfTheOwedRuns(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shapes = append(shapes, map[string]any{"name": s.Name})
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "rerun": []string{"alone-32"}, "next_dump": []any{
		map[string]any{"shape": "large-48", "kind": "first", "waiting_since": "2026-12-19T06:00:00Z"},
		map[string]any{"shape": "prod-32", "kind": "rerun", "waiting_since": "2026-12-20T06:00:00Z", "held_ruling": "first"},
		map[string]any{"shape": "shared-64", "kind": "rerun", "waiting_since": "2026-12-21T06:00:00Z", "held_ruling": "person"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, _ := c.decide(&rep, &campaignDump{Index: 1}, true)
	if outcome != nil || len(runs) != 4 || runs[0].Shape != "prod-32" || runs[1].Shape != "shared-64" || runs[2].Shape != "large-48" ||
		!runs[0].Owed || !runs[1].Owed || !runs[2].Owed || runs[3].Owed {
		t.Errorf("the next dump's runs are %+v (outcome %+v), want prod-32's ruled first and shared-64's sent to the person ahead, then large-48's, all owed, then alone-32's rerun", runs, outcome)
	}
	for _, refused := range []string{"prod-32=first", "prod-32=later:dispatch://example/1", "db-huge-1=stop:dispatch://example/1", "prod-32"} {
		if _, err := campaignHeldRuling(table, refused); err == nil {
			t.Errorf("-held-ruling %q was taken", refused)
		}
	}
	if shape, err := campaignHeldRuling(table, "prod-32=first:dispatch://example/comment/1"); err != nil || shape != "prod-32" {
		t.Errorf("-held-ruling prod-32=first:dispatch://example/comment/1 gave %q, %v", shape, err)
	}
}

// The prepared copy's runs clone once it is ready: the A' copy and the move to Hyperdisk ending
// later hold none of them, and their own runs clone once their copy is ready.
func TestCampaignClonesEachCopysRunsAtThatCopysReadyTime(t *testing.T) {
	// A derive's copy is keyed derive-N, the first derive-1.
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}, "derive-1": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	ended := map[string]time.Time{}
	var derive *campaignCopy
	for _, cp := range st.Dumps[0].Copies {
		ended[cp.Key] = tc.cluster.jobs[cp.Job].endedAt
		if cp.Role == campaignRoleDerive {
			derive = cp
		}
	}
	if derive == nil || !tc.cluster.jobs[derive.Job].createdAt.Before(ended[tableCopyAPrime]) || !ended[derive.Key].After(ended[tableCopyPrepared].Add(time.Hour)) {
		t.Errorf("the move to Hyperdisk is %+v, want it started at the prepared copy's freeze, before the A' copy ended (%s), and ending well after the prepared copy", derive, ended[tableCopyAPrime])
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 {
			continue
		}
		serving, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape)
		created := tc.cluster.jobs[j.Name].createdAt
		switch {
		case serving.Key == tableCopyPrepared && !created.Before(ended[tableCopyAPrime]):
			t.Errorf("%s's first run was made at %s, once the A' copy ended (%s), want it at the prepared copy's ready time", j.Shape, created, ended[tableCopyAPrime])
		case serving.Key != tableCopyPrepared && created.Before(ended[serving.Key]):
			t.Errorf("%s's first run was made at %s, before its copy %s was ready (%s)", j.Shape, created, serving.Key, ended[serving.Key])
		}
	}
}

// wave1Shapes are the shapes of wave 1's runs in the order the namespace took their Jobs.
func wave1Shapes(tc *testCampaign, st *campaignState) []string {
	var out []string
	for _, name := range tc.cluster.creates {
		if j := jobOfName(st, name); j.Role == campaignRoleShape && j.Dump == 1 && j.Wave == 1 {
			out = append(out, j.Shape)
		}
	}
	return out
}

// Each place, as it frees, goes to the first run in campaign-plan's order whose copy is ready: the
// cheaper first, whatever the planned prewarms, and -first-wave-waits's first run last.
func TestCampaignGivesEachFreedPlaceToTheFirstReadyRunInCampaignPlansOrder(t *testing.T) {
	tc := newTestCampaign(t, nil)
	// With no derived shape every copy is ready at wave 1's start; four places for six runs.
	table := testShapeTable()
	table["shapes"] = slices.Delete(table["shapes"].([]any), 3, 4)
	table["fleet"].(map[string]any)["places"] = 4
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	// shared-64, the dearest, is planned to wait longest for its meaning graphs.
	tc.start = append(tc.start, "-scope-bytes", "shared-64=7.2e12")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	wave1 := wave1Shapes(tc, st)
	if len(wave1) != 6 || !slices.Equal(wave1[4:], []string{"shared-64", "prod-32"}) || tc.cluster.atOnce["1"] != 4 {
		t.Errorf("wave 1 made %v, %d at once, want four at once and then shared-64, the dearest, and prod-32 last", wave1, tc.cluster.atOnce["1"])
	}
	// Two runs of wave 1 wait for their places, then the second runs, while the earlier runs go on:
	// at least two prewarm steps end, and no more than four runs go at once.
	if len(tc.cluster.yields) < 2 || tc.cluster.peak > 4 {
		t.Errorf("the runs told to end a step are %v, and %d went at once, want two at least, one for each run waiting for its place, and four at most", tc.cluster.yields, tc.cluster.peak)
	}
}

// A run that waits for a place ends the prewarm step a running run's runner is in, an unjudged one
// too: ep-32-cache's default-scope restart after its judged line, which then skips the steps after it.
func TestCampaignEndsAnUnjudgedStepForARunWaitingForAPlace(t *testing.T) {
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = slices.Delete(table["shapes"].([]any), 3, 4)
	table["fleet"].(map[string]any)["places"] = 4
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.cluster.steps = map[string]string{"prod-32": "", "large-48": "", "alone-32": "", "n4-48-inrow": "", "shared-64": "", "ep-32-cache": "prewarm-restart-2"}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if j := jobOfState(tc.stateNow(), "ep-32-cache", shapeKindFirst); j == nil || j.Yielded != "prewarm-restart-2" {
		t.Errorf("ep-32-cache's first run, its runner in its unjudged default-scope restart, was told to end %q, want prewarm-restart-2 (yields %v)", j.Yielded, tc.cluster.yields)
	}
}

// The campaign's own window rule is judged on the prepared copy's freeze alone: frozen in time for a
// clone to be made and patched within the dump's 24 hours, the window holds though the A' copy froze
// too late and no place frees in time, and the dump's runs go to the next dump; frozen too late, the
// first dump's window stops the campaign.
func TestCampaignJudgesTheWindowOnThePreparedCopysFreeze(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frozen time.Duration
		stops  bool
	}{{"frozen in time", 10 * time.Minute, false}, {"frozen too late", time.Minute, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			// The restores end two polls later, 5 minutes before the snapshot plus 24 hours; -clone is
			// 10 minutes, and the A' copy froze a minute before its end.
			c.clock.at = testCampaignSnapshot.Add(24*time.Hour - 25*time.Minute)
			c.cluster.frozenBefore = map[string]time.Duration{tableCopyPrepared: tc.frozen}
			err := c.run(c.start...)
			var exit exitStatusError
			st := c.stateNow()
			d := st.Dumps[0]
			switch {
			case tc.stops && (!errors.As(err, &exit) || exit.status != campaignExitStopped || !d.WindowLate || !strings.Contains(st.Outcome.Stopped, "prepared copy was frozen and counted")):
				t.Errorf("the campaign ended with %v, dump 1's window late %t, want the window's stop on the prepared copy's freeze; it printed:\n%s", err, d.WindowLate, &c.out)
			case !tc.stops && (!errors.As(err, &exit) || exit.status != campaignExitNextDump || d.WindowLate || st.Outcome != nil):
				t.Errorf("the campaign ended with %v, dump 1's window late %t (%s), want the window held and the runs owed to the next dump; it printed:\n%s", err, d.WindowLate, d.Done, &c.out)
			}
		})
	}
}

// -case-none takes CASE=REFERENCE alone, on -resume; the state keeps the last for each case, and
// every shapes-report after it takes it.
func TestCampaignGivesShapesReportTheCasesTheOwnersSpecNamesNone(t *testing.T) {
	for _, refused := range []string{"alone", "alone=", "both=dispatch://example/1"} {
		if _, err := campaignCaseNone(refused); err == nil {
			t.Errorf("-case-none %q was taken", refused)
		}
	}
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	if err := tc.run(append(slices.Clone(tc.start), "-case-none", "alone=dispatch://example/1")...); err == nil || !strings.Contains(err.Error(), "-case-none comes with -resume") {
		t.Errorf("-case-none on a new campaign's start ended with %v, want its refusal", err)
	}
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	before := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-case-none", "alone=dispatch://example/1", "-case-none", "alone=dispatch://example/2")
	if st := tc.stateNow(); err != nil || !slices.Equal(st.CaseNone, []string{"alone=dispatch://example/2"}) || len(tc.tools.reports) == before {
		t.Fatalf("-resume -case-none ended with %v, the state keeping %v after %d reports, want alone's last and a report; it printed:\n%s", err, st.CaseNone, len(tc.tools.reports)-before, &tc.out)
	}
	for _, args := range tc.tools.reports[before:] {
		if argAfter(args, "-case-none") != "alone=dispatch://example/2" {
			t.Errorf("shapes-report ran with %v, want -case-none alone=dispatch://example/2", args)
		}
	}
}

// A second run and its two controls go to the next dump together where any of the three is late, a
// late control's second run and other control included, and the plan shapes-report reads says so.
func TestCampaignMovesASecondRunAndItsControlsTogether(t *testing.T) {
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32", "shared-64"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	runs = append(runs, campaignPlannedRun{Shape: "large-48", Kind: shapeKindRerun}, campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst})
	// prod-32's delay control and alone-32's second run would start past the dump's 24 hours.
	fits := []bool{true, true, false, false, true, true, true, true, true, false, true}
	if got, want := trioFits(runs, fits), []bool{false, false, false, false, false, false, true, true, true, false, true}; !slices.Equal(got, want) {
		t.Errorf("the runs fit %v, want %v: each late run's second run and controls moved with it, the rest as planned", got, want)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := writeIndentedJSON(path, map[string]any{"headroom": true, "waves": []any{map[string]any{"runs": []any{
		map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}, map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := markPlanUnfit(path, []int{1}, false); err != nil {
		t.Fatal(err)
	}
	plan, _, err := readStepFile[campaignPlanRead](path, "plan", "a campaign-plan output", false)
	if err != nil || !plan.Headroom || len(plan.Waves) != 1 || !plan.Waves[0].Runs[0].CloneFits || plan.Waves[0].Runs[1].CloneFits || !plan.Waves[0].Runs[1].ReplayFits {
		t.Errorf("the plan reads %+v (%v), want its second run marked as not fitting and the rest kept", plan, err)
	}
}

// A run whose planned prewarm puts its replay past the dump's 24 hours is still made once a place
// frees in time for its clone and patch, so its lateness is measured, not assumed.
func TestCampaignMakesARunWhosePlaceFreesInTimeWhateverItsPlannedPrewarm(t *testing.T) {
	tc := newTestCampaign(t, nil)
	// ep-32-cache's scope at the dry run's rate is planned at about six days.
	tc.start = append(tc.start, "-scope-bytes", "ep-32-cache=1e15")
	_ = tc.run(tc.start...)
	st := tc.stateNow()
	j := jobOfState(st, "ep-32-cache", shapeKindFirst)
	if j.Name == "" || !slices.Contains(tc.cluster.creates, j.Name) || j.PlannedPrewarmS < 24*3600 {
		t.Fatalf("ep-32-cache's first run is %+v, created %t, want a run made though planned past 24 hours; it printed:\n%s", j, slices.Contains(tc.cluster.creates, j.Name), &tc.out)
	}
	// Twice its planned prewarm end would outlive its instance: its full store holds step 4 for the
	// instance's 35 hours less an hour less the replay before step 4, 10,800 s with its data cache's
	// two hours (the plan drops the headroom steps, which would start a replay past 24 hours).
	if s := j.Store; s == nil || s.FullS != 111600 || s.Step4S != s.FullS {
		t.Errorf("ep-32-cache's first run's store is %+v, want its full store with 111,600 s of step 4, its instance's life less an hour", s)
	}
	for _, w := range st.Waves {
		for _, r := range w.Runs {
			if r.Shape == "ep-32-cache" && r.Kind == shapeKindFirst && !r.Fits {
				t.Errorf("wave %d records ep-32-cache's first run as not fitting: %+v", w.Wave, r)
			}
		}
	}
}

// -stop-resolution takes SHAPE=REFERENCE alone, on -resume, and the state keeps the last for each shape.
func TestCampaignKeepsAStoppedShapesPostedResolution(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{"prod-32", "prod-32=", "db-huge-1=dispatch://example/1"} {
		if _, err := campaignStopResolution(table, refused); err == nil {
			t.Errorf("-stop-resolution %q was taken", refused)
		}
	}
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if err := tc.run(append(slices.Clone(tc.start), "-stop-resolution", "large-48=dispatch://example/1")...); err == nil || !strings.Contains(err.Error(), "-stop-resolution comes with -resume") {
		t.Errorf("-stop-resolution on a new campaign's start ended with %v, want its refusal", err)
	}
	resume := []string{"-state", tc.state, "-resume", "-stop-resolution", "large-48=dispatch://example/1", "-stop-resolution", "large-48=dispatch://example/2"}
	if err := tc.run(resume...); err != nil {
		t.Fatalf("-resume -stop-resolution ended with %v", err)
	}
	if st := tc.stateNow(); !slices.Equal(st.StopResolutions, []string{"large-48=dispatch://example/2"}) {
		t.Errorf("the state keeps the resolutions %v, want large-48's last", st.StopResolutions)
	}
}

// The database's architect takes a shape with no second run: -resume with -taken and the next dump
// runs that shape's second run and its controls, and the result posts its runs as the layout and
// search-check runs.
func TestCampaignTakenUpWithTheShapeTheArchitectTookRunsItsSecondRun(t *testing.T) {
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	next := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + snapshot.Format(time.RFC3339) + "/",
		"-dump-snapshot", snapshot.Format(time.RFC3339)}
	for _, refused := range []struct {
		args  []string
		names string
	}{
		{append(slices.Clone(tc.start), "-taken", "ep-32-cache"), "-taken comes with -resume"},
		{[]string{"-state", tc.state, "-resume", "-taken", "ep-32-cache"}, "give the dump's flags"},
		{append(slices.Clone(next), "-taken", "db-huge-1"), "no shape or ladder run"},
	} {
		if err := tc.run(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("%v ended with %v, want a refusal naming %s", refused.args, err, refused.names)
		}
	}
	if err := tc.run(append(next, "-taken", "ep-32-cache")...); err != nil {
		t.Fatalf("-resume -taken ep-32-cache ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var dump2 []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == 2 {
			dump2 = append(dump2, j.Shape+"/"+string(j.Kind))
		}
	}
	slices.Sort(dump2)
	if want := []string{"ep-32-cache/control", "ep-32-cache/control-delay", "ep-32-cache/second"}; st.Taken != "ep-32-cache" || !slices.Equal(dump2, want) {
		t.Errorf("the campaign took %q and ran %v on dump 2, want ep-32-cache and %v", st.Taken, dump2, want)
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignPostStorage)); err != nil || !strings.Contains(string(b), "## The runs at ep-32-cache, the shape the database's architect takes") {
		t.Errorf("the storage post does not mark ep-32-cache's runs: %v %s", err, b)
	}
}

// run-job's own names hold 30 characters: a host's recall Jobs fit beside the longest host name,
// and two hosts' recall Jobs, or one host's two attempts, differ.
func TestCampaignNamesTheJobsAfterAHostWithinRunJobsThirtyCharacters(t *testing.T) {
	c := &campaign{st: &campaignState{ID: "c1a2c"}}
	host := "c1a2c-d10-w12-r6-" + strings.Repeat("x", 13)
	if len(host) != 30 {
		t.Fatalf("the test's host %q is %d characters, want 30", host, len(host))
	}
	names := map[string]bool{}
	for _, h := range []string{host, host[:29] + "y"} {
		for _, suffix := range []string{"rc1", "rc12"} {
			name := c.followName(h, suffix)
			if len(name) > 30 || names[name] {
				t.Errorf("the Job after %s (%s) is %q: over 30 characters, or another host's", h, suffix, name)
			}
			names[name] = true
		}
	}
}

// jobOfName is the state's Job of name.
func jobOfName(st *campaignState, name string) *campaignJob {
	if i := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name }); i >= 0 {
		return st.Jobs[i]
	}
	return &campaignJob{}
}

// The disks of the session count's worked values, and two on which IOPS, not throughput, sets it.
func TestCampaignPrewarmSessionsAreAQuarterOfTheDiskOverOneSessionsReads(t *testing.T) {
	for _, tc := range []struct {
		name        string
		scope       string
		iops, mibps float64
		probeMs     float64
		want        int
	}{
		{"PD-SSD at its caps", "graphs", 60000, 1200, 2, 3},
		{"production's 864 GB of PD-SSD", "graphs", 31920, 654.7, 2, 1},
		{"PD-SSD at 64 vCPUs or more", "graphs", 100000, 1200, 2, 3},
		{"PD-SSD at its caps, reranked", tableScopeRerank, 60000, 1200, 2, 3},
		{"production's disk, reranked", tableScopeRerank, 31920, 654.7, 2, 1},
		{"a disk of few IOPS", "graphs", 8000, 1200, 2, 2},
		{"a fast probe budget", tableScopeRerank, 60000, 1200, 0.1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prewarmSessions(tc.scope, tc.iops, tc.mibps, campaignSessionMiBps, tc.probeMs); got != tc.want {
				t.Errorf("prewarmSessions(%s, %g IOPS, %g MiB/s, probe %g ms) = %d, want %d", tc.scope, tc.iops, tc.mibps, tc.probeMs, got, tc.want)
			}
		})
	}
}

func TestCampaignTakenUpAfterACrashMidWaveFollowsItsJobsAndMakesNoneTwice(t *testing.T) {
	tc := newTestCampaign(t, nil)
	// Three copies, then the third shape Job of wave 1: the namespace took it, and the pod went.
	tc.cluster.crashAt = 6
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first run ended with %v, want the crash", err)
	}
	crashed := tc.cluster.creates[5]
	tc.cluster.crashAt = 0
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the campaign taken up again ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Fatalf("the campaign's outcome is %+v, want prod-32 named", st.Outcome)
	}
	made := map[string]int{}
	for _, name := range tc.cluster.creates {
		made[name]++
	}
	for _, j := range st.Jobs {
		if made[j.Name] != 1 {
			t.Errorf("the Job %s (%s) was made %d times, want once", j.Name, j.what(), made[j.Name])
		}
	}
	if len(tc.cluster.creates) != len(st.Jobs) {
		t.Errorf("the namespace holds %d Jobs and the state %d", len(tc.cluster.creates), len(st.Jobs))
	}
	if j := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == crashed }); j < 0 || !st.Jobs[j].Judged {
		t.Errorf("the Job %s made before the crash was not followed to its end and judged", crashed)
	}
	if tc.tools.catalogs != 1 || st.Catalog == nil || st.Catalog.FetchedAt.IsZero() {
		t.Errorf("the campaign fetched Cloud SQL's SKUs %d times (state %+v), want once, kept with its fetched_at", tc.tools.catalogs, st.Catalog)
	}
}

// Every shape failing, each case climbs its own ladder, alone and shared each in its own tenancy,
// and with both ladders spent no case names a shape: the campaign stops.
func TestCampaignStopsWithTheReasonWhenEveryShapeAndBothLaddersFail(t *testing.T) {
	fail := []string{"fail"}
	outcomes := map[string][]string{"shared-96/ladder": fail, "alone-64/ladder": fail, "alone-96/ladder": fail}
	for _, name := range []string{"prod-32", "large-48", "shared-64", "alone-32", "n4-48", "n4-48-inrow", "ep-32-cache"} {
		outcomes[name+"/first"] = fail
	}
	tc := newTestCampaign(t, outcomes)
	err := tc.run(tc.start...)
	var status exitStatusError
	if !errors.As(err, &status) || status.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want its stop's exit %d; it printed:\n%s", err, campaignExitStopped, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "" || !strings.Contains(st.Outcome.Stopped, "shared case") || !strings.Contains(st.Outcome.Stopped, "alone case") ||
		!strings.Contains(err.Error(), st.Outcome.Stopped) {
		t.Fatalf("the outcome is %+v and the error %v, want the stop of no case naming a shape, its reason in both", st.Outcome, err)
	}
	if !strings.Contains(tc.out.String(), st.Outcome.Stopped) {
		t.Errorf("the campaign did not print the stop's reason for the architect:\n%s", &tc.out)
	}
	wave := map[string]int{}
	var ladder []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Kind == shapeKindLadder {
			ladder, wave[j.Shape] = append(ladder, j.Shape), j.Wave
			args := tc.cluster.jobs[j.Name].args
			tier, alone := map[string]string{"shared-96": "db-custom-96-638976", "alone-64": "db-custom-64-425984", "alone-96": "db-custom-96-638976"}[j.Shape], strings.HasPrefix(j.Shape, "alone")
			if argAfter(args, "--tier") != tier || slices.Contains(args, "--drop-neighbours") != alone {
				t.Errorf("the ladder run %s took --tier %s and --drop-neighbours %t, want %s and %t", j.Shape, argAfter(args, "--tier"), !alone, tier, alone)
			}
		}
	}
	slices.Sort(ladder)
	if want := []string{"alone-64", "alone-96", "shared-96"}; !slices.Equal(ladder, want) || wave["alone-96"] <= wave["alone-64"] {
		t.Errorf("after every shape failed the campaign ran the ladder runs %v in the waves %v, want %v, alone-96 after alone-64", ladder, wave, want)
	}
}

func TestCampaignStopsWhenThePreparedCopyFails(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails"}})
	err := tc.run(tc.start...)
	var status exitStatusError
	if !errors.As(err, &status) || status.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want its stop's exit %d", err, campaignExitStopped)
	}
	if st := tc.stateNow(); st.Outcome == nil || !strings.Contains(st.Outcome.Stopped, "BackoffLimitExceeded") || len(shapeJobs(st, 0)) != 0 {
		t.Fatalf("the outcome is %+v with shape Jobs %v, want a stop naming the copy's failure and no shape run", st.Outcome, shapeJobs(st, 0))
	}
}

func TestCampaignRecordsAFailedJobRunsItAgainAndStopsItsShapeAfterTwo(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"job-fails"}, "large-48/rerun": {"job-fails"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	first := jobOfState(st, "large-48", shapeKindFirst)
	if first == nil || first.State != jobFailed || !strings.Contains(first.Failure, "BackoffLimitExceeded") {
		t.Fatalf("large-48's first Job is recorded as %+v, want failed with its reason", first)
	}
	rerun := jobOfState(st, "large-48", shapeKindRerun)
	if rerun == nil || rerun.Wave <= first.Wave || !slices.Contains(tc.cluster.jobs[rerun.Name].args, "--prewarm") {
		t.Fatalf("large-48's run again is %+v, want a later wave's rerun with a first run's steps", rerun)
	}
	if st.FailureStops["large-48"] == "" || !strings.Contains(tc.out.String(), "large-48") {
		t.Errorf("large-48 is not stopped and told after its two failed Jobs: stops %v; it printed:\n%s", st.FailureStops, &tc.out)
	}
	if n := len(slices.DeleteFunc(shapeJobs(st, 0), func(s string) bool { return !strings.HasPrefix(s, "large-48/") })); n != 2 {
		t.Errorf("large-48 ran %d times, want its first run and one run again", n)
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the outcome is %+v, want prod-32 named once large-48 stopped", st.Outcome)
	}
}

func TestCampaignRunsAShapeVoidForAServersCPUAgainOnTheLargerFleetInAWaveOfItsPlaces(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"void-cpu"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	first, rerun := jobOfState(st, "large-48", shapeKindFirst), jobOfState(st, "large-48", shapeKindRerun)
	if rerun == nil {
		t.Fatalf("large-48, void for a server's CPU, did not run again: %v", shapeJobs(st, 0))
	}
	if args := tc.cluster.jobs[first.Name].args; argAfter(args, "--api-replicas") != "4" {
		t.Errorf("large-48's first run did not serve with the table's fleet: %v", args)
	}
	if args := tc.cluster.jobs[rerun.Name].args; argAfter(args, "--api-replicas") != "6" || rerun.Fleet != "larger" {
		t.Errorf("large-48's run again (fleet %q) did not serve with the larger fleet: %v", rerun.Fleet, args)
	}
	if tc.cluster.atOnce[strconv.Itoa(rerun.Wave)] > 4 {
		t.Errorf("the wave of the larger fleet's run ran %d at once, more than its 4 places", tc.cluster.atOnce[strconv.Itoa(rerun.Wave)])
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the outcome is %+v, want prod-32 named", st.Outcome)
	}
}

func TestCampaignRefusesBeforeItsFirstCreate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testCampaign)
		names  string
	}{
		{"a stub with no -query-delays", func(c *testCampaign) { c.tools.help = "usage: loadgen stub-embed\n" }, "-query-delays"},
		{"a warm-up under 30 minutes", func(c *testCampaign) { c.start[slices.Index(c.start, "-warmup")+1] = "29m" }, "-warmup"},
		{"no session read rate", func(c *testCampaign) { c.start = append(c.start, "-prewarm-session-mibps", "0") }, "-prewarm-session-mibps"},
		{"no scope bytes for every run", func(c *testCampaign) { c.start[slices.Index(c.start, "-scope-bytes")+1] = "prod-32=3.6e12" }, "-scope-bytes"},
		{"no neighbour tier with a shape alone", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-tier")+1] = "" }, "-neighbour-tier"},
		{"a first-wave wait of no shape", func(c *testCampaign) { c.start = append(c.start, "-first-wave-waits", "db-huge-1") }, "-first-wave-waits"},
		{"a cold read rate of no shape", func(c *testCampaign) { c.start = append(c.start, "-cold-read-rate", "db-huge-1=2e9") }, "db-huge-1"},
		{"an older main commit as the base", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-base-commit")+1] = testOlderMainCommit
		}, testBaseCommit},
		{"a table with no rule", func(c *testCampaign) { c.tools.unruled = []string{"example_unruled"} }, "example_unruled"},
		{"no storage quota and no cap", func(c *testCampaign) { c.cluster.storage = 0 }, "-campaign-storage-cap"},
		{"a cap with no source", func(c *testCampaign) { c.start = append(c.start, "-campaign-storage-cap", "2052Gi") }, "-campaign-storage-cap-source"},
		{"a cap of no size", func(c *testCampaign) {
			c.start = append(c.start, "-campaign-storage-cap", "plenty", "-campaign-storage-cap-source", "dispatch://example/1")
		}, "-campaign-storage-cap"},
		{"no hub growth", func(c *testCampaign) {
			i := slices.Index(c.start, "-hub-growth")
			c.start = slices.Delete(c.start, i, i+2)
		}, "-hub-growth"},
		{"a hub growth with a stream of no growth", func(c *testCampaign) {
			hub := testHubStreams(testHubGrowth)
			delete(hub["streams"].([]any)[1].(map[string]any), "growth_bytes_per_hour")
			b, err := json.Marshal(hub)
			if err == nil {
				err = os.WriteFile(c.start[slices.Index(c.start, "-hub-growth")+1], b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "growth_bytes_per_hour"},
		{"a hub growth beside -dry-run", func(c *testCampaign) { c.start = append(c.start, "-dry-run") }, "-hub-growth"},
		{"a head whose store writes no leg's drop", func(c *testCampaign) {
			c.tools.migrations = map[string]string{campaignMigrations + "/20261222000000_related_checks_legs.up.sql": "ALTER TABLE related_checks ADD COLUMN cross_project_ms integer;\n"}
		}, "cross_project_dropped, cross_project_drop_reason"},
		{"a room too small for one least store", func(c *testCampaign) { c.cluster.storage = 400 << 30 }, "ep-32-cache's first run's least store takes"},
		{"a quota of fewer claims than one hub", func(c *testCampaign) { c.cluster.claims = 2 }, "leaves the campaign 2 claims"},
		{"a given time whose attempt and rerun do not fit an instance's life", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-recall-time")+1] = "16h"
		}, "does not fit"},
		{"a depth with no constant", func(c *testCampaign) {
			i := slices.Index(c.start, "issue_x=api.issue_x")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "issue_x"},
		{"an empty neighbour prefix", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-prefix")+1] = "" }, "-neighbour-prefix"},
		{"no mark", func(c *testCampaign) { c.start = dropFlags(c.start, "-mark-sql") }, "-mark-sql"},
		{"a psql reference from no commit", func(c *testCampaign) { c.start = dropFlags(c.start, "-recall-commit") }, "-recall-commit"},
		{"a check version no dry run ran", func(c *testCampaign) {
			if err := os.WriteFile(argAfter(c.start, "-recall-command"), []byte("psql -X -f meaning-recall-check.sql \"$COPY_DSN\" # v2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "no dry run ran this check version"},
		{"a dry run that passed no cap", func(c *testCampaign) {
			path := argAfter(c.start, "-recall-dry-run")
			proof, _, err := readStepFile[campaignCheckProof](path, "dry-run check", "a dry-run-check.json", false)
			if err == nil {
				proof.Inputs = slices.DeleteFunc(proof.Inputs, func(n string) bool { return n == "cap" })
				var b []byte
				if b, err = json.Marshal(proof); err == nil {
					err = os.WriteFile(path, b, 0o644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "passed its check no cap"},
		{"no constant for the capped scan's cap", func(c *testCampaign) {
			i := slices.Index(c.start, "cap=api.cap")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "cap"},
		{"request lines with no degraded mark", func(c *testCampaign) {
			path := filepath.Join(filepath.Dir(c.state), "request-lines.log")
			if err := os.WriteFile(path, []byte(strings.Join(searchAnswers(testCampaignSnapshot, 3, ""), "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}, searchDegradedField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			tc.change(c)
			err := c.run(c.start...)
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the campaign with %s ended with %v, want a refusal naming %s", tc.name, err, tc.names)
			}
			if len(c.cluster.creates) != 0 {
				t.Errorf("the campaign with %s made %v", tc.name, c.cluster.creates)
			}
		})
	}
}

// testStoreCampaign is a campaign of the test table whose runs' stores are sized from
// testHubStreams: a 30-minute warm-up, an hour's window, headroom steps of 1.2 and 1.5 for 15
// minutes, each copy's 3.6 TB in a run's scope read at 2 GB/s by step 1's 8 sessions.
func testStoreCampaign(t *testing.T, table map[string]any) *campaign {
	t.Helper()
	read, err := readShapeTable(writeShapeTable(t, t.TempDir(), table))
	if err != nil {
		t.Fatal(err)
	}
	var hub campaignHubFile
	b, err := json.Marshal(testHubStreams(testHubGrowth))
	if err == nil {
		err = json.Unmarshal(b, &hub)
	}
	if err != nil {
		t.Fatal(err)
	}
	return &campaign{table: read, st: &campaignState{Config: campaignConfig{Warmup: campaignDuration(30 * time.Minute), Window: campaignDuration(time.Hour),
		Headroom: []string{"1.2", "1.5"}, HeadroomDuration: campaignDuration(15 * time.Minute), PrewarmDuration: campaignDuration(20 * time.Minute),
		ScopeBytes: campaignPerShape{All: 3.6e12}, ColdReadRate: campaignPerShape{All: 2e9}, StepOneSessions: 8,
		PrewarmSessionMiBps: campaignSessionMiBps, PrewarmProbeMs: campaignProbeMs, Hub: &hub}}}
}

// Step 4's planned prewarm end reads the copy's scope at step 1's read rate scaled by step 4's
// sessions over step 1's: the server's own count, or the one the shape's dispatch_env sets.
func TestCampaignPlansStepFourAtItsOwnSessionCount(t *testing.T) {
	table := testShapeTable()
	testTableShapeAt(table, 1)["dispatch_env"] = map[string]any{tablePrewarmSessionsEnv: "4"}
	c := testStoreCampaign(t, table)
	for _, tc := range []struct {
		shape     string
		one       int
		rate, end float64
	}{{"prod-32", 8, 7.5e8, 4800}, {"large-48", 4, 1.5e9, 2400}} {
		shape, _ := c.table.shape(tc.shape)
		p := c.prewarmPlan(shape, campaignPlannedRun{Shape: tc.shape, Kind: shapeKindFirst})
		s := p.step4
		if s == nil || s.Step != "restart" || s.Sessions != 3 || s.StepOneSessions != tc.one || s.StepOneRate != 2e9 || s.Rate != tc.rate || s.PlannedEndS != tc.end {
			t.Errorf("%s's step 4 is planned as %+v, want 3 sessions against step 1's %d, the 2 GB/s step-1 rate scaled to %g B/s, ending at %g s", tc.shape, s, tc.one, tc.rate, tc.end)
		}
	}
}

// A run's store: its full store where the room holds it beside the other queued runs' least stores;
// else the largest store the room holds there, at least its least; none where its least does not
// fit. The room counts each claim once: the namespace's free storage with the campaign's own
// Jobs' PVCs given back, less the whole claims of every campaign Job running, a copy's hub among them.
func TestCampaignGivesARunTheLargestStoreTheRoomHolds(t *testing.T) {
	const gib = 1 << 30
	// prod-32's first run: 12,690 s of replay before step 4 at the ten-times rate (its headroom
	// steps at their factors); step 4's least 3,600 s and full 9,600 s, twice its 4,800 s planned end.
	// Each replica holds the events stream's 20 GiB an hour and the revisions stream's 10 GiB limit:
	// a least store of three claims of 126 GiB, a full store of three of 168 GiB.
	run := func(name string, state string, store *campaignRunStore) *campaignJob {
		return &campaignJob{Name: name, Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindFirst, State: state, Store: store,
			Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst, Headroom: true}}
	}
	held := &campaignRunStore{RoomBytes: 504 * gib}
	for _, tc := range []struct {
		name      string
		free      float64
		claims    float64
		others    []*campaignJob
		bound     map[string]campaignClaims
		want      float64
		cut, none bool
	}{
		{name: "a room for the full store", free: 1 << 40, want: 9600},
		{name: "a room for less than the full store", free: 450 * gib, want: 7110, cut: true},
		{name: "a room under the least store", free: 300 * gib, none: true},
		{name: "a queued run's least store beside the full store", free: 1000 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, want: 9600},
		{name: "a queued run's least store left no room for the full store", free: 850 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, cut: true, want: 8118},
		{name: "a running copy's hub", free: 540 * gib, others: []*campaignJob{{Name: "c-copy", Role: campaignRolePrepare, State: jobRunning}}, cut: true, want: 8550},
		{name: "a running run's claims counted once", free: 1000*gib - 504*gib, others: []*campaignJob{run("r3", jobRunning, held)},
			bound: map[string]campaignClaims{"r3": {Bytes: 504 * gib, Count: 3}}, cut: true, want: 9270},
		{name: "no claim left", free: 1 << 40, claims: 2, none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testStoreCampaign(t, testShapeTable())
			j := run("r1", jobQueued, nil)
			c.st.Jobs = append([]*campaignJob{j}, tc.others...)
			room := campaignRoom{Storage: &tc.free, Bound: tc.bound}
			if tc.claims > 0 {
				room.Claims = &tc.claims
			}
			s, err := c.storeFor(j, room)
			switch {
			case err != nil:
				t.Fatal(err)
			case tc.none && s != nil:
				t.Errorf("the run takes the store %+v, want none: its least store does not fit", s)
			case tc.none:
			case s == nil:
				t.Errorf("the run takes no store, want %g s of step 4", tc.want)
			case s.Cut != tc.cut || s.Step4S < tc.want-100 || s.Step4S > tc.want || s.LeastS != 3600 || s.FullS != 9600:
				t.Errorf("the run takes %+v, want about %g s of step 4 (cut %t) between its least 3,600 s and its full 9,600 s", s, tc.want, tc.cut)
			}
		})
	}
}

// No run waits for another's verdict: the shared case's second run starts once its cheapest first
// run passes, while the A' copy is not ready and ep-32-cache's first run is in its step 1.
func TestCampaignStartsASecondRunWhileOtherRunsAreUnderWay(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}, "ep-32-cache/first": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	second, cache := jobOfState(st, "prod-32", shapeKindSecond), jobOfState(st, "ep-32-cache", shapeKindFirst)
	aprime := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyAPrime })]
	if second == nil || cache == nil {
		t.Fatalf("the campaign ran %v, want prod-32's second run and ep-32-cache's first", shapeJobs(st, 0))
	}
	if made := tc.cluster.jobs[second.Name].createdAt; !made.Before(tc.cluster.jobs[aprime.Job].endedAt) || !made.Before(tc.cluster.jobs[cache.Name].endedAt) {
		t.Errorf("prod-32's second run was made at %s, not before the A' copy was ready (%s) and ep-32-cache's first run ended its step 1 (%s)",
			made, tc.cluster.jobs[aprime.Job].endedAt, tc.cluster.jobs[cache.Name].endedAt)
	}
}

// A Job that ends after its measured step keeps its verdict and counts toward no stop: shapes-report
// takes it with -job-ended, also where it is the dump's last Job to end. alone-32's two Jobs ending
// so stop nothing; prod-32, the named shape, owes the readings its first run's Job lost, run on the
// next dump with only the steps that lost them.
func TestCampaignKeepsTheVerdictOfARunWhoseJobEndedAfterItsMeasuredStep(t *testing.T) {
	ended := []string{"ends-after-measured"}
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"last-ends-after-measured"}, "alone-32/first": ended, "alone-32/second": ended})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	var endedArgs []string
	for _, args := range tc.tools.reports {
		for k, a := range args {
			if a == "-job-ended" && !slices.Contains(endedArgs, args[k+1]) {
				endedArgs = append(endedArgs, args[k+1])
			}
		}
	}
	for _, j := range []*campaignJob{jobOfState(st, "prod-32", shapeKindFirst), jobOfState(st, "alone-32", shapeKindFirst), jobOfState(st, "alone-32", shapeKindSecond)} {
		if j == nil || j.State != jobFailed || !j.Judged || !slices.ContainsFunc(endedArgs, func(v string) bool { return strings.HasPrefix(v, j.Dir+"=") }) {
			t.Fatalf("a run is %+v, want its Job failed after its measured step, judged, and given to shapes-report with -job-ended (%v); it printed:\n%s", j, endedArgs, &tc.out)
		}
	}
	if len(st.FailureStops) > 0 {
		t.Errorf("the campaign stopped %v, though each failed Job ended after its verdict", st.FailureStops)
	}
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe prod-32's lost readings; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	err = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339))
	st = tc.stateNow()
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 2 || j.Shape != "prod-32" || j.Kind != shapeKindFirst {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		if !slices.Equal(j.Planned.Steps, []string{"1", "2", "restart"}) || slices.Contains(args, "--headroom") ||
			argAfter(args, "--prewarm") != "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3" {
			t.Errorf("prod-32's owed run on dump 2 runs the steps %v with %v, want 1, 2 and its restart alone", j.Planned.Steps, args)
		}
		if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" {
			t.Errorf("dump 2 ended with %v and the outcome %+v, want prod-32 named; it printed:\n%s", err, st.Outcome, &tc.out)
		}
		return
	}
	t.Errorf("dump 2 ran %v (%v), want prod-32's owed first run; it printed:\n%s", shapeJobs(st, 0), err, &tc.out)
}

// A Job that ends after its measured step and before its copy's recall check ends keeps its
// verdict, taken once the check ended, and counts toward no stop.
func TestCampaignTakesTheVerdictOfARunEndedBeforeTheCheckOnceTheCheckEnds(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"slow"}, "large-48/first": {"ends-after-measured"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	j := jobOfState(st, "large-48", shapeKindFirst)
	a := st.Dumps[0].Copies[0].Recall.Attempts[0]
	recall := tc.cluster.jobs[a.Job]
	switch {
	case a.Host == j.Name:
		t.Fatalf("large-48's first run hosted the prepared copy's check; the test wants another host")
	case j.State != jobFailed || !tc.cluster.jobs[j.Name].endedAt.Before(recall.endedAt):
		t.Errorf("large-48's first run is %s, its Job ended at %s, want failed before the check ended at %s", j.State, tc.cluster.jobs[j.Name].endedAt, recall.endedAt)
	case !j.Judged || tc.tools.judged[j.Name].Before(recall.endedAt):
		t.Errorf("large-48's first run was judged (%t) at %s, want once the check ended at %s", j.Judged, tc.tools.judged[j.Name], recall.endedAt)
	case st.FailureStops["large-48"] != "" || jobOfState(st, "large-48", shapeKindRerun) != nil:
		t.Errorf("large-48's Job, ended after its measured step, counted for nothing: stops %v, runs %v", st.FailureStops, shapeJobs(st, 0))
	}
}

// The first run of a copy at the head's build to pause after its measured step hosts the copy's
// recall check; a check with no result runs once more on that host while it pauses, and then, or
// where the host is gone, the next run of the copy to pause hosts it; where no run is left, the
// copy's runs on the dump go to the next dump (-host-lost), counting toward no stop.
func TestCampaignHostsARecallCheckOnTheNextRunWhereItsHostGaveNoResult(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outcomes map[string][]string
		hosts    []string
		lost     bool
	}{
		{"no result twice on the host, then a pass on the next", map[string][]string{"recall/prepared": {"recall-none", "recall-none"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "alone-32", "large-48"}, false},
		{"the host gone, then a pass on the next", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "large-48"}, false},
		{"the host gone and none left", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}},
			[]string{"alone-32"}, true},
		{"an M line naming another head, then a pass on the host", map[string][]string{"recall/prepared": {"recall-other-head"}},
			[]string{"alone-32", "alone-32"}, false},
		{"a non-zero exit with no V line, then a pass on the host, no miss", map[string][]string{"recall/prepared": {"recall-none"}},
			[]string{"alone-32", "alone-32"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, tc.outcomes)
			err := c.run(c.start...)
			st := c.stateNow()
			rc := st.Dumps[0].Copies[0].Recall
			var hosts []string
			for _, a := range rc.Attempts {
				hosts = append(hosts, jobOfName(st, a.Host).Shape)
			}
			if !slices.Equal(hosts, tc.hosts) {
				t.Errorf("the prepared copy's check was hosted by %v, want %v; it printed:\n%s", hosts, tc.hosts, &c.out)
			}
			var exit exitStatusError
			if tc.lost {
				// With no run left, the check waits for a fix on its host's kept instance while that
				// instance's life holds a full bound; only after it do the copy's runs move.
				if !errors.As(err, &exit) || exit.status != campaignExitWaits || rc.Held != shapeRecallNoResult || rc.HostLost != "" {
					t.Fatalf("the campaign ended with %v and the check %+v, want it waiting for a fix on its host's kept instance; it printed:\n%s", err, rc, &c.out)
				}
				deleteAfter, _ := time.Parse(time.RFC3339, argAfter(c.cluster.jobs[rc.Attempts[0].Host].args, "--delete-after"))
				c.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
				err = c.run("-state", c.state, "-resume")
				st = c.stateNow()
				rc = st.Dumps[0].Copies[0].Recall
			}
			var lost []string
			for _, args := range c.tools.reports {
				if v := argAfter(args, "-host-lost"); v != "" {
					lost = append(lost, v)
				}
			}
			switch {
			case tc.lost && (rc.HostLost == "" || !slices.Contains(lost, st.Dumps[0].Copies[0].Instance+"@"+stampUTC(testCampaignSnapshot))):
				t.Errorf("the check's host is lost %q, and shapes-report took -host-lost %v, want the prepared copy's on dump 1 once its host's life held no bound", rc.HostLost, lost)
			case tc.lost && (!errors.As(err, &exit) || exit.status != campaignExitNextDump || st.FailureStops["alone-32"] != ""):
				t.Errorf("the campaign ended with %v and the stops %v, want the copy's runs owed to the next dump and no stop", err, st.FailureStops)
			case !tc.lost && (err != nil || rc.Passed == nil || !*rc.Passed):
				t.Errorf("the campaign ended with %v and the check %+v, want it passed on its last host", err, rc)
			}
		})
	}
}

// The dry run's runs size their hub claims from every byte sent (--prewarm-past-60-size, twice the
// planned step-4 end, no --hub-claim-bytes); each run that replayed measures the hub store's growth by
// stream, posted in hub-growth.json, and a run that measured none fails the dry run.
func TestCampaignDryRunMeasuresTheHubStoresGrowth(t *testing.T) {
	dry := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		i := slices.Index(tc.start, "-hub-growth")
		tc.start = append(dropFlags(slices.Delete(tc.start, i, i+2), "-recall-dry-run"), "-dry-run")
		return tc, tc.run(tc.start...)
	}
	tc, err := dry(nil)
	if err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		size := map[bool]string{true: "9600s", false: ""}[j.Kind.firstSteps()]
		if slices.Contains(args, "--hub-claim-bytes") || argAfter(args, "--prewarm-past-60-size") != size || j.Store != nil {
			t.Errorf("the dry run's %s %s run takes --hub-claim-bytes %q and --prewarm-past-60-size %q, want none and %q", j.Shape, j.Kind,
				argAfter(args, "--hub-claim-bytes"), argAfter(args, "--prewarm-past-60-size"), size)
		}
	}
	posted, _, err := readStepFile[campaignHubFile](filepath.Join(tc.state, campaignHubGrowthFile), "hub growth", "a hub-growth.json", false)
	if err != nil || len(posted.Streams) != 2 || *posted.Streams[1].GrowthBytesPerHour != testHubGrowth || posted.Streams[0].Discard != "new" {
		t.Errorf("the dry run posted %+v (%v), want each stream's growth, limit and discard", posted, err)
	}
	// It posts the bytes each run's hub was sized for, and each campaign first run's least and full
	// store by stream: prod-32's, before step 4 12,690 s at the ten-times rate, holds the revisions
	// stream at its 10 GiB limit and the events stream's 20 GiB an hour over 3,600 s more, or 6,400 s,
	// twice its step 4's end at the 3 GB/s its step 1 read.
	stores, _, err := readStepFile[struct {
		Runs []struct {
			Run      string `json:"run"`
			HubClaim struct {
				Basis string `json:"basis"`
			} `json:"hub_claim"`
			Window string         `json:"step_4_window"`
			Step4  *campaignStep4 `json:"step_4_plan"`
		} `json:"runs"`
		First []struct {
			Shape string                `json:"shape"`
			Least []campaignStreamBytes `json:"least"`
			Full  []campaignStreamBytes `json:"full"`
		} `json:"first_runs"`
		Room campaignRoom `json:"room"`
	}](filepath.Join(tc.state, "dry-run-stores.json"), "stores", "the dry run's stores", false)
	if err != nil || len(stores.Runs) != len(shapeJobs(st, 0)) || len(stores.First) != 7 || stores.Room.Storage == nil {
		t.Fatalf("the dry run posted the stores %+v (%v), want each of its %d runs, the 7 first runs and the room", stores, err, len(shapeJobs(st, 0)))
	}
	for _, r := range stores.Runs {
		if j := jobOfName(st, r.Run); r.HubClaim.Basis != "every_byte_sent" || (j.Kind.firstSteps() && (r.Window != "9600s" || r.Step4 == nil || r.Step4.Rate != 7.5e8)) {
			t.Errorf("the dry run posted its run %s's store as %+v, want every byte sent, and on a first run the 9,600 s step-4 window at 750,000,000 B/s", r.Run, r)
		}
	}
	prod := stores.First[0]
	least := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 16290 / 3600}}
	full := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 19090 / 3600}}
	if prod.Shape != "prod-32" || !slices.Equal(prod.Least, least) || !slices.Equal(prod.Full, full) {
		t.Errorf("the dry run posted prod-32's first run's stores as %+v, want the least %v and the full %v", prod, least, full)
	}
	tc, err = dry(map[string][]string{"alone-32/first": {"no-growth"}})
	if err == nil || !strings.Contains(err.Error(), "measured no hub store growth by stream") || !strings.Contains(err.Error(), jobOfState(tc.stateNow(), "alone-32", shapeKindFirst).Name) {
		t.Errorf("the dry run whose alone-32 run measured no growth ended with %v, want its failure naming the run", err)
	}
}

// A run whose copy is ready too late for its clone to be made and patched within 24 hours of the
// snapshot is never made: late from its copy, the plan says so, and the next dump owes it, planned
// first with the last report's owed runs (-previous). campaign-plan plans a copy still under way as
// ready at its Job's create plus -copy-time, not now.
func TestCampaignMakesNoRunWhoseCopyIsReadyTooLate(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}})
	tc.clock.at = testCampaignSnapshot.Add(24*time.Hour - time.Hour)
	tc.start[slices.Index(tc.start, "-copy-time")+1] = "30m"
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the late runs; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	inrow := jobOfState(st, "n4-48-inrow", shapeKindFirst)
	if inrow == nil || inrow.State != jobLate || !strings.Contains(inrow.Late, "its copy aprime") || tc.cluster.jobs[inrow.Name] != nil {
		t.Fatalf("n4-48-inrow's first run is %+v, want it never made, late from its copy", inrow)
	}
	w := st.Waves[slices.IndexFunc(st.Waves, func(w *campaignWaveState) bool { return w.Dump == 1 && w.Wave == inrow.Wave })]
	plan, _, _ := readStepFile[struct {
		Waves []struct {
			Runs []struct {
				CopyFits  bool `json:"copy_fits"`
				CloneFits bool `json:"clone_fits"`
			} `json:"runs"`
		} `json:"waves"`
	}](w.Plan, "plan", "a campaign-plan output", false)
	if r := plan.Waves[0].Runs[inrow.Planned.PlanIndex]; r.CopyFits || r.CloneFits {
		t.Errorf("the plan says n4-48-inrow's first run fits its copy %t and its clone %t, want neither", r.CopyFits, r.CloneFits)
	}
	aprime := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyAPrime })]
	want := "aprime=n4-48-inrow@" + stampUTC(tc.cluster.jobs[aprime.Job].createdAt.Add(30*time.Minute))
	args := tc.tools.plans[slices.IndexFunc(tc.tools.plans, func(a []string) bool { return filepath.Base(argAfter(a, "-out")) == "plan.json" })]
	var copies []string
	for k, a := range args {
		if a == "-copy" {
			copies = append(copies, args[k+1])
		}
	}
	if !slices.Contains(copies, want) {
		t.Errorf("dump 1's plan took -copy %q, want %q, the copy's create plus -copy-time", copies, want)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	before := len(tc.tools.plans)
	_ = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339))
	previous := ""
	for _, args := range tc.tools.plans[before:] {
		previous = cmp.Or(previous, argAfter(args, "-previous"))
	}
	owed, _, err := readStepFile[campaignReport](previous, "report", "a shapes-report output", false)
	if err != nil || !slices.ContainsFunc(owed.NextDump, func(n campaignOwedEntry) bool { return n.Shape == "n4-48-inrow" }) {
		t.Errorf("dump 2's plan took -previous %q holding %+v (%v), want the owed n4-48-inrow run", previous, owed.NextDump, err)
	}
}

// A copy whose recall check passes on neither of two dumps in a row, whatever its end, an invalid
// check included, stops its runs; the prepared copy's stops the campaign, posted for the architect.
func TestCampaignStopsOnAPreparedCopyWithNoPassOnTwoDumps(t *testing.T) {
	for _, second := range []string{"recall-miss", "recall-invalid"} {
		t.Run(second, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss", second}})
			var exit exitStatusError
			if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
				t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
			}
			snapshot := tc.clock.now().Truncate(time.Second)
			const head = "fedcba9876543210"
			tc.tools.depths[head] = 4000
			err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
				"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
			st := tc.stateNow()
			if !errors.As(err, &exit) || exit.status != campaignExitStopped || st.Outcome == nil ||
				!slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
					return s.Copy != "" && strings.Contains(s.Reason, "passed on neither of two dumps")
				}) {
				t.Errorf("dump 2 ended with %v, the outcome %+v and the stops %+v, want the campaign stopped on the prepared copy's two checks with no pass; it printed:\n%s", err, st.Outcome, st.Stops, &tc.out)
			}
		})
	}
}

// A recall check that ends control_never_falls or invalid holds the copy's runs for the architect:
// it runs once, with no rerun, and no shape the copy serves runs again.
func TestCampaignHoldsACopysRunsWhoseCheckHoldsThem(t *testing.T) {
	for _, outcome := range []string{shapeRecallControlNeverFalls, shapeRecallInvalid} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-" + outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
			if rc := prepared.Recall; rc == nil || len(rc.Attempts) != 1 || rc.Held != outcome || rc.Passed != nil || rc.File == "" {
				t.Fatalf("the prepared copy's check is %+v, want one attempt held on %s; the campaign ended with %v and printed:\n%s", rc, outcome, err, &tc.out)
			}
			if !slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
				return s.Copy == prepared.Instance && strings.Contains(s.Reason, "holds its runs for the architect")
			}) {
				t.Errorf("the stops are %+v, want the prepared copy held for the architect; it printed:\n%s", st.Stops, &tc.out)
			}
			checked := tc.cluster.jobs[prepared.Recall.Attempts[0].Job].endedAt
			for _, j := range st.Jobs {
				if serving, _ := (&campaign{st: st, table: tc.table()}).copyOf(st.Dumps[j.Dump-1], j.Shape); j.Role == campaignRoleShape && serving != nil &&
					serving.Key == tableCopyPrepared && tc.cluster.jobs[j.Name].createdAt.After(checked) {
					t.Errorf("the run %s of a shape the held copy serves was made at %s, after its check ended at %s", j.Name, tc.cluster.jobs[j.Name].createdAt, checked)
				}
			}
		})
	}
}

// Every run at the head's build of a copy whose check on the dump has not run pauses after its
// measured step, a second run or a delay control made on a dump that owes it as well as a first
// run; the base's control never does, nor any run once the check has a record or does not run.
func TestCampaignPausesTheHeadBuildsRunsUntilTheCopysCheckRuns(t *testing.T) {
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "recall.sh"}}}
	d := &campaignDump{Index: 1, ServerCommit: "0123456789abcdef"}
	for _, tc := range []struct {
		name   string
		recall *campaignCopyRecall
		kind   shapeRunKind
		want   bool
	}{
		{"a first run, the check not run", nil, shapeKindFirst, true},
		{"a second run, the check not run", nil, shapeKindSecond, true},
		{"a delay control, the check not run", nil, shapeKindControlDelay, true},
		{"the base's control, the check not run", nil, shapeKindControl, false},
		{"a second run, the check recorded", &campaignCopyRecall{File: "recall-record.json"}, shapeKindSecond, false},
		{"a first run, the host lost", &campaignCopyRecall{HostLost: "no run left"}, shapeKindFirst, false},
	} {
		if got := c.pausesForCheck(d, &campaignCopy{Key: tableCopyPrepared, Recall: tc.recall}, tc.kind); got != tc.want {
			t.Errorf("%s: pauses %t, want %t", tc.name, got, tc.want)
		}
	}
}

// dropFlags is args without each of flags and the value after it, wherever they come.
func dropFlags(args []string, flags ...string) []string {
	var out []string
	for k := 0; k < len(args); k++ {
		if slices.Contains(flags, args[k]) {
			k++
			continue
		}
		out = append(out, args[k])
	}
	return out
}

// checkArgs are the values of each of flag in a recall Job's args, in order.
func checkArgs(args []string, flag string) []string {
	var out []string
	for k := range len(args) - 1 {
		if args[k] == flag {
			out = append(out, args[k+1])
		}
	}
	return out
}

// parseTestDuration is s as Go reads a duration, 0 where it is none.
func parseTestDuration(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d
}

// Each attempt at the check is bounded at its given time and 30 minutes, past 2 hours where the
// given time is, and names the commit its script came from; a run that may host it pauses for all
// its instance's life leaves the check, which holds an attempt, its rerun and their start.
func TestCampaignBoundsEachRecallAttemptAtTheGivenTimeAndHalfAnHour(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "3h30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, cp := range st.Dumps[0].Copies {
		a := cp.Recall.Attempts[0]
		args := tc.cluster.jobs[a.Job].args
		if argAfter(args, "--deadline") != "14400s" || a.Deadline != campaignDuration(4*time.Hour) || argAfter(args, "--check-commit") != testRecallCommit {
			t.Errorf("the copy %s's check took --deadline %q (%s) and --check-commit %q, want 14400s, the given 3h30m and 30 minutes, and %s",
				cp.Key, argAfter(args, "--deadline"), time.Duration(a.Deadline), argAfter(args, "--check-commit"), testRecallCommit)
		}
		if most, err := time.ParseDuration(argAfter(tc.cluster.jobs[a.Host].args, "--pause-max")); err != nil || most < 8*time.Hour+15*time.Minute {
			t.Errorf("the copy %s's check's host pauses for --pause-max %q, want at least two attempts of 4 hours and 15 minutes to start them", cp.Key, argAfter(tc.cluster.jobs[a.Host].args, "--pause-max"))
		}
	}
}

// The psql reference runs beside its two files, each under its own name, with the restoring
// login's DSN alone in COPY_DSN, the host's address, production's, the head's and main's commits and
// the copy's multiple in its env, and as psql -v the server build's 20 depths, the guard's two
// prefixes and its copy's frozen_at, a derived copy's its prepared copy's; every restore is marked
// and guarded with the files and the neighbour prefix it is given.
func TestCampaignGivesThePsqlReferenceItsFilesEnvAndVariables(t *testing.T) {
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	inputs := filepath.Join(tc.state, "inputs", "recall", st.RecallVersions[0].Hash)
	prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	derived := 0
	for _, cp := range st.Dumps[0].Copies {
		if cp.Role == campaignRoleDerive {
			derived++
			if cp.FrozenAt == nil || !cp.FrozenAt.Equal(*prepared.FrozenAt) {
				t.Errorf("the derived copy %s keeps frozen_at %v, want its prepared copy's %v", cp.Key, cp.FrozenAt, prepared.FrozenAt)
			}
		}
		if cp.Role == campaignRolePrepare {
			args := tc.cluster.jobs[cp.Job].args
			if argAfter(args, "--mark-sql") != filepath.Join(tc.state, "inputs", "mark.sql") || argAfter(args, "--guard-sql") != filepath.Join(tc.state, "inputs", "guard.sql") ||
				argAfter(args, "--neighbour-prefix") != "example_neighbour_" {
				t.Errorf("the copy %s's prepare takes --mark-sql %q, --guard-sql %q and --neighbour-prefix %q, want the kept files and the prefix", cp.Key,
					argAfter(args, "--mark-sql"), argAfter(args, "--guard-sql"), argAfter(args, "--neighbour-prefix"))
			}
		}
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		if argAfter(args, "--command-file") != filepath.Join(inputs, "meaning-recall-check.sh") ||
			!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(inputs, "meaning-recall-check.sql"), filepath.Join(inputs, "meaning-recall-worker.sql")}) {
			t.Errorf("the copy %s's check runs %q beside %q, want the kept files under their own names", cp.Key, argAfter(args, "--command-file"), checkArgs(args, "--check-input"))
		}
		env := checkArgs(args, "--check-env")
		want := []string{"COPY_HOST=10.1.0.7", "PROD_ADDRESS=10.0.0.9", "HEAD_SHA=0123456789abcdef", "MAIN_SHA=" + testBaseCommit, "COPY_MULTIPLE=10"}
		if argAfter(args, "--check-dsn-env") != "COPY_DSN" || !slices.Equal(env, want) {
			t.Errorf("the copy %s's check takes --check-dsn-env %q and --check-env %q, want COPY_DSN and %q", cp.Key, argAfter(args, "--check-dsn-env"), env, want)
		}
		vars := map[string]string{}
		given := checkArgs(args, "--check-arg")
		for k := 0; k+1 < len(given); k += 2 {
			name, v, _ := strings.Cut(given[k+1], "=")
			if given[k] != "-v" {
				t.Errorf("the copy %s's check takes %q, not psql -v NAME=VALUE pairs", cp.Key, given)
				break
			}
			vars[name] = v
		}
		for _, name := range campaignCheckNames() {
			if vars[name] != "3000" {
				t.Errorf("the copy %s's check takes -v %s=%q, want the server build's 3000", cp.Key, name, vars[name])
			}
		}
		if vars["neighbour_prefix"] != "example_neighbour_" || vars["instance_prefix"] != "example-scratch-" || cp.FrozenAt == nil ||
			vars["frozen_at"] != cp.FrozenAt.UTC().Format(time.RFC3339Nano) || len(vars) != 25 {
			t.Errorf("the copy %s's check takes the variables %v, want the 20 depths, t, cap, the two prefixes and its frozen_at %v", cp.Key, vars, cp.FrozenAt)
		}
	}
	if derived == 0 {
		t.Fatalf("the campaign made no derived copy, whose check takes its prepared copy's frozen_at")
	}
}

// A copy with no frozen_at in its record has no check: its start is refused, naming the copy.
func TestCampaignRefusesACheckWithoutItsCopysFrozenAt(t *testing.T) {
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "meaning-recall-check.sh"}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Dir: t.TempDir()}
	_, err := c.recallArgs(context.Background(), &campaignDump{Index: 1}, &campaignCopy{Key: tableCopyAPrime}, host, "example-scratch-x", time.Hour, nil)
	if err == nil || !strings.Contains(err.Error(), "copy aprime") || !strings.Contains(err.Error(), "frozen_at") {
		t.Errorf("a check of a copy with no frozen_at started with %v, want it refused naming the copy", err)
	}
}

// The Go test is built once at the dump's server commit and its own files' version for the recall
// pod's architecture, under the build lock, and run as the check with its DSN alone, its test's name
// and the given time, and its inputs in its env under their names in capitals with CB_RECALL_.
func TestCampaignBuildsTheGoTestAtTheServerCommitAndRunsItAlone(t *testing.T) {
	tc := newTestGoTestCampaign(t, nil, testGoTestServer)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	v := st.RecallVersions[0]
	binary := filepath.Join(tc.state, "inputs", "recall-"+testGoTestServer+"-"+v.Hash[:12]+"-arm64.test")
	if want := [][]string{{st.Config.Repo, testGoTestServer, testGoTestServer, strings.Join(campaignRecallTestFiles, ","), "github.com/sjawhar/envoy/internal/dispatch/api", "arm64",
		st.Config.RecallBuildLock, binary}}; !slices.EqualFunc(tc.tools.builds, want, slices.Equal) {
		t.Errorf("the check's test was built %v, want once %v", tc.tools.builds, want)
	}
	for _, cp := range st.Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		env := checkArgs(args, "--check-env")
		if argAfter(args, "--check-binary") != binary || argAfter(args, "--check-commit") != testGoTestServer || argAfter(args, "--check-dsn-env") != campaignGoTestDSNEnv ||
			!slices.Equal(checkArgs(args, "--check-arg"), []string{"-test.run=^(" + testGoTestName + ")$", "-test.timeout=1200s", "-test.v"}) ||
			slices.Contains(args, "--command-file") || !slices.Contains(env, "CB_RECALL_NEIGHBOUR_PREFIX=example_neighbour_") ||
			!slices.Contains(env, "CB_RECALL_HEAD_SHA="+testGoTestServer) || !slices.Contains(env, "CB_RECALL_MAIN_SHA="+testBaseCommit) || !slices.Contains(env, "COPY_MULTIPLE=10") ||
			!slices.Contains(env, "CB_RECALL_ISSUE_L=3000") || !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "CB_RECALL_FROZEN_AT=") }) ||
			!slices.Equal(checkInputNames(args), recallVersionInputs(true, v)) {
			t.Errorf("the copy %s's check took %q, want the binary built at %s with its DSN alone, its test and the given time", cp.Key, args, testGoTestServer)
		}
	}
}

// A recall check of a test binary is cluster.sh recall run in the issue pod, under the run name, with
// the loadtest image and the harness loadgen; its record and log are read from its CLUSTER_ROOT, and
// a cluster.sh that exits non-zero ends the check failed, naming the exit.
func TestCampaignRunsABinaryCheckThroughClusterShRecallInThePod(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "cluster.sh")
	if err := os.WriteFile(script, []byte(`#!/bin/bash
printf '%s\n' "$@" >"$LOADTEST_CLUSTER_ROOT.args"
d=$LOADTEST_CLUSTER_ROOT/recall/$LOADTEST_RUN_NAME-recall-0a0b0c0d
mkdir -p "$d"
printf '{"outcome": "pass", "loadgen": "%s"}\n' "$LOADTEST_CLUSTER_LOADGEN" >"$d/recall.json"
echo "V|pass" >"$d/recall.log"
[ "${FAKE_EXIT:-0}" = 0 ] || echo "recall: the check did not run"
exit "${FAKE_EXIT:-0}"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	k := kubeCampaignCluster{cfg: campaignConfig{ClusterSh: script, Image: "example.invalid/loadtest" + testDigest, HarnessLoadgen: "/example/loadgen"}, dir: dir}
	args := []string{campaignRoleRecall, "--namespace", "example-namespace", "--instance", "example-scratch-x", "--check-binary", "/example/recall.test"}
	await := func(name string) campaignJobStatus {
		for range 200 {
			s, err := k.Status(context.Background(), name)
			if err != nil {
				t.Fatal(err)
			}
			if s.State != jobRunning {
				return s
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("cluster.sh recall of %s did not end", name)
		return campaignJobStatus{}
	}
	if err := k.Create(context.Background(), "c1a2c-0a1b2c3d-rc1", args); err != nil {
		t.Fatal(err)
	}
	if s := await("c1a2c-0a1b2c3d-rc1"); s.State != jobSucceeded {
		t.Errorf("cluster.sh recall that exited 0 ended %+v", s)
	}
	out := t.TempDir()
	if err := k.Fetch(context.Background(), "c1a2c-0a1b2c3d-rc1", time.Time{}, time.Time{}, out); err != nil {
		t.Fatal(err)
	}
	rec, _ := os.ReadFile(filepath.Join(out, campaignRecallFile))
	given, _ := os.ReadFile(filepath.Join(k.recallDir("c1a2c-0a1b2c3d-rc1"), "root.args"))
	if !strings.Contains(string(rec), `"loadgen": "/example/loadgen"`) || !strings.HasSuffix(string(given), "--name\nc1a2c-0a1b2c3d-rc1\n--image\nexample.invalid/loadtest"+testDigest+"\n") {
		t.Errorf("cluster.sh recall ran with %q and gave the record %q, want the check's args, its run name and image, and the harness loadgen", given, rec)
	}
	t.Setenv("FAKE_EXIT", "1")
	if err := k.Create(context.Background(), "c1a2c-0a1b2c3d-rc2", args); err != nil {
		t.Fatal(err)
	}
	if s := await("c1a2c-0a1b2c3d-rc2"); s.State != jobFailed || !strings.Contains(s.Reason, "exited 1: recall: the check did not run") {
		t.Errorf("cluster.sh recall that exited 1 ended %+v, want failed naming its exit and last line", s)
	}
}

// The check's Go test is built from a git worktree of the server commit given, not from the
// repository's working tree, with the test's own files taken from the commit they came from, and
// runs; test files that do not build against the server commit fail the build. The test's own files
// are read at their commit, each under a directory named.
func TestCampaignBuildsTheRecallTestAtItsCommit(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	repo := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.email=campaign@example.invalid", "-c", "user.name=campaign"}, args...)...)
		cmd.Dir = repo
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	write := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		git("add", ".")
		git("commit", "-q", "-m", message)
		return git("rev-parse", "HEAD")
	}
	test := func(say string) string {
		return "package recall\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDepth(t *testing.T) { fmt.Println(\"" + say + "\", " + say[strings.LastIndex(say, " ")+1:] + ") }\n"
	}
	git("init", "-q")
	write("go.mod", "module example.invalid/recall\n\ngo 1.22\n")
	write("depth.go", "package recall\n\nconst depth = 1\n")
	write("depth_test.go", test("depth"))
	write("testdata/check/queries.txt", "q1\n")
	server := commit("depth 1")
	write("depth.go", "package recall\n\nconst depth = 2\n")
	write("depth_test.go", test("fixed depth"))
	write("testdata/check/more.txt", "q2\n")
	fixed := commit("the test fixed, the server's depth 2")
	write("depth.go", "package recall\n\nconst depth, depthTwo = 2, 2\n")
	write("depth_test.go", test("fixed depthTwo"))
	serverCode := commit("a test that needs the server's depthTwo")
	write("depth.go", "package recall\n\nconst depth = 3\n")
	files := []string{"depth_test.go", "testdata/check/"}
	run := func(from string) (string, error) {
		out := filepath.Join(t.TempDir(), "recall.test")
		if err := (podCampaignTools{}).BuildRecallTest(context.Background(), repo, server, from, files, "example.invalid/recall", runtime.GOARCH, filepath.Join(t.TempDir(), "build.lock"), out); err != nil {
			return "", err
		}
		b, err := exec.Command(out, "-test.run", "^TestDepth$", "-test.v").CombinedOutput()
		return string(b), err
	}
	if out, err := run(server); err != nil || !strings.Contains(out, "depth 1\n") {
		t.Errorf("the test built at %s printed %q (%v), want the commit's depth 1", server, out, err)
	}
	if out, err := run(fixed); err != nil || !strings.Contains(out, "fixed depth 1\n") {
		t.Errorf("the test from %s built at %s printed %q (%v), want the fixed test at the server commit's depth 1", fixed, server, out, err)
	}
	if _, err := run(serverCode); err == nil || !strings.Contains(err.Error(), "depthTwo") {
		t.Errorf("the test from %s, which needs the server's depthTwo, built at %s with %v, want it refused", serverCode, server, err)
	}
	if trees := git("worktree", "list"); strings.Count(trees, "\n") != 0 {
		t.Errorf("the builds left the worktrees %q", trees)
	}
	got, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, fixed, files)
	want := map[string]string{}
	for name, text := range map[string]string{"depth_test.go": test("fixed depth"), "testdata/check/queries.txt": "q1\n", "testdata/check/more.txt": "q2\n"} {
		sum := sha256.Sum256([]byte(text))
		want[name] = hex.EncodeToString(sum[:])
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("the test's files at %s are %v (%v), want %v", fixed, got, err, want)
	}
	if _, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, server, []string{"testdata/none/"}); err == nil || !strings.Contains(err.Error(), "testdata/none/") {
		t.Errorf("the test's files under a directory the commit holds none of were read with %v, want it refused naming it", err)
	}
}

// After an attempt cut at its bound, the check runs once more on its host given what the host's
// instance's life leaves after its later steps, more than the bound.
func TestCampaignGivesARerunAfterACutAttemptWhatItsHostsLifeLeaves(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-cut"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	rc := tc.stateNow().Dumps[0].Copies[0].Recall
	if len(rc.Attempts) != 2 || rc.Attempts[0].Host != rc.Attempts[1].Host || rc.Passed == nil || !*rc.Passed {
		t.Fatalf("the prepared copy's check is %+v, want a cut attempt and a pass on the same host", rc)
	}
	first, again := rc.Attempts[0], rc.Attempts[1]
	host := tc.cluster.jobs[first.Host]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(host.args, "--delete-after"))
	made := tc.cluster.jobs[again.Job].createdAt
	if again.Deadline <= first.Deadline || made.Add(time.Duration(again.Deadline)).After(deleteAfter.Add(-campaignLifeMargin)) ||
		argAfter(tc.cluster.jobs[again.Job].args, "--deadline") != clusterSeconds(again.Deadline) {
		t.Errorf("the rerun after the cut attempt (bound %s) is bounded at %s (--deadline %q), made at %s, want more than the bound within its host's life to %s",
			time.Duration(first.Deadline), time.Duration(again.Deadline), argAfter(tc.cluster.jobs[again.Job].args, "--deadline"), made, deleteAfter)
	}
}

// A rerun never runs past its host's pause, which must still hold its start.
func TestCampaignBoundsARerunWithinItsHostsPause(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	now := testCampaignSnapshot.Add(5 * time.Hour)
	paused := now.Add(-10 * time.Minute)
	c := &campaign{table: table, now: func() time.Time { return now }, st: &campaignState{Config: campaignConfig{RecallTime: campaignDuration(20 * time.Minute),
		Warmup: campaignDuration(30 * time.Minute), PrewarmDuration: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Shape: "prod-32", Kind: shapeKindFirst, PausedAt: &paused,
		Args: []string{"--delete-after", stampUTC(now.Add(30 * time.Hour)), "--pause-max", "3600s"}, Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst}}
	for _, cut := range []bool{true, false} {
		if bound, err := c.rerunBound(host, cut); err != nil || bound != 35*time.Minute {
			t.Errorf("a rerun (after a cut %t) of a host paused 10 minutes of its hour is bounded at %s (%v), want the 35 minutes its pause leaves less 15 to start it", cut, bound, err)
		}
	}
}

// The dry run runs the check through its route on its copies, at the head's depths where they are
// mapped, else at none, the command's defaults, saying which; its records gate no verdict, so an
// invalid or no_proof check on the seed fails nothing. A check with no result (a non-zero exit, no V
// line, a verdict word other than pass, miss, no_proof and invalid, depths other than those passed),
// readings that walked a slice without its graph, or a copy whose guard did not refuse it before its
// mark, fail the dry run.
func TestCampaignDryRunRunsTheCheckThroughItsRoute(t *testing.T) {
	dry := func(outcomes map[string][]string, change func(*testCampaign)) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(dropFlags(tc.start, "-hub-growth", "-recall-dry-run"), "-dry-run")
		if change != nil {
			change(tc)
		}
		return tc, tc.run(tc.start...)
	}
	tc, err := dry(map[string][]string{"recall/prepared": {"recall-invalid"}, "recall/aprime": {"recall-no_proof"}}, nil)
	st := tc.stateNow()
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Fatalf("the dry run with an invalid and a no_proof check ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	if !slices.ContainsFunc(tc.tools.reports, func(a []string) bool { return slices.Contains(a, "-recall-not-gating") }) {
		t.Errorf("no shapes-report of the dry run took -recall-not-gating: %v", tc.tools.reports)
	}
	for _, cp := range st.Dumps[0].Copies {
		if b, err := os.ReadFile(cp.Recall.File); err != nil || !strings.Contains(string(b), `"issue_l": "head"`) || strings.Contains(string(b), `"stand-in"`) {
			t.Errorf("the dry run's copy %s's check record says %s (%v), want every value's source the head", cp.Key, b, err)
		}
	}
	// Where the head maps no constant the dry run passes check doc v2's stand-in values, named so.
	standIns := func(tc *testCampaign) {
		tc.start = dropFlags(tc.start, "-depth-constant")
		for _, name := range campaignCheckNames() {
			tc.start = append(tc.start, "-dry-run-stand-in", name+"=1000")
		}
	}
	tc, err = dry(nil, standIns)
	if err != nil {
		t.Fatalf("the dry run with stand-ins ended with %v; it printed:\n%s", err, &tc.out)
	}
	for _, cp := range tc.stateNow().Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		b, _ := os.ReadFile(cp.Recall.File)
		if !slices.Contains(checkArgs(args, "--check-arg"), "cap=1000") || len(checkArgs(args, "--check-arg")) != 50 || !strings.Contains(string(b), `"cap": "stand-in"`) {
			t.Errorf("the dry run's copy %s's check with stand-ins took %q and recorded %s, want each stand-in passed and named its source", cp.Key, checkArgs(args, "--check-arg"), b)
		}
	}
	if c, err := dry(nil, func(tc *testCampaign) { tc.start = dropFlags(tc.start, "-depth-constant") }); err == nil || !strings.Contains(err.Error(), "-dry-run-stand-in") {
		t.Errorf("the dry run with neither the head's constants nor stand-ins ended with %v, want it refused; it printed:\n%s", err, &c.out)
	}
	for _, tc := range []struct {
		outcomes map[string][]string
		names    string
	}{
		{map[string][]string{"recall/prepared": {"recall-none"}}, "has no result: the check exited 2"},
		{map[string][]string{"recall/prepared": {"recall-other-depths"}}, "has no result: readings at depths other than those passed"},
		{map[string][]string{"recall/prepared": {"recall-unknown-verdict"}}, `has no result: the verdict "maybe"`},
		{map[string][]string{"recall/prepared": {"recall-walked-without-graph"}}, "walked a slice without its graph"},
		{map[string][]string{tableCopyPrepared: {"guard-open"}}, "guard_before"},
	} {
		if c, err := dry(tc.outcomes, nil); err == nil || !strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "dry run's") {
			t.Errorf("the dry run with %v ended with %v, want it failed naming %q; it printed:\n%s", tc.outcomes, err, tc.names, &c.out)
		}
	}
}

// A check owner's fix of an invalid check, named once its host's pause is over while the host's
// instance lives, runs the check again on that instance only once the host's later steps have ended,
// never in them: the host kept its instance for it, and deletes it after. A pass there lets the
// copy's runs count.
func TestCampaignRunsAFixedCheckOnItsHostsKeptInstanceAfterItsLastStep(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	preparedOf := func(st *campaignState) *campaignCopy {
		return st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	}
	tc.cluster.crashWhen = func(st *campaignState) bool {
		rc := preparedOf(st).Recall
		return rc != nil && rc.Held == shapeRecallInvalid && jobOfName(st, rc.Attempts[0].Host).Resumed
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced once the invalid check's host was resumed; it printed:\n%s", err, &tc.out)
	}
	prepared := preparedOf(tc.stateNow())
	first := prepared.Recall.Attempts[0]
	host := tc.cluster.jobs[first.Host]
	if host.ended {
		t.Fatalf("the host %s ended before the fix was named; the test wants it in its later steps", first.Host)
	}
	const ref = "dispatch://example/comment/fix-1"
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", prepared.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref)
	st := tc.stateNow()
	rc := preparedOf(st).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Job == "" || again.Host != first.Host || again.Instance != first.Instance {
		t.Fatalf("the prepared copy's check is %+v, want it run once more for the fix on its host's instance %s; the campaign ended with %v and printed:\n%s", rc, first.Instance, err, &tc.out)
	}
	ran := tc.cluster.jobs[again.Job]
	if ran.createdAt.Before(host.endedAt) || again.Deadline != campaignDuration(50*time.Minute) || argAfter(ran.args, "--deadline") != "3000s" {
		t.Errorf("the fix's check was made at %s bounded at %s, its host in its later steps until %s, want it after them with the full bound of 50 minutes",
			ran.createdAt, time.Duration(again.Deadline), host.endedAt)
	}
	if rc.Passed == nil || !*rc.Passed || rc.Held != "" {
		t.Errorf("the prepared copy's check after the fix is %+v, want it passed", rc)
	}
	if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, prepared.Instance+"="+filepath.Join(tc.state, "runs", again.Job, "recall-record.json")) {
		t.Errorf("the last shapes-report took %v, want the fix's check record as the copy's -recall", last)
	}
	i := slices.IndexFunc(st.Jobs, func(o *campaignJob) bool { return o.Role == campaignRoleDelete && o.Host == first.Host })
	if i < 0 || st.Jobs[i].Args[len(st.Jobs[i].Args)-1] != first.Instance || tc.cluster.jobs[st.Jobs[i].Name].createdAt.Before(ran.endedAt) {
		t.Errorf("the host's kept instance %s was not deleted once the fix's check ended at %s", first.Instance, ran.endedAt)
	}
	if err := tc.run("-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@"+stampUTC(testCampaignSnapshot)+"="+ref); err == nil {
		t.Errorf("a -recall-fix of no copy of the campaign was taken")
	}
}

// A fix named once the host's instance's life no longer holds a full bound never runs on that
// instance: it goes to the next run of the copy at the head's build to end its step 2, and with none
// left the copy's runs on the dump go to the next dump.
func TestCampaignSendsAFixTheHostsLifeNoLongerHoldsToTheNextHost(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	preparedOf := func(st *campaignState) *campaignCopy {
		return st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	}
	tc.cluster.crashWhen = func(st *campaignState) bool {
		rc := preparedOf(st).Recall
		return rc != nil && rc.Held == shapeRecallInvalid && jobOfName(st, rc.Attempts[0].Host).Resumed
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced once the invalid check's host was resumed; it printed:\n%s", err, &tc.out)
	}
	prepared := preparedOf(tc.stateNow())
	first := prepared.Recall.Attempts[0]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[first.Host].args, "--delete-after"))
	tc.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
	const ref = "dispatch://example/comment/fix-late"
	if err := tc.run("-state", tc.state, "-resume", "-recall-fix", prepared.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref); errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the campaign taken up with the fix spun past %s without ending its dump: %v; it printed:\n%s", testCampaignBound, err, &tc.out)
	}
	rc := preparedOf(tc.stateNow()).Recall
	if slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Host == first.Host }) {
		t.Errorf("the fix ran on the host %s's instance, whose life no longer held a full bound: %+v", first.Host, rc.Attempts)
	}
	if !slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Job != "" }) && rc.HostLost == "" {
		t.Errorf("the prepared copy's check is %+v, want the fix run on the copy's next host or its runs moved to the next dump; it printed:\n%s", rc, &tc.out)
	}
}

// A host whose invalid check has a fix named and not yet run ends its step 4 once a later end would
// leave the fix less than a full bound after step 5 within its instance's life, and not before.
func TestCampaignEndsAHostsStepFourWhereANamedFixWouldNoLongerFit(t *testing.T) {
	clock := &fakeCampaignClock{at: testCampaignSnapshot}
	deleteAfter := testCampaignSnapshot.Add(campaignDeleteAfter)
	threshold := deleteAfter.Add(-campaignLifeMargin - 50*time.Minute - campaignRecallStart)
	cluster := &fakeCampaignCluster{t: t, clock: clock, yields: map[string]string{}, fixRooms: map[string]string{}, steps: map[string]string{}, jobs: map[string]*fakeCampaignJob{
		"c1a2c-d1-w1-r1": {args: []string{"--prewarm", "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3"}, reads: 1, outcome: "pass"}}}
	c := &campaign{dir: t.TempDir(), kube: cluster, now: clock.now, out: io.Discard, st: &campaignState{Schema: campaignSchema,
		Config:         campaignConfig{RecallTime: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}},
		RecallFixes:    []string{"example-scratch-copy@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/fix-1"},
		Dumps: []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Instance: "example-scratch-copy",
			Recall: &campaignCopyRecall{Held: shapeRecallInvalid, Attempts: []*campaignRecallAttempt{{Host: "c1a2c-d1-w1-r1", Instance: "example-scratch-host", Job: "c1a2c-0a1b2c3d-rc1"}}}}}}},
		Jobs: []*campaignJob{{Name: "c1a2c-d1-w1-r1", Role: campaignRoleShape, Dump: 1, State: jobRunning, Args: []string{"--delete-after", stampUTC(deleteAfter)}},
			{Name: "c1a2c-0a1b2c3d-rc1", Role: campaignRoleRecall, Dump: 1, State: jobSucceeded, Fetched: true}}}}
	for _, at := range []time.Time{threshold.Add(-time.Minute), threshold} {
		clock.at = at
		if err := c.cutForFixes(context.Background()); err != nil {
			t.Fatal(err)
		}
		if yielded := cluster.fixRooms["c1a2c-d1-w1-r1"] != ""; yielded != !at.Before(threshold) || len(cluster.yields) != 0 || (yielded && c.st.Jobs[0].Yielded != "prewarm-restart") {
			t.Errorf("at %s, %s before its instance's life ends, the host's step 4 ended %t (recorded %q), want it ended from %s on",
				at, deleteAfter.Sub(at), yielded, c.st.Jobs[0].Yielded, threshold)
		}
	}
}

// A check that exits 3 with a REFUSED|input| line naming an input the campaign passed, as the check
// names it (the command's -v name, or the Go test's CB_RECALL_ name in capitals), wherever the line
// is, is the campaign's fault: its record says so, the copy waits, posted for the architect, not the
// check's owner, and nothing reruns it until -resume brings the corrected input with a fix, which
// runs on the host's kept instance.
func TestCampaignHoldsACheckThatExitsNamingAnInputUntilTheInputIsCorrected(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		goTest        bool
	}{
		{"the command's refusal before any read", "recall-input-fault", false},
		{"the command's refusal after its M line", "recall-refused-after-m", false},
		{"the Go test's refusal in capitals", "recall-input-fault", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {c.outcome}}
			tc := newTestCampaign(t, outcomes)
			if c.goTest {
				tc = newTestGoTestCampaign(t, outcomes, testGoTestServer)
			}
			_ = tc.run(tc.start...)
			cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
			b, _ := os.ReadFile(cp.Recall.File)
			if rc := cp.Recall; len(rc.Attempts) != 1 || rc.Held != campaignRecallInputFault || !strings.Contains(string(b), `"fault": "campaign_input"`) ||
				!strings.Contains(tc.out.String(), "post it for the architect, not the check's owner") {
				t.Fatalf("the check that exited 3 refusing the cap it was passed is %+v with the record %s, want it held once as the campaign's inputs' fault for the architect; it printed:\n%s", rc, b, &tc.out)
			}
			_ = tc.run("-state", tc.state, "-resume", "-depth-constant", "cap=api.cap", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/cap-corrected")
			if rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall; len(rc.Attempts) != 2 || rc.Attempts[1].Fix == "" || rc.Passed == nil || !*rc.Passed {
				t.Errorf("after the corrected input the check is %+v, want it run once more by the fix route and passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// copyOfState is the copy key of st's dump n.
func copyOfState(st *campaignState, n int, key string) *campaignCopy {
	d := st.Dumps[n-1]
	return d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Key == key })]
}

// An exit 3 whose output names no input the campaign passed, as the check would name it, is the
// check's own error stop, not the campaign's fault: psql stopped on an error, or a refusal of a name
// in the other check's form. No result, its lines posted for the check's owner, one rerun on its host.
func TestCampaignRerunsAnExitThreeThatRefusedNoInputItPassed(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		goTest        bool
	}{
		{"psql's error stop", "recall-error-stop", false},
		{"psql's error stop once its readings began", "recall-error-after-readings", false},
		{"the command's refusal of a name it was not passed", "recall-refused-unpassed", false},
		{"the Go test's refusal of a name it was not passed", "recall-refused-unpassed", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {c.outcome}}
			tc := newTestCampaign(t, outcomes)
			if c.goTest {
				tc = newTestGoTestCampaign(t, outcomes, testGoTestServer)
			}
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || strings.Contains(rc.Attempts[0].Failure, "a fault of the campaign's inputs") ||
				!strings.Contains(tc.out.String(), "stopped with exit 3, no result: post its E and ERROR lines") || rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want no result posted for the check's owner, then one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// A verdict word other than pass, miss, no_proof and invalid is no result, and so is a check whose
// one verdict line reads pass where cluster.sh judged its record no result (its M line names another
// head): the campaign takes recall.json's outcome, never its verdict, and reruns the check on its host.
func TestCampaignTakesACheckByItsOutcomeNeverItsVerdictWord(t *testing.T) {
	for _, outcome := range []string{"recall-unknown-verdict", "recall-other-head"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || !strings.Contains(rc.Attempts[0].Failure, "no result") ||
				rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want its first end no result and one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// A check that had no proof holds the copy, its host's instance kept for the decision, with no rerun
// and no raise; the decision, a pass, is recorded with its reference as the copy's check there.
func TestCampaignAppliesTheDecisionOnACheckThatHadNoProof(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof"}})
	_ = tc.run(tc.start...)
	st := tc.stateNow()
	cp := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	host := cp.Recall.Attempts[0].Host
	switch {
	case len(cp.Recall.Attempts) != 1 || cp.Recall.Held != shapeRecallControlNeverFalls || st.Dumps[0].RecallMissed:
		t.Fatalf("the check that had no proof is %+v (dump missed %t), want it held once, with no rerun and no raise", cp.Recall, st.Dumps[0].RecallMissed)
	case slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }):
		t.Errorf("the host %s's instance was deleted while its check waited for the decision", host)
	}
	const ref = "dispatch://example/comment/no-proof-ruled-a-pass"
	_ = tc.run("-state", tc.state, "-resume", "-recall-decision", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=pass:"+ref)
	st = tc.stateNow()
	rc := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })].Recall
	b, _ := os.ReadFile(rc.File)
	if rc.Passed == nil || !*rc.Passed || rc.Held != "" || len(rc.Attempts) != 1 || !strings.Contains(string(b), `"decided_by": "`+ref+`"`) ||
		!strings.Contains(string(b), `"outcome": "pass"`) || !strings.Contains(string(b), `"verdict": "no_proof"`) {
		t.Errorf("after the decision the check is %+v with the record %s, want it passed by the decision, recorded with its reference", rc, b)
	}
}

// testRecallVersion writes a later version of the psql reference into a directory of its own, its
// script marked by mark, and gives its script and its two .sql files.
func testRecallVersion(t *testing.T, mark string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"meaning-recall-check.sh": "psql -X -f meaning-recall-check.sql \"$COPY_DSN\" # " + mark + "\n",
		"meaning-recall-check.sql": "select 1; -- " + mark + "\n", "meaning-recall-worker.sql": "select 2;\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "meaning-recall-check.sh"), []string{filepath.Join(dir, "meaning-recall-check.sql"), filepath.Join(dir, "meaning-recall-worker.sql")}
}

// testRecallRecord is the recall record at path, each field as written.
func testRecallRecord(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	rec, _, err := readStepFile[map[string]json.RawMessage](path, "recall check", "a recall record", false)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// A fix that is a later version of the check runs that version: its own files, kept under the
// version's hash and delivered as the first were, from its own commit, bounded at its own posted time
// and 30 minutes, which must fit an attempt and its rerun in an instance's life; each attempt's record
// names the version it ran, beside the hash of what ran, and the fix. A version that takes the same
// inputs runs with no dry run of its own.
func TestCampaignRunsAFixThatIsALaterVersionOfTheCheck(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	if cp.Recall.Held != shapeRecallInvalid {
		t.Fatalf("the prepared copy's check is %+v, want it invalid; it printed:\n%s", cp.Recall, &tc.out)
	}
	command, inputs := testRecallVersion(t, "v2")
	const ref = "dispatch://example/comment/fix-v2"
	const commit = "7302730273027302730273027302730273027303"
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	fix := []string{"-state", tc.state, "-resume", "-recall-fix", key + "=" + ref, "-recall-version-command", command,
		"-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-commit", commit}
	if err := tc.run(append(slices.Clone(fix), "-recall-version-time", "16h")...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("a fix version of 16 hours was taken with %v, want it refused as not fitting an instance's life", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused version left %d versions", n)
	}
	err := tc.run(append(fix, "-recall-version-time", "1h")...)
	st := tc.stateNow()
	files, ferr := psqlRecallFiles(command, inputs)
	if ferr != nil {
		t.Fatal(ferr)
	}
	hash := recallVersionHash(files)
	if n := len(st.RecallVersions); n != 2 || st.RecallVersions[1].Hash != hash || st.RecallVersions[1].Fix != key+"="+ref || len(st.RecallVersions[1].Unproven) != 0 {
		t.Fatalf("the campaign keeps the versions %+v, want the fix's %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, hash, err, &tc.out)
	}
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	first, again := rc.Attempts[0], rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Version != hash || first.Version != st.RecallVersions[0].Hash {
		t.Fatalf("the prepared copy's check is %+v, want its invalid attempt at the first version, then one for the fix at %s", rc, hash)
	}
	args := tc.cluster.jobs[again.Job].args
	kept := filepath.Join(tc.state, "inputs", "recall", hash)
	if argAfter(args, "--command-file") != filepath.Join(kept, "meaning-recall-check.sh") || argAfter(args, "--check-commit") != commit ||
		!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(kept, "meaning-recall-check.sql"), filepath.Join(kept, "meaning-recall-worker.sql")}) {
		t.Errorf("the fix's check ran %q beside %q from %q, want the fix's version kept under %s, from %s", argAfter(args, "--command-file"),
			checkArgs(args, "--check-input"), argAfter(args, "--check-commit"), kept, commit)
	}
	if argAfter(args, "--deadline") != "5400s" || again.Deadline != campaignDuration(90*time.Minute) {
		t.Errorf("the fix's check is bounded at %s (--deadline %q), want its version's hour and 30 minutes", time.Duration(again.Deadline), argAfter(args, "--deadline"))
	}
	rec := testRecallRecord(t, rc.File)
	var ran struct {
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal(rec["check"], &ran)
	if string(rec["check_version"]) != `"`+hash+`"` || string(rec["fix"]) != `"`+ref+`"` || string(rec["check_commit"]) != `"`+commit+`"` || ran.SHA256 == "" {
		t.Errorf("the fix's check record names check_version %s, fix %s, check_commit %s and ran %q, want %s, %s, %s and the hash of what ran",
			rec["check_version"], rec["fix"], rec["check_commit"], ran.SHA256, hash, ref, commit)
	}
	if rc.Passed == nil || !*rc.Passed {
		t.Errorf("the prepared copy's check after the fix is %+v, want it passed", rc)
	}
}

// A fix whose version takes an input no dry run passed waits for that version's dry run, counting
// toward no stop and no hold: no attempt runs it, its check's invalid record leaves the reports, the
// copy's runs wait, and the host keeps its instance. Once the dry run's record, naming every input,
// comes, the fix takes a named fix's route: on the host's kept instance, given the new input.
func TestCampaignHoldsAFixWithANewInputUntilItsDryRun(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	host := cp.Recall.Attempts[0].Host
	command, inputs := testRecallVersion(t, "v3")
	const ref = "dispatch://example/comment/fix-v3"
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	reports := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", key+"="+ref, "-recall-version-command", command, "-recall-version-input", inputs[0],
		"-recall-version-input", inputs[1], "-recall-version-commit", "7302730273027302730273027302730273027304", "-recall-value", "window_rows=500")
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	var exit exitStatusError
	switch {
	case !errors.As(err, &exit) || exit.status != campaignExitWaits:
		t.Errorf("the campaign with a fix that waits for its version's dry run ended with %v, want it waiting for an input; it printed:\n%s", err, &tc.out)
	case len(st.RecallVersions) != 2 || !slices.Equal(st.RecallVersions[1].Unproven, []string{"window_rows"}):
		t.Fatalf("the campaign keeps the versions %+v, want the fix's waiting for a dry run that passed window_rows", st.RecallVersions)
	case len(rc.Attempts) != 1 || rc.Awaiting == "" || rc.HostLost != "" || !strings.Contains(tc.out.String(), "-recall-version-dry-run"):
		t.Fatalf("the prepared copy's check is %+v, want no attempt at the unproven version, its invalid record set aside, its runs not moved, and the dry run asked for; it printed:\n%s", rc, &tc.out)
	case len(tc.tools.reports) == reports:
		t.Fatalf("no shapes-report followed the fix that waits for its dry run")
	}
	last := tc.tools.reports[len(tc.tools.reports)-1]
	if !slices.Contains(last, cp.Instance+"="+rc.File) || slices.Contains(last, "-host-lost") || string(testRecallRecord(t, rc.File)["fault"]) != `"awaiting_dry_run"` {
		t.Errorf("the last shapes-report took %v, want the copy's record %s marked awaiting_dry_run, which holds nothing and counts toward no stop, and no -host-lost", last, rc.File)
	}
	if slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }) {
		t.Errorf("the host %s's instance was deleted while its fix waits for its dry run", host)
	}
	v := st.RecallVersions[1]
	unproven := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ := json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, st.RecallVersions[0]), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(unproven, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", unproven); err == nil || !strings.Contains(err.Error(), "window_rows") {
		t.Errorf("a dry run that passed no window_rows was taken for the version with %v, want it refused naming it", err)
	}
	proof := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ = json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, v), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(proof, b, 0o644); err != nil {
		t.Fatal(err)
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proof)
	rc = copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host || again.Version != v.Hash ||
		!slices.Contains(checkArgs(tc.cluster.jobs[again.Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
		t.Errorf("after the version's dry run the check is %+v, want the fix run once on its host %s at %s given window_rows=500, and passed; the campaign ended with %v and printed:\n%s",
			rc, host, v.Hash, err, &tc.out)
	}
}

// The Go test's version is the hash of its own files at its commit, never the server commit: a
// campaign at another server commit whose test files are the dry run's starts, and one whose test
// files differ from them is refused.
func TestCampaignVersionsTheGoTestByItsOwnFilesNotTheServerCommit(t *testing.T) {
	const dryRunAt = "dddddddddddddddddddddddddddddddddddddddd"
	tc := newTestGoTestCampaign(t, nil, dryRunAt)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign at %s with the test files the dry run at %s ran ended with %v; it printed:\n%s", testGoTestServer, dryRunAt, err, &tc.out)
	}
	if v := tc.stateNow().RecallVersions[0]; v.Commit != testGoTestServer || len(v.Files) != len(testRecallTestFiles) {
		t.Errorf("the campaign's check version is %+v, want the test's files at %s", v, testGoTestServer)
	}
	changed := newTestGoTestCampaign(t, nil, dryRunAt)
	changed.tools.testFiles[testGoTestServer] = map[string]string{campaignRecallTestFiles[0]: "func TestMeaningRecallCheck(t *testing.T) { t.Log(\"v2\") }\n",
		campaignRecallTestFiles[1] + "queries.json": "[]\n"}
	if err := changed.run(changed.start...); err == nil || !strings.Contains(err.Error(), "no dry run ran this check version") {
		t.Errorf("the campaign whose test files differ from the dry run's ended with %v, want it refused", err)
	}
	if len(changed.cluster.creates) != 0 {
		t.Errorf("the refused campaign made %v", changed.cluster.creates)
	}
}

// A test-only fix of the Go test takes the test's files from the fix's commit into a build of the runs'
// server commit, once for that commit and the files' version, and runs with that commit's HEAD_SHA and
// depths; its record names both commits and the files' hash. A fixed test that does not build at the
// runs' commit is a server-code fix, refused as a test-only one.
func TestCampaignBuildsATestOnlyFixIntoTheRunsServerCommit(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}}, testGoTestServer)
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	const fixAt, serverCode = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1", "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	tc.tools.testFiles[fixAt] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[fixAt][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { t.Log(\"fixed\") }\n"
	tc.tools.testFiles[serverCode] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[serverCode][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { _ = meaningVectorWalkDepthV2 }\n"
	tc.tools.unbuildable[serverCode] = true
	resume := []string{"-state", tc.state, "-resume", "-recall-fix"}
	if err := tc.run(append(slices.Clone(resume), key+"=dispatch://example/comment/needs-the-server", "-recall-version-commit", serverCode)...); err == nil ||
		!strings.Contains(err.Error(), "server-code fix") {
		t.Errorf("a fixed test that does not build at the runs' server commit was taken with %v, want it refused as a server-code fix", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused fix left %d versions", n)
	}
	const ref = "dispatch://example/comment/test-only-fix"
	err := tc.run(append(resume, key+"="+ref, "-recall-version-commit", fixAt)...)
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	if len(st.RecallVersions) != 2 || v.Commit != fixAt || v.Fix != key+"="+ref {
		t.Fatalf("the campaign keeps the versions %+v, want the test's files at %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, fixAt, err, &tc.out)
	}
	binary := filepath.Join(tc.state, "inputs", "recall-"+testGoTestServer+"-"+v.Hash[:12]+"-arm64.test")
	if !slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] == testGoTestServer && b[2] == fixAt && b[7] == binary }) ||
		slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] != testGoTestServer }) {
		t.Errorf("the check's test was built %v, want the fix's files from %s built into the runs' server commit %s as %s, and no build at another commit", tc.tools.builds, fixAt, testGoTestServer, binary)
	}
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	args := tc.cluster.jobs[again.Job].args
	env := checkArgs(args, "--check-env")
	if again.Fix != ref || again.Version != v.Hash || argAfter(args, "--check-binary") != binary || argAfter(args, "--check-commit") != testGoTestServer ||
		!slices.Contains(env, "CB_RECALL_HEAD_SHA="+testGoTestServer) || !slices.Contains(env, "CB_RECALL_ISSUE_L=3000") {
		t.Errorf("the fix's check is %+v and took %q, want the fix's binary %s run at the runs' commit %s with its HEAD_SHA and depths", again, args, binary, testGoTestServer)
	}
	rec := testRecallRecord(t, rc.File)
	if string(rec["server_commit"]) != `"`+testGoTestServer+`"` || string(rec["check_commit"]) != `"`+fixAt+`"` || string(rec["check_version"]) != `"`+v.Hash+`"` ||
		rc.Passed == nil || !*rc.Passed {
		t.Errorf("the fix's check record names server_commit %s, check_commit %s and check_version %s (passed %v), want %s, %s, %s and a pass",
			rec["server_commit"], rec["check_commit"], rec["check_version"], rc.Passed, testGoTestServer, fixAt, v.Hash)
	}
}

// A server-code fix is a new server commit: -resume takes it beside the fix, at depths that raise
// nothing; the dump ends, the fixed copy's runs leave the hold and go to the next dump, counting toward
// no stop, and every run goes again at the new commit, as after a raise.
func TestCampaignTakesAServerCodeFixAsANewServerCommit(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 3000
	newHead := []string{"-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-fix" + testDigest}
	if err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/x"}, newHead...)...); err == nil {
		t.Errorf("a server-code fix of no copy of the campaign was taken")
	}
	var exit exitStatusError
	err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", key + "=dispatch://example/comment/graph-build-fix"}, newHead...)...)
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	switch {
	case !errors.As(err, &exit) || exit.status != campaignExitNextDump || st.Config.ServerCommit != head || st.Dumps[0].Done == "":
		t.Fatalf("the server-code fix ended with %v, server commit %s and dump 1 done %q, want the dump ended and the next at %s; it printed:\n%s",
			err, st.Config.ServerCommit, st.Dumps[0].Done, head, &tc.out)
	case rc.File != "" || rc.Held != "" || rc.HostLost == "":
		t.Errorf("the fixed copy's check is %+v, want its runs moved to the next dump, no longer held", rc)
	}
	if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"@"+stampUTC(testCampaignSnapshot)) ||
		slices.ContainsFunc(last, func(a string) bool { return strings.HasPrefix(a, cp.Instance+"=") }) {
		t.Errorf("the last shapes-report took %v, want the fixed copy's runs moved with -host-lost and its invalid record gone", last)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	err = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339))
	st = tc.stateNow()
	if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head {
		t.Fatalf("the next dump is %+v, want it at the fix's server commit %s; the campaign ended with %v and printed:\n%s", st.Dumps, head, err, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		if rc := cp.Recall; rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head {
			t.Errorf("dump 2's copy %s's check is %+v, want one that passed at %s", cp.Key, cp.Recall, head)
		}
	}
	if !slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == 2 && j.Shape == "prod-32" && j.Judged
	}) {
		t.Errorf("no run of prod-32, which the fixed copy serves, was judged on dump 2")
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign at the fix's server commit ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}

// A raise's commit runs the Go test version it carries: test files that changed there, taking the
// same inputs, run from then on with no dry run of their own, each attempt bounded at the time posted
// with the raise and 30 minutes.
func TestCampaignRunsTheGoTestVersionARaisesCommitCarries(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}}, testGoTestServer)
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	tc.tools.testFiles[head] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[head][campaignRecallTestFiles[1]+"queries.json"] = "[\"a deeper query\"]\n"
	snapshot := tc.clock.now().Truncate(time.Second)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-recall-version-time", "1h")
	st := tc.stateNow()
	if len(st.RecallVersions) != 2 || st.RecallVersions[1].Commit != head || len(st.RecallVersions[1].Unproven) != 0 {
		t.Fatalf("the campaign keeps the versions %+v, want the test's files at the raise's commit %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, head, err, &tc.out)
	}
	v := st.RecallVersions[1]
	binary := filepath.Join(tc.state, "inputs", "recall-"+head+"-"+v.Hash[:12]+"-arm64.test")
	for _, cp := range st.Dumps[1].Copies {
		a := cp.Recall.Attempts[0]
		if args := tc.cluster.jobs[a.Job].args; a.Version != v.Hash || argAfter(args, "--check-binary") != binary || argAfter(args, "--deadline") != "5400s" ||
			!slices.Contains(checkArgs(args, "--check-arg"), "-test.timeout=3600s") {
			t.Errorf("dump 2's copy %s's check ran %s (%q) bounded at %q, want the raise's version %s built as %s, bounded at its hour and 30 minutes", cp.Key, a.Version,
				argAfter(args, "--check-binary"), argAfter(args, "--deadline"), v.Hash, binary)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign at the raise ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}

// testRecallOnlyProof writes the recall part's dry-run-check.json of version v, with every input it
// passes, failed for failure where it is not "" and refusing an input for inputFault where it is not
// "", and gives its path.
func testRecallOnlyProof(t *testing.T, v *campaignRecallVersion, failure, inputFault string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, err := json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, v), RecallTime: v.Time, RecallOnly: true, Failure: failure, InputFault: inputFault})
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// The dry run's recall part alone (-dry-run -recall-only) makes the prepared copy only, marked and
// frozen, runs its check on that copy's own instance with every input, the one given directly among
// them, and no run; it fetches no catalog and posts no estimate. Its dry-run-check.json, the record
// -resume -recall-version-dry-run takes, is written whether or not the check passed.
func TestCampaignDryRunsTheRecallPartAlone(t *testing.T) {
	recallOnly := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(dropFlags(tc.start, "-hub-growth", "-recall-dry-run"), "-dry-run", "-recall-only", "-recall-value", "window_rows=500")
		return tc, tc.run(tc.start...)
	}
	tc, err := recallOnly(nil)
	if err != nil {
		t.Fatalf("the recall part's dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var roles []string
	for _, j := range st.Jobs {
		roles = append(roles, j.Role)
	}
	proof, perr := readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	cp := st.Dumps[0].Copies[0]
	switch {
	case !slices.Equal(roles, []string{campaignRolePrepare, campaignRoleRecall}) || len(st.Dumps[0].Copies) != 1:
		t.Errorf("the recall part's dry run made %v of the copies %+v, want the prepared copy and its check alone", roles, st.Dumps[0].Copies)
	case cp.Recall.Attempts[0].Host != cp.Job || cp.Recall.Attempts[0].Instance != cp.Instance:
		t.Errorf("the copy's check ran on %+v, want the copy's own instance %s", cp.Recall.Attempts[0], cp.Instance)
	case perr != nil || proof.Failure != "" || !slices.Contains(proof.Inputs, "window_rows") || !maps.Equal(proof.Version, st.RecallVersions[0].Files):
		t.Errorf("the recall part's record is %+v (%v), want the check version it ran with every input, window_rows among them", proof, perr)
	case tc.tools.catalogs != 0 || st.Estimate != nil:
		t.Errorf("the recall part's dry run fetched %d catalogs and posted the estimate %+v, want neither", tc.tools.catalogs, st.Estimate)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-none"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || !strings.Contains(proof.Failure, "the check exited 2") || proof.InputFault != "" {
		t.Errorf("the recall part's dry run whose check exited 2 ended with %v and left the record %+v (%v), want it failed and its failure recorded", err, proof, perr)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-input-fault"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || proof.Failure == "" || !strings.Contains(proof.InputFault, "cap") {
		t.Errorf("the recall part's dry run whose check refused the cap it was passed ended with %v and left the record %+v (%v), want it failed and the refused input recorded", err, proof, perr)
	}
}

// A recall part's dry run that refused an input the campaign passed is the campaign's fault, for the
// architect: the copy's record stays awaiting_dry_run and the version waits for a corrected dry run.
// One that did not pass otherwise goes to the check's owner as an invalid check does: the fix's
// version never runs, and the copy's record is invalid again, with no awaiting_dry_run fault, so it
// holds the copy and its dump counts toward the two-dumps stop.
func TestCampaignSendsAFailedRecallPartDryRunToTheChecksOwnerAsInvalid(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	command, inputs := testRecallVersion(t, "v4")
	_ = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/fix-v4",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1],
		"-recall-version-commit", "7302730273027302730273027302730273027305", "-recall-value", "window_rows=500")
	v := tc.stateNow().RecallVersions[1]
	_ = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "has no result: the check exited 3", "it refused the input window_rows"))
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	if rec := testRecallRecord(t, rc.File); rc.Awaiting == "" || string(rec["fault"]) != `"awaiting_dry_run"` || st.RecallVersions[1].Failed != "" ||
		len(st.RecallVersions[1].Unproven) == 0 || !strings.Contains(tc.out.String(), "post it for the architect, not the check's owner") {
		t.Errorf("after the recall part's dry run refused an input the check is %+v with the fault %s and the version %+v, want it still awaiting its dry run, for the architect; it printed:\n%s",
			rc, rec["fault"], st.RecallVersions[1], &tc.out)
	}
	_ = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "has no result: the check exited 2", ""))
	st = tc.stateNow()
	rc = copyOfState(st, 1, tableCopyPrepared).Recall
	rec := testRecallRecord(t, rc.File)
	switch {
	case len(rc.Attempts) != 1 || rc.Held != shapeRecallInvalid || rc.Awaiting != "" || st.RecallVersions[1].Failed == "":
		t.Errorf("the check after its fix's failed dry run is %+v and the version %+v, want it held invalid, the version failed, and nothing run", rc, st.RecallVersions[1])
	case string(rec["outcome"]) != `"invalid"` || rec["fault"] != nil:
		t.Errorf("the copy's record after the failed dry run has outcome %s and fault %s, want invalid and none", rec["outcome"], rec["fault"])
	case !strings.Contains(tc.out.String(), "post it for the check's owner"):
		t.Errorf("the failed dry run was not posted for the check's owner; it printed:\n%s", &tc.out)
	}
}

// A Go test campaign whose -recall-time is not its dry run's starts, its time held to the fit rule
// alone: a time that fits bounds its attempts, and one that does not is refused.
func TestCampaignTakesAGoTestTimeOtherThanItsDryRunsByTheFitRule(t *testing.T) {
	tc := newTestGoTestCampaign(t, nil, testGoTestServer)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the Go test campaign of 30 minutes, its dry run's 20, ended with %v; it printed:\n%s", err, &tc.out)
	}
	if a := tc.stateNow().Dumps[0].Copies[0].Recall.Attempts[0]; argAfter(tc.cluster.jobs[a.Job].args, "--deadline") != "3600s" {
		t.Errorf("the check is bounded at %q, want its 30 minutes and 30 more", argAfter(tc.cluster.jobs[a.Job].args, "--deadline"))
	}
	unfit := newTestGoTestCampaign(t, nil, testGoTestServer)
	unfit.start[slices.Index(unfit.start, "-recall-time")+1] = "16h"
	if err := unfit.run(unfit.start...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("the Go test campaign of 16 hours ended with %v, want it refused by the fit rule", err)
	}
}

// A raise whose check version takes an input no dry run passed waits for that version's dry run, as
// a named fix with a new input does: no check runs, with no fall back to the version before it, and
// the first run of each copy to end its step 2 goes on and keeps its instance for the check. Once
// the recall part's dry run passed, the check runs there, given the new input.
func TestCampaignHoldsARaisesHostsWhileItsNewInputWaitsForItsDryRun(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	snapshot := tc.clock.now().Truncate(time.Second)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-recall-value", "window_rows=500")
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || len(st.Dumps) != 2 || !slices.Equal(v.Unproven, []string{"window_rows"}) {
		t.Fatalf("the raise with a new input ended with %v, dumps %d and the version %+v, want it waiting for the version's dry run; it printed:\n%s", err, len(st.Dumps), v, &tc.out)
	}
	hosts := map[string]string{}
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if rc == nil || len(rc.Attempts) != 0 || rc.WaitHost == "" || rc.HostLost != "" ||
			slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == rc.WaitHost }) {
			t.Fatalf("dump 2's copy %s's check is %+v, want no attempt, a run keeping its instance for it, and its runs not moved", cp.Key, rc)
		}
		hosts[cp.Key] = rc.WaitHost
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "", ""))
	st = tc.stateNow()
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if len(rc.Attempts) != 1 || rc.Attempts[0].Host != hosts[cp.Key] || rc.Attempts[0].Version != v.Hash ||
			!slices.Contains(checkArgs(tc.cluster.jobs[rc.Attempts[0].Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
			t.Errorf("dump 2's copy %s's check after the dry run is %+v, want one attempt at %s on its kept host %s, given window_rows=500, passed", cp.Key, rc, v.Hash, hosts[cp.Key])
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign after the version's dry run ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}
