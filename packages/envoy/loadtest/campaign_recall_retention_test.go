package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type recallRetentionCluster struct {
	*hookedCampaignCluster
	collector kubeCampaignCluster
	room      *campaignRoom
}

func (k *recallRetentionCluster) CollectRecall(ctx context.Context, claim, dst string) (campaignRecallReceipt, error) {
	return k.collector.collectRecall(ctx, claim, dst)
}

func (k *recallRetentionCluster) Room(ctx context.Context, runs []string) (campaignRoom, error) {
	if k.room != nil {
		return *k.room, nil
	}
	return k.hookedCampaignCluster.Room(ctx, runs)
}

type recallRetentionFixture struct {
	campaign *campaign
	cluster  *recallRetentionCluster
	clock    *fakeCampaignClock
	log      *bytes.Buffer
	root     string
	claim    string
	files    map[string][]byte
	identity recallEvidenceIdentity
	host     *campaignJob
	attempt  *campaignJob
	record   map[string]any
}

const recallRetentionClaim = "c-retain-rc1-evidence"

var recallRetentionNamespaces atomic.Int64

func newRecallRetentionFixture(t *testing.T) *recallRetentionFixture {
	t.Helper()
	root := t.TempDir()
	c := testStoreCampaign(t, testShapeTable())
	c.dir = filepath.Join(root, "state")
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	clock := &fakeCampaignClock{at: testCampaignSnapshot.Add(time.Hour)}
	log := &bytes.Buffer{}
	c.now, c.sleep, c.poll, c.out = clock.now, clock.sleep, time.Second, log
	c.st.Schema, c.st.ID, c.st.StartedAt = campaignSchema, "c-retain", clock.now()
	c.records = testRecordsOf(t, c.dir, c.st.ID)
	c.st.Estimate, c.st.Checks = &campaignEstimate{}, &campaignChecks{}
	at := clock.now()
	c.st.InstanceLoad = &campaignInstanceLoad{ReadAt: &at}
	c.st.Config.RecallLauncher, c.st.Config.RecallEvidenceGiB = true, 1
	c.st.Config.Repo = filepath.Join(root, "repository")
	c.st.Config.Namespace = fmt.Sprintf("example-%d", recallRetentionNamespaces.Add(1))
	c.st.Config.Image = "example.invalid/loadtest@sha256:" + strings.Repeat("0", 64)
	c.st.Config.ServerCommit, c.st.Config.BaseCommit = testFullServerCommit, testBaseCommit
	c.st.Config.InstancePrefix, c.st.Config.ProdAddress = "example-scratch-", "192.0.2.9"
	c.st.Config.Project, c.st.Config.ProdInstance = "example-project", "example-production"
	c.st.Config.PublicProjects = filepath.Join(root, campaignPublicProjectsFile)
	if err := writeIndentedJSON(c.st.Config.PublicProjects, publicProjects{ReadAt: at, Keys: testCopyProjects}); err != nil {
		t.Fatal(err)
	}
	f := &recallRetentionFixture{campaign: c, clock: clock, log: log, root: root, claim: recallRetentionClaim, files: testPreparedRecallFiles("")}
	version := &campaignRecallVersion{Files: map[string]string{}, Commit: testRecallCommit, Time: campaignDuration(time.Minute)}
	var content bytes.Buffer
	for _, name := range campaignPreparedFiles {
		data := f.files["source/"+name]
		version.Files[name] = recallRetentionHash(data)
		content.Write(data)
	}
	version.ContentVersion, version.Hash = recallRetentionHash(content.Bytes()), recallVersionHash(version.Files)
	version.Command = filepath.Join(root, "claims", f.claim, "source", "meaning-recall-check.sh")
	c.st.Config.RecallCommand = version.Command
	c.st.RecallVersions = []*campaignRecallVersion{version}
	executable, identity := testPreparedRecallExecutable(version, testFullServerCommit, testBaseCommit, "/synthetic/stage")
	f.identity = identity
	c.prepareRecall = func(context.Context, string, *campaignRecallVersion) (string, string, error) {
		return "/synthetic/stage", identity.BinarySHA256, nil
	}
	maps.Copy(f.files, executable)
	for name, data := range map[string]string{
		"outcome/stdout":       recallRetentionStdout + "\nV|pass\nE|wall_seconds|1|exit|0|version|" + version.ContentVersion + "\n",
		"outcome/stderr":       recallRetentionStderr + "\n",
		"outcome/exit":         "0\n",
		"outcome/started":      "2026-12-20T07:00:00Z\n",
		"outcome/ended":        "2026-12-20T07:00:01Z\n",
		"outcome/monitor.json": string(recallRetentionSessions(recallRetentionApplication, "terminal", 0)),
	} {
		f.files[name] = []byte(data)
	}
	f.files["output/evidence.jsonl"] = recallRetentionEvidence(t, f.identity, "")
	cp := &campaignCopy{Key: tableCopyPrepared, Role: campaignRolePrepare, Instance: "example-scratch-copy", Ready: &at, FrozenAt: &at, Multiple: 1,
		Recall: &campaignCopyRecall{ServerCommit: testFullServerCommit}}
	c.st.Dumps = []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, ServerCommit: testFullServerCommit, Copies: []*campaignCopy{cp}}}
	writeTestGraphKinds(t, c, 1)
	f.host = &campaignJob{Name: "c-retain-host", Role: campaignRoleShape, Dump: 1, Wave: 1, Shape: "alone-32", Kind: shapeKindFirst,
		State: jobSucceeded, Fetched: true, Resumed: true, CreatedAt: at, Dir: c.path("runs", "c-retain-host"),
		Args:    []string{campaignRoleShape, "--delete-after", stampUTC(at.Add(30 * time.Hour))},
		Planned: &campaignPlannedRun{Shape: "alone-32", Kind: shapeKindFirst, Fleet: "sized", Job: "c-retain-host"}}
	f.attempt = &campaignJob{Name: "c-retain-rc1", Role: campaignRoleRecall, Dump: 1, Copy: cp.Key, Host: f.host.Name,
		State: jobCreating, CreatedAt: at, Dir: c.path("runs", "c-retain-rc1"), Args: []string{campaignRoleRecall,
			"--instance", "example-scratch-host", "--deadline", "300s", "--check-commit", testFullServerCommit, "--command-file", version.Command,
			"--check-stage", "/synthetic/stage",
			"--check-claim", f.claim, "--check-claim-bytes", "3221225472", "--check-evidence-bytes", "1073741824",
			"--check-version", version.ContentVersion, "--check-file-version", version.Hash, "--check-binary-sha", f.identity.BinarySHA256,
			"--check-env", "CB_RECALL_HEAD_SHA=" + testFullServerCommit, "--check-env", "CB_RECALL_MAIN_SHA=" + testBaseCommit}}
	cp.Recall.Attempts = []*campaignRecallAttempt{{Host: f.host.Name, Job: f.attempt.Name, Instance: "example-scratch-host", Claim: f.claim, Version: version.Hash}}
	c.st.Jobs = []*campaignJob{f.host, f.attempt}
	f.record = fakeRecallRecord("pass", f.attempt.Args)
	f.record["post"] = []string{"V|pass", "E|wall_seconds|1|exit|0"}
	f.record["output_tail"] = f.record["post"]
	base := &fakeCampaignCluster{t: t, state: c.dir, clock: clock, polls: 1, outcomes: map[string][]string{}, attempts: map[string]int{},
		jobs: map[string]*fakeCampaignJob{}, runs: map[string]string{}, atOnce: map[string]int{}, storage: 100 << 40}
	hooked := &hookedCampaignCluster{fakeCampaignCluster: base, fetched: func(name, dir string) {
		if name == f.attempt.Name {
			if err := writeIndentedJSON(filepath.Join(dir, campaignRecallFile), f.record); err != nil {
				t.Fatal(err)
			}
		}
	}}
	f.cluster = &recallRetentionCluster{hookedCampaignCluster: hooked, collector: kubeCampaignCluster{cfg: c.st.Config, dir: c.dir}}
	c.kube, c.tools = f.cluster, &fakeCampaignTools{cluster: base}
	return f
}

func (f *recallRetentionFixture) writeClaim(t *testing.T) {
	t.Helper()
	for name, data := range f.files {
		writeRecallRetention(t, filepath.Join(f.root, "claims", f.claim, filepath.FromSlash(name)), data, 0o600)
	}
	if err := f.campaign.save(); err != nil {
		t.Fatal(err)
	}
}

// recallRetentionKubectl is the directory of a fake kubectl on PATH that answers each namespace from the
// root of the fixture served under it, so a test's fixtures run in parallel.
type recallRetentionKubectl string

func (k recallRetentionKubectl) serve(t *testing.T, f *recallRetentionFixture, scenario string) {
	t.Helper()
	writeRecallRetention(t, filepath.Join(f.root, "scenario"), []byte(scenario), 0o600)
	if err := os.Symlink(f.root, filepath.Join(string(k), f.campaign.st.Config.Namespace)); err != nil {
		t.Fatal(err)
	}
}

func installRecallKubectl(t *testing.T) recallRetentionKubectl {
	t.Helper()
	namespaces := t.TempDir()
	script := fmt.Sprintf(`#!/bin/bash
root=%q/$2
[ "$1" = -n ] && [ -L "$root" ] || exit 90
printf '%%s\n' "$*" >>"$root/calls"
shift 2
case "$1" in
  create)
    [ "$2" = -f ] && [ "$3" = - ] || exit 91
    manifest=$(cat)
    [[ "$manifest" == *"claimName: %s"* ]] || exit 92
    printf '%%s\n' "$manifest" >"$root/collector.yaml"
    ;;
  delete)
    [ "$2" = pod ] && [ "$3" = %s-collector ] || exit 93
    ;;
  wait)
    [ "$3" = pod/%s-collector ] || exit 94
    [ "$(cat "$root/scenario")" != collector-failure ] || exit 1
    ;;
  exec)
    pod=$2
    [ "$pod" = %s-collector ] || exit 95
    claim="$root/claims/${pod%%-collector}"
    scenario=$(cat "$root/scenario")
    if [ "${!#}" = recall-stat ]; then
      if [ "$scenario" = full ]; then printf 'space 0\n'; else printf 'space 1073741824\n'; fi
      for file in "$claim"/source/* "$claim"/executable/* "$claim"/outcome/* "$claim"/output/evidence.jsonl; do
        [ -f "$file" ] || continue
        sum=$(sha256sum "$file") || exit 96
        printf 'file %%s %%s %%s\n' "${file#"$claim"/}" "$(wc -c <"$file")" "${sum%%%% *}"
      done
    elif [ "$6" = cat ]; then
      path=${!#}
      path=${path#/work/recall-private/}
      cat "$claim/$path" || exit 97
      if [ "$path" = output/evidence.jsonl ]; then
        [ "$scenario" != stream-interruption ] || exit 1
        [ "$scenario" != hash-mismatch ] || printf 'corrupt'
      fi
    else
      exit 98
    fi
    ;;
  *) exit 99 ;;
esac
`, namespaces, recallRetentionClaim, recallRetentionClaim, recallRetentionClaim, recallRetentionClaim)
	bin := t.TempDir()
	writeRecallRetention(t, filepath.Join(bin, "kubectl"), []byte(script), 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return recallRetentionKubectl(namespaces)
}

func finishRecallRetention(t *testing.T, c *campaign) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	return c.finishJobs(ctx)
}

func assertRecallRetentionPrivate(t *testing.T, f *recallRetentionFixture) {
	t.Helper()
	private := f.campaign.path("recall-private", f.attempt.Name)
	for name, want := range f.files {
		got, err := os.ReadFile(filepath.Join(private, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("private staging did not preserve %s (%v)", name, err)
		}
		retained, err := os.ReadFile(filepath.Join(f.root, "claims", f.claim, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(retained, want) {
			t.Errorf("the retained claim lost %s (%v)", name, err)
		}
	}
	if err := filepath.WalkDir(private, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if entry.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("private staging %s has mode %04o, want %04o", path, info.Mode().Perm(), want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(f.campaign.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == f.campaign.path("recall-private") {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("PRIVATE_CANARY_RETAINED_")) {
			t.Errorf("private bytes reached public campaign file %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(f.root, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.log.String()+string(calls), "PRIVATE_CANARY_RETAINED_") || strings.Contains(string(calls), "job-files") || strings.Contains(string(calls), "delete pvc") {
		t.Error("private collection disclosed bytes, framed them publicly, or deleted the claim")
	}
}

func TestCampaignRecallRequiresCompletePrivateEvidence(t *testing.T) {
	kubectl := installRecallKubectl(t)
	cases := []string{"success", "absent", "truncated", "full", "over-allowance"}
	for _, kind := range []string{"identity", "snapshot", "queries", "counted", "exact", "form"} {
		cases = append(cases, "missing-"+kind)
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			scenario := "success"
			switch name {
			case "absent":
				delete(f.files, "output/evidence.jsonl")
			case "truncated":
				data := f.files["output/evidence.jsonl"]
				f.files["output/evidence.jsonl"] = data[:len(data)-1]
			case "full":
				scenario = "full"
			case "over-allowance":
				at := slices.Index(f.attempt.Args, "--check-evidence-bytes")
				f.attempt.Args[at+1] = strconv.Itoa(len(f.files["output/evidence.jsonl"]) - 1)
			default:
				if kind, ok := strings.CutPrefix(name, "missing-"); ok {
					f.files["output/evidence.jsonl"] = recallRetentionEvidence(t, f.identity, kind)
				}
			}
			f.writeClaim(t)
			kubectl.serve(t, f, scenario)
			if err := finishRecallRetention(t, f.campaign); err != nil {
				t.Fatal(err)
			}
			rc := f.campaign.st.Dumps[0].Copies[0].Recall
			passed := rc.Passed != nil && *rc.Passed
			if passed != (name == "success") {
				t.Errorf("completed recall qualified %t with %s private evidence", passed, name)
			}
			receipt, err := recallEvidenceFromJob(f.attempt.Dir)
			if err != nil {
				t.Fatal(err)
			}
			public, err := os.ReadFile(filepath.Join(f.attempt.Dir, "recall-record.json"))
			if err != nil {
				t.Fatal(err)
			}
			var record struct {
				Outcome  string                `json:"outcome"`
				Evidence campaignRecallReceipt `json:"evidence"`
			}
			if err := json.Unmarshal(public, &record); err != nil {
				t.Fatal(err)
			}
			if (record.Outcome == shapeRecallPass) != (name == "success") || record.Evidence.Claim != f.claim {
				t.Error("the public recall record did not preserve the collection gate and claim receipt")
			}
			switch name {
			case "success":
				if receipt.Claim != f.claim || !receipt.qualifies() || receipt.Rows != 7 || receipt.Bytes != int64(len(f.files["output/evidence.jsonl"])) || receipt.SHA256 != recallRetentionHash(f.files["output/evidence.jsonl"]) {
					t.Error("the qualifying public receipt does not describe the collected private evidence")
				}
				assertRecallRetentionPrivate(t, f)
			case "absent":
				if !receipt.Absent {
					t.Error("the receipt did not record evidence absence")
				}
				if _, err := os.Stat(f.campaign.path("recall-private", f.attempt.Name, "output", "evidence.jsonl")); !os.IsNotExist(err) {
					t.Error("collection fabricated evidence for an absent artifact")
				}
			case "truncated":
				if !receipt.Truncated {
					t.Error("the receipt did not record the truncated evidence")
				}
			case "full":
				if !receipt.Full {
					t.Error("the receipt did not record the full retained claim")
				}
			case "over-allowance":
				if !receipt.OverAllowance {
					t.Error("the receipt did not record the exceeded evidence allowance")
				}
			}
		})
	}
}

func TestCampaignRecallBindsRetainedAttemptIdentityAndOutcome(t *testing.T) {
	kubectl := installRecallKubectl(t)
	cases := []string{"source-bytes", "executable-bytes", "identity-head", "identity-main", "identity-version", "identity-binary",
		"receipt-head", "receipt-main", "receipt-version", "receipt-binary", "invalid-started", "reversed-times", "private-exit",
		"public-exit", "public-verdict", "private-verdict", "missing-completion", "duplicate-verdict", "completion-version", "completion-wall-time"}
	for _, path := range []string{"source/meaning-recall-check.md", "executable/meaning-recall.test", "executable/recall-head.txt",
		"executable/recall-main.txt", "executable/recall-version.txt", "executable/recall-binary.sha256",
		"outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended"} {
		cases = append(cases, "missing:"+path)
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			identity := f.identity
			switch name {
			case "source-bytes":
				f.files["source/meaning-recall-check.md"] = []byte("different original bytes\n")
			case "executable-bytes":
				f.files["executable/meaning-recall.test"] = []byte("different executable bytes\n")
			case "identity-head":
				identity.Head = strings.Repeat("f", 40)
			case "identity-main":
				identity.Main = strings.Repeat("f", 40)
			case "identity-version":
				identity.Version = strings.Repeat("f", 64)
			case "identity-binary":
				identity.BinarySHA256 = strings.Repeat("f", 64)
			case "receipt-head":
				f.files["executable/recall-head.txt"] = []byte(strings.Repeat("f", 40) + "\n")
			case "receipt-main":
				f.files["executable/recall-main.txt"] = []byte(strings.Repeat("f", 40) + "\n")
			case "receipt-version":
				f.files["executable/recall-version.txt"] = []byte(strings.Repeat("f", 64) + "  -\n")
			case "receipt-binary":
				f.files["executable/recall-binary.sha256"] = []byte(f.identity.BinarySHA256 + "  /another/stage/meaning-recall.test\n")
			case "invalid-started":
				f.files["outcome/started"] = []byte("not-a-timestamp\n")
			case "reversed-times":
				f.files["outcome/ended"] = []byte("2026-12-20T06:59:59Z\n")
			case "private-exit":
				f.files["outcome/exit"] = []byte("3\n")
			case "public-exit":
				f.record["exit_status"] = 3
			case "public-verdict":
				f.record["verdict"] = "miss"
			case "private-verdict":
				f.files["outcome/stdout"] = bytes.Replace(f.files["outcome/stdout"], []byte("V|pass\n"), []byte("V|miss\n"), 1)
			case "missing-completion":
				f.files["outcome/stdout"] = []byte(recallRetentionStdout + "\nV|pass\n")
			case "duplicate-verdict":
				f.files["outcome/stdout"] = append(f.files["outcome/stdout"], []byte("V|pass\n")...)
			case "completion-version":
				f.files["outcome/stdout"] = bytes.Replace(f.files["outcome/stdout"], []byte("version|"+f.identity.Version), []byte("version|"+strings.Repeat("f", 64)), 1)
			case "completion-wall-time":
				f.files["outcome/stdout"] = bytes.Replace(f.files["outcome/stdout"], []byte("wall_seconds|1|"), []byte("wall_seconds|NaN|"), 1)
			default:
				path, _ := strings.CutPrefix(name, "missing:")
				delete(f.files, path)
			}
			if strings.HasPrefix(name, "identity-") {
				f.files["output/evidence.jsonl"] = recallRetentionEvidence(t, identity, "")
			}
			f.writeClaim(t)
			kubectl.serve(t, f, "success")
			if err := finishRecallRetention(t, f.campaign); err != nil {
				t.Fatal(err)
			}
			if rc := f.campaign.st.Dumps[0].Copies[0].Recall; rc.Passed != nil && *rc.Passed {
				t.Errorf("a completed recall qualified with mismatched or incomplete %s", name)
			}
			assertRecallRetentionPrivate(t, f)
		})
	}
}

func TestCampaignRecallCollectionResumesWithoutAnotherExecution(t *testing.T) {
	kubectl := installRecallKubectl(t)
	for _, scenario := range []string{"collector-failure", "stream-interruption", "hash-mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			f.writeClaim(t)
			kubectl.serve(t, f, scenario)
			if err := finishRecallRetention(t, f.campaign); !errors.Is(err, errCampaignWaits) {
				t.Fatalf("interrupted collection returned %v, want a resumable collection wait", err)
			}
			st, err := readCampaignState(f.campaign.dir)
			if err != nil {
				t.Fatal(err)
			}
			attempt := jobOfName(st, f.attempt.Name)
			rc := st.Dumps[0].Copies[0].Recall
			if attempt.State != jobSucceeded || attempt.Fetched || attempt.Reads != 1 || rc.Passed != nil || len(rc.Attempts) != 1 || rc.Attempts[0].Claim != f.claim || rc.Attempts[0].Failure != "" {
				t.Fatalf("collection failure did not preserve a single completed, unqualified, retryable attempt: %+v; %+v", attempt, rc)
			}
			for _, path := range []string{f.campaign.path("recall-private"), f.attempt.Dir} {
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
			}
			writeRecallRetention(t, filepath.Join(f.root, "scenario"), []byte("success"), 0o600)
			replacementLog := &bytes.Buffer{}
			replacement := &campaign{dir: f.campaign.dir, records: testRecordsOf(t, f.campaign.dir, st.ID), st: st, table: f.campaign.table, now: f.clock.now, sleep: f.clock.sleep,
				poll: time.Second, out: replacementLog}
			replacement.kube = &recallRetentionCluster{hookedCampaignCluster: f.cluster.hookedCampaignCluster,
				collector: kubeCampaignCluster{cfg: st.Config, dir: replacement.dir}}
			if err := finishRecallRetention(t, replacement); err != nil {
				t.Fatal(err)
			}
			rc = replacement.st.Dumps[0].Copies[0].Recall
			if rc.Passed == nil || !*rc.Passed || len(rc.Attempts) != 1 || rc.Attempts[0].Claim != f.claim || !attempt.Fetched || attempt.Reads != 2 {
				t.Errorf("replacement issue pod did not qualify the same retained attempt after recollection: %+v; %+v", attempt, rc)
			}
			if !slices.Equal(f.cluster.creates, []string{f.attempt.Name}) || f.cluster.attempts["recall/"+tableCopyPrepared] != 1 {
				t.Errorf("collection recovery repeated recall execution: %v", f.cluster.creates)
			}
			f.campaign, f.attempt = replacement, attempt
			f.log.Write(replacementLog.Bytes())
			assertRecallRetentionPrivate(t, f)
		})
	}
}

func recallRetentionAdmission(t *testing.T) *recallRetentionFixture {
	t.Helper()
	f := newRecallRetentionFixture(t)
	f.writeClaim(t)
	f.host.State, f.host.Fetched, f.host.Resumed = jobQueued, false, false
	f.campaign.st.Jobs = []*campaignJob{f.host}
	f.campaign.st.Dumps[0].Copies[0].Recall.Attempts = nil
	zero := 0.0
	f.campaign.st.Config.Hub = &campaignHubFile{Streams: []campaignHubStream{{Stream: "retention-fixture", GrowthBytesPerHour: &zero, MaxBytes: 7 << 30, Discard: "new"}}}
	return f
}

func TestCampaignRecallAdmissionReservesBytesAndClaimBeforeHostStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bytes  float64
		claims float64
		start  bool
	}{
		{name: "bytes-short", bytes: 29 << 30, claims: 4},
		{name: "claim-short", bytes: 30 << 30, claims: 3},
		{name: "exact-fit", bytes: 30 << 30, claims: 4, start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := recallRetentionAdmission(t)
			room := campaignRoom{Storage: &tc.bytes, Claims: &tc.claims, From: "synthetic namespace quota", Bound: map[string]campaignClaims{}}
			f.cluster.room = &room
			f.cluster.created = func(name string) {
				st, err := readCampaignState(f.campaign.dir)
				if err != nil {
					t.Fatal(err)
				}
				if j := jobOfName(st, name); j.RecallClaimBytes != 3<<30 {
					t.Errorf("host started without its saved three-GiB private claim reservation: %d", j.RecallClaimBytes)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
			defer cancel()
			reading, err := f.cluster.Room(ctx, f.campaign.claimingNames())
			if err != nil {
				t.Fatal(err)
			}
			made, err := f.campaign.makeRun(ctx, f.host, reading)
			if err != nil || made != tc.start || (len(f.cluster.creates) == 1) != tc.start {
				t.Fatalf("host admission started %t, creates %v, error %v; want start %t", made, f.cluster.creates, err, tc.start)
			}
			if tc.start {
				free, claims, _, _ := f.campaign.roomLeft(reading)
				if free != 0 || claims != 0 {
					t.Errorf("host admission left %.0f bytes and %.0f claims, want its hub and private reservation to consume the exact room", free, claims)
				}
			}
		})
	}
}

func TestCampaignRecallReservationTransfersOnceAndRetainedClaimConsumesQuota(t *testing.T) {
	t.Parallel()
	f := recallRetentionAdmission(t)
	storage, claims := float64(100<<30), 10.0
	room := campaignRoom{Storage: &storage, Claims: &claims, From: "synthetic namespace quota", Bound: map[string]campaignClaims{}}
	f.cluster.room = &room
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	if made, err := f.campaign.makeRun(ctx, f.host, room); err != nil || !made {
		t.Fatalf("host admission: made %t: %v", made, err)
	}
	assertRoom := func(wantBytes, wantClaims float64) {
		t.Helper()
		reading, err := f.cluster.Room(ctx, f.campaign.claimingNames())
		if err != nil {
			t.Fatal(err)
		}
		free, count, _, _ := f.campaign.roomLeft(reading)
		if free != wantBytes || count != wantClaims {
			t.Errorf("room after transition is %.0f bytes, %.0f claims; want %.0f bytes, %.0f claims", free, count, wantBytes, wantClaims)
		}
	}
	assertRoom(70<<30, 6)
	if _, err := f.campaign.record(f.attempt); err != nil {
		t.Fatal(err)
	}
	if err := f.campaign.create(ctx, f.attempt); err != nil {
		t.Fatal(err)
	}
	assertRoom(70<<30, 6)
	storage, claims = 70<<30, 6
	room.Bound = map[string]campaignClaims{f.host.Name: {Bytes: 27 << 30, Count: 3}, f.attempt.Name: {Bytes: 3 << 30, Count: 1}}
	assertRoom(70<<30, 6)
	f.attempt.State, f.attempt.Fetched = jobSucceeded, true
	assertRoom(70<<30, 6)
	f.host.State, f.host.Fetched = jobSucceeded, true
	storage, claims = 97<<30, 9
	room.Bound = map[string]campaignClaims{f.attempt.Name: {Bytes: 3 << 30, Count: 1}}
	assertRoom(97<<30, 9)
	if _, err := os.Stat(filepath.Join(f.root, "claims", f.claim, "output", "evidence.jsonl")); err != nil {
		t.Fatalf("ordinary host completion lost retained evidence: %v", err)
	}
}

func TestCampaignCompletedRecallClaimStillConsumesCampaignStorageCap(t *testing.T) {
	t.Parallel()
	f := recallRetentionAdmission(t)
	f.host.State, f.host.Fetched, f.host.RecallClaimBytes = jobSucceeded, true, 3<<30
	f.attempt.State, f.attempt.Fetched = jobSucceeded, true
	f.campaign.st.Jobs = []*campaignJob{f.host, f.attempt}
	f.campaign.st.Config.StorageCap = 32 << 30
	storage, claims := float64(97<<30), 9.0
	room := campaignRoom{Storage: &storage, Claims: &claims, From: "synthetic quota after hub cleanup; private claim retained",
		Bound: map[string]campaignClaims{f.attempt.Name: {Bytes: 3 << 30, Count: 1}}}
	f.cluster.room = &room
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	reading, err := f.cluster.Room(ctx, f.campaign.claimingNames())
	if err != nil {
		t.Fatal(err)
	}
	free, _, _, _ := f.campaign.roomLeft(reading)
	if free != 29<<30 {
		t.Errorf("completed retained claim left %.0f bytes under the campaign cap, want 29 GiB", free)
	}
	next := &campaignJob{Name: "c-retain-next", Role: campaignRoleShape, Dump: 1, Wave: 1, Shape: "alone-32", Kind: shapeKindFirst, State: jobQueued,
		CreatedAt: f.clock.now(), Planned: &campaignPlannedRun{Shape: "alone-32", Kind: shapeKindFirst, Fleet: "sized", Job: "c-retain-next"}}
	f.campaign.st.Jobs = append(f.campaign.st.Jobs, next)
	if made, err := f.campaign.makeRun(ctx, next, reading); err != nil || made || len(f.cluster.creates) != 0 {
		t.Errorf("retained claim was ignored by capped host admission: started %t, creates %v, error %v", made, f.cluster.creates, err)
	}
}

func recallLimitStage(t *testing.T, f *recallRetentionFixture) {
	t.Helper()
	c := f.campaign
	f.writeClaim(t)
	v := c.version()
	source := filepath.Dir(v.Command)
	v.Inputs = []string{filepath.Join(source, "meaning-recall-check.md"), filepath.Join(source, "api__meaning_recall_check_test.go"), filepath.Join(source, "meaning_recall_contract_test.go.txt")}
	c.st.Config.RecallGOARCH, c.st.Config.RecallBuildLock = "amd64", filepath.Join(f.root, "build.lock")
	if err := os.MkdirAll(c.path("recall-stages"), 0o700); err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(c.path("recall-stages"))
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(parent, testFullServerCommit+"-"+v.Hash+"-amd64")
	binary := []byte("synthetic staged executable\n")
	for name, data := range map[string]string{
		"recall-head.txt":      testFullServerCommit + "\n",
		"recall-main.txt":      testBaseCommit + "\n",
		"recall-version.txt":   v.ContentVersion + "  -\n",
		"meaning-recall.test":  string(binary),
		"recall-binary.sha256": recallRetentionHash(binary) + "  " + filepath.Join(stage, "meaning-recall.test") + "\n",
		"packages/envoy/internal/dispatch/api/meaning_recall_check_test.go":    "synthetic\n",
		"packages/envoy/internal/dispatch/api/meaning_recall_contract_test.go": "synthetic\n",
	} {
		writeRecallRetention(t, filepath.Join(stage, filepath.FromSlash(name)), []byte(data), 0o600)
	}
	writeRecallRetention(t, filepath.Join(f.host.Dir, shapeInstanceFile), []byte(`{"name": "example-scratch-host", "address": "192.0.2.10"}`), 0o600)
	c.st.Dumps[0].Copies[0].Recall.Attempts = nil
	c.st.Jobs = []*campaignJob{f.host}
}

func TestCampaignGivesEachPreparedAttemptItsCheckLimitAndStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		dryRun bool
	}{
		{name: "dry-run", dryRun: true},
		{name: "counted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			c := f.campaign
			c.st.Config.DryRun = tc.dryRun
			recallLimitStage(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
			defer cancel()
			j, err := c.recallJob(ctx, f.host, c.st.Dumps[0].Copies[0], "example-scratch-host", c.recallBound(), "")
			if err != nil {
				t.Fatal(err)
			}
			if limit, stop, sessions, deadline := argAfterFlag(j.Args, "--check-limit"), argAfterFlag(j.Args, "--check-stop"), argAfterFlag(j.Args, "--check-sessions"), argAfterFlag(j.Args, "--deadline"); limit != "60s" || stop != "60s" || sessions != "300s" || deadline != "2220s" {
				t.Errorf("the attempt takes the limit %q, SIGKILL bound %q, session bound %q and Job deadline %q; want 60s (the 1 minute recall time), 60s, 300s and 2220s (the recall time, its 30 minute margin for the copy wait and the end, the 60 s before SIGKILL and the 5 minute session bound)",
					limit, stop, sessions, deadline)
			}
		})
	}
}

type recallPlanTools struct {
	campaignTools
	plans [][]string
}

func (r *recallPlanTools) Loadgen(_ context.Context, args []string) (int, error) {
	r.plans = append(r.plans, slices.Clone(args))
	return 2, nil
}

func TestCampaignReservesEachLauncherAttemptsStopAndCollectionInItsScheduleAndFit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		dryRun bool
	}{
		{name: "dry-run", dryRun: true},
		{name: "counted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			c := f.campaign
			c.st.Config.DryRun, c.st.Config.RecallTime = tc.dryRun, campaignDuration(time.Hour)
			tools := &recallPlanTools{}
			c.tools = tools
			ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
			defer cancel()
			_, _ = c.plan(ctx, filepath.Join(f.root, "plan", "plan.json"), testCampaignSnapshot, testCampaignSnapshot.Add(time.Hour),
				[]campaignPlannedRun{{Shape: "alone-32", Kind: shapeKindFirst}}, false, func(string) string { return tableCopyPrepared }, nil)
			if len(tools.plans) != 1 || argAfterFlag(tools.plans[0], "-recall-time") != "2h6m30s" {
				t.Fatalf("campaign-plan was given %q, want -recall-time 2h6m30s for a 1 hour recall time: the hour, the 60 s stop, the 5 minute session bound and the 1h0m30s collection", tools.plans)
			}
			life := time.Duration(math.MaxInt64)
			for _, s := range c.table.Shapes {
				life = min(life, c.checkLife(s, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Headroom: true}))
			}
			edge := (life-15*time.Minute)/2 - 30*time.Minute - 60*time.Second - 5*time.Minute - time.Hour - 30*time.Second
			if err := c.refuseUnfitTime("-recall-time", campaignDuration(edge)); err != nil {
				t.Errorf("a recall time of %s, whose attempt and rerun fill the instance's %s with their stops, session bounds and collections, was refused: %v", edge, life, err)
			}
			if err := c.refuseUnfitTime("-recall-time", campaignDuration(edge+time.Second)); err == nil || !strings.Contains(err.Error(), "session") || !strings.Contains(err.Error(), "collection") {
				t.Errorf("a recall time of %s, a second past what the instance's %s holds with each attempt's 60 s stop, was refused with %v; want it refused naming the session bound and the collection", edge+time.Second, life, err)
			}
		})
	}
}

func TestARunsLifeHoldsTheWaitForTheReadOfSearchItems(t *testing.T) {
	c := testStoreCampaign(t, testShapeTable())
	shape := c.table.Shapes[0]
	first, control := campaignPlannedRun{Shape: shape.Name, Kind: shapeKindFirst}, campaignPlannedRun{Shape: shape.Name, Kind: shapeKindControl}
	free, freeControl := c.checkLife(shape, first), c.checkLife(shape, control)
	c.st.Config.ReplayArgs = append(c.st.Config.ReplayArgs, "--expect-search-read", "dispatch: read the pages")
	if took := free - c.checkLife(shape, first); took != 2*time.Hour {
		t.Errorf("the wait takes %s of a run's life, want its limit, 2h", took)
	}
	if took := freeControl - c.checkLife(shape, control); took != 0 {
		t.Errorf("the base's control, which waits for no such line, loses %s of its life", took)
	}
}

func TestACampaignPlansTheReadOfSearchItemsWhereItsLoadsWaitForIt(t *testing.T) {
	table := testShapeTable()
	testTableShapeAt(table, 0)["search_pages_warm_bytes"] = 69793218560
	c, tools := testStoreCampaign(t, table), &recallPlanTools{}
	c.tools = tools
	plan := func() {
		_, _ = c.plan(t.Context(), filepath.Join(t.TempDir(), "plan.json"), testCampaignSnapshot, testCampaignSnapshot.Add(time.Hour),
			[]campaignPlannedRun{{Shape: "prod-32", Kind: shapeKindFirst}, {Shape: "large-48", Kind: shapeKindFirst}}, false, func(string) string { return "" }, nil)
	}
	plan()
	c.st.Config.ReplayArgs = append(c.st.Config.ReplayArgs, "--expect-search-read", "dispatch: read the pages")
	plan()
	if len(tools.plans) != 2 || slices.Contains(tools.plans[0], "-search-read-bytes") || !slices.Equal(checkArgs(tools.plans[1], "-search-read-bytes"), []string{"prod-32=69793218560"}) {
		t.Errorf("campaign-plan was given %q, want prod-32's bytes alone, and only once the loads wait for the read", tools.plans)
	}
}

func recallStoppedAtItsLimit(f *recallRetentionFixture, below bool) {
	limit := "LIMIT|seconds|60|elapsed|75|stop_seconds|60|stop_elapsed|15|stopped|1|units|3"
	f.files["outcome/stdout"] = []byte(recallRetentionStdout + "\nU|issue|none|every|1.0|0.5|0.0\n")
	f.files["outcome/exit"] = []byte("5\n")
	f.files["outcome/signal"] = []byte("TERM\n" + limit + "\n")
	f.record = fakeRecallRecord("pass", f.attempt.Args)
	f.record["exit_status"], f.record["verdict"], f.record["outcome"] = 5, nil, "incomplete_at_limit"
	f.record["reason"] = "the check reached its limit of 60 s"
	f.record["limit"] = map[string]any{"seconds": 60, "elapsed": 75, "stop_seconds": 60, "stop_elapsed": 15, "stopped": true, "units": 3}
	f.record["post"] = []string{"E|wall_seconds|75|exit|5", limit}
	if below {
		f.record["outcome"], f.record["reason"] = "miss", "the check reached its limit of 60 s; below its floor: ask project one"
		f.record["read_forms"] = []any{map[string]any{"kind": "ask", "case": "project", "form": "one", "queries": 40, "mean": 0.9612, "lowest": 0.88, "below_floor": true}}
	}
}

func TestCampaignRecordsADryRunCheckIncompleteAtItsLimitWithoutARerun(t *testing.T) {
	kubectl := installRecallKubectl(t)
	for _, below := range []bool{false, true} {
		t.Run(fmt.Sprintf("a form below its floor %t", below), func(t *testing.T) {
			t.Parallel()
			testDryRunCheckStoppedAtItsLimit(t, kubectl, below)
		})
	}
}

func testDryRunCheckStoppedAtItsLimit(t *testing.T, kubectl recallRetentionKubectl, below bool) {
	f := newRecallRetentionFixture(t)
	c := f.campaign
	c.st.Config.DryRun = true
	recallStoppedAtItsLimit(f, below)
	f.writeClaim(t)
	kubectl.serve(t, f, "success")
	for pass := range 2 {
		if err := finishRecallRetention(t, c); err != nil || !strings.Contains(c.st.CheckFault, "limit") {
			t.Fatalf("pass %d: the dry run whose check was cancelled at its limit gave %v and the fault %q, want it to go on and keep the limit for its end; it printed:\n%s", pass, err, c.st.CheckFault, f.log)
		}
	}
	rc := c.st.Dumps[0].Copies[0].Recall
	if len(rc.Attempts) != 1 || rc.Attempts[0].Failure != c.st.CheckFault || rc.Passed != nil || rc.Held != "" || !slices.Equal(f.cluster.creates, []string{f.attempt.Name}) {
		t.Errorf("the check incomplete at its limit left attempts %+v, passed %v, held %q and creates %v; want its one attempt naming the limit, neither passed nor held, and no rerun",
			rc.Attempts, rc.Passed, rc.Held, f.cluster.creates)
	}
	record, _, err := readStepFile[map[string]json.RawMessage](filepath.Join(f.attempt.Dir, "recall-record.json"), "recall check", "a recall record", false)
	if err != nil {
		t.Fatal(err)
	}
	type recallLimit struct {
		Seconds     int  `json:"seconds"`
		Elapsed     int  `json:"elapsed"`
		StopSeconds int  `json:"stop_seconds"`
		StopElapsed int  `json:"stop_elapsed"`
		Stopped     bool `json:"stopped"`
		Units       int  `json:"units"`
	}
	var outcome string
	var kept recallLimit
	_ = json.Unmarshal(record["outcome"], &outcome)
	_ = json.Unmarshal(record["limit"], &kept)
	if want := (recallLimit{Seconds: 60, Elapsed: 75, StopSeconds: 60, StopElapsed: 15, Stopped: true, Units: 3}); outcome != "incomplete_at_limit" || kept != want {
		t.Errorf("the dry run's recall record holds the outcome %q and limit %+v, want incomplete_at_limit with its limit %+v", outcome, kept, want)
	}
	var elapsed struct {
		Collection *float64 `json:"collection_seconds"`
		Sessions   *struct {
			Seconds      float64 `json:"seconds"`
			LimitSeconds float64 `json:"limit_seconds"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(record["evidence"], &elapsed); err != nil || elapsed.Collection == nil || *elapsed.Collection < 0 || elapsed.Sessions == nil ||
		elapsed.Sessions.Seconds != 12 || elapsed.Sessions.LimitSeconds != 300 {
		t.Errorf("the dry run's recall record holds the collection's elapsed time %v and the sessions' %+v (%v), want each one's elapsed seconds, the sessions' 12 s of their 300 s bound",
			elapsed.Collection, elapsed.Sessions, err)
	}
	proof, _, err := readStepFile[campaignCheckProof](c.path(campaignDryRunCheckFile), "dry-run check", "a dry run's dry-run-check.json", false)
	if err != nil {
		t.Fatal(err)
	}
	if proof.IncompleteAtLimit == "" || proof.Failure != "" || proof.SetupStop != "" {
		t.Errorf("dry-run-check.json is %+v, want it incomplete at the limit, with no failure", proof)
	}
	if err := checkProof(proof, c.version()); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("a campaign could start from the dry run incomplete at its limit: %v", err)
	}
	if below && !strings.Contains(proof.IncompleteAtLimit, "ask project one") {
		t.Errorf("dry-run-check.json's %q does not name the form below its floor for the check's owner", proof.IncompleteAtLimit)
	}
	if post := filepath.Join(f.attempt.Dir, "recall-record.json"); !strings.Contains(f.log.String(), "post in "+post) {
		t.Errorf("the campaign did not post the incomplete check's record %s for the check's owner; it printed:\n%s", post, f.log)
	}
}

func TestCampaignTakesACountedCheckStoppedAtItsLimitAsTheCopysResult(t *testing.T) {
	kubectl := installRecallKubectl(t)
	for _, tc := range []struct {
		name, outcome string
		below         bool
	}{
		{name: "no form below its floor", outcome: "incomplete_at_limit"},
		{name: "a form below its floor", outcome: "miss", below: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			c := f.campaign
			recallStoppedAtItsLimit(f, tc.below)
			f.writeClaim(t)
			kubectl.serve(t, f, "success")
			for range 2 {
				if err := finishRecallRetention(t, c); err != nil {
					t.Fatalf("the counted check stopped at its limit ended the campaign's step with %v; it printed:\n%s", err, f.log)
				}
			}
			cp := c.st.Dumps[0].Copies[0]
			rc := cp.Recall
			record := filepath.Join(f.attempt.Dir, "recall-record.json")
			if rc.File != record || rc.Held != "" || rc.HostLost != "" || len(rc.Attempts) != 1 || rc.Attempts[0].Failure != "" || (rc.Passed == nil) == tc.below || (rc.Passed != nil && *rc.Passed) || !slices.Equal(f.cluster.creates, []string{f.attempt.Name}) {
				t.Fatalf("the counted check stopped at its limit left %+v (passed %v) and creates %v, want its record as the copy's result, never a pass, a miss %t, holding nothing, and no rerun", rc, rc.Passed, f.cluster.creates, tc.below)
			}
			if rec := testRecallRecord(t, rc.File); string(rec["outcome"]) != `"`+tc.outcome+`"` {
				t.Errorf("the copy's record holds the outcome %s, want %s", rec["outcome"], tc.outcome)
			}
			if c.waitsForHost(c.st.Dumps[0], cp) || c.pausesForCheck(c.st.Dumps[0], cp, shapeKindFirst) {
				t.Error("a run of the copy would host its check again")
			}
			if strings.Contains(f.log.String(), "passed") {
				t.Errorf("the campaign called the check stopped at its limit passed:\n%s", f.log)
			}
		})
	}
}

func TestCampaignRecordsEachUnitStateOfARecallCheckThatEndedWithoutAVerdict(t *testing.T) {
	kubectl := installRecallKubectl(t)
	unitLine := func(id, phase, state string) string {
		return fmt.Sprintf("O|unit|%s|%s|rank|0|state|%s|seconds|1.000000|reason|\n", id, phase, state)
	}
	unitRecord := func(id, phase, state string) string {
		return fmt.Sprintf(`{"kind":"unit","value":{"id":%q,"phase":%q,"rank":0,"state":%q,"seconds":1,"counts":{"rows":null}}}`+"\n", id, phase, state)
	}
	for _, tc := range []struct {
		name, exit, stdout, records string
		states                      map[string]string
		counts                      map[string]int
		missing                     int
	}{
		{
			name: "stopped", exit: "5",
			stdout: unitLine("connections", "setup", "completed") + "O|count|connections|rows|unknown\n" + unitLine("setup", "setup", "completed") +
				unitLine("issue_none_every_1", "search", "incomplete") + unitLine("issue_none_every_2", "search", "completed") +
				unitLine("exact_references", "reference", "refused") + unitLine("report", "report", "unstarted") + "O|summary|incomplete|measurement_only|version|%s\n" +
				"E|wall_seconds|30|exit|5|version|%s\n",
			records: `{"kind":"counted","value":{"unit":"issue_none_every_1","row":"` + recallRetentionRow + `"}}` + "\n" +
				unitRecord("connections", "setup", "completed") + unitRecord("setup", "setup", "completed") + unitRecord("issue_none_every_1", "search", "incomplete") +
				unitRecord("exact_references", "reference", "refused") + unitRecord("report", "report", "unstarted") +
				`{"kind":"manifest","value":{"mode":"measurement_only","outcome":"incomplete","version":"%s","units":[` +
				`{"id":"connections","phase":"setup","rank":0,"state":"completed","seconds":1,"counts":{}},{"id":"setup","phase":"setup","rank":0,"state":"completed","seconds":1,"counts":{}},` +
				`{"id":"issue_none_every_1","phase":"search","rank":0,"state":"incomplete","seconds":1,"counts":{}},{"id":"issue_none_every_2","phase":"search","rank":0,"state":"completed","seconds":1,"counts":{}},` +
				`{"id":"exact_references","phase":"reference","rank":0,"state":"refused","seconds":1,"counts":{}},{"id":"report","phase":"report","rank":0,"state":"unstarted","seconds":1,"counts":{}}]}}` + "\n",
			states: map[string]string{"connections": "completed", "setup": "completed", "issue_none_every_1": "incomplete", "issue_none_every_2": "incomplete",
				"exact_references": "refused", "report": "unstarted"},
			counts:  map[string]int{"completed": 2, "incomplete": 2, "refused": 1, "unstarted": 1},
			missing: 1,
		},
		{name: "killed", exit: "137", states: map[string]string{}, counts: map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			c := f.campaign
			version := c.version().ContentVersion
			f.files["outcome/stdout"] = []byte(recallRetentionStdout + "\n" + strings.ReplaceAll(tc.stdout, "%s", version))
			f.files["outcome/exit"] = []byte(tc.exit + "\n")
			f.files["output/evidence.jsonl"] = append(recallRetentionEvidence(t, f.identity, ""), strings.ReplaceAll(tc.records, "%s", version)...)
			f.record = fakeRecallRecord("pass", f.attempt.Args)
			exit, _ := strconv.Atoi(tc.exit)
			f.record["exit_status"], f.record["verdict"], f.record["outcome"], f.record["reason"] = exit, nil, "no_result", "the check exited "+tc.exit
			f.writeClaim(t)
			kubectl.serve(t, f, "success")
			_ = finishRecallRetention(t, c)
			record, _, err := readStepFile[map[string]json.RawMessage](filepath.Join(f.attempt.Dir, "recall-record.json"), "recall check", "a recall record", false)
			if err != nil {
				t.Fatal(err)
			}
			var evidence struct {
				Units *struct {
					Check   string            `json:"check"`
					States  map[string]string `json:"states"`
					Counts  map[string]int    `json:"counts"`
					Missing int               `json:"missing_records"`
				} `json:"units"`
			}
			if err := json.Unmarshal(record["evidence"], &evidence); err != nil {
				t.Fatal(err)
			}
			u := evidence.Units
			if u == nil || u.Check != "incomplete" || !maps.Equal(u.States, tc.states) || !maps.Equal(u.Counts, tc.counts) || u.Missing != tc.missing {
				t.Fatalf("the check that exited %s with no V line is recorded with units %+v, want it incomplete with the states %v, counts %v and %d units missing a record",
					tc.exit, u, tc.states, tc.counts, tc.missing)
			}
			if bytes.Contains(record["evidence"], []byte(recallRetentionRow)) {
				t.Error("a private row reached the public record of the units")
			}
		})
	}
}

func TestCampaignHoldsARecallChecksHostAndCopyUntilItsSessionsAreConfirmedEnded(t *testing.T) {
	kubectl := installRecallKubectl(t)
	request := []byte(`{"schema":"recall-sessions-request-v1","attempt":"c-retain-rc1","application":"` + recallRetentionApplication + `","seconds":300,` +
		`"target":{"instance":"example-scratch-host","address":"192.0.2.10","production_address":"192.0.2.9","instance_prefix":"example-scratch-","neighbour_prefix":"nbr_"}}` + "\n")
	for _, tc := range []struct {
		name    string
		monitor []byte
		held    bool
	}{
		{name: "confirmed", monitor: recallRetentionSessions(recallRetentionApplication, "terminal", 0)},
		{name: "running", monitor: recallRetentionSessions(recallRetentionApplication, "unknown", 1), held: true},
		{name: "unreadable", monitor: recallRetentionSessions(recallRetentionApplication, "", 1), held: true},
		{name: "writer-lost", monitor: request, held: true},
		{name: "other-tag", monitor: recallRetentionSessions("a56-run:4e65d3fbe8ad6535", "terminal", 0), held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecallRetentionFixture(t)
			c := f.campaign
			f.files["outcome/monitor.json"] = tc.monitor
			f.writeClaim(t)
			kubectl.serve(t, f, "success")
			for pass := range 2 {
				err := finishRecallRetention(t, c)
				if tc.held != (err != nil) || (err != nil && !strings.Contains(err.Error(), "session")) {
					t.Fatalf("pass %d: the check whose session receipt is %s ended the campaign's step with %v, want it held (%t) naming the sessions; it printed:\n%s", pass, tc.name, err, tc.held, f.log)
				}
				if !tc.held {
					break
				}
			}
			rc := c.st.Dumps[0].Copies[0].Recall
			if tc.held && (len(rc.Attempts) != 1 || rc.Attempts[0].Failure != "" || rc.File != "" || rc.Passed != nil || !slices.Equal(f.cluster.creates, []string{f.attempt.Name})) {
				t.Errorf("the check with unconfirmed sessions left attempts %+v, record %q, passed %v and creates %v; want its one attempt still pending, with no result and no other check on the copy",
					rc.Attempts, rc.File, rc.Passed, f.cluster.creates)
			}
			if !tc.held && (rc.Passed == nil || !*rc.Passed) {
				t.Errorf("the check whose sessions were confirmed ended left passed %v, want its pass", rc.Passed)
			}
			record, _, err := readStepFile[map[string]json.RawMessage](filepath.Join(f.attempt.Dir, "recall-record.json"), "recall check", "a recall record", false)
			if err != nil {
				t.Fatal(err)
			}
			var evidence struct {
				Sessions *struct {
					Application string  `json:"application"`
					Confirmed   bool    `json:"confirmed"`
					Terminal    int     `json:"terminal"`
					Seconds     float64 `json:"seconds"`
				} `json:"sessions"`
			}
			if err := json.Unmarshal(record["evidence"], &evidence); err != nil {
				t.Fatal(err)
			}
			if s := evidence.Sessions; s == nil || s.Application != recallRetentionApplication || s.Confirmed == tc.held || (!tc.held && (s.Terminal != 1 || s.Seconds != 12)) {
				t.Errorf("the recall record holds the sessions %+v, want the tag %s confirmed (%t), with one terminal backend in 12 s when confirmed", s, recallRetentionApplication, !tc.held)
			}
		})
	}
}
