package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testClusterKubectl = `#!/usr/bin/env bash
printf '%s\n' "$*" >>"${BASH_SOURCE[0]}.log"
case " $* " in *" create "*) exit 1 ;; esac
`

func TestClusterShTakesTheArgumentsOfEachCampaignJob(t *testing.T) {
	root := t.TempDir()
	file := func(name string, mode os.FileMode, v any) string {
		b, ok := v.(string)
		if !ok {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			b = string(raw)
		}
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	up := []string{"--storage-class", "example-rwo", "--pg-major", "18", "--listener-image", "example.invalid/listener" + testDigest, "--runner-compute-class", "example-class",
		"--github-fake", "0", "--github-fake-image", "example.invalid/loadtest" + testDigest, "--github-fake-graphql-costs", testGraphQLCosts(t),
		"--legion-sample", file("legion-sample.json", 0o600, map[string]any{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z", "source": "a test", "lines": []string{
			`time=2026-11-30T06:48:10.282Z msg="legion intake: whole read" project=LGA stateSeq=1 stateId=bb4cda9d-d956-4711-ad84-e7f7067fd033 bytes=930500 duration=1.29s ok=true`}}),
		"--accept-private-projects", file("accepted-projects", 0o600, testCopyProjects[0]+"\n"), "--accept-private-reason", "a test keeps it"}
	for _, name := range []string{"chat", "gateway", "broker", "merge-window", "identity", "file-store"} {
		up = append(up, "--"+name+"-no-record", "the test's day has no record")
	}
	tc := newTestCampaign(t, nil)
	schedule, err := os.ReadFile(argAfter(tc.start, "-schedule"))
	if err != nil {
		t.Fatal(err)
	}
	load := func(multiple int) string {
		doc := testAgentsLoad(multiple)
		doc.Agents.ScheduleSHA256 = sha256Hex(schedule)
		return file(fmt.Sprintf("mix-%d.json", multiple), 0o600, doc)
	}
	replay := []string{"--mix", load(10), "--headroom-mix", "1.2=" + load(12), "--headroom-mix", "1.5=" + load(15), "--share", "0.5",
		"--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "22", "--merges-per-day", "1450",
		"--webhook-no-record", "the test's day has no record", "--embed-no-record", "the test's day has no record",
		"--stub-embed-latency", "250ms", "--stub-embed-documents-latency", "300ms"}
	if err := tc.run(append(dropFlags(tc.start, "-up-args", "-replay-args"),
		"-up-args", file("up-args.json", 0o600, up), "-replay-args", file("replay-args.json", 0o600, replay), "-floors", "none")...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	jobs := map[string][]string{}
	for _, name := range tc.cluster.creates {
		j := tc.cluster.jobs[name]
		key := strings.TrimSpace(j.role + " " + string(j.kind))
		if _, ok := jobs[key]; !ok && j.role != campaignRoleRecall {
			jobs[key] = j.args
		}
	}
	for _, want := range []string{campaignRolePrepare, campaignRoleDerive, "shape first", "shape second", "shape control"} {
		if !slices.Contains(jobs[want], "--dispatch-commit") {
			t.Errorf("the campaign made no %s Job that names its build's commit: %q", want, jobs[want])
		}
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	loadgen := file("bin/loadgen", 0o755, "#!/bin/sh\n"+testLoadgenEnv+"=1 exec '"+binary+"' \"$@\"\n")
	now := time.Now().UTC().Truncate(time.Second)
	var copied map[string]any
	if b, err := os.ReadFile("testdata/mix/copy.json"); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(b, &copied); err != nil {
		t.Fatal(err)
	}
	copied["ready_at"], copied["source"] = stampUTC(now.Add(-10*time.Minute)), map[string]any{"kind": "dump",
		"snapshot_time": stampUTC(now.Add(-3 * time.Hour)), "build_started_at": stampUTC(now.Add(-2 * time.Hour))}
	copied["file_search"] = copyFileSearchAll
	reuse := file("copy.json", 0o600, copied)
	var public []string
	for _, span := range copied["project_spans"].([]any) {
		public = append(public, span.(map[string]any)["project"].(string))
	}
	run := func(t *testing.T, args []string) (string, bool) {
		kubectl := filepath.Join(t.TempDir(), "kubectl")
		if err := os.WriteFile(kubectl, []byte(testClusterKubectl), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", append([]string{"cluster/cluster.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(kubectl)+":"+os.Getenv("PATH"), "LOADTEST_CLUSTER_IN_CLUSTER=1", "LOADTEST_CLUSTER_ROOT="+t.TempDir(),
			"LOADTEST_CLUSTER_LOADGEN="+loadgen, "LOADTEST_CLUSTER_FIXTUREBUCKETS="+loadgen, "LOADTEST_IMAGE=example.invalid/loadtest"+testDigest,
			"LOADTEST_RUN_NAME=example-run", "LOADTEST_LOG_RUN=i0002-7", "LOADTEST_JOB_DEADLINE_SECONDS=126000", "LEGION_ISSUE=EXAMPLE-2", "POD_UID=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("cluster.sh went past a create that kubectl refused:\n%s", out)
		}
		log, err := os.ReadFile(kubectl + ".log")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(out), bytes.Contains(log, []byte(" create "))
	}
	for key, made := range jobs {
		args := slices.Clone(made)
		for flag, at := range map[string]time.Time{"--delete-after": now.Add(30 * time.Hour), "--start-by": now.Add(12 * time.Hour)} {
			if i := slices.Index(args, flag); i >= 0 {
				args[i+1] = stampUTC(at)
			}
		}
		if i := slices.Index(args, "--reuse-copy"); i >= 0 {
			args[i+1] = reuse
		}
		if i := slices.Index(args, "--production-flags"); i >= 0 {
			var read productionFlags
			if b, err := os.ReadFile(args[i+1]); err != nil {
				t.Fatal(err)
			} else if err := json.Unmarshal(b, &read); err != nil {
				t.Fatal(err)
			}
			read.ReadAt = now
			args[i+1] = file(strings.ReplaceAll(key, " ", "-")+"/"+productionFlagsFile, 0o600, read)
		}
		if i := slices.Index(args, "--public-projects"); i >= 0 {
			args[i+1] = file(campaignPublicProjectsFile, 0o600, publicProjects{ReadAt: now, Keys: append([]string{"LATER"}, public...)})
		}
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			if out, created := run(t, args); !created || !strings.Contains(out, "kubectl create of the tool's Job") {
				t.Errorf("cluster.sh did not get to its first create with the campaign's arguments %q:\n%s", args, out)
			}
			if !slices.Contains(args, "--dispatch-commit") {
				return
			}
			if args[0] == campaignRoleShape || args[0] == campaignRoleDerive {
				ask, err := (podCampaignTools{}).RunRequests(t.Context(), "cluster/cluster.sh", append(slices.Clone(args), "--print-requests"))
				claims := 3.0
				if err != nil || ask[quotaClaims] != claims || ask[quotaPods] <= claims {
					t.Errorf("cluster.sh adds up the requests of the campaign's arguments %q as %v (%v)", args, ask, err)
				}
			}
			if out, created := run(t, dropFlags(args, "--dispatch-commit")); created || !strings.Contains(out, "--dispatch-commit is required") || !strings.Contains(out, "no scratch instance was made") {
				t.Errorf("without --dispatch-commit cluster.sh created %t, want it to refuse before its first create:\n%s", created, out)
			}
			if out, created := run(t, dropFlags(args, "--public-projects")); created || !strings.Contains(out, "--public-projects FILE is required") {
				t.Errorf("without --public-projects cluster.sh created %t, want it to refuse before its first create:\n%s", created, out)
			}
			if args[0] != campaignRoleDerive {
				if out, created := run(t, dropFlags(args, "--production-flags")); created || !strings.Contains(out, "--production-flags FILE is required") {
					t.Errorf("without --production-flags cluster.sh created %t, want it to refuse before its first create:\n%s", created, out)
				}
				if out, created := run(t, dropFlags(args, "--private-projects")); created || !strings.Contains(out, "--private-projects none is required") {
					t.Errorf("without --private-projects cluster.sh created %t, want it to refuse before its first create:\n%s", created, out)
				}
			}
		})
	}
}

const testRunKubectl = `#!/usr/bin/env bash
shift 2
if [ "$2" = resourcequota ]; then
  echo '{"items": [{"metadata": {"name": "all"}, "status": {"hard": {"requests.cpu": "308", "memory": "776Gi", "pods": "154", "services": "74", "requests.storage": "9084Gi", "services.nodeports": "0"},
      "used": {"requests.cpu": "116050m", "memory": "501888Mi", "pods": "18", "services": "21", "requests.storage": "8870Gi", "services.nodeports": "0"}}},
    {"metadata": {"name": "few-pods"}, "status": {"hard": {"pods": "30"}, "used": {"pods": "18"}}},
    {"metadata": {"name": "no-priority-class"}, "spec": {"scopeSelector": {"matchExpressions": [{"operator": "Exists", "scopeName": "PriorityClass"}]}}, "status": {"hard": {"pods": "0"}, "used": {"pods": "0"}}}]}'
  exit
fi
if [ "$2 $3 $4" = "pods -o json" ]; then
  pod() { printf '{"metadata": {"name": "%s"}, "status": {"phase": "%s"}, "spec": {"containers": [{"resources": {"requests": {"cpu": "%s", "memory": "%s"}}}], "initContainers": [%s]}}' "$@"; }
  sidecar='{"restartPolicy": "Always", "resources": {"requests": {"cpu": "12", "memory": "4Gi"}}}' first='{"resources": {"requests": {"cpu": "2", "memory": "1Gi"}}}'
  echo "{\"items\": [$(pod c1-d1-c1-x7k2p Running 500m 512Mi ""), $(pod c1-d1-c1-dispatch-5d9c Running 8050m 16Gi "$sidecar"), $(pod c1-d1-c1-migrate-1 Succeeded 8 16Gi ""),
    $(pod c1-d1-c1-r2-runner-1 Pending 1 2Gi "$first"), $(pod other-1 Running 4 4Gi "")]}"
  exit
fi
if [ "$2" = services ]; then echo '{"items": [{"metadata": {"name": "c1-d1-c1-nats"}}, {"metadata": {"name": "c1-d1-c1-listener"}}, {"metadata": {"name": "nats"}}]}'; exit; fi
labels=",app.kubernetes.io/part-of=dispatch-loadtest,dispatch-loadtest/run=lt-20261222t010101-ab12,"
if [ "$1 $2" = "get pods" ]; then
  labels+="dispatch-loadtest/role=runner,job-name=c1-d1-c1-runner,"
  found="c1-d1-c1-runner-a1b2c c1-d1-c1-runner-x7k2p" none=""
  [[ " $* " != *" --field-selector=status.phase=Running "* ]] || found=c1-d1-c1-runner-x7k2p
else
  claim() { printf '{"metadata": {"name": "%s"}, "spec": {"resources": {"requests": {"storage": "%s"}}}}' "$1" "$2"; }
  found="{\"items\": [$(claim c1-d1-c1-nats-js-c1-d1-c1-nats-0 10Gi), $(claim c1-d1-c1-r2-nats-js-c1-d1-c1-r2-nats-0 20Gi), $(claim c1-d1-c1-r2-nats-js-c1-d1-c1-r2-nats-1 20Gi), $(claim other-nats-js-other-nats-0 40Gi)]}"
  none='{"items": []}'
fi
IFS=, read -ra terms <<<"$4"
for term in "${terms[@]}"; do
  [[ $labels == *",$term,"* ]] && continue
  printf '%s\n' "$none"
  exit
done
printf '%s\n' "$found"
`

func TestCampaignReadsTheFlagsThatAConfigMapGives(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	for _, c := range []struct{ name, answer, wrong string }{
		{"given", `{"data":{"production-flags.json":"{\"instance\":\"example-prod\",\"read_at\":\"2026-12-18T06:10:00Z\",\"flags\":{\"max_connections\":\"500\"}}"}}`, ""},
		{"absent", "", ""},
		{"another key", `{"data":{"flags":"{}"}}`, "production-flags.json"},
		{"no flag", `{"data":{"production-flags.json":"{\"read_at\":\"2026-12-18T06:10:00Z\"}"}}`, "holds no read_at or no flag"},
	} {
		script := "#!/bin/sh\n[ \"$*\" = '-n example get configmap c1a2c-production-flags --ignore-not-found -o json' ] || { echo \"$*\" >&2; exit 1; }\ncat <<'EOF'\n" + c.answer + "\nEOF\n"
		if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		given, err := k.GivenFlags(t.Context(), "c1a2c-production-flags")
		switch {
		case c.wrong != "":
			if err == nil || !strings.Contains(err.Error(), c.wrong) {
				t.Errorf("%s: the flags are %+v with %v, want an error with %q", c.name, given, err, c.wrong)
			}
		case err != nil || (given != nil) != (c.answer != ""):
			t.Errorf("%s: the flags are %+v with %v", c.name, given, err)
		case given != nil && (given.Instance != "example-prod" || given.Flags["max_connections"] != "500" || given.ReadAt.IsZero()):
			t.Errorf("%s: the flags are %+v", c.name, given)
		}
	}
}

// Each object of a run's copy carries the id cluster.sh drew in the Job as its run label, and the
// Job's own name only ahead of its name, so the campaign finds a run's runner and claims by name.
func TestCampaignFindsARunsRunnerAndClaimsByTheNameItGaveTheJob(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(testRunKubectl), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	if pod, err := k.runner(t.Context(), "c1-d1-c1"); err != nil || pod != "c1-d1-c1-runner-x7k2p" {
		t.Errorf("the runner of c1-d1-c1 is %q with %v, want c1-d1-c1-runner-x7k2p", pod, err)
	}
	if pod, err := k.runner(t.Context(), "c1-d1-c2"); !errors.Is(err, errCampaignNoRunner) {
		t.Errorf("a run with no runner answered the pod %q with %v, want no runner", pod, err)
	}
	if paused, err := k.Paused(t.Context(), "c1-d1-c2"); paused || err != nil {
		t.Errorf("a run that went down answered paused %t with %v, want not paused", paused, err)
	}
	if step, err := k.Yield(t.Context(), "c1-d1-c2"); step != "" || err != nil {
		t.Errorf("a run with no runner answered a yield with the step %q and %v, want none", step, err)
	}
	if asked, err := k.SwapAsked(t.Context(), "c1-d1-c2"); asked || err != nil {
		t.Errorf("a run with no runner answered that it asked for its swap %t with %v, want not", asked, err)
	}
	room, err := k.Room(t.Context(), []string{"c1-d1-c1", "c1-d1-c1-r2", "c1-d1-c2"})
	want := map[string]campaignClaims{"c1-d1-c1": {Bytes: 10 << 30, Count: 1}, "c1-d1-c1-r2": {Bytes: 40 << 30, Count: 2}}
	if err != nil || !maps.Equal(room.Bound, want) {
		t.Errorf("the runs hold the claims %+v with %v, want %+v", room.Bound, err, want)
	}
	for line, free := range map[string]float64{quotaCPU: 191.95, quotaMemory: 776<<30 - 501888<<20, quotaPods: 12, quotaServices: 53, quotaStorage: 214 << 30} {
		if l, ok := room.Lines[line]; !ok || math.Abs(l.Free-free) > 1e-6 {
			t.Errorf("the quotas leave %+v of %s, want %g: the least of each quota that counts a run's pods", l, line, free)
		}
	}
	if len(room.Lines) != 5 || room.Storage == nil || *room.Storage != 214<<30 || room.Claims != nil {
		t.Errorf("the room is %+v, want the five lines that the quotas set", room)
	}
	used := map[string]campaignAsk{"c1-d1-c1": {quotaCPU: 20.55, quotaMemory: 20<<30 + 512<<20, quotaPods: 2, quotaServices: 2}, "c1-d1-c1-r2": {quotaCPU: 2, quotaMemory: 2 << 30, quotaPods: 1}}
	if !maps.EqualFunc(room.Used, used, func(a, b campaignAsk) bool {
		return maps.EqualFunc(a, b, func(a, b float64) bool { return math.Abs(a-b) < 1e-6 })
	}) {
		t.Errorf("the runs take %+v of the quota, want %+v", room.Used, used)
	}
}

// Today's profile and the mix are over what one Secret holds as plain JSON, and the campaign
// gives its Jobs the profile gzipped under the sha256 its calibration recorded.
func TestCampaignKeepsAProfileItsJobsCanCarry(t *testing.T) {
	src := filepath.Join(t.TempDir(), "profile.json")
	p := testNeighbourProfile(nil, nil)
	p.Databases[0].Gaps = []string{strings.Repeat("a statement of the replayed hour ", campaignJobFilesLimit/32)}
	writeTestNeighbourProfile(t, src, p)
	kept, err := keepGzipped(src, filepath.Join(t.TempDir(), "profile.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	plain, plainSum, err := readNeighbourProfile(src)
	if err != nil {
		t.Fatal(err)
	}
	got, sum, err := readNeighbourProfile(kept)
	if err != nil || sum != plainSum || !reflect.DeepEqual(got, plain) {
		t.Errorf("the kept profile reads with sha256 %s and %v, want the plain one's %s and its content", sum, err, plainSum)
	}
	for path, carried := range map[string]bool{src: false, kept: true} {
		c := &campaign{st: &campaignState{}, table: shapeTable{Shapes: []tableShape{{Case: shapeShared}}}}
		c.st.Config.NeighbourProfile = path
		if err := c.refuseUncarriedRunFiles(); (err == nil) != carried {
			t.Errorf("the profile %s ended the check with %v, want it carried: %t", filepath.Base(path), err, carried)
		}
	}
}

// A read of the namespace asks again while the API server does not answer, and at once gives an answer
// that is no fault of the network's.
func TestCampaignAsksTheAPIServerAgainWhereItDidNotAnswer(t *testing.T) {
	bin := t.TempDir()
	script := "#!/usr/bin/env bash\necho x >>" + filepath.Join(bin, "calls") + "\nread -r fault <" + filepath.Join(bin, "fault") + `
[ "$(wc -l <"${0%/*}/calls")" -gt 2 ] && [[ $fault != *NotFound* ]] && { echo '{"status": {"conditions": [{"type": "Complete", "status": "True"}]}}'; exit; }
echo "$fault" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	wait := kubectlRetryWait
	kubectlRetryWait = time.Millisecond
	defer func() { kubectlRetryWait = wait }()
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	for fault, want := range map[string]struct {
		state string
		calls int
	}{
		"Unable to connect to the server: net/http: TLS handshake timeout":                            {jobSucceeded, 3},
		"The connection to the server 10.0.0.1 was refused - did you specify the right host or port?": {jobSucceeded, 3},
		"Error from server (InternalError): an error on the server":                                   {jobSucceeded, 3},
		`Error from server (NotFound): jobs.batch "c1-d1-c1" not found`:                               {jobAbsent, 1},
	} {
		for file, text := range map[string]string{"fault": fault + "\n", "calls": ""} {
			if err := os.WriteFile(filepath.Join(bin, file), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := k.Status(t.Context(), "c1-d1-c1")
		calls, readErr := os.ReadFile(filepath.Join(bin, "calls"))
		if err != nil || readErr != nil || got.State != want.state || bytes.Count(calls, []byte("x")) != want.calls {
			t.Errorf("after %q the Job is %+v with %v on %d calls, want %s on %d", fault, got, err, bytes.Count(calls, []byte("x")), want.state, want.calls)
		}
	}
}

// campaign-end.sh reads the annotation, so its name and form are one with that script's.
func TestTheReadyMarkIsAnAnnotationOfTheCopysJob(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nprintf '%s|' \"$@\" >\"$0.call\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	err := k.MarkReady(t.Context(), "c1-d1-c1", "example-scratch-prepared-c1-d1-c1-abc123", 4.266)
	call, readErr := os.ReadFile(filepath.Join(bin, "kubectl.call"))
	if want := "-n|example|annotate|job|c1-d1-c1|dispatch-loadtest/ready-copy=example-scratch-prepared-c1-d1-c1-abc123 4.27|--overwrite|"; err != nil || readErr != nil || string(call) != want {
		t.Errorf("a ready copy's mark is %q with %v and %v, want %q", call, err, readErr, want)
	}
}

func TestCampaignStartsTheEndOfEachCopyAndRunBeforeItsJob(t *testing.T) {
	bin := t.TempDir()
	kubectl, cluster := filepath.Join(bin, "kubectl"), filepath.Join(bin, "cluster.sh")
	for file, text := range map[string]string{
		kubectl: "#!/usr/bin/env bash\necho \"$*\" >>\"$0.log\"\ncase \" $* \" in *\" delete \"*) rm -f \"$0.made\" ;; *jsonpath*) echo 1 ;; *' logs '*) cat \"$0.announcement\" ;; *) cat \"$0.made\" 2>/dev/null || true ;; esac\n",
		cluster: "#!/usr/bin/env bash\n(IFS=$'\\t'; printf '%s\\n' \"$*\" >>\"$0.calls\")\necho \"number $LOADTEST_LOG_RUN\" >>\"$0.numbers\"\nwhile [ \"$1\" != --name ]; do shift; done\necho \"$2\"\n",
	} {
		if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	k := kubeCampaignCluster{cfg: campaignConfig{ClusterSh: cluster, Namespace: "example-ns", Image: "example.invalid/loadtest" + testDigest, JobDeadline: campaignDuration(36 * time.Hour)}, dir: bin}
	create := func(args ...string) [][]string {
		t.Helper()
		_ = os.Remove(cluster + ".calls")
		if err := k.Create(t.Context(), "c1-d1-w1-r1", args, "i0002-7"); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(cluster + ".calls")
		if err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		for line := range strings.Lines(string(b)) {
			calls = append(calls, strings.Split(strings.TrimSuffix(line, "\n"), "\t"))
		}
		return calls
	}
	life := time.Now().Add(35 * time.Hour).UTC().Truncate(time.Second)
	if err := os.WriteFile(kubectl+".announcement", []byte("end-run: deletes what is left of c1-d1-w1-r1's run at "+stampUTC(life.Add(20*time.Minute))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := []string{campaignRoleShape, "--namespace", "example-ns", "--delete-after", stampUTC(life)}

	calls := create(run...)
	if len(calls) != 2 || argAfterFlag(calls[0], "--name") != "c1-d1-w1-r1-end" || argAfterFlag(calls[1], "--name") != "c1-d1-w1-r1" {
		t.Fatalf("a run's create made %q, want its end-run Job and then its own", calls)
	}
	if got := calls[1][slices.Index(calls[1], "--")+1:]; !slices.Equal(got, run) {
		t.Errorf("the run's Job runs %q, want %q", got, run)
	}
	if b, err := os.ReadFile(cluster + ".numbers"); err != nil || string(b) != "number \nnumber i0002-7\n" {
		t.Errorf("cluster.sh had the numbers %q (%v), want the run's for its own Job and none for its end-run Job", b, err)
	}
	cmd := exec.Command("bash", append([]string{"cluster/cluster.sh"}, slices.DeleteFunc(slices.Clone(calls[0]), func(a string) bool { return a == "--create" })...)...)
	cmd.Env = append(os.Environ(), "LEGION_ISSUE=EXAMPLE-2", "LOADTEST_CLUSTER_ROOT="+t.TempDir())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run-job refused the campaign's end-run Job %q: %v", calls[0], err)
	}
	var list struct {
		Items []struct {
			Spec struct {
				BackoffLimit int `json:"backoffLimit"`
				Template     struct {
					Spec struct {
						Containers []struct {
							Args []string `json:"args"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("run-job printed %d objects (%v), want the end-run Job alone:\n%s", len(list.Items), err, out)
	}
	job := list.Items[0].Spec
	want := []string{"end-run", "--namespace", "example-ns", "--job", "c1-d1-w1-r1", "--at", stampUTC(life.Add(20 * time.Minute))}
	if job.BackoffLimit != 5 || !slices.Equal(job.Template.Spec.Containers[0].Args, want) {
		t.Errorf("the end-run Job starts %d further pods and runs %q, want 5 and %q", job.BackoffLimit, job.Template.Spec.Containers[0].Args, want)
	}

	for _, c := range []struct {
		what, at, condition string
		made                int
	}{
		{"after one that was cut off between the two Jobs", want[len(want)-1], "", 1},
		{"beside an earlier run's end-run Job that still waits", stampUTC(life.Add(-time.Hour)), "", 2},
		{"beside an end-run Job that has ended", want[len(want)-1], `{"type": "Complete", "status": "True"}`, 2},
		{"beside an end-run Job that has failed", want[len(want)-1], `{"type": "Failed", "status": "True"}`, 2},
	} {
		args, err := json.Marshal(append(slices.Clone(want[:len(want)-1]), c.at))
		if err != nil {
			t.Fatal(err)
		}
		job := `{"spec": {"template": {"spec": {"containers": [{"args": ` + string(args) + `}]}}}, "status": {"conditions": [` + c.condition + `]}}`
		if err := os.WriteFile(kubectl+".made", []byte(job), 0o600); err != nil {
			t.Fatal(err)
		}
		calls := create(run...)
		if _, err := os.Stat(kubectl + ".made"); len(calls) != c.made || argAfterFlag(calls[len(calls)-1], "--name") != "c1-d1-w1-r1" || (err == nil) != (c.made == 1) {
			t.Errorf("a create %s made %q and left the old one %t, want %d Jobs, the run's last", c.what, calls, err == nil, c.made)
		}
		_ = os.Remove(kubectl + ".made")
	}
	if calls := create("instance", "--namespace", "example-ns", "delete", "example-instance"); len(calls) != 1 {
		t.Errorf("the delete of an instance made %q, want no end-run Job: it brings no pods up", calls)
	}
}

func TestCampaignMakesNoRunUntilItsCleanupIsReadyAndNamesTheRunAndTime(t *testing.T) {
	wait := campaignEndRunWait
	campaignEndRunWait = 100 * time.Millisecond
	t.Cleanup(func() { campaignEndRunWait = wait })
	for _, test := range []struct {
		name, ready, said string
		taken, reused     bool
	}{
		{"ready and named", "1", "correct", true, false},
		{"not ready", "0", "correct", false, false},
		{"no announcement", "1", "", false, false},
		{"another run", "1", "another", false, false},
		{"another time", "1", "old", false, false},
		{"reused ready", "1", "correct", true, true},
		{"reused not ready", "0", "correct", false, true},
		{"reused another time", "1", "old", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			bin := t.TempDir()
			kubectl, cluster := filepath.Join(bin, "kubectl"), filepath.Join(bin, "cluster.sh")
			life := time.Now().UTC().Truncate(time.Second).Add(5 * time.Hour)
			at := stampUTC(life.Add(20 * time.Minute))
			said := map[string]string{"correct": "end-run: deletes what is left of guarded-run's run at " + at,
				"another": "end-run: deletes what is left of other-run's run at " + at,
				"old":     "end-run: deletes what is left of guarded-run's run at " + stampUTC(life)}[test.said]
			if test.reused {
				args, err := json.Marshal([]string{"end-run", "--namespace", "example-ns", "--job", "guarded-run", "--at", at})
				if err != nil {
					t.Fatal(err)
				}
				made := `{"spec":{"template":{"spec":{"containers":[{"args":` + string(args) + `}]}}},"status":{}}`
				if err := os.WriteFile(kubectl+".made", []byte(made), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for file, text := range map[string]string{
				kubectl: "#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" >>\"$0.calls\"\ncase \" $* \" in\n" +
					" *' delete '*) touch \"$0.deleted\" ;;\n *' logs '*) printf '%s\\n' " + strconv.Quote(said) + " ;;\n" +
					" *jsonpath*) printf '%s' " + strconv.Quote(test.ready) + " ;;\n *) cat \"$0.made\" 2>/dev/null || true ;;\nesac\n",
				cluster: "#!/usr/bin/env bash\nwhile [ \"$1\" != --name ]; do shift; done\nprintf '%s\\n' \"$2\" >>\"$0.calls\"\necho \"$2\"\n",
			} {
				if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			k := kubeCampaignCluster{cfg: campaignConfig{ClusterSh: cluster, Namespace: "example-ns", Image: "example.invalid/loadtest" + testDigest, JobDeadline: campaignDuration(6 * time.Hour)}}
			err := k.Create(t.Context(), "guarded-run", []string{"shape", "--delete-after", stampUTC(life)}, "i0002-7")
			b, readErr := os.ReadFile(cluster + ".calls")
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			made := strings.Fields(string(b))
			wantMade := 1
			if test.reused {
				wantMade = 0
			}
			if test.taken {
				reads, _ := os.ReadFile(kubectl + ".calls")
				if err != nil || len(made) != wantMade+1 || made[len(made)-1] != "guarded-run" ||
					!bytes.Contains(reads, []byte(" logs ")) || !bytes.Contains(reads, []byte("jsonpath=")) {
					t.Errorf("ready cleanup: made %v, error %v, reads %s", made, err, reads)
				}
			} else if _, deleted := os.Stat(kubectl + ".deleted"); err == nil || len(made) != wantMade || deleted != nil ||
				!strings.Contains(err.Error(), "guarded-run-end") || !strings.Contains(err.Error(), "guarded-run") {
				t.Errorf("unready cleanup: made %v, error %v, deleted %v; want cleanup alone, deleted, and both names", made, err, deleted == nil)
			}
		})
	}
}
