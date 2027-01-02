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
	"net/http"
	"net/http/httptest"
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

const recallRetentionRow = "PRIVATE_CANARY_RETAINED_ROW"
const recallRetentionVector = "PRIVATE_CANARY_RETAINED_VECTOR"
const recallRetentionStdout = "PRIVATE_CANARY_RETAINED_STDOUT"
const recallRetentionStderr = "PRIVATE_CANARY_RETAINED_STDERR"
const recallRetentionApplication = "a56-run:9c03baa0baa164dc"

func recallRetentionSessions(application, state string, unknown int) []byte {
	terminal, backends := 0, ""
	if state != "" {
		backends = `{"backend":{"attempt":"c-retain-rc1","role":"","instance":"example-scratch-host","database":"dispatch","address":"192.0.2.10","pid":42,` +
			`"backend_start":"2026-12-20T07:00:00Z","application":"` + application + `","user":"scratch"},"state":"` + state + `","cancel":true,"terminate":false}`
		if state == "terminal" {
			terminal = 1
		}
	}
	return []byte(fmt.Sprintf(`{"schema":"recall-run-monitor-v1","attempt":"c-retain-rc1","claim_uid":"","application":%q,"backends":[%s],`+
		`"summary":{"schema":"recall-run-monitor-v1","attempt":"c-retain-rc1","terminal":%d,"unknown":%d,"confirmed_at":"2026-12-20T07:00:13Z"},`+
		`"started_at":"2026-12-20T07:00:01Z","ended_at":"2026-12-20T07:00:13Z","limit_seconds":300}`+"\n", application, backends, terminal, unknown))
}

func writeRecallRetention(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func recallRetentionHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func recallRetentionEvidence(t *testing.T, identity recallEvidenceIdentity, omit string) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, kind := range []string{"identity", "snapshot", "queries", "counted", "exact", "control", "form"} {
		if kind == omit {
			continue
		}
		var value any = map[string]any{"row": recallRetentionRow, "vector": recallRetentionVector}
		if kind == "identity" {
			value = identity
		}
		line, err := json.Marshal(struct {
			Kind  string `json:"kind"`
			Value any    `json:"value"`
		}{Kind: kind, Value: value})
		if err != nil {
			t.Fatal(err)
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func testPreparedRecallFiles(mark string) map[string][]byte {
	files := map[string][]byte{}
	for _, name := range campaignPreparedFiles {
		files["source/"+name] = []byte("synthetic original " + name + "\n" + mark)
	}
	return files
}

func testPreparedRecallExecutable(v *campaignRecallVersion, head, main, stage string) (map[string][]byte, recallEvidenceIdentity) {
	binary := []byte("synthetic retained executable\n")
	identity := recallEvidenceIdentity{Head: head, Main: main, Version: v.ContentVersion, BinarySHA256: recallRetentionHash(binary), Hashes: v.Files}
	files := map[string][]byte{}
	for name, data := range map[string]string{
		"meaning-recall.test":  string(binary),
		"recall-head.txt":      head + "\n",
		"recall-main.txt":      main + "\n",
		"recall-version.txt":   v.ContentVersion + "  -\n",
		"recall-binary.sha256": identity.BinarySHA256 + "  " + filepath.Join(stage, "meaning-recall.test") + "\n",
	} {
		files["executable/"+name] = []byte(data)
	}
	return files, identity
}

func (f *fakeCampaignCluster) RecallContract(_ context.Context, stage string, v *campaignRecallVersion, goarch string) error {
	if goarch != "amd64" {
		return fmt.Errorf("unsupported simulated recall architecture %q", goarch)
	}
	st, err := readCampaignState(f.state)
	if err != nil {
		return err
	}
	_, err = preparedRecallStageIdentity(stage, st.Config.ServerCommit, st.Config.BaseCommit, v.ContentVersion)
	return err
}

func (tc *testCampaign) prepareRecall(_ context.Context, server string, v *campaignRecallVersion) (string, string, error) {
	st, err := readCampaignState(tc.state)
	if err != nil {
		return "", "", err
	}
	stage := filepath.Join(tc.state, "recall-stages", server+"-"+v.Hash+"-amd64")
	files, identity := testPreparedRecallExecutable(v, server, st.Config.BaseCommit, stage)
	for name, data := range files {
		writeRecallRetention(tc.t, filepath.Join(stage, strings.TrimPrefix(name, "executable/")), data, 0o600)
	}
	for source, name := range map[string]string{
		"api__meaning_recall_check_test.go":   "meaning_recall_check_test.go",
		"meaning_recall_contract_test.go.txt": "meaning_recall_contract_test.go",
	} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(v.Command), source))
		if err != nil {
			return "", "", err
		}
		writeRecallRetention(tc.t, filepath.Join(stage, "packages/envoy/internal/dispatch/api", name), data, 0o600)
	}
	return stage, identity.BinarySHA256, nil
}

func (f *fakeCampaignCluster) CollectRecall(_ context.Context, claim, dst string) (campaignRecallReceipt, error) {
	name := strings.TrimSuffix(claim, "-evidence")
	j := f.jobs[name]
	if j == nil || j.role != campaignRoleRecall || argAfter(j.args, "--check-claim") != claim {
		return campaignRecallReceipt{}, fmt.Errorf("no simulated recall claim %s", claim)
	}
	args := j.args
	files := map[string][]byte{}
	for _, source := range append([]string{argAfter(args, "--command-file")}, checkArgs(args, "--check-input")...) {
		data, err := os.ReadFile(source)
		if err != nil {
			return campaignRecallReceipt{}, err
		}
		files["source/"+filepath.Base(source)] = data
	}
	v := &campaignRecallVersion{ContentVersion: argAfter(args, "--check-version"), Files: map[string]string{}}
	for path, data := range files {
		v.Files[strings.TrimPrefix(path, "source/")] = recallRetentionHash(data)
	}
	env := map[string]string{}
	for _, kv := range checkArgs(args, "--check-env") {
		key, value, _ := strings.Cut(kv, "=")
		env[key] = value
	}
	executable, identity := testPreparedRecallExecutable(v, env["CB_RECALL_HEAD_SHA"], env["CB_RECALL_MAIN_SHA"], argAfter(args, "--check-stage"))
	maps.Copy(files, executable)
	rec := f.recallRecord(j)
	if j.outcome != "recall-graphs-stop" {
		files["output/evidence.jsonl"] = recallRetentionEvidence(f.t, identity, "")
	}
	files["outcome/stdout"] = []byte(strings.Join(rec["post"].([]string), "\n") + "\n")
	files["outcome/stderr"] = []byte(recallRetentionStderr + "\n")
	if exit := rec["exit_status"]; exit != nil {
		files["outcome/exit"] = []byte(fmt.Sprint(exit) + "\n")
	}
	files["outcome/started"] = []byte(j.createdAt.Format(time.RFC3339) + "\n")
	files["outcome/ended"] = []byte(f.clock.now().Format(time.RFC3339) + "\n")
	monitor := recallRetentionSessions(recallRetentionApplication, "terminal", 0)
	monitor = bytes.ReplaceAll(monitor, []byte("c-retain-rc1"), []byte(name))
	monitor = bytes.ReplaceAll(monitor, []byte(recallRetentionApplication), []byte(recallRunApplication(name)))
	files["outcome/monitor.json"] = monitor
	receipt := campaignRecallReceipt{Claim: claim, CollectedAt: f.clock.now(), Retention: "retained"}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		data := files[path]
		writeRecallRetention(f.t, filepath.Join(dst, path), data, 0o600)
		receipt.Files = append(receipt.Files, recallCollectedFile{Name: path, Bytes: int64(len(data)), SHA256: recallRetentionHash(data)})
	}
	evidence, written := files["output/evidence.jsonl"]
	if receipt.Absent = !written; written {
		receipt.Bytes, receipt.SHA256 = int64(len(evidence)), recallRetentionHash(evidence)
	}
	return receipt, nil
}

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
			"disk_type": "PD_SSD", "storage_gb": 6426, "scope": "graphs", "dispatch_env": map[string]any{tableVectorArmsEnv: "on", campaignFileSearchEnv: copyFileSearchAll}, "restarts": []any{"restart"}})
	}
	n4 := pdSSD("n4-48", "alone", "db-custom-N4-48-393216")
	n4["copy"], n4["disk_type"], n4["iops"], n4["throughput_mibps"] = "derived", "HYPERDISK_BALANCED", 70000, 1200
	n4["derive"] = map[string]any{"tier": "db-custom-N4-48-393216", "disk_type": "HYPERDISK_BALANCED", "iops": 70000, "throughput_mibps": 1200}
	inrow := pdSSD("n4-48-inrow", "alone", "db-custom-N4-48-393216")
	inrow["layout"], inrow["copy"], inrow["disk_type"], inrow["iops"], inrow["throughput_mibps"] = "A'", "aprime", "HYPERDISK_BALANCED", 70000, 1200
	cache := pdSSD("ep-32-cache", "alone", "db-perf-optimized-N-32")
	cache["edition"], cache["data_cache_gb"], cache["scope"] = "ENTERPRISE_PLUS", 1500, "rerank"
	cache["restarts"] = []any{"stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank", "restart", "restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs"}
	return map[string]any{
		"shapes": []any{
			pdSSD("prod-32", "shared", "db-custom-32-212992"), pdSSD("large-48", "shared", "db-custom-48-319488"),
			pdSSD("alone-32", "alone", "db-custom-32-212992"), n4, inrow, cache, pdSSD("shared-64", "shared", "db-custom-64-425984"),
		},
		"ladders":            map[string]any{"shared": []any{"db-custom-96-638976"}, "alone": []any{"db-custom-64-425984", "db-custom-96-638976"}},
		"ladder_disk_limits": map[string]any{"db-custom-64-425984": withLimits(map[string]any{}), "db-custom-96-638976": withLimits(map[string]any{})},
		"fleet": map[string]any{"name": "sized", "args": []any{"--layout", "split", "--api-replicas", "4"}, "places": 6,
			"differences": []any{"a worker has more CPUs than production's"},
			"larger":      map[string]any{"name": "larger", "args": []any{"--layout", "split", "--api-replicas", "6", "--sql-proxy-cpu", "4"}, "places": 4}},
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

func testTableShapeAt(table map[string]any, i int) map[string]any {
	return table["shapes"].([]any)[i].(map[string]any)
}

var testCampaignSnapshot = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

const testStepOneRate = 1.125e9

const testHubGrowth = 20 << 30

func testMeasure(id string, value float64) measure {
	return measure{ID: id, Value: &value, State: measurePass}
}

var testCampaignPrices = map[string]float64{
	"db-custom-32-212992": 4000, "db-custom-48-319488": 6000, "db-custom-N4-48-393216": 7000, "db-perf-optimized-N-32": 8000,
	"db-custom-64-425984": 9000, "db-custom-96-638976": 12000, "db-custom-N4-80-655360": 10000,
	"db-custom-2-7680": 2000,
}

type fakeCampaignClock struct{ at time.Time }

func (c *fakeCampaignClock) now() time.Time { return c.at }

func (c *fakeCampaignClock) sleep(ctx context.Context, d time.Duration) error {
	c.at = c.at.Add(d)
	return ctx.Err()
}

var errFakeCampaignCrash = errors.New("the issue pod was replaced")

type fakeCampaignCluster struct {
	t                *testing.T
	state            string
	clock            *fakeCampaignClock
	polls            int
	outcomes         map[string][]string
	givenFlags       func() (*productionFlags, error)
	firstWord        func(*campaignState) (*campaignFirstWord, error)
	runWord          func() *campaignFirstWord
	attempts         map[string]int
	jobs             map[string]*fakeCampaignJob
	creates          []string
	runs             map[string]string
	disks            map[string]string
	crashAt          int
	crashWhen        func(*campaignState) bool
	logs             map[string]string
	atOnce           map[string]int
	peak, peakLarger int
	yields           map[string]string
	fixRooms         map[string]string
	steps            map[string]string
	resumes          map[string]time.Time
	frozenBefore     map[string]time.Duration
	storage          float64
	claims           float64
	otherUsed        float64
	lines            campaignAsk
	records          *fakeCampaignRecords
	loseAt           func(j *campaignJob, before bool) bool
	loseResume       bool
	deleteFails      int
	cloneTakes       time.Duration
	moveSets         time.Duration
	readCheck        func(rec map[string]any, args []string)
	cutLogs          bool
}

// recallRecord gives the record of a check's Job as readCheck left it, so that a test can put the harness's own reader in the place of the simulated one.
func (f *fakeCampaignCluster) recallRecord(j *fakeCampaignJob) map[string]any {
	rec := fakeRecallRecord(j.outcome, j.args)
	if f.readCheck != nil {
		f.readCheck(rec, j.args)
	}
	return rec
}

func (f *fakeCampaignCluster) loses(j *campaignJob, before bool) bool {
	if f.loseAt == nil || !f.loseAt(j, before) {
		return false
	}
	f.loseAt = nil
	return true
}

func (f *fakeCampaignCluster) holds(act, name string, held func(*campaignJob) bool) {
	f.t.Helper()
	if f.records == nil {
		return
	}
	if j := jobOfName(f.records.state(f.t), name); j.Name == "" || !held(j) {
		f.t.Errorf("the campaign did %s on the Job %s before its records off the pod held it: %+v", act, name, j)
	}
	if lacks := f.records.lacks(f.t, f.state); len(lacks) > 0 {
		f.t.Errorf("the campaign did %s on the Job %s while its records off the pod lacked %v", act, name, lacks)
	}
}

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

func (f *fakeCampaignCluster) Create(_ context.Context, name string, args []string, logRun string) error {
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
	f.holds("a create", name, func(j *campaignJob) bool { return j.State == jobCreating && slices.Equal(j.Args, args) })
	if f.loses(rec, true) {
		return errFakeCampaignCrash
	}
	if rec.Role == campaignRoleRecall {
		if why := fakeRecallRefusal(args); why != "" {
			f.t.Errorf("cluster.sh recall refuses %v: %s", args, why)
			return errors.New(why)
		}
	}
	var key []string
	for k := 0; k < len(args); k++ {
		if args[k] == "--instance-part" || args[k] == "--delete-after" || args[k] == "--production-flags" {
			k++
			continue
		}
		key = append(key, args[k])
	}
	run := strings.Join(key, " ")
	if other, ok := f.runs[run]; ok && rec.Role != campaignRoleRecall && (rec.Role != campaignRoleDelete || f.jobs[other].outcome != "job-fails") {
		f.t.Errorf("the run of the Job %s was made again as the Job %s", other, name)
	}
	f.runs[run] = name
	if source := argAfter(args, "--prepared"); source != "" {
		for other, o := range f.jobs {
			if argAfter(o.args, "--prepared") == source && f.cloning(o) {
				f.t.Errorf("Cloud SQL loses the clone of the Job %s: the Job %s's clone of %s has not its shape yet", name, other, source)
			}
		}
	}
	j := &fakeCampaignJob{args: slices.Clone(args), logRun: logRun, role: rec.Role, shape: rec.Shape, kind: rec.Kind, outcome: "pass", createdAt: f.clock.now(),
		snapshot: st.Dumps[rec.Dump-1].Snapshot, copy: rec.Copy}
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
	held := f.otherUsed + f.recordsBytes()
	for _, other := range f.jobs {
		if b, _ := other.claim(); !other.ended {
			held += b
		}
	}
	if f.storage > 0 && held > f.storage {
		f.t.Errorf("with the Job %s made, the Jobs under way may claim %.0f bytes beside the other claims, past the quota's %.0f", name, held, f.storage)
	}
	for line, hard := range f.lines {
		asked := 0.0
		for _, other := range f.jobs {
			if !other.ended {
				asked += other.ask()[line]
			}
		}
		if asked > hard {
			f.t.Errorf("with the Job %s made, the Jobs under way ask for %g of the quota's %g %s", name, asked, hard, line)
		}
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
	if f.loses(rec, false) || len(f.creates) == f.crashAt || (f.crashWhen != nil && f.crashWhen(st)) {
		f.crashWhen = nil
		return errFakeCampaignCrash
	}
	return nil
}

func (f *fakeCampaignCluster) cloning(j *fakeCampaignJob) bool {
	return !j.ended && argAfter(j.args, "--prepared") != "" && f.clock.now().Before(j.createdAt.Add(f.cloneTakes))
}

// moving is whether a move has no servers yet: its clone is being made, or changed for moveSets after that.
func (f *fakeCampaignCluster) moving(j *fakeCampaignJob) bool {
	return !j.ended && j.role == campaignRoleDerive && f.clock.now().Before(j.createdAt.Add(f.cloneTakes+f.moveSets))
}

func (f *fakeCampaignCluster) Status(_ context.Context, name string) (campaignJobStatus, error) {
	if run, ok := f.jobs[strings.TrimSuffix(name, campaignRunnerJob)]; ok && strings.HasSuffix(name, campaignRunnerJob) {
		if f.cloning(run) || f.moving(run) {
			return campaignJobStatus{State: jobAbsent}, nil
		}
		return campaignJobStatus{State: jobRunning}, nil
	}
	j, ok := f.jobs[name]
	if !ok {
		return campaignJobStatus{State: jobAbsent}, nil
	}
	polls := map[string]int{"fast": f.polls - 1, "slow": 20 * f.polls, "measures-late": 8 + f.polls, "last-ends-after-measured": 40 * f.polls,
		"long-later-steps": 40 * f.polls, "copy-at-end": 40 * f.polls}[j.outcome]
	switch {
	case j.outcome == "swap-early":
		polls = f.polls
	case strings.HasPrefix(j.outcome, "swap-") || argAfter(j.args, "--swap-index") == swapModeFirst:
		polls = 20 * f.polls
	case polls == 0:
		polls = f.polls
	}
	paused := f.paused(j)
	switch {
	case j.ended:
	case paused && j.outcome == "ends-paused":
		j.ended, j.endedAt = true, f.clock.now()
	case paused || f.cloning(j) || f.moving(j):
		return campaignJobStatus{State: jobRunning}, nil
	case j.reads < polls:
		j.reads++
		return campaignJobStatus{State: jobRunning}, nil
	case f.swapping(j):
		return campaignJobStatus{State: jobRunning}, nil
	default:
		j.ended, j.endedAt = true, f.clock.now()
	}
	if j.role == campaignRoleDelete && f.deleteFails > 0 {
		f.deleteFails--
		j.outcome = "job-fails"
	}
	if j.outcome == "job-fails" || j.outcome == "pod-dies" || j.outcome == "ends-paused" || j.outcome == "late-at-start" || strings.HasSuffix(j.outcome, "ends-after-measured") || strings.HasPrefix(j.outcome, "recall-limit") {
		return campaignJobStatus{State: jobFailed, Reason: "BackoffLimitExceeded: Job has reached the specified backoff limit"}, nil
	}
	return campaignJobStatus{State: jobSucceeded}, nil
}

func (f *fakeCampaignCluster) Made(_ context.Context, name string) (campaignMadeJob, error) {
	j, ok := f.jobs[name]
	if !ok {
		return campaignMadeJob{}, fmt.Errorf("jobs.batch %q not found", name)
	}
	return campaignMadeJob{CreatedAt: j.createdAt, Args: slices.Clone(j.args)}, nil
}

func (f *fakeCampaignCluster) swapping(j *fakeCampaignJob) bool {
	if mode := argAfter(j.args, "--swap-index"); mode == "" || (mode != swapModeFirst && !strings.HasPrefix(j.outcome, "swap-")) {
		return false
	}
	switch {
	case j.swapAnswer == "":
		j.swapAsked = true
		return true
	case j.swapAnswer == swapGo && j.swapEnded == "" && j.swapPolls < 1:
		j.swapPolls++
		return true
	}
	return false
}

func (f *fakeCampaignCluster) GivenFlags(_ context.Context, configMap string) (*productionFlags, error) {
	if st, err := readCampaignState(f.state); err != nil || configMap != st.ID+"-production-flags" {
		f.t.Errorf("the flags are read from the ConfigMap %s, want <campaign>-production-flags of the state (%v)", configMap, err)
	}
	if f.givenFlags == nil {
		return nil, nil
	}
	return f.givenFlags()
}

func (f *fakeCampaignCluster) FirstWord(_ context.Context, configMap string) (*campaignFirstWord, error) {
	if strings.HasSuffix(configMap, campaignRunWordConfigMap) {
		if f.runWord == nil {
			return nil, nil
		}
		return f.runWord(), nil
	}
	st, err := readCampaignState(f.state)
	if err != nil || configMap != st.ID+campaignFirstWordConfigMap {
		f.t.Errorf("the word is read from the ConfigMap %s, want <campaign>%s of the state (%v)", configMap, campaignFirstWordConfigMap, err)
	}
	if f.firstWord == nil {
		return nil, nil
	}
	return f.firstWord(st)
}

func (f *fakeCampaignCluster) SwapAsked(_ context.Context, name string) (bool, error) {
	j := f.jobs[name]
	return j != nil && !j.ended && j.swapAsked && j.swapAnswer == "", nil
}

func (f *fakeCampaignCluster) SwapAnswer(_ context.Context, name, answer string) error {
	f.holds("a swap's answer", name, func(j *campaignJob) bool {
		return j.Swap != nil && j.Swap.Answer != "" && strings.HasPrefix(answer, j.Swap.Answer)
	})
	if j := f.jobs[name]; j == nil || !j.swapAsked || j.swapAnswer != "" {
		f.t.Errorf("the campaign answered the run %s's swap with %q, which it had not asked for or was answered", name, answer)
		return nil
	}
	f.jobs[name].swapAnswer = answer
	return nil
}

func (f *fakeCampaignCluster) Yield(_ context.Context, name string) (string, error) {
	f.holds("a yield", name, func(j *campaignJob) bool { return j.YieldAsked })
	return f.end(name)
}

func (f *fakeCampaignCluster) end(name string) (string, error) {
	j, ok := f.jobs[name]
	if !ok || j.ended {
		f.t.Errorf("the campaign told the Job %s, not running, to end its step", name)
		return "", nil
	}
	if j.swapAnswer == swapGo && j.swapEnded == "" {
		j.swapEnded = "yield"
		f.yields[name] = campaignSwapStep
		return campaignSwapStep, nil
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

func (f *fakeCampaignCluster) FixRoom(_ context.Context, name string) (string, error) {
	f.holds("a fix's room", name, func(j *campaignJob) bool { return j.FixRoomAsked })
	step, err := f.end(name)
	if step != "" {
		delete(f.yields, name)
		f.fixRooms[name] = step
	}
	return step, err
}

func (f *fakeCampaignCluster) Paused(_ context.Context, name string) (bool, error) {
	return f.paused(f.jobs[name]), nil
}

func (f *fakeCampaignCluster) MarkReady(_ context.Context, name, instance string, hourUSD float64) error {
	f.jobs[name].ready = fmt.Sprintf("%s %.2f", instance, hourUSD)
	return nil
}

func (f *fakeCampaignCluster) Resume(_ context.Context, name string) error {
	f.holds("a resume", name, func(j *campaignJob) bool { return j.ResumeAsked })
	if !f.paused(f.jobs[name]) {
		f.t.Errorf("the campaign resumed the run %s, which was not paused", name)
	}
	f.jobs[name].resumed, f.resumes[name] = true, f.clock.now()
	if f.loseResume {
		f.loseResume = false
		return errFakeCampaignCrash
	}
	return nil
}

func (f *fakeCampaignCluster) Warmup(context.Context, string) (campaignWarmupLook, error) {
	return campaignWarmupLook{}, nil
}

func (f *fakeCampaignCluster) EndWarmup(_ context.Context, name string) error {
	f.t.Errorf("the campaign ended the warm-up of the Job %s, which is in none", name)
	return nil
}

func (f *fakeCampaignCluster) recordsBytes() float64 {
	if f.records == nil || !f.records.made {
		return 0
	}
	return campaignRecordsClaimBytes
}

func (f *fakeCampaignCluster) Room(_ context.Context, runs []string) (campaignRoom, error) {
	room := campaignRoom{From: "the ResourceQuota example-quota", Bound: map[string]campaignClaims{}, Lines: map[string]campaignRoomLine{}, Used: map[string]campaignAsk{}}
	taken := campaignAsk{}
	used, count := f.otherUsed+f.recordsBytes(), 0
	if used > f.otherUsed {
		count++
	}
	for name, j := range f.jobs {
		if j.reads == 0 || j.ended {
			continue
		}
		b, n := j.claim()
		used, count = used+b, count+n
		for line, v := range j.ask() {
			taken[line] += v
		}
		if slices.Contains(runs, name) {
			room.Bound[name], room.Used[name] = campaignClaims{Bytes: b, Count: n}, j.ask()
		}
	}
	line := func(name string, hard, free float64) {
		room.Lines[name] = campaignRoomLine{Hard: hard, Free: free, From: "the ResourceQuota example-quota's " + name}
	}
	if f.storage > 0 {
		free := f.storage - used
		room.Storage = &free
		line(quotaStorage, f.storage, free)
	}
	if f.claims > 0 {
		free := f.claims - float64(count)
		room.Claims = &free
		line(quotaClaims, f.claims, free)
	}
	for name, hard := range f.lines {
		line(name, hard, hard-taken[name])
	}
	return room, nil
}

func (f *fakeCampaignCluster) Log(_ context.Context, name string) (string, error) {
	log, ok := f.logs[f.jobs[name].copy]
	if !ok && f.logs != nil {
		return "", errors.New("the pod of the Job is gone")
	}
	if j := f.jobs[name]; !ok && j.role == campaignRoleDerive && !f.cloning(j) {
		return "cluster.sh: derive: scratch instance " + argAfter(j.args, "--instance-prefix") + argAfter(j.args, "--instance-part") + "-abc123: {}\n", nil
	}
	return log, nil
}

func (f *fakeCampaignCluster) FetchLog(ctx context.Context, name, dir string) error {
	kept := f.t.TempDir()
	if err := f.Fetch(ctx, name, time.Time{}, f.clock.now(), kept); err != nil {
		return err
	}
	entries, err := os.ReadDir(kept)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	var log bytes.Buffer
	if err := frameStepFiles(&log, kept, name, names); err != nil {
		return err
	}
	lines := log.String()
	if f.cutLogs {
		lines = lines[strings.Index(lines, "\n")+1:]
	}
	return jobFilesOfLog(lines, name, dir)
}

func (f *fakeCampaignCluster) Fetch(_ context.Context, name string, from, to time.Time, dir string) error {
	j := f.jobs[name]
	if j.role != campaignRoleRecall {
		st, err := readCampaignState(f.state)
		if err != nil {
			return err
		}
		if got := argAfter(kubeCampaignCluster{cfg: st.Config}.fetchArgs(name, from, to, dir), "-view"); got != testLogView {
			f.t.Errorf("the files of the Job %s are read with -view %q, want %q", name, got, testLogView)
		}
	}
	if j.outcome == "job-fails" || j.outcome == "pod-dies" || j.role == campaignRoleDelete || (j.role == campaignRoleShape && !j.ended && !j.measured()) {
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
	if j.role == campaignRoleRecall {
		if j.outcome == "recall-absent" {
			return nil
		}
		rec := f.recallRecord(j)
		rec["instance"], rec["started_at"], rec["ended_at"], rec["took_s"] = argAfter(a, "--instance"), j.createdAt, f.clock.now(), f.clock.now().Sub(j.createdAt).Seconds()
		write(campaignRecallFile, rec)
		return nil
	}
	inst := "example-scratch-" + argAfter(a, "--instance-part") + "-a1b2c3"
	snapshot := j.snapshot
	switch a[0] {
	case campaignRolePrepare:
		for _, flag := range []string{"--mark-sql", "--guard-sql", "--neighbour-prefix", "--instance-prefix"} {
			if v := argAfter(a, flag); v == "" || strings.HasPrefix(v, "--") {
				f.t.Errorf("the prepare %s takes no %s: %v", name, flag, a)
			}
		}
		f.disks[inst] = argAfter(a, "--storage-type")
		write(shapeInstanceFile, map[string]any{"name": inst, "tier": argAfter(a, "--tier"), "edition": argAfter(a, "--edition"),
			"dataDiskType": argAfter(a, "--storage-type"), "dataDiskSizeGb": argAfter(a, "--storage-gb"), "zone": "example-zone-b", "address": "10.1.0.6"})
		frozenAt := f.clock.now().Add(-cmp.Or(f.frozenBefore[j.copy], time.Minute))
		before := map[bool]string{true: "passed", false: "refused"}[j.outcome == "guard-open"]
		prepared := map[string]any{"snapshot": snapshot, "instance": map[string]any{"name": inst},
			"guard_before": before, "guard_after": "passed", "mark": map[string]any{"sha256": strings.Repeat("b", 64), "instance": inst},
			"frozen_at": frozenAt, "steps": []any{map[string]any{"step": "restore", "started_at": j.createdAt, "ended_at": f.clock.now()}},
			"search_items_search": testHeadSearchIndex, "search_items_search_next": false, "search_items_search_old": false,
			"search_index_build": map[string]any{"outcome": "built", "line": testSearchBuiltLine}}
		switch j.outcome {
		case "search-build-failed":
			prepared["search_index_build"] = map[string]any{"outcome": "failed", "line": testSearchFailedLine}
		case "search-index-main":
			prepared["search_items_search"] = testMainSearchIndex
		case "search-index-next":
			prepared["search_items_search_next"] = true
		case "search-index-old":
			prepared["search_items_search_old"] = true
		}
		switch result := strings.TrimPrefix(j.outcome, "walk-depth-"); result {
		case "missed":
			prepared["graph_reads"] = map[string]any{"depth": map[string]any{"result": result, "exit": 0}}
		case "chosen", "deeper":
			prepared["graph_reads"] = map[string]any{"depth": map[string]any{"result": result, "exit": 0,
				"dispatch_env": map[string]string{"DISPATCH_WALK_DEPTH": map[string]string{"chosen": "100", "deeper": "200"}[result]}}}
		}
		write("prepare.json", prepared)
		kind := copySourceDump
		if argAfter(a, "--seed-manifest") != "" {
			kind = copySourceSeed
		}
		copied := map[string]any{"schema": 1, "copy_id": name, "multiple": 10, "source": map[string]any{"kind": kind, "snapshot_time": snapshot, "build_started_at": j.createdAt},
			"private_projects": []string{"QZXV"}, "project_spans": []copyProjectSpan{{Project: "QZXV"}, {Project: testCopyProjects[0]}, {Project: testCopyProjects[1]}, {Project: probeProjectA}}}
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
		instance := map[string]any{"name": inst, "tier": argAfter(a, "--tier"), "edition": argAfter(a, "--edition"),
			"dataDiskType": f.disks[argAfter(a, "--prepared")], "dataDiskSizeGb": argAfter(a, "--storage-gb"),
			"dataCacheEnabled": slices.Contains(a, "--data-cache"), "zone": "example-zone-b", "address": "10.1.0.7", "secret": "example-login"}
		if iops := argAfter(a, "--iops"); iops != "" {
			instance["dataDiskProvisionedIops"], instance["dataDiskProvisionedThroughput"] = iops, argAfter(a, "--throughput")
		}
		write(shapeInstanceFile, instance)
		env, production := map[string]string{}, map[string]any{}
		for k, v := range a {
			switch v {
			case "--dispatch-env":
				name, value, _ := strings.Cut(a[k+1], "=")
				env[name] = value
			case "--production-env":
				name, value, _ := strings.Cut(a[k+1], "=")
				env[name], production[name] = value, map[string]any{"value": value, "set": true}
			}
		}
		wave, _ := strconv.Atoi(argAfter(a, "--wave"))
		late := map[string]string{"input-after-mark": judgeInputFile, "copy-after-mark": copyRecordFile}[j.outcome]
		if (late != copyRecordFile || j.fetchedOnce) && (j.outcome != "copy-at-end" || j.ended) {
			copied, err := os.ReadFile(argAfter(a, "--reuse-copy"))
			if err != nil {
				return err
			}
			write(copyRecordFile, json.RawMessage(copied))
		}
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
			if late != judgeInputFile || j.fetchedOnce {
				write(judgeInputFile, map[string]any{})
			}
		}
		if argAfter(a, "--run-kind") != string(shapeKindControl) {
			write(campaignPrewarmRateFile, map[string]any{"rate_bytes_per_s": testStepOneRate})
		}
		if slices.Contains(a, "--neighbour-profile") {
			write(shapeNeighbourFile, neighbourFile{ScheduleSentShare: 1, ScheduleLowestMinuteShare: 1})
		}
		if file := argAfter(a, "--schedule"); file != "" {
			in, err := readMixSchedule(file)
			if err != nil {
				return err
			}
			start, err := strconv.Atoi(argAfter(a, "--schedule-start-minute"))
			if err != nil {
				return err
			}
			window, err := time.ParseDuration(argAfter(a, "--duration"))
			if err != nil {
				return err
			}
			replay := testReplay(in, start, window)
			if j.outcome == "flat" {
				flatten(replay)
			}
			write(summaryFileName, map[string]any{"mix": map[string]any{"schedule": replay}})
		}
		if j.outcome == "no-growth" {
			write(campaignHubStoreFile, map[string]any{"streams": []any{}})
		} else {
			write(campaignHubStoreFile, testHubStreams(testHubGrowth))
		}
		rec := map[string]any{"dump_snapshot": snapshot, "copy": argAfter(a, "--prepared"), "wave": wave,
			"kind": argAfter(a, "--run-kind"), "replay_start": replayStart, "sql_proxy": nil}
		if image := argAfter(a, "--sql-proxy-image"); image != "" {
			size := func(cpu string) map[string]any { return map[string]any{"cpu": json.Number(cpu), "memory": "4Gi"} }
			rec["sql_proxy"] = map[string]any{"image": image, "connection_name": "example-project:example-zone:" + inst,
				"servers": size(cmp.Or(argAfter(a, "--sql-proxy-cpu"), "12")), "driver": size(cmp.Or(argAfter(a, "--driver-sql-proxy-cpu"), "16"))}
		}
		write(campaignMeasuredFile, rec)
		if late != "" && !j.fetchedOnce {
			j.fetchedOnce = true
			return errors.New("the file " + late + " lacks a chunk")
		}
		if !j.ended || j.outcome == "ends-paused" || strings.HasSuffix(j.outcome, "ends-after-measured") {
			return nil
		}
		claim := map[string]any{"basis": "every_byte_sent", "bytes": 1 << 40, "claim_gi": 1280}
		if n := argAfter(a, "--hub-claim-bytes"); n != "" {
			claim = map[string]any{"basis": "hub_claim_bytes", "bytes": n, "claim_gi": 0}
		}
		shapeRec := map[string]any{"dispatch_env": env, "production_env": production, "hub_claim": claim,
			"index_upkeep": map[string]any{"in_build": argAfter(a, "--run-kind") != string(shapeKindControl), "rebuilder_started": argAfter(a, "--run-kind") != string(shapeKindControl)}}
		if j.outcome == "late-at-start" {
			shapeRec["late"] = map[string]any{"cause": "own_steps", "at": f.clock.now(), "start_by": argAfter(a, "--start-by")}
		}
		write(shapeRecordFile, shapeRec)
		write("verbs.json", []any{})
		write(shapeRunRecordFile, rec)
		nth := map[string]int{}
		for _, item := range strings.Split(argAfter(a, "--prewarm"), ",") {
			if kind, _, _ := strings.Cut(item, ":"); kind == "restart" || kind == "stop" {
				if nth[kind]++; nth[kind] > 1 {
					kind += "-" + strconv.Itoa(nth[kind])
				}
				write("prewarm-"+kind+".json", map[string]any{})
			}
		}
		write("related-checks.json", map[string]any{})
		for factor := range strings.SplitSeq(argAfter(a, "--headroom"), ",") {
			if factor != "" {
				write("summary-headroom-"+factor+".json", map[string]any{})
			}
		}
		if argAfter(a, "--after-hour-bound") != "" && j.outcome != "no-after-hour" {
			for name, v := range fakeAfterHourFiles(j.outcome, j.createdAt) {
				write(name, v)
			}
		}
		if j.swapAnswer != "" {
			write(campaignSwapFile, fakeSwapRecord(j))
		}
	}
	return nil
}

type fakeCampaignJob struct {
	logRun      string
	args        []string
	role        string
	shape       string
	kind        shapeRunKind
	outcome     string
	reads       int
	createdAt   time.Time
	snapshot    time.Time
	copy        string
	ended       bool
	endedAt     time.Time
	pausedAt    time.Time
	resumed     bool
	swapAsked   bool
	swapAnswer  string
	swapPolls   int
	swapEnded   string
	fetchedOnce bool
	ready       string
}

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

// ask is what the fake's Job takes of each line of the quota: a shape run, on the larger fleet more, or a
// move.
func (j *fakeCampaignJob) ask() campaignAsk {
	bytes, n := j.claim()
	ask := campaignAsk{quotaStorage: bytes, quotaClaims: float64(n)}
	switch {
	case j.role == campaignRoleShape && argAfter(j.args, "--api-replicas") == "6":
		maps.Copy(ask, campaignAsk{quotaCPU: 140, quotaMemory: 260 << 30, quotaEphemeral: 40 << 30, quotaPods: 16, quotaServices: 16})
	case j.role == campaignRoleShape:
		maps.Copy(ask, campaignAsk{quotaCPU: 100, quotaMemory: 200 << 30, quotaEphemeral: 30 << 30, quotaPods: 14, quotaServices: 16})
	case j.role == campaignRoleDerive:
		maps.Copy(ask, campaignAsk{quotaCPU: 24, quotaMemory: 50 << 30, quotaEphemeral: 12 << 30, quotaPods: 8, quotaServices: 10})
	}
	return ask
}

func (j *fakeCampaignJob) measured() bool {
	return j.reads >= map[bool]int{true: 8, false: 1}[j.outcome == "measures-late"] && j.outcome != "slow" && j.outcome != "job-fails" && j.outcome != "pod-dies" && j.outcome != "late-at-start"
}

func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func testHubStreams(growth float64) map[string]any {
	return map[string]any{"streams": []any{
		map[string]any{"stream": "revisions", "replicas": 3, "growth_bytes_per_hour": growth / 10, "max_bytes": 10 << 30, "discard": "new"},
		map[string]any{"stream": "events", "replicas": 3, "growth_bytes_per_hour": growth, "max_bytes": -1, "discard": "old"},
	}, "max_file_store": 2 << 40}
}

func fakeRecallRefusal(args []string) string {
	command := argAfter(args, "--command-file")
	file := func(path string) bool { _, err := os.Stat(path); return err == nil }
	switch {
	case !regexpClusterSeconds.MatchString(argAfter(args, "--deadline")):
		return "--deadline D is required, a whole number of s, m or h"
	case !campaignFullCommit(argAfter(args, "--check-commit")):
		return "--check-commit SHA is required, 40 hex characters"
	case slices.Contains(args, "--dry-run") && argAfter(args, "--ready-max") != "":
		return "--ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips"
	case command == "":
		return "--command-file FILE is required"
	case !file(command):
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

func fakeRecallRecord(outcome string, args []string) map[string]any {
	const refusedPassed, refusedUnpassed = "REFUSED|input|CB_RECALL_DOCUMENT_CAP", "REFUSED|input|document_cap"
	env, depths := map[string]string{}, map[string]float64{}
	for k := range len(args) - 1 {
		switch args[k] {
		case "--check-env":
			name, v, _ := strings.Cut(args[k+1], "=")
			env[name] = v
		}
	}
	for _, name := range campaignDepthNames() {
		if n, err := strconv.ParseFloat(env[campaignRecallEnv+strings.ToUpper(name)], 64); err == nil {
			depths[name] = n
		}
	}
	head := env["CB_RECALL_HEAD_SHA"]
	if outcome == "recall-other-head" {
		head = strings.Repeat("f", 40)
	}
	verdict := cmp.Or(map[string]string{"recall-miss": "miss", "recall-no_proof": "no_proof", "recall-" + shapeRecallControlNeverFalls: "no_proof",
		"recall-invalid": "invalid", "recall-walked-without-graph": "invalid", "recall-unknown-verdict": "maybe"}[outcome], "pass")
	lines := []string{fmt.Sprintf("M|head|%s|main|%s|multiple|%s|version|%s", head, env["CB_RECALL_MAIN_SHA"], env["CB_RECALL_COPY_MULTIPLE"], argAfter(args, "--check-version"))}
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
	stop := map[string]string{"recall-setup-stop": "pass_index:search_items(project_key,kind,issue_key)", "recall-graphs-stop": "graphs"}[outcome]
	switch outcome {
	case "recall-input-fault":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{refusedPassed, "E|wall_seconds|1|exit|3"}, []any{}
	case "recall-refused-after-m":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{lines[0], refusedPassed, "E|wall_seconds|60|exit|3"}, []any{}
	case "recall-refused-unpassed":
		exit, reason = 3, "the check exited 3"
		lines, readings = []string{refusedUnpassed, "E|wall_seconds|1|exit|3"}, []any{}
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
		reason = "its M line is not the run the check was given: head " + head + " where " + env["CB_RECALL_HEAD_SHA"] + " was given"
	case "recall-other-depths":
		reason = "readings at depths other than those passed"
	case "recall-unknown-verdict":
		reason = `the verdict "maybe" is none of pass, miss, no_proof and invalid`
	case "recall-no-verdict":
		reason, verdict = "no verdict line", ""
		lines = append(slices.Clone(lines[:len(lines)-2]), lines[len(lines)-1])
	case "recall-setup-stop", "recall-graphs-stop":
		exit, verdict = 4, ""
		lines, readings = []string{"STOPPED|not_ready|" + stop, "E|wall_seconds|30|exit|4|version|" + strings.Repeat("c", 12)}, []any{}
		if !slices.Contains(args, "--dry-run") {
			reason = "the check stopped at setup on a copy the readiness wait found ready: " + lines[0]
		}
	case "recall-not-ready":
		exit, verdict, reason = 124, "", "not ready after "+cmp.Or(argAfter(args, "--ready-max"), "30m")
		lines, readings = []string{}, []any{}
	case "recall-limit", "recall-limit-below":
		exit, verdict, reason = 5, "", "the check reached its limit of "+argAfter(args, "--check-limit")
		lines, readings = []string{lines[0], "P|issue|none|every|40|0.9950|0.9700|0"}, []any{}
		if outcome == "recall-limit-below" {
			lines = append(lines, "P|ask|project|one|40|0.9612|0.8800|1")
		}
		lines = append(lines, "E|wall_seconds|1212|exit|5", "LIMIT|seconds|1200|elapsed|1212|stop_seconds|60|stop_elapsed|12|stopped|1|units|9")
	}
	for i, line := range lines {
		if strings.HasPrefix(line, "E|") {
			fields := strings.Split(line, "|")
			lines[i] = strings.Join(fields[:5], "|") + "|version|" + argAfter(args, "--check-version")
		}
	}
	var refused any
	for _, l := range lines {
		if name, ok := strings.CutPrefix(l, "REFUSED|input|"); ok && refused == nil {
			refused = name
		}
	}
	rec := map[string]any{"claim": argAfter(args, "--check-claim"), "stage": argAfter(args, "--check-stage"),
		"source_directory": filepath.Dir(argAfter(args, "--command-file")), "content_version": argAfter(args, "--check-version"),
		"file_version": argAfter(args, "--check-file-version"), "binary_sha256": argAfter(args, "--check-binary-sha"), "collection_pending": false,
		"exit_status": exit, "depths_passed": depths, "readings": readings, "controls": []any{}, "errors": []any{}, "unparsed": []any{},
		"post": lines, "output_tail": lines, "reason": nil, "verdict": nil, "outcome": map[string]string{"pass": shapeRecallPass, "miss": shapeRecallMiss,
			"no_proof": shapeRecallControlNeverFalls, "invalid": shapeRecallInvalid}[verdict],
		"refused_input": refused}
	if verdict != "" && exit != nil {
		rec["verdict"] = verdict
	}
	switch outcome {
	case "recall-setup-stop", "recall-graphs-stop":
		rec["not_ready"] = stop
		rec["outcome"] = "setup_stop"
	case "recall-not-ready":
		rec["not_ready"] = "search_items_fill"
	}
	if reason != "" {
		rec["outcome"], rec["reason"] = shapeRecallNoResult, reason
	}
	if strings.HasPrefix(outcome, "recall-limit") {
		rec["outcome"], rec["limit"] = "incomplete_at_limit", map[string]any{"seconds": 1200, "elapsed": 1212, "stop_seconds": 60, "stop_elapsed": 12, "stopped": true, "units": 9}
		forms := []any{map[string]any{"kind": "issue", "case": "none", "form": "every", "queries": 40, "mean": 0.995, "lowest": 0.97, "below_floor": false}}
		if outcome == "recall-limit-below" {
			forms = append(forms, map[string]any{"kind": "ask", "case": "project", "form": "one", "queries": 40, "mean": 0.9612, "lowest": 0.88, "below_floor": true})
			rec["outcome"], rec["reason"] = shapeRecallMiss, reason+"; below its floor: ask project one"
		}
		rec["read_forms"] = forms
	}
	return rec
}

type fakeCampaignTools struct {
	cluster     *fakeCampaignCluster
	context     string
	help        string
	unruled     []string
	catalogs    int
	depths      map[string]int64
	reports     [][]string
	plans       [][]string
	migrations  map[string]string
	judged      map[string]time.Time
	searchLines map[string][]measure
	seedFetches []fakeSeedFetch
	carryMu     sync.Mutex
	carries     []string
	carryErr    map[string]string
	schemas     [][]string
	timesFail   bool
	loadFails   bool
	reportFails bool
	imageTags   []string
	images      map[string]fakeCampaignImage
	flags       func() (map[string]string, error)
	hours       []fakeHoursReading
	hoursHold   func(r fakeHoursReading) bool
}

type fakeHoursReading struct {
	job, file, releases string
	at                  time.Time
}

type fakeCampaignImage struct {
	digest string
	err    error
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
	if r := f.cluster.records; r != nil && jobOfName(r.state(f.cluster.t), job).State == "" {
		f.cluster.t.Errorf("the seed's carrier for the Job %s started before the records off the pod held it", job)
	}
	f.carryMu.Lock()
	defer f.carryMu.Unlock()
	f.carries = append(f.carries, job)
	if why := cmp.Or(f.carryErr[job], f.carryErr["*"]); why != "" {
		return errors.New(why)
	}
	return nil
}

func (f *fakeCampaignTools) carried() map[string]int {
	f.carryMu.Lock()
	defer f.carryMu.Unlock()
	out := map[string]int{}
	for _, j := range f.carries {
		out[j]++
	}
	return out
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
		if got := argAfter(args, "-view"); got != testLogView {
			f.cluster.t.Errorf("judge of %s's %s run took -view %q, want %q", job.Shape, job.Kind, got, testLogView)
		}
		if spread, err := readSessionSpread(argAfter(args, "-session-spread"), testSchedule(46).Hour); err != nil || spread == nil || argAfter(args, "-sessions-floor") != "12000" || argAfter(args, "-busiest-session-limit") != "0.022" {
			f.cluster.t.Errorf("judge of %s's %s run took %q, want the start's file of production's sessions (%v), -sessions-floor 12000 and -busiest-session-limit 0.022", job.Shape, job.Kind, args, err)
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
		read, _, err := readStepFile[judgeInputJSON](filepath.Join(argAfter(args, "-step"), judgeInputFile), "judge's input", "a judge's input", true)
		if err != nil {
			return 0, err
		}
		if read.Void != nil {
			lines = append(lines, serverMetricsVoidMeasure(read.Void))
		}
		commit := st.Dumps[job.Dump-1].ServerCommit
		if job.Kind == shapeKindControl {
			commit = testBaseCommit
		}
		return write(filepath.Join(argAfter(args, "-step"), reportFile), report{Schema: reportSchema, Run: reportRun{ServerCommit: commit}, Measures: lines})
	case "neighbour-schema":
		if argAfter(args, "-profile") == "" || argAfter(args, "-repo") == "" || argAfter(args, "-schema-at") == "" {
			f.cluster.t.Errorf("neighbour-schema %v reads no profile, repository or release", args)
		}
		f.schemas = append(f.schemas, slices.Clone(args))
		return write(argAfter(args, "-out"), map[string]any{"sets": []any{}})
	case "search-times":
		step := argAfter(args, "-step")
		if _, judged := f.judged[filepath.Base(step)]; !judged || argAfter(args, "-pod-prefix") != filepath.Base(step)+"-" ||
			argAfter(args, "-project") == "" || argAfter(args, "-view") != testLogView || argAfter(args, "-namespace") != "example-namespace" {
			f.cluster.t.Errorf("search-times %v names no judged run, its pods, its project, its log view and its namespace", args)
		}
		if f.timesFail {
			return 1, nil
		}
		return 0, os.WriteFile(filepath.Join(step, searchTimesFile), []byte("time,route\n"), 0o644)
	case "neighbour-cpu":
		if f.loadFails {
			return 1, nil
		}
		return write(argAfter(args, "-out"), neighbourCPUFile{Meets: true})
	case "neighbour-hours":
		return f.neighbourHours(args)
	case "shape-price":
		st, err := readCampaignState(f.cluster.state)
		if err != nil {
			return 0, err
		}
		if _, statErr := os.Stat(argAfter(args, "-catalog")); st.Catalog == nil || argAfter(args, "-catalog") != st.Catalog.File || statErr != nil {
			f.cluster.t.Errorf("shape-price %v does not price from the campaign's stored catalog", args)
			return 2, nil
		}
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
		out := map[string]any{"monthly_usd": map[string]any{"zonal": map[string]any{"total": price / 2}, "regional": map[string]any{"total": price}}}
		if ruling := argAfter(args, "-neighbour-tier-ruling"); ruling != "" {
			out["neighbour_tier"] = map[string]any{"ruled": "the highest minute is 1.127 of its target: allowed by " + ruling}
		}
		return write(argAfter(args, "-out"), out)
	case "shapes-report":
		if f.reportFails {
			return 1, nil
		}
		f.reports = append(f.reports, slices.Clone(args))
	case "campaign-plan":
		f.plans = append(f.plans, slices.Clone(args))
	}
	return podCampaignTools{}.Loadgen(ctx, args)
}

func (f *fakeCampaignTools) neighbourHours(args []string) (int, error) {
	st, err := readCampaignState(f.cluster.state)
	if err != nil {
		return 0, err
	}
	cfg := st.Config
	if argAfter(args, "-profile") != cfg.NeighbourProfile || argAfter(args, "-project") != "example-project" || argAfter(args, "-instance") != "example-production" ||
		argAfter(args, "-tier") != cfg.NeighbourTier || slices.Contains(args, "-api") {
		f.cluster.t.Errorf("neighbour-hours %v does not read production with the campaign's own profile and tier", args)
	}
	releases, err := os.ReadFile(argAfter(args, "-releases"))
	if err != nil {
		return 0, err
	}
	at, err := time.Parse(time.RFC3339, argAfter(args, "-at"))
	if err != nil {
		return 0, err
	}
	out := argAfter(args, "-out")
	r := fakeHoursReading{job: filepath.Base(filepath.Dir(out)), file: filepath.Base(out), releases: string(releases), at: at}
	f.hours = append(f.hours, r)
	read := testNeighbourHours(at)
	if f.hoursHold != nil && !f.hoursHold(r) {
		read.Holds, read.Why = false, "the example hour does not hold"
	}
	if err := writeIndentedJSON(out, read); err != nil || read.Holds {
		return 0, err
	}
	return neighbourHoursNotHeld, nil
}

func (f *fakeCampaignTools) RunRequests(_ context.Context, clusterSh string, args []string) (campaignAsk, error) {
	if filepath.Base(clusterSh) != "cluster.sh" || !slices.Contains(args, "--print-requests") || argAfter(args, "--namespace") == "" {
		return nil, fmt.Errorf("%s was asked for a run's requests with %v", clusterSh, args)
	}
	return (&fakeCampaignJob{role: args[0], args: args}).ask(), nil
}

func (f *fakeCampaignTools) HarnessHelp(context.Context, string) (string, error) { return f.help, nil }

func (f *fakeCampaignTools) KubeContext(context.Context) (string, error) { return f.context, nil }

func (f *fakeCampaignTools) MergeBase(_ context.Context, repo, commit string) (string, error) {
	if repo == "" || commit == "" {
		f.cluster.t.Errorf("git merge-base of %q in %q, not of the head's commit in -repo", commit, repo)
	}
	return testBaseCommit, nil
}

func (f *fakeCampaignTools) ImageDigest(_ context.Context, image, tag string) (string, error) {
	f.imageTags = append(f.imageTags, tag)
	if result, ok := f.images[tag]; ok {
		return result.digest, result.err
	}
	return image + "-" + tag + testDigest, nil
}

func (f *fakeCampaignTools) UnruledTables(context.Context, string, string, string) ([]string, error) {
	return f.unruled, nil
}

func (f *fakeCampaignTools) MeaningBounds(_ context.Context, _, _, commit, out string, constants []string) (string, error) {
	values := map[string]any{}
	for _, name := range constants {
		values[name] = map[string]any{"value": f.depths[commit], "decl": "var", "file": "packages/envoy/internal/dispatch/api/search.go", "symbol": name}
	}
	first, rest, _ := strings.Cut(testMeaningBounds, "\n")
	var rec map[string]any
	if err := json.Unmarshal([]byte(rest), &rec); err != nil {
		return "", err
	}
	rec["commit"] = commit
	if len(values) > 0 {
		rec["constants"] = values
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	if out != "" {
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			return "", err
		}
	}
	return first + "\n" + string(b) + "\n", nil
}

func (f *fakeCampaignTools) ListInstances(_ context.Context, _, prefix string) ([]json.RawMessage, error) {
	names := []string{prefix + "left-behind"}
	deleted := map[string]bool{}
	for _, j := range f.cluster.jobs {
		if j.role == campaignRoleDelete && j.ended && j.outcome != "job-fails" {
			deleted[j.args[len(j.args)-1]] = true
		}
	}
	for _, j := range f.cluster.jobs {
		name := prefix + argAfter(j.args, "--instance-part") + "-a1b2c3"
		stays := j.role == campaignRolePrepare || j.role == campaignRoleDerive || slices.Contains(j.args, "--keep-instance") || j.outcome == "pod-dies"
		life, err := time.Parse(time.RFC3339, argAfter(j.args, "--delete-after"))
		if stays && !deleted[name] && err == nil && f.cluster.clock.now().Before(life) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	items := make([]json.RawMessage, len(names))
	for i, name := range names {
		items[i] = json.RawMessage(`{"name": "` + name + `"}`)
	}
	return items, nil
}

func (f *fakeCampaignTools) ProductionFlags(_ context.Context, project, instance string, at time.Time) (productionFlags, error) {
	if project != "example-project" || instance != "example-production" {
		f.cluster.t.Errorf("the campaign read the flags of %s in %s, not production's", instance, project)
	}
	flags, err := map[string]string{"max_wal_size": "8192", "wal_compression": "lz4"}, error(nil)
	if f.flags != nil {
		flags, err = f.flags()
	}
	return productionFlags{Instance: instance, ReadAt: at, Tier: "db-custom-32-212992", Edition: tableEditionEnterprise, DatabaseVersion: "POSTGRES_18", Flags: flags}, err
}

func (f *fakeCampaignTools) MemoryMax(context.Context, string, string, time.Time, time.Time) (float64, bool, error) {
	return 150 << 30, true, nil
}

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

const (
	testBaseCommit      = "5b1f0c2a9d3e4f6a7b8c9d0e1f2a3b4c5d6e7f80"
	testOlderMainCommit = "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"
	testKubeContext     = "example-campaign-cluster"
	testLogView         = "projects/example-project/locations/global/buckets/example-bucket/views/example-view"
)

const (
	testHeadSearchIndex  = "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)"
	testMainSearchIndex  = "CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)"
	testSearchBuiltLine  = `time=2026-12-22T09:02:46Z level=INFO msg="dispatch: built the search indexes in the background; a search of the present now reads them" built=4 took=2m45s`
	testSearchFailedLine = `time=2026-12-22T09:01:40Z level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later" retry=1m0s`
)

const testMeaningBounds = "-bound ask_part>10000 -bound issue>=5100\n{\"commit\": \"0123456789abcdef\", \"bounds\": {\"ask_part\": {\"key\": \"ask\", \"column\": \"embedding_prefix\", \"predicate\": \"kind = 'ask_part'\", \"bound\": 10000, \"large_when\": \">\"}, \"issue\": {\"key\": \"issue\", \"column\": \"embedding_prefix\", \"predicate\": \"kind = 'issue'\", \"bound\": 5100, \"large_when\": \">=\"}}}\n"

func writeTestGraphKinds(t *testing.T, c *campaign, index int) {
	t.Helper()
	path := c.path("dumps", strconv.Itoa(index), "graph-kinds.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	_, record, _ := strings.Cut(testMeaningBounds, "\n")
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

type testCampaign struct {
	t          *testing.T
	state      string
	clock      *fakeCampaignClock
	cluster    *fakeCampaignCluster
	tools      *fakeCampaignTools
	monitoring *fakeCampaignMonitoring
	store      *fakeCatalogStore
	records    *fakeCampaignRecords
	start      []string
	out        bytes.Buffer
	public     func() []string
	read       publicProjects
	shipped    bool
}

// testCopyProjects are the projects of each dump's copies, beside one that the scrub replaced.
var testCopyProjects = []string{"ACME", "BETA"}

// readPublic stands for an operator who reads the public projects before the start, and again before the
// reading that the campaign has ends. A test without one sets public to nil.
func (tc *testCampaign) readPublic() {
	tc.t.Helper()
	if tc.public == nil {
		return
	}
	reading := publicProjects{ReadAt: tc.clock.now().Truncate(time.Second), Keys: tc.public()}
	if reading.ReadAt.Sub(tc.read.ReadAt) < publicProjectsLife/4 && slices.Equal(reading.Keys, tc.read.Keys) {
		return
	}
	tc.read = reading
	for _, path := range []string{argAfter(tc.start, "-public-projects"), filepath.Join(tc.state, "inputs", campaignPublicProjectsFile)} {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if err := writeIndentedJSON(path, reading); err != nil {
			tc.t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			tc.t.Fatal(err)
		}
		tc.records.renew(b)
	}
}

func (tc *testCampaign) sleep(ctx context.Context, d time.Duration) error {
	err := tc.clock.sleep(ctx, d)
	tc.readPublic()
	return err
}

func (tc *testCampaign) runOn(kube campaignCluster, tools campaignTools, args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	tc.read = publicProjects{}
	tc.readPublic()
	return campaignCommand(ctx, args, campaignDeps{out: &tc.out, tools: tools, now: tc.clock.now, sleep: tc.sleep, prepareRecall: tc.prepareRecall,
		kube: func(campaignConfig) campaignCluster { return kube }, records: tc.recordsStore, monitoring: tc.monitoring.url, storage: tc.store.url, tokens: cloudsqlTestTokens})
}

func (tc *testCampaign) run(args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	tc.read = publicProjects{}
	tc.readPublic()
	deps := campaignDeps{out: &tc.out, tools: tc.tools, now: tc.clock.now, sleep: tc.sleep, prepareRecall: tc.prepareRecall,
		kube: func(campaignConfig) campaignCluster { return tc.cluster }, records: tc.recordsStore, monitoring: tc.monitoring.url, storage: tc.store.url, tokens: cloudsqlTestTokens}
	if tc.shipped {
		deps.prepareRecall = nil
	}
	return campaignCommand(ctx, args, deps)
}

func (tc *testCampaign) recordsStore(namespace, campaign string) campaignRecordsStore {
	if namespace != "example-namespace" || campaign == "" || (tc.records.made && campaign != tc.records.owner.Campaign) {
		tc.t.Errorf("the campaign opened the records of %q in %q, not its own", campaign, namespace)
	}
	return tc.records
}

const (
	testTransactionsMetric = "cloudsql.googleapis.com/database/postgresql/transaction_count"
	testStatementsMetric   = "cloudsql.googleapis.com/database/postgresql/statements_executed_count"
	testTuplesMetric       = "cloudsql.googleapis.com/database/postgresql/tuples_processed_count"
)

type fakeCampaignMonitoring struct {
	url      string
	mu       sync.Mutex
	series   map[string]map[string][]cloudsqlPoint
	tuples   map[string]map[string][]cloudsqlPoint
	fails    map[string]int
	requests []string
}

func (m *fakeCampaignMonitoring) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, metric := r.URL.Query(), cloudsqlMetricOf(r)
	m.requests = append(m.requests, metric)
	switch {
	case r.URL.Path != "/v3/projects/example-project/timeSeries" || !strings.Contains(q.Get("filter"), `resource.labels.database_id="example-project:example-production"`):
		http.Error(w, "no such instance: "+r.URL.String(), http.StatusNotFound)
		return
	case q.Get("interval.startTime") != "2026-12-20T05:00:00Z" || q.Get("interval.endTime") != "2026-12-20T06:00:00Z":
		http.Error(w, "a window other than the hour to the snapshot: "+r.URL.String(), http.StatusBadRequest)
		return
	case m.fails[metric] > 0:
		m.fails[metric]--
		http.Error(w, "backend error", http.StatusInternalServerError)
		return
	}
	byDatabase := m.series[metric]
	if metric == testTuplesMetric {
		byDatabase = map[string][]cloudsqlPoint{}
		for name := range m.tuples {
			byDatabase[name] = nil
		}
	}
	names := slices.Sorted(maps.Keys(byDatabase))
	page, next := names, ""
	switch {
	case q.Get("pageToken") == "page-2":
		page = names[1:]
	case len(names) > 1:
		page, next = names[:1], "page-2"
	}
	var answer string
	if metric == testTuplesMetric {
		answer = testTuplesAnswer(page, m.tuples)
	} else {
		series := map[string][]cloudsqlPoint{}
		for _, name := range page {
			series[name] = byDatabase[name]
		}
		answer = cloudsqlLabeledAnswer(metric, "database", series)
	}
	if next != "" {
		answer = strings.TrimSuffix(answer, "}") + `,"nextPageToken":"` + next + `"}`
	}
	_, _ = io.WriteString(w, answer)
}

func testTuplesAnswer(databases []string, tuples map[string]map[string][]cloudsqlPoint) string {
	var series []string
	for _, db := range databases {
		for _, op := range slices.Sorted(maps.Keys(tuples[db])) {
			var points []string
			for _, p := range tuples[db][op] {
				points = append(points, fmt.Sprintf(`{"interval":{"startTime":%q,"endTime":%q},"value":{"int64Value":"%g"}}`,
					p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), p.Value))
			}
			series = append(series, fmt.Sprintf(`{"metric":{"type":%q,"labels":{"database":%q,"operation_type":%q}},"resource":{"type":"cloudsql_database","labels":{"database_id":%q}},"metricKind":"DELTA","valueType":"INT64","points":[%s]}`,
				testTuplesMetric, db, op, cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance), strings.Join(points, ",")))
		}
	}
	return `{"timeSeries":[` + strings.Join(series, ",") + `],"unit":"1"}`
}

func (m *fakeCampaignMonitoring) requested() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func testHourPoints(values ...float64) []cloudsqlPoint {
	points := make([]cloudsqlPoint, len(values))
	for i, v := range values {
		points[i] = cloudsqlPoint{At: testCampaignSnapshot.Add(-time.Hour + time.Duration(i+1)*time.Minute), Value: v}
	}
	return points
}

var (
	testCatalogNewer = testCampaignSnapshot.Add(-30 * time.Minute)
	testCatalogOlder = testCatalogNewer.Add(-time.Hour)
)

const (
	testCatalogColumn     = "enrollment_hidden_column"
	testCatalogIndex      = "CREATE INDEX requests_hidden_idx ON public.requests USING btree (enrollment_hidden_column)"
	testCatalogConstraint = "CHECK ((state = ANY (ARRAY['hidden_literal'::text])))"
)

func testCatalogSnapshotAt(at time.Time, inserts int64) catalogSnapshot {
	requests := catalogTestRelation("public", "requests", 16384, inserts, 0, 0)
	requests.Columns = []catalogSnapshotColumn{{Name: testCatalogColumn, Type: "text", NotNull: true}}
	broker := catalogTestRead("broker", requests)
	broker.Indexes = []catalogSnapshotIndex{catalogTestIndex("public", "requests_hidden_idx", "requests", 8192, testCatalogIndex)}
	broker.Constraints = []catalogSnapshotConstraint{catalogTestConstraint("public", "requests_state_check", "requests", testCatalogConstraint)}
	return catalogTestSnapshot(at, catalogTestRead("dispatch"), broker, catalogTestRead("legion_infra"), catalogTestRead("legion_sandbox"),
		catalogTestUnreadable("ledger", "no_connect"), catalogTestRead("postgres"))
}

func testCatalogPair() []catalogSnapshot {
	return []catalogSnapshot{testCatalogSnapshotAt(testCatalogNewer, 40), testCatalogSnapshotAt(testCatalogOlder, 10)}
}

func testCatalogPairRefs(t *testing.T, dir string) (older, newer *neighbourSnapshotRef) {
	t.Helper()
	pair, err := chooseCatalogPair(dir, testCampaignSnapshot.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return neighbourSnapshotRefOf(pair.older), neighbourSnapshotRefOf(pair.newer)
}

func testNeighbourProfile(older, newer *neighbourSnapshotRef) neighbourProfile {
	var idle neighbourMinutes
	for m := range idle {
		idle[m] = 12
	}
	sizes, rule := neighbourSizeMeasured, neighbourSizesRule
	if newer == nil {
		sizes, rule = neighbourSizeSeed, neighbourSeedSizesRule
	}
	return neighbourProfile{Hour: time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC), Multiple: 10, Instance: neighbourInstance{DispatchDatabase: "dispatch"},
		Sizes: neighbourSizesSource{Older: older, Newer: newer, Rule: rule},
		Databases: []neighbourDatabase{
			{Name: "broker", Group: neighbourGroupBroker, Schema: neighbourSchemaBroker, Source: neighbourSourceOwn, Load: true, ReplayedSeries: true, SizeSource: sizes,
				Relations: []neighbourRelation{{Name: "requests", Kind: "table", Bytes: 16384}, {Name: "requests_hidden_idx", Kind: "index", Bytes: 8192}},
				Writes:    &neighbourWrites{Operations: []neighbourWriteOp{{Operation: "INSERT", Tables: []neighbourTableShare{{Table: "requests", Tuples: 30, Share: 1}}}}}},
			{Name: "legion_infra", Group: neighbourGroupDaemons, Schema: neighbourSchemaDaemon, Source: neighbourSourceOwn, Load: true, ReplayedSeries: true, SizeSource: sizes},
			{Name: "legion_sandbox", Group: neighbourGroupDaemons, Schema: neighbourSchemaDaemon, Source: neighbourSourceIdle, SizeSource: sizes,
				SourceWhy: "no series in the replayed hour, so it carries its data and no load", IdleSeries: &neighbourIdleSeries{}},
			{Name: "ledger", Group: neighbourGroupDaemons, Schema: neighbourSchemaCatalog, Source: neighbourSourceIdle, ReplayedSeries: true, SizeSource: neighbourSizeEmpty,
				SourceWhy: "idle: no tuple written and 720 statements, at most 1.1 times postgres's 733", IdleSeries: &neighbourIdleSeries{Statements: idle}},
		}}
}

func writeTestNeighbourProfile(t *testing.T, path string, p neighbourProfile) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

type fakeCatalogStore struct {
	url       string
	mu        sync.Mutex
	objects   map[string][]byte
	downloads []string
	bearers   []string
}

func (s *fakeCatalogStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bearers = append(s.bearers, r.Header.Get("Authorization"))
	const objects = "/storage/v1/b/example-bucket/o"
	q := r.URL.Query()
	switch {
	case r.URL.Path == objects:
		var names []string
		for _, name := range slices.Sorted(maps.Keys(s.objects)) {
			if strings.HasPrefix(name, q.Get("prefix")) {
				names = append(names, name)
			}
		}
		page, next := names, ""
		switch {
		case q.Get("pageToken") == "page-2":
			page = names[2:]
		case len(names) > 2:
			page, next = names[:2], "page-2"
		}
		items := []map[string]string{}
		for _, name := range page {
			items = append(items, map[string]string{"name": name})
		}
		answer := map[string]any{"kind": "storage#objects", "items": items}
		if next != "" {
			answer["nextPageToken"] = next
		}
		_ = json.NewEncoder(w).Encode(answer)
	case strings.HasPrefix(r.URL.Path, objects+"/") && q.Get("alt") == "media":
		name := strings.TrimPrefix(r.URL.Path, objects+"/")
		if strings.Contains(name, "/") && !strings.Contains(r.URL.EscapedPath(), "%2F") {
			http.Error(w, "an object name's slashes are escaped in its path", http.StatusBadRequest)
			return
		}
		b, ok := s.objects[name]
		if !ok {
			http.Error(w, "no such object: "+name, http.StatusNotFound)
			return
		}
		s.downloads = append(s.downloads, name)
		_, _ = w.Write(b)
	default:
		http.Error(w, "no such route: "+r.URL.String(), http.StatusNotFound)
	}
}

func (s *fakeCatalogStore) put(t *testing.T, prefix string, snapshots ...catalogSnapshot) {
	t.Helper()
	dir := writeCatalogTestSnapshots(t, "", snapshots...)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		s.objects[prefix+"snapshots/"+e.Name()] = b
	}
}

func (s *fakeCatalogStore) sha256(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256(s.objects[name])
	return hex.EncodeToString(sum[:])
}

func (s *fakeCatalogStore) downloaded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.downloads)
}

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
	tc := &testCampaign{t: t, state: filepath.Join(root, "state"), clock: &fakeCampaignClock{at: at}, records: &fakeCampaignRecords{}}
	tc.public = func() []string { return append([]string{"LATER"}, testCopyProjects...) }
	for _, name := range []string{"cluster.sh", "loadgen"} {
		file(name, []byte("#!/bin/sh\n"))
	}
	if err := os.Mkdir(filepath.Join(root, "repository"), 0o755); err != nil {
		t.Fatal(err)
	}
	tc.cluster = &fakeCampaignCluster{t: t, state: tc.state, clock: tc.clock, polls: 2, outcomes: outcomes, attempts: map[string]int{},
		jobs: map[string]*fakeCampaignJob{}, runs: map[string]string{}, disks: map[string]string{}, atOnce: map[string]int{}, yields: map[string]string{},
		steps: map[string]string{}, resumes: map[string]time.Time{}, storage: 100 << 40, fixRooms: map[string]string{}, records: tc.records}
	tc.tools = &fakeCampaignTools{cluster: tc.cluster, context: testKubeContext, help: "usage: loadgen stub-embed\n\n  -query-delays string\n    \tproduction's query-embedding times\n",
		depths: map[string]int64{testFullServerCommit: 3000}, judged: map[string]time.Time{}, migrations: map[string]string{
			campaignMigrations + "/20261222000000_related_checks_legs.up.sql": "ALTER TABLE related_checks ADD COLUMN cross_project_ms integer, " +
				"ADD COLUMN cross_project_dropped boolean NOT NULL DEFAULT false, ADD COLUMN cross_project_drop_reason text;\n"}}
	tc.monitoring = &fakeCampaignMonitoring{fails: map[string]int{}, series: map[string]map[string][]cloudsqlPoint{},
		tuples: map[string]map[string][]cloudsqlPoint{"dispatch": {"insert": testHourPoints(50)}}}
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric] = map[string][]cloudsqlPoint{"dispatch": testHourPoints(120, 80), "legion_infra": testHourPoints(0, 3), "legion_sandbox": testHourPoints(0, 0),
			"postgres": testHourPoints(30, 30)}
	}
	srv := httptest.NewServer(tc.monitoring)
	t.Cleanup(srv.Close)
	tc.monitoring.url = srv.URL
	tc.store = &fakeCatalogStore{objects: map[string][]byte{}}
	storeSrv := httptest.NewServer(tc.store)
	t.Cleanup(storeSrv.Close)
	tc.store.url = storeSrv.URL
	pairDir := writeCatalogTestSnapshots(t, "", testCatalogPair()...)
	older, newer := testCatalogPairRefs(t, pairDir)
	command, recallInputs := testRecallVersion(t, "")
	tc.start = []string{"-state", tc.state, "-table", writeShapeTable(t, root, testShapeTable()),
		"-dump-bucket", "example-dumps", "-dump-prefix", "dumps/2026-12-20T06:00:00Z/", "-dump-snapshot", testCampaignSnapshot.Format(time.RFC3339),
		"-project", "example-project", "-prod-instance", "example-production", "-prod-address", "10.0.0.9",
		"-instance-prefix", "example-scratch-", "-tool-configmap", "example-tool", "-tool-key", "tool.py", "-namespace", "example-namespace", "-context", testKubeContext,
		"-cluster-sh", filepath.Join(root, "cluster.sh"), "-image", "example.invalid/loadtest" + testDigest,
		"-dispatch-image", "example.invalid/envoy-head" + testDigest, "-base-commit", testBaseCommit,
		"-up-args", file("up-args.json", []string{"--listener-image", "example.invalid/listener" + testDigest, "--runner-compute-class", "example-class"}),
		"-replay-args", file("replay-args.json", []string{"--mix", file("mix.json", testAgentsLoad(10)), "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak",
			"--headroom-mix", "1.2=" + file("mix-1.2.json", testAgentsLoad(12)), "--headroom-mix", "1.5=" + file("mix-1.5.json", testAgentsLoad(15))}),
		"-prepare-args", file("prepare-args.json", []string{"--private-projects", "none"}), "-title-check-accept", testTitleColumns,
		"-public-projects", file("public-projects.json", publicProjects{ReadAt: at, Keys: tc.public()}),
		"-aprime-sql", file("aprime.sql", []byte("select 1;\n")), "-neighbour-profile", writeTestNeighbourProfile(t, filepath.Join(root, "profile.json"), testNeighbourProfile(older, newer)),
		"-neighbour-tier", file("neighbour-cpu.json", map[string]any{"tier": map[string]any{"name": "db-custom-8-32768"}}),
		"-neighbour-releases", file("neighbour-releases.json", []any{}),
		"-copy-tier", "db-custom-96-638976", "-hyperdisk-copy-tier", "db-custom-N4-80-655360",
		"-prepare-stop-first", "483", "-first-runs-by", "2027-01-14T07:00:00Z",
		"-prepare-hours", testPrepareHours,
		"-copy-time", "2h", "-clone", "10m", "-warmup", "30m", "-window", "1h", "-scope-bytes", "3.6e12", "-cold-read-rate", "2e9",
		"-prewarm-duration", "20m", "-prewarm-at", "35m", "-harness-loadgen", filepath.Join(root, "loadgen"),
		"-degraded-mark-evidence", file("request-lines.log", []byte(evidence)), "-rules-seed-dsn-file", file("seed.dsn", []byte("postgres://example.invalid/seed\n")),
		"-named-changes", file("named-changes.json", []any{}), "-session-spread", file("session-spread.json", testSessionSpread(testSchedule(46).Hour)), "-sessions-floor", "12000", "-busiest-session-limit", "0.022", "-version-pass", "off", "-server-commit", testFullServerCommit, "-repo", filepath.Join(root, "repository"),
		"-neighbour-schema-args", file("neighbour-schema-args.json", []string{"-schema-at", testFullServerCommit}),
		"-recall-launcher", "-recall-goarch", "amd64", "-recall-build-lock", filepath.Join(root, "build.lock"),
		"-recall-root-issue", "EXAMPLE-1", "-issue", "EXAMPLE-2", "-log-view", testLogView,
		"-recall-source", "dispatch://example/artifact/meaning-recall-check-sh@v1", "-recall-commit", testRecallCommit, "-recall-time", "20m",
		"-neighbour-prefix", "example_neighbour_", "-mark-sql", file("mark-0a.sql", []byte("select 'mark';\n")), "-mark-source", "dispatch://example/artifact/mark@v1",
		"-guard-sql", file("guard-g1.sql", []byte("select 'guard';\n")), "-guard-source", "dispatch://example/artifact/guard@v1",
		"-sql-proxy-image", "registry.example.com/cloud-sql-proxy:" + testSQLProxyVersion + "-alpine" + testDigest, "-sql-proxy-service-account", "example-proxy",
		"-sql-proxy-admin-address", "192.0.2.8", "-sql-proxy-version", testSQLProxyVersion,
		"-poll", "10m", "-hub-growth", file("hub-growth.json", testHubStreams(testHubGrowth)), "-after-hour-collection", "5m", "-after-hour-restart", "3m",
		"-rehearsal-report", testRehearsalReport(t, root), "-dry-run-shared", filepath.Join(root, "dry-run-shared.json"),
		"-dry-run-steps", file("dry-run-prepare.json", map[string]any{"steps": testDryRunSteps}),
		"-schedule", file(testScheduleName, testSchedule(46)), "-schedule-full-count", testScheduleFullCount,
		"-catalog-snapshots", pairDir}
	testDegradedCauses(t, root, map[string]int64{searchClassBusy: 5, searchClassEmbedderUnavailable: 2})
	tc.start = append(tc.start, "-recall-command", command)
	for _, input := range recallInputs {
		tc.start = append(tc.start, "-recall-input", input)
	}
	for _, name := range testCheckNames {
		tc.start = append(tc.start, "-depth-constant", name+"=api."+name)
	}
	content, files, err := preparedRecallFiles(command, recallInputs)
	if err != nil {
		t.Fatal(err)
	}
	tc.start = append(tc.start, "-recall-dry-run", testDryRunProof(t, root, &campaignRecallVersion{Files: files, ContentVersion: content, Time: campaignDuration(20 * time.Minute)}))
	return tc
}

func testDryRunProof(t *testing.T, dir string, v *campaignRecallVersion) string {
	t.Helper()
	b, err := json.Marshal(campaignCheckProof{Version: v.Files, ContentVersion: v.ContentVersion, Inputs: recallVersionInputs(v), RecallTime: v.Time, Record: "recall-record.json"})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, campaignDryRunCheckFile), b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, campaignDryRunCheckFile)
}

func testSeedStart(t *testing.T, tc *testCampaign) (string, []string) {
	t.Helper()
	seed := writeRestoreTestSeedParts(t, []byte("a seed's dump"))
	start := dropFlags(testDryRunStart(tc.start), "-dump-bucket", "-dump-prefix", "-dump-snapshot", "-public-projects")
	start = withCampaignArgs(t, start, "-up-args", "--github-fake", "sample", "--github-fake-image", "example.invalid/github-fake"+testDigest,
		"--github-fake-graphql-costs", testGraphQLCosts(t))
	start = withCampaignArgs(t, start, "-replay-args", "--merges-per-day", "1450")
	return seed.manifest, append(start, "-seed-manifest", seed.manifest, "-seed-issue", restoreTestSeedIssue)
}

func testSeedCopyJobs(st *campaignState) []string {
	var out []string
	for _, j := range st.Jobs {
		if j.Role == campaignRolePrepare {
			out = append(out, j.Name)
		}
	}
	slices.Sort(out)
	return out
}

func testNoCheckStart(start []string) []string {
	start = slices.DeleteFunc(slices.Clone(start), func(a string) bool { return a == "-recall-launcher" })
	return dropFlags(start, "-recall-command", "-recall-input", "-recall-source", "-recall-commit", "-recall-goarch", "-recall-build-lock",
		"-recall-root-issue", "-recall-time", "-depth-constant", "-recall-dry-run")
}

func testNoCheckRehearsal(tc *testCampaign, why string) []string {
	return append(dropFlags(testNoCheckStart(testDryRunStart(tc.start)), "-schedule", "-schedule-full-count", "-neighbour-releases"),
		"-rehearsal", why, "-floors", "none", "-no-recall-check")
}

const testRehearsalRun = "c0a03-d1-w1-r2"

// testRehearsalReport writes the report of the rehearsal as the commit that ran it writes one.
func testRehearsalReport(t *testing.T, dir string) string {
	t.Helper()
	file := filepath.Join(dir, "rehearsal-shapes.json")
	if err := os.WriteFile(file, []byte(`{"rehearsal": "one small run of every step", "recall_check": "recall check: not run in this rehearsal", "rule": "a dry run's",
 "shapes": [{"name": "ep-8-cache", "case": "alone", "tier": "db-perf-optimized-N-8", "layout": "A", "runs": [{"dir": "/campaign/runs/`+testRehearsalRun+`",
  "run": {"copy": "example-scratch-copy", "wave": 1, "kind": "first", "layout": "A", "server_commit": "`+testRecallCommit+`", "harness_commit": "`+testBaseCommit+`"},
  "late": false, "counted": true, "void": false, "passes": false, "lines": [{"id": "db.cpu.p95_1m", "state": "fail"}],
  "planned_records": ["shape.json", "after-hour.json"], "planned_records_lacking": ["after-hour.json"]}]}],
 "cases": [], "named": null, "recall_missed": null, "recalls": [], "copies_stopped": [], "copies_held_check": [], "recall_not_gating": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func testShapesNamed(t *testing.T, names ...string) []string {
	t.Helper()
	table := testShapeTable()
	table["shapes"] = slices.DeleteFunc(table["shapes"].([]any), func(s any) bool { return !slices.Contains(names, s.(map[string]any)["name"].(string)) })
	ladders := map[string]any{}
	for _, s := range table["shapes"].([]any) {
		ladders[s.(map[string]any)["case"].(string)] = []any{}
	}
	table["ladders"] = ladders
	delete(table, "ladder_disk_limits")
	return []string{"-table", writeShapeTable(t, t.TempDir(), table), "-first-wave-waits", names[0]}
}

func testDryRunStart(start []string) []string {
	return append(dropFlags(start, "-hub-growth", "-prepare-stop-first", "-prepare-hours", "-first-runs-by", "-recall-dry-run", "-dry-run-steps", "-dry-run-shared",
		"-sql-proxy-image", "-sql-proxy-service-account", "-sql-proxy-admin-address", "-sql-proxy-version"), "-dry-run")
}

const testPrepareHours = "before-sets=0.4/0.5,sets=0.6/0.8/1,after-sets=0.4/0.5/0.6,fill=0.4/0.5/0.6,indexes=0.5/0.8/1,after-indexes=0.4/0.6/0.8,clone=0.5/1,runs=1/2"

const testScheduleFullCount = "dispatch://example/comment/full-count"

var testDryRunSteps = []campaignStep{{Step: "restore", StartedAt: "2026-12-18T06:10:00Z", EndedAt: "2026-12-18T07:40:00Z"},
	{Step: "multiply", StartedAt: "2026-12-18T07:40:00Z", EndedAt: "2026-12-18T08:05:00Z"}}

const (
	testDegradedRoute   = "GET /api/v1/search"
	testDegradedAnswers = 1000
)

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
	runDir, half := filepath.Join(dir, "dry-run-shared"), filepath.Join(dir, "dry-run-shared.json")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []measure{}
	for _, id := range []string{measureDBCPUP95, measureDBCPUMax, "family.search.read.p95", "family.search.read.p99", "family.search.read.5xx_rate",
		"route." + testDegradedRoute + ".p95", "route." + testDegradedRoute + ".p99", "route." + testDegradedRoute + ".5xx_rate",
		measureVoidDiskWriteLimit, measureVoidSearchColdGraph, measureVoidGraphNotWalkable, measureVoidVectors,
		"void.embed.query.p50", "void.embed.query.p95", "void.embed.query.p99", "void.dispatch.server.cpu_p95", measureVoidServerMetrics, fmt.Sprintf(measureVoidRequestLinesFormat, testDegradedRoute)} {
		m := measure{ID: id, State: measurePass, Gated: !strings.HasPrefix(id, "void."), Value: new(0.0)}
		if strings.HasSuffix(id, ".p99") && strings.HasPrefix(id, "route.") {
			m.Basis = &measureBasis{Total: testDegradedAnswers, AtOrBelow: testDegradedAnswers}
		}
		lines = append(lines, m)
	}
	for _, class := range searchClasses {
		lines = append(lines, measure{ID: "route." + testDegradedRoute + ".degraded." + class, State: measurePass, Value: new(float64(counts[class]))})
	}
	for _, cause := range sortedKeys(counts) {
		if !slices.Contains(searchClasses, cause) {
			lines = append(lines, measure{ID: "route." + testDegradedRoute + ".degraded." + cause, State: measurePass, Value: new(float64(counts[cause]))})
		}
	}
	if err := writeIndentedJSON(filepath.Join(runDir, reportFile), report{Measures: lines}); err != nil {
		t.Fatal(err)
	}
	sum := shapesSummary{Shapes: []shapeResult{{Name: "seed-shared", Case: shapeShared, Runs: []shapeRun{{Dir: runDir, Counted: true, Record: shapeRunRecord{Kind: shapeKindFirst}, Planned: []string{shapeRecordFile}}}}}}
	if err := writeIndentedJSON(half, sum); err != nil {
		t.Fatal(err)
	}
	testDryRunFinalListing(t, half)
	return path
}

func testDryRunFinalListing(t *testing.T, shapes string) {
	t.Helper()
	if err := writeIndentedJSON(filepath.Join(filepath.Dir(shapes), "instances-after.json"), map[string]any{
		"listed_at": "2026-12-21T12:00:00Z", "last_instance_step_at": "2026-12-21T11:00:00Z",
		"completed": true, "campaign_instances": []any{}, "names": []string{}, "instances": []any{}}); err != nil {
		t.Fatal(err)
	}
}

func testSearchRouteLines(route string, answers int64, degraded map[string]float64) []measure {
	p99 := gatedLine("route."+route+".p99", measurePass)
	p99.Basis = &measureBasis{AtOrBelow: answers, Total: answers}
	out := []measure{p99}
	for _, cause := range slices.Sorted(maps.Keys(degraded)) {
		out = append(out, testMeasure("route."+route+".degraded."+cause, degraded[cause]))
	}
	return out
}

const testFullServerCommit = "0123456789abcdef0123456789abcdef01234567"

const testRecallCommit = "7302730273027302730273027302730273027302"

const testCampaignBound = time.Minute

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

func wave1Shapes(tc *testCampaign, st *campaignState) []string {
	var out []string
	for _, name := range tc.cluster.creates {
		if j := jobOfName(st, name); j.Role == campaignRoleShape && j.Dump == 1 && j.Wave == 1 {
			out = append(out, j.Shape)
		}
	}
	return out
}

func jobOfName(st *campaignState, name string) *campaignJob {
	if i := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name }); i >= 0 {
		return st.Jobs[i]
	}
	return &campaignJob{}
}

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
	return &campaign{table: read, st: &campaignState{Config: campaignConfig{VersionPass: "off", Warmup: campaignDuration(30 * time.Minute), Window: campaignDuration(time.Hour),
		Headroom: []string{"1.2", "1.5"}, HeadroomDuration: campaignDuration(15 * time.Minute), PrewarmDuration: campaignDuration(20 * time.Minute),
		ScopeBytes: campaignPerShape{All: 3.6e12}, ColdReadRate: campaignPerShape{All: 2e9},
		PrewarmSessionMiBps: campaignSessionMiBps, PrewarmProbeMs: campaignProbeMs, Hub: &hub}}}
}

func checkArgs(args []string, flag string) []string {
	var out []string
	for k := range len(args) - 1 {
		if args[k] == flag {
			out = append(out, args[k+1])
		}
	}
	return out
}

func parseTestDuration(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d
}

func copyOfState(st *campaignState, n int, key string) *campaignCopy {
	d := st.Dumps[n-1]
	return d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Key == key })]
}

func testRecallVersion(t *testing.T, mark string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range testPreparedRecallFiles(mark) {
		writeRecallRetention(t, filepath.Join(dir, strings.TrimPrefix(name, "source/")), data, 0o600)
	}
	return filepath.Join(dir, "meaning-recall-check.sh"), []string{filepath.Join(dir, "meaning-recall-check.md"),
		filepath.Join(dir, "api__meaning_recall_check_test.go"), filepath.Join(dir, "meaning_recall_contract_test.go.txt")}
}

func testRecallRecord(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	rec, _, err := readStepFile[map[string]json.RawMessage](path, "recall check", "a recall record", false)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func testRecallOnlyProof(t *testing.T, v *campaignRecallVersion, failure, inputFault string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, err := json.Marshal(campaignCheckProof{Version: v.Files, ContentVersion: v.ContentVersion, Inputs: recallVersionInputs(v), RecallTime: v.Time, RecallOnly: true, Failure: failure, InputFault: inputFault})
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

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

func testInputTaken(err error) bool {
	var exit exitStatusError
	return err == nil || errors.As(err, &exit)
}

func testShapeStoppedLate(t *testing.T, j *campaignJob) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(j.Dir, shapeRecordFile))
	return err == nil && strings.Contains(string(b), `"own_steps"`)
}

func testStoppedOnAMiss(err error, st *campaignState) bool {
	var exit exitStatusError
	last := st.Dumps[len(st.Dumps)-1]
	return errors.As(err, &exit) && exit.status == campaignExitStopped && st.Outcome != nil && st.Outcome.Named == "" && last.Done == "" &&
		strings.Contains(st.Outcome.Stopped, "missed its floor on server commit "+last.ServerCommit)
}

const testTitleColumns = "comments.body,artifact_versions.markdown"

func testNextDump(tc *testCampaign, head string) []string {
	snapshot := tc.clock.now().Truncate(time.Second)
	args := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + stampUTC(snapshot) + "/", "-dump-snapshot", stampUTC(snapshot), "-title-check-accept", testTitleColumns}
	if head != "" {
		args = append(args, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
	}
	return args
}

const testAfterHourLost = "no restarted Dispatch pod was ready within the start's own bound, 900 s from the scale-up"

func fakeAfterHourFiles(outcome string, created time.Time) map[string]any {
	ready := created.Add(2 * time.Hour)
	at := func(d time.Duration) *time.Time { return new(ready.Add(d)) }
	n := func(v int64) *int64 { return &v }
	rec := afterHourRecord{BoundS: 1200, Before: afterHourCounts{At: ready.Add(-3 * time.Minute), SearchItemsQueue: n(50), SearchTermQueue: n(4)},
		AtReady: &afterHourCounts{At: ready, SearchItemsQueue: n(48), SearchTermQueue: n(4)}, WriteAtBoot: new(false),
		FirstPod: "dispatch-7c4f-x1", FirstStartedAt: at(-40 * time.Second), FirstReadyAt: &ready, BoundEnd: at(20 * time.Minute),
		SearchItemsQueue: &afterHourQueue{Count: n(0), At: at(4 * time.Minute)}, SearchTermQueue: &afterHourQueue{Count: n(3), At: at(11 * time.Minute)},
		Pass:         &afterHourPass{Pod: "dispatch-7c4f-x1", Time: ready.Add(10 * time.Minute), Duration: "1m0s", Start: ready.Add(9 * time.Minute), WaitedS: 580},
		PassesBefore: []afterHourPass{}, ReadsEndedAt: at(11 * time.Minute),
		Times: afterHourTimes{ScaleDownS: new(60.0), CollectionS: new(300.0), RestartS: new(150.0), DrainS: new(240.0), PassS: new(60.0), PassWaitS: new(580.0)}}
	switch outcome {
	case "after-hour-mark":
		rec.SearchItemsQueue = &afterHourQueue{Count: n(12), At: rec.BoundEnd, Mark: afterHourMarkNotDrained}
		rec.Times.DrainS = nil
	case "after-hour-lost":
		rec = afterHourRecord{BoundS: 1200, Lost: testAfterHourLost, Before: rec.Before, PassesBefore: []afterHourPass{}}
	}
	kept := keptLinesRecord{File: keptLinesGzFile, Lines: 2400, Bytes: 360000, CompressedBytes: 41000, ByMessage: map[string]int{keywordTookMessage: 1100},
		Pods: []keptCoverage{{Period: "hour", Pod: "dispatch-5d9c", Covers: true, Gaps: []keptGap{}, Planned: []keptPlanned{}},
			{Period: "after_hour", Pod: "dispatch-7c4f-x1", Gaps: []keptGap{{From: ready, To: ready.Add(20 * time.Minute), Why: "the pod's container restarted 1 times"}},
				Planned: []keptPlanned{{At: ready.Add(-40 * time.Second), What: keptPlannedRestart}}}},
		TakenAfterRestart: []keptTaken{{Pod: "dispatch-7c4f-x1", Kind: "comment", ID: "c-7", CommittedAt: "2026-12-20T09:59:59Z", TakenAt: ready.Add(time.Minute)}},
		ByPeriod:          map[string]int{"hour": 2400}}
	if strings.HasPrefix(outcome, "swap-") {
		kept.ByPeriod[keptSwapPeriod] = 42
		kept.Pods = append(kept.Pods, keptCoverage{Period: keptSwapPeriod, Pod: "dispatch-7c4f-x2", Covers: true, Gaps: []keptGap{},
			Planned: []keptPlanned{{At: ready.Add(5 * time.Hour), What: keptPlannedKill}}})
	}
	count := pgQueueCountThrough{pgQueueCount: pgQueueCount{Table: queueCountTable, IntervalS: 1,
		Seconds: []queueCountSecond{{At: created, Count: 3}, {At: created.Add(time.Second), Count: 9}, {At: ready, Count: 48}},
		Missed:  []time.Time{created.Add(2 * time.Second)}}, WindowEnd: created.Add(time.Hour), EndedAt: ready.Add(11 * time.Minute)}
	return map[string]any{afterHourFile: rec, keptLinesFile: kept, queueCountFile: count}
}

const (
	testSwapStartLine  = `time=2026-12-20T12:10:00Z level=INFO msg="dispatch: building a search index" index=search_items_search_next leftover=false`
	testSwapFailedLine = `time=2026-12-20T13:05:00Z level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later" error="build the search index search_items_search_next: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built=[]`
	testSwapBuiltLine  = `time=2026-12-20T13:20:00Z level=INFO msg="dispatch: built the search indexes in the background; a search of the present now reads them" built=1 took=1h10m0s`
)

func fakeSwapRecord(j *fakeCampaignJob) swapIndexRecord {
	mode := argAfter(j.args, "--swap-index")
	if j.swapAnswer != swapGo {
		return swapIndexRecord{Mode: mode, NotRun: strings.TrimPrefix(j.swapAnswer, "skip: ")}
	}
	up := time.Date(2026, 12, 20, 11, 20, 0, 0, time.UTC)
	back := up.Add(20 * time.Minute)
	at := func(d time.Duration) *time.Time { return new(back.Add(d)) }
	rec := swapIndexRecord{Mode: mode, ScaleUpAt: &up, IndexBack: &swapIndexBack{StartedAt: back, EndedAt: at(19*time.Minute + 40*time.Second),
		PsqlTimes: []string{"Time: 1180123.456 ms (19:40.123)"}, Read: testMainSearchIndex + "|t", OK: true},
		Definition: testMainSearchIndex, Ended: swapEndedFirst, EndedAt: at(20 * time.Minute)}
	if mode == swapModeFirst {
		return rec
	}
	rec.BoundEnd, rec.BuildStart = at(2*time.Hour), &swapLine{At: at(30 * time.Minute), Line: testSwapStartLine}
	switch j.outcome {
	case "swap-failed":
		rec.BuildFailure, rec.Ended, rec.EndedAt, rec.StoppedAt = &swapLine{At: at(85 * time.Minute), Line: testSwapFailedLine}, swapEndedFailed, at(85*time.Minute), at(85*time.Minute)
		rec.Cut, rec.BuildLowerBoundS, rec.Old = true, new(3300.0), true
	default:
		rec.BuildEnd, rec.Ended, rec.EndedAt, rec.StoppedAt = &swapLine{At: at(100 * time.Minute), Line: testSwapBuiltLine}, swapEndedBuilt, at(100*time.Minute), at(100*time.Minute)
		rec.Definition = testHeadSearchIndex
	}
	return rec
}

func testShapeRunsMade(tc *testCampaign) int {
	n := 0
	for _, j := range tc.cluster.jobs {
		if j.role == campaignRoleShape {
			n++
		}
	}
	return n
}

func testCampaignResult(t *testing.T, tc *testCampaign) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testLoadedDatabases(tc *testCampaign) {
	tc.monitoring.tuples["legion_sandbox"] = map[string][]cloudsqlPoint{"insert": testHourPoints(0, 30)}
	tc.monitoring.tuples["legion_infra"] = map[string][]cloudsqlPoint{"update": testHourPoints(5)}
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric]["legion_new"] = testHourPoints(40, 30)
	}
}

func testClonesOf(tc *testCampaign, instance string) []string {
	var out []string
	for name, j := range tc.cluster.jobs {
		if argAfter(j.args, "--prepared") == instance {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

type hookedCampaignCluster struct {
	*fakeCampaignCluster
	created  func(name string)
	statused func(name string)
	fetched  func(name, dir string)
}

func (h *hookedCampaignCluster) Create(ctx context.Context, name string, args []string, logRun string) error {
	_, had := h.jobs[name]
	err := h.fakeCampaignCluster.Create(ctx, name, args, logRun)
	if _, has := h.jobs[name]; has && !had && h.created != nil {
		h.created(name)
	}
	return err
}

func (h *hookedCampaignCluster) Status(ctx context.Context, name string) (campaignJobStatus, error) {
	s, err := h.fakeCampaignCluster.Status(ctx, name)
	if err == nil && h.statused != nil && h.jobs[name] != nil {
		h.statused(name)
	}
	return s, err
}

func (h *hookedCampaignCluster) Fetch(ctx context.Context, name string, from, to time.Time, dir string) error {
	err := h.fakeCampaignCluster.Fetch(ctx, name, from, to, dir)
	if err == nil && h.fetched != nil {
		h.fetched(name, dir)
	}
	return err
}

func testClaimsUnderWay(f *fakeCampaignCluster) float64 {
	held := f.otherUsed + f.recordsBytes()
	for _, j := range f.jobs {
		if b, _ := j.claim(); !j.ended {
			held += b
		}
	}
	return held
}

const testGiB = 1 << 30

func testTightRoom(tc *testCampaign) {
	tc.cluster.storage, tc.cluster.otherUsed = 2400*testGiB, 300*testGiB
}

func testPlanRun(t *testing.T, plan string, i int) map[string]json.RawMessage {
	t.Helper()
	var p struct {
		Waves []struct {
			Runs []map[string]json.RawMessage `json:"runs"`
		} `json:"waves"`
	}
	b, err := os.ReadFile(plan)
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil || len(p.Waves) == 0 || i >= len(p.Waves[0].Runs) {
		t.Fatalf("the plan %s holds no run %d (%v): %s", plan, i, err, b)
	}
	return p.Waves[0].Runs[i]
}

type neighbourPostTools struct{ *fakeCampaignTools }

func (n neighbourPostTools) Loadgen(ctx context.Context, args []string) (int, error) {
	code, err := n.fakeCampaignTools.Loadgen(ctx, args)
	if err == nil && code == 0 && args[0] == "neighbour-cpu" {
		out := argAfter(args, "-out")
		md := "| Item | Measured | Target |\n| --- | ---: | ---: |\n| CPU, " + filepath.Base(filepath.Dir(out)) + " | 1.02 | 1.00 |\n"
		err = os.WriteFile(strings.TrimSuffix(out, ".json")+".md", []byte(md), 0o644)
	}
	return code, err
}

// testAgentsLoad is a load by agents of one hour of a day on which 2,289 agents were connected.
func testAgentsLoad(multiple int) mixDocument {
	const perHour = 3600
	day := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	class := classifyRoute(http.MethodGet, "/api/v1/issues")
	issues := mixRoute{Method: http.MethodGet, Route: "/api/v1/issues", Family: class.Family, Kind: class.Kind, RequestsPerDay: 24 * perHour, Basis: "counter",
		InHour: &mixClientCounts{Agents: perHour}, CallerKinds: map[string]float64{"session": perHour}, UserAgents: []mixAgent{{Product: "pi-envoy", Requests: perHour}}}
	issues.RequestsPerHour[22] = perHour
	return mixDocument{Schema: mixAgentsSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: day, To: day.Add(24 * time.Hour), Complete: true}, Routes: []mixRoute{issues},
		Agents: &mixAgents{Target: tenfoldRegisteredSessions * multiple, Connected: tenfoldRegisteredSessions, Multiple: float64(multiple), Registered: tenfoldRegisteredSessions, Hour: day.Add(18 * time.Hour),
			Page: mixAgentsPage{Rules: "4", Rates: "7"}, WeekSHA256: "week", HourSHA256: "hour", CaptureSHA256: []string{"capture"}, Closes: &mixCloses{Share: 0.08, Source: mixClosesGiven}}}
}

func withCampaignArgs(t *testing.T, start []string, flag string, extra ...string) []string {
	t.Helper()
	return withCampaignArgsOf(t, start, flag, func(args []string) []string { return append(args, extra...) })
}

// withHeadroom gives the start these headroom factors alone, with the load of each.
func withHeadroom(t *testing.T, start []string, factors string) []string {
	t.Helper()
	return append(withCampaignArgsOf(t, start, "-replay-args", func(args []string) []string {
		kept, mixes := splitHeadroomMixes(args)
		for i := 1; i < len(mixes); i += 2 {
			if factor, _, _ := strings.Cut(mixes[i], "="); slices.Contains(strings.Split(factors, ","), factor) {
				kept = append(kept, headroomMixFlag, mixes[i])
			}
		}
		return kept
	}), "-headroom", factors)
}

func withCampaignArgsOf(t *testing.T, start []string, flag string, of func([]string) []string) []string {
	t.Helper()
	b, err := os.ReadFile(argAfter(start, flag))
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(b, &args); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(of(args)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), strings.TrimPrefix(flag, "-")+".json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return append(dropFlags(start, flag), flag, path)
}

func testGraphQLCosts(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "graphql-costs.json")
	if err := os.WriteFile(path, []byte(`[{"kind":"SYNTHETIC.repository","query_sha256":"`+strings.Repeat("a", 64)+`","cost":2,"source":"SYNTHETIC test fixture, not a GitHub measurement"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testCopyDeletes(tc *testCampaign, cp *campaignCopy) []*fakeCampaignJob {
	var out []*fakeCampaignJob
	for _, j := range tc.stateNow().Jobs {
		if j.Role == campaignRoleDelete && j.Host == cp.Job {
			out = append(out, tc.cluster.jobs[j.Name])
		}
	}
	return out
}

func testDeleteTime(t *testing.T, j *fakeCampaignJob) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, argAfter(j.args, "--delete-after"))
	if err != nil {
		t.Fatal(err)
	}
	return at
}
