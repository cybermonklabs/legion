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
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
// "fast", twenty times as many where "slow", forty times as many after its measured step where
// "long-later-steps") and then ends as outcomes give its shape and kind's
// attempt ("pass" where none is given); its files are what cluster.sh's Job writes to its log for
// its args, a copy frozen frozenBefore[COPY] before its end (a minute where none is given), its
// copy.json ready at that freeze (no ready time where "unready") from a build started at its create. A run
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
	polls := map[string]int{"fast": f.polls - 1, "slow": 20 * f.polls, "measures-late": 8 + f.polls, "last-ends-after-measured": 40 * f.polls,
		"long-later-steps": 40 * f.polls}[j.outcome]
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
	if j.outcome == "job-fails" || j.outcome == "ends-paused" || j.outcome == "late-at-start" || strings.HasSuffix(j.outcome, "ends-after-measured") {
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
		frozenAt := f.clock.now().Add(-cmp.Or(f.frozenBefore[st.Jobs[slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name })].Copy], time.Minute))
		before := map[bool]string{true: "passed", false: "refused"}[j.outcome == "guard-open"]
		write("prepare.json", map[string]any{"snapshot": snapshot, "instance": map[string]any{"name": inst},
			"guard_before": before, "guard_after": "passed", "mark": map[string]any{"sha256": strings.Repeat("b", 64), "instance": inst},
			"frozen_at": frozenAt, "steps": []any{map[string]any{"step": "restore", "started_at": j.createdAt, "ended_at": f.clock.now()}}})
		copied := map[string]any{"schema": 1, "copy_id": name, "multiple": 10, "source": map[string]any{"kind": copySourceDump, "snapshot_time": snapshot, "build_started_at": j.createdAt}}
		if j.outcome != "unready" {
			copied["ready_at"] = frozenAt
		}
		write("copy.json", copied)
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
		switch j.outcome {
		case "late":
			replayStart = nil
			write(shapeGraphsWarmFile, map[string]any{"walkable_at": nil, "gave_up": shapeGraphsWaitLate,
				"graphs": []any{map[string]any{"graph": "meaning_vectors_p_big_hnsw", "large": true, "walkable": false, "why": "residency below the bound"}}})
		case "late-at-start":
			replayStart = nil
			write(shapeGraphsWarmFile, map[string]any{"walkable_at": j.createdAt.Add(20 * time.Minute), "seconds_from_start": 1200, "graphs": []any{}})
		default:
			write(shapeGraphsWarmFile, map[string]any{"walkable_at": j.createdAt.Add(20 * time.Minute), "seconds_from_start": 1200, "graphs": []any{}})
			write(judgeInputFile, map[string]any{})
		}
		if argAfter(a, "--run-kind") != string(shapeKindControl) {
			write(campaignPrewarmRateFile, map[string]any{"rate_bytes_per_s": testStepOneRate})
		}
		if slices.Contains(a, "--neighbour-profile") {
			write(shapeNeighbourFile, neighbourFile{ScheduleSentShare: 1, ScheduleLowestMinuteShare: 1})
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
		shapeRec := map[string]any{"dispatch_env": env, "hub_claim": claim}
		if j.outcome == "late-at-start" {
			shapeRec["late"] = map[string]any{"cause": "own_steps", "at": f.clock.now(), "start_by": argAfter(a, "--start-by")}
		}
		write(shapeRecordFile, shapeRec)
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
// "measures-late", at its eighth, after a host's two attempts at a check; a Job that fails, or that
// stops past its start-by before any load, never does.
func (j *fakeCampaignJob) measured() bool {
	return j.reads >= map[bool]int{true: 8, false: 1}[j.outcome == "measures-late"] && j.outcome != "slow" && j.outcome != "job-fails" && j.outcome != "late-at-start"
}

func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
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

// fakeRecallRefusal is why cluster.sh recall refuses args, "" where it takes them.
func fakeRecallRefusal(args []string) string {
	binary, command := argAfter(args, "--check-binary"), argAfter(args, "--command-file")
	file := func(path string) bool { _, err := os.Stat(path); return err == nil }
	switch {
	case !regexpClusterSeconds.MatchString(argAfter(args, "--deadline")):
		return "--deadline D is required, a whole number of s, m or h"
	case !campaignFullCommit(argAfter(args, "--check-commit")):
		return "--check-commit SHA is required, 40 hex characters"
	case slices.Contains(args, "--dry-run") && argAfter(args, "--ready-max") != "":
		return "--ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips"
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
// "recall-unknown-verdict" prints a verdict word the check has none of, and "recall-no-verdict"
// exits 0 with no V line. "recall-setup-stop" stops at setup on a head with no pass index, exit 4
// and one STOPPED|not_ready line: setup_stop under --dry-run, else no result; "recall-not-ready"
// finds the copy not ready within --ready-max and runs no check (exit 124). An exit 3 refuses the
// documents' cap as the check names it (document_cap to psql, CB_RECALL_DOCUMENT_CAP to the Go
// test) before any read ("recall-input-fault") or after the M line ("recall-refused-after-m"), or in
// the other check's form of it, which this one was not passed ("recall-refused-unpassed");
// "recall-error-stop" is psql's own stop on an error before any read, and
// "recall-error-after-readings" its stop once its readings began, with no refusal. refused_input is
// the name on a REFUSED|input| line wherever it is.
func fakeRecallRecord(outcome string, args []string) map[string]any {
	binary := slices.Contains(args, "--check-binary")
	refusal := map[bool]string{true: "REFUSED|input|" + campaignGoTestEnv + "DOCUMENT_CAP", false: "REFUSED|input|document_cap"}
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
	case "recall-no-verdict":
		reason, verdict = "no verdict line", ""
		lines = append(slices.Clone(lines[:len(lines)-2]), lines[len(lines)-1])
	case "recall-setup-stop":
		exit, verdict = 4, ""
		lines, readings = []string{"STOPPED|not_ready|pass_index:search_items(project_key,kind,issue_key)", "E|wall_seconds|30|exit|4|version|" + strings.Repeat("c", 12)}, []any{}
		if !slices.Contains(args, "--dry-run") {
			reason = "the check stopped at setup on a copy the readiness wait found ready: " + lines[0]
		}
	case "recall-not-ready":
		exit, verdict, reason = 124, "", "not ready after "+cmp.Or(argAfter(args, "--ready-max"), "30m")
		lines, readings = []string{}, []any{}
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
	switch outcome {
	case "recall-setup-stop":
		rec["not_ready"] = "pass_index:search_items(project_key,kind,issue_key)"
		rec["outcome"] = "setup_stop"
	case "recall-not-ready":
		rec["not_ready"] = "search_items_fill"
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
	// searchLines are the search routes' lines the judge adds to each run of a shape.
	searchLines map[string][]measure
	// seedFetches are cluster.sh seed-fetch's calls, each with the prepare Jobs made by then;
	// carries each seed-carry call's Job, guarded by carryMu, as the campaign's carriers run beside
	// it; carryErr, where it gives one for a Job or for "*", every Job, that carrier's failure.
	seedFetches []fakeSeedFetch
	carryMu     sync.Mutex
	carries     []string
	carryErr    map[string]string
}

func (f *fakeCampaignTools) SeedFetch(_ context.Context, clusterSh, namespace, manifest, issue, dir string) error {
	prepared := 0
	for _, j := range f.cluster.jobs {
		if j.role == campaignRolePrepare {
			prepared++
		}
	}
	f.seedFetches = append(f.seedFetches, fakeSeedFetch{manifest: manifest, issue: issue, dir: dir, prepared: prepared})
	return os.MkdirAll(dir, 0o755)
}

func (f *fakeCampaignTools) SeedCarry(_ context.Context, clusterSh, namespace, job, manifest, dir, log string) error {
	f.carryMu.Lock()
	defer f.carryMu.Unlock()
	f.carries = append(f.carries, job)
	if why := cmp.Or(f.carryErr[job], f.carryErr["*"]); why != "" {
		return errors.New(why)
	}
	return nil
}

// carried is how many carriers each Job had.
func (f *fakeCampaignTools) carried() map[string]int {
	f.carryMu.Lock()
	defer f.carryMu.Unlock()
	out := map[string]int{}
	for _, j := range f.carries {
		out[j]++
	}
	return out
}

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
		lines = append(lines, f.searchLines[job.Shape]...)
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
		return write(argAfter(args, "-out"), neighbourCPUFile{Meets: true})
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
			// A run is priced at its judged disk at ten times, and on Hyperdisk at its peak too; one that
			// replayed nothing has no readings to be priced at.
			if _, judged := os.Stat(filepath.Join(filepath.Dir(in), reportFile)); inst.Tier != "" && judged == nil {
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

type fakeSeedFetch struct {
	manifest, issue, dir string
	prepared             int
}

// testRecallTestFiles are the Go test's own files at a commit that changed none of them.
var testRecallTestFiles = map[string]string{campaignRecallTestFiles[0]: "func TestMeaningRecallCheck(t *testing.T) {}\n",
	campaignRecallTestFiles[1] + "queries.json": "[]\n"}

// testBaseCommit is the main commit the head's build merged; testOlderMainCommit an older main
// commit, an ancestor of the head's that is not its merge base.
const (
	testBaseCommit      = "5b1f0c2a9d3e4f6a7b8c9d0e1f2a3b4c5d6e7f80"
	testOlderMainCommit = "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"
)

// testMeaningBounds is meaning-bounds' output at the head's commit: the bounds, one of each
// comparison, then the record.
const testMeaningBounds = "-bound ask_part>10000 -bound issue>=5100\n{\"commit\": \"0123456789abcdef\", \"bounds\": {\"ask_part\": {\"bound\": 10000, \"large_when\": \">\"}, \"issue\": {\"bound\": 5100, \"large_when\": \">=\"}}}\n"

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

// runOn runs the campaign as run does, in the namespace kube with the commands tools.
func (tc *testCampaign) runOn(kube campaignCluster, tools campaignTools, args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	return campaignCommand(ctx, args, campaignDeps{out: &tc.out, tools: tools, now: tc.clock.now, sleep: tc.clock.sleep,
		kube: func(campaignConfig) campaignCluster { return kube }})
}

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

// testCheckNames are the check's 26 inputs that the server build's constants set: its 20 depths, and
// the filter count bound T, the capped scan's cap and the filter pass's row bound R of documents and
// of comments.
var testCheckNames = []string{"issue_l", "issue_d", "issue_one", "issue_x", "ask_l", "ask_d", "ask_one", "ask_x",
	"message_l", "message_d", "message_one", "message_x", "document_l", "document_d", "document_one", "document_x",
	"comment_l", "comment_d", "comment_one", "comment_x", "document_t", "document_cap", "document_r", "comment_t", "comment_cap", "comment_r"}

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
		"-poll", "10m", "-hub-growth", file("hub-growth.json", testHubStreams(testHubGrowth)),
		"-degraded-causes", testDegradedCauses(t, root, map[string]int64{searchClassBusy: 5, searchClassEmbedderUnavailable: 2}),
		"-dry-run-steps", file("dry-run-prepare.json", map[string]any{"steps": testDryRunSteps}),
		"-schedule", file(testScheduleName, testSchedule(46)), "-schedule-full-count", testScheduleFullCount}
	for _, name := range testCheckNames {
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

// testDryRunStart is a counted campaign's start as the dry run's: -dry-run, with none of the
// inputs the dry run makes itself.
func testDryRunStart(start []string) []string {
	return append(dropFlags(start, "-hub-growth", "-recall-dry-run", "-degraded-causes", "-dry-run-steps"), "-dry-run")
}

// testScheduleName is the test schedule's file name, as mix-fetch -schedule-hours names a
// schedule, and testScheduleFullCount where a test campaign's full count of the hour is posted.
const (
	testScheduleName      = "schedule-2026-11-30T22.json"
	testScheduleFullCount = "dispatch://example/comment/full-count"
)

// testSchedule is a schedule of the hour 22 whose minutes each hold 100 requests but busiest, which
// holds 200.
func testSchedule(busiest int) mixScheduleDocument {
	d := mixScheduleDocument{Schema: mixScheduleSchema, Hour: time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC),
		Source: mixScheduleSource{View: "example-view", PagesRead: 1, Lines: 6100, Complete: true}, Counts: make([]int64, 60)}
	for i := range d.Counts {
		d.Counts[i] = 100
	}
	d.Counts[busiest] = 200
	d.derive()
	return d
}

// testDryRunSteps are the steps of the dry run's prepared copy at multiple 1.
var testDryRunSteps = []campaignStep{{Step: "restore", StartedAt: "2026-12-18T06:10:00Z", EndedAt: "2026-12-18T07:40:00Z"},
	{Step: "multiply", StartedAt: "2026-12-18T07:40:00Z", EndedAt: "2026-12-18T08:05:00Z"}}

// testDegradedRoute is the search route of a test dry run's degraded answers, and
// testDegradedAnswers the answers its p99 counted.
const (
	testDegradedRoute   = "GET /api/v1/search"
	testDegradedAnswers = 1000
)

// testDegradedCauses writes into dir a dry run's degraded-causes.json of testDegradedRoute's
// answers, counts of each class or cause among testDegradedAnswers, and gives its path.
func testDegradedCauses(t *testing.T, dir string, counts map[string]int64) string {
	t.Helper()
	route := campaignDegradedRoute{Route: testDegradedRoute}
	for _, cause := range slices.Sorted(maps.Keys(counts)) {
		route.Causes = append(route.Causes, campaignDegradedCause{Cause: cause, Count: counts[cause], Answers: testDegradedAnswers, Run: "c0000-d1-w1-r1"})
	}
	b, err := json.Marshal(campaignDegraded{Routes: []campaignDegradedRoute{route}})
	path := filepath.Join(dir, campaignDegradedFile)
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// testSearchRouteLines are a judge's lines of a search route: its p99 over answers, and each
// class's or meaning_partial cause's count of its degraded answers.
func testSearchRouteLines(route string, answers int64, degraded map[string]float64) []measure {
	p99 := gatedLine("route."+route+".p99", measurePass)
	p99.Basis = &measureBasis{AtOrBelow: answers, Total: answers}
	out := []measure{p99}
	for _, cause := range slices.Sorted(maps.Keys(degraded)) {
		out = append(out, testMeasure("route."+route+".degraded."+cause, degraded[cause]))
	}
	return out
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

// jobOfName is the state's Job of name.
func jobOfName(st *campaignState, name string) *campaignJob {
	if i := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name }); i >= 0 {
		return st.Jobs[i]
	}
	return &campaignJob{}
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

// copyOfState is the copy key of st's dump n.
func copyOfState(st *campaignState, n int, key string) *campaignCopy {
	d := st.Dumps[n-1]
	return d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Key == key })]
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

// testHeldCampaign runs a campaign over two dumps on each of which large-48's run stops past its
// start-by, late from its own steps, so that shapes-report holds large-48; change, where given, alters
// the start's args first.
func testHeldCampaign(t *testing.T, change func(*testCampaign)) *testCampaign {
	t.Helper()
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"late-at-start", "late-at-start"}, "large-48/rerun": {"late-at-start", "late-at-start"}})
	if change != nil {
		change(tc)
	}
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("dump 1, large-48 late, ended with %v, want the next dump to owe its run; it printed:\n%s", err, &tc.out)
	}
	_ = tc.run(testNextDump(tc, "")...)
	if rep, err := (&campaign{st: tc.stateNow()}).latestReport(); err != nil || !slices.Contains(rep.heldShapes(), "large-48") {
		t.Fatalf("after large-48 was late on two dumps the last report holds %v (%v), want large-48; it printed:\n%s", rep.heldShapes(), err, &tc.out)
	}
	return tc
}

// testInputTaken is whether a run of the campaign took the inputs it was given: it ended, its work
// done or waiting, rather than refusing them.
func testInputTaken(err error) bool {
	var exit exitStatusError
	return err == nil || errors.As(err, &exit)
}

// testShapeStoppedLate is whether run j's shape.json says it stopped late.
func testShapeStoppedLate(t *testing.T, j *campaignJob) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(j.Dir, shapeRecordFile))
	return err == nil && strings.Contains(string(b), `"own_steps"`)
}

// testNextDump is -resume's args for the next dump at the fake clock's now, at the new head given
// where it is not "".
func testNextDump(tc *testCampaign, head string) []string {
	snapshot := tc.clock.now().Truncate(time.Second)
	args := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + stampUTC(snapshot) + "/", "-dump-snapshot", stampUTC(snapshot)}
	if head != "" {
		args = append(args, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
	}
	return args
}
