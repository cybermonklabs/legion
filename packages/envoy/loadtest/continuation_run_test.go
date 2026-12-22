package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

const continuationRunScript = "job/continuation-run.sh"

// writeFakeTools writes each tool of tools, a bash script body, as an executable in a new directory,
// and answers that directory.
func writeFakeTools(t *testing.T, tools map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range tools {
		if err := testexec.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// bedFixtures are what kubectl answers for the Job infra-7641-cost-x7k2p in builds: its two pods,
// the earlier on no node, the later on gke-c4d-1 with the claims pgdata and scratch; the node, a
// c4d-highmem-32; each claim's volume; and the cluster's storage classes, build-scratch among them,
// whose type is dynamic, so only the disk names its type (bedDisks).
var bedFixtures = map[string]string{
	"-n builds get pods -l batch.kubernetes.io/job-name=infra-7641-cost-x7k2p -o json": `{"items": [
		{"metadata": {"name": "infra-7641-cost-x7k2p-aaaaa", "creationTimestamp": "2026-12-21T08:00:00Z"}, "spec": {"volumes": []}, "status": {"phase": "Failed"}},
		{"metadata": {"name": "infra-7641-cost-x7k2p-bbbbb", "creationTimestamp": "2026-12-21T09:00:00Z"},
		 "spec": {"nodeName": "gke-c4d-1", "volumes": [{"name": "scratch", "ephemeral": {}}, {"name": "pgdata", "ephemeral": {}}, {"name": "tmp", "emptyDir": {}}]},
		 "status": {"phase": "Running", "startTime": "2026-12-21T09:00:05Z"}}]}`,
	"get node gke-c4d-1 -o json": `{"metadata": {"name": "gke-c4d-1", "labels": {"node.kubernetes.io/instance-type": "c4d-highmem-32",
		"cloud.google.com/machine-family": "c4d", "topology.kubernetes.io/zone": "us-central1-a", "cloud.google.com/compute-class": "build-nosandbox-c4d"}}}`,
	"-n builds get pvc infra-7641-cost-x7k2p-bbbbb-scratch -o json": `{"spec": {"volumeName": "pvc-1111"}, "status": {"capacity": {"storage": "60Gi"}}}`,
	"-n builds get pvc infra-7641-cost-x7k2p-bbbbb-pgdata -o json":  `{"spec": {"volumeName": "pvc-2222"}, "status": {"capacity": {"storage": "200Gi"}}}`,
	"get pv pvc-1111 -o json": `{"metadata": {"name": "pvc-1111"}, "spec": {"storageClassName": "build-scratch",
		"csi": {"driver": "pd.csi.storage.gke.io", "volumeHandle": "projects/example-project/zones/us-central1-a/disks/pvc-1111"}}}`,
	"get pv pvc-2222 -o json": `{"metadata": {"name": "pvc-2222"}, "spec": {"storageClassName": "build-scratch",
		"csi": {"driver": "pd.csi.storage.gke.io", "volumeHandle": "projects/example-project/zones/us-central1-a/disks/pvc-2222"}}}`,
	"get storageclass build-scratch -o json": `{"metadata": {"name": "build-scratch"}, "provisioner": "pd.csi.storage.gke.io", "parameters": {"type": "dynamic"}}`,
	"get storageclass": "NAME            PROVISIONER             RECLAIMPOLICY   VOLUMEBINDINGMODE      ALLOWVOLUMEEXPANSION   AGE\n" +
		"build-scratch   pd.csi.storage.gke.io   Delete          WaitForFirstConsumer   true                   90d\n" +
		"premium-rwo     pd.csi.storage.gke.io   Delete          WaitForFirstConsumer   true                   400d\n",
	"get storageclass -o json": `{"items": [
		{"metadata": {"name": "build-scratch"}, "provisioner": "pd.csi.storage.gke.io", "parameters": {"type": "dynamic"}},
		{"metadata": {"name": "premium-rwo", "annotations": {"storageclass.kubernetes.io/is-default-class": "true"}}, "provisioner": "pd.csi.storage.gke.io", "parameters": {"type": "pd-ssd"}}]}`,
}

// bedDisks are what gcloud compute disks list answers for each claim's disk, as Compute Engine
// writes its numbers: as strings.
var bedDisks = map[string]string{
	"--project example-project --filter=name=pvc-1111 AND zone:us-central1-a --format=json": `[{"name": "pvc-1111", "type": "https://www.googleapis.com/compute/v1/projects/example-project/zones/us-central1-a/diskTypes/hyperdisk-balanced", "sizeGb": "60", "provisionedIops": "3600", "provisionedThroughput": "290"}]`,
	"--project example-project --filter=name=pvc-2222 AND zone:us-central1-a --format=json": `[{"name": "pvc-2222", "type": "https://www.googleapis.com/compute/v1/projects/example-project/zones/us-central1-a/diskTypes/hyperdisk-balanced", "sizeGb": "200", "provisionedIops": "4200", "provisionedThroughput": "440"}]`,
}

// bedResults is `dispatch results --issue INFRA-7159 --json` in the shape Dispatch answers it, with
// c-copy, whose pass does not stand, between c-replay-judge and c-series, whose pass stands.
const bedResults = `{"issue": "INFRA-7159", "verification_artifact_id": "079e3c3b-55de-4241-a198-cf35b8b848e0", "checks": [
  {"block_id": "c-replay-judge", "ref": "dispatch://INFRA-7159/artifact/verification-md#b-c-replay-judge", "issue_key": "INFRA-7159",
   "artifact_id": "079e3c3b-55de-4241-a198-cf35b8b848e0", "text": "The replay matches production's mix, and the judge fails a missed limit.",
   "when": "before_merge", "surface": "cli", "run": "In a Job, replay the mix at multiple 1.", "negative_control": "The run without the delay.",
   "serves": ["dispatch://INFRA-7159/spec#b-r-replay"], "version": 27, "sha256": "5992d90541843349e80276212629542ef5803c8b6954f552a8c0ee1033e1332e",
   "results": [], "compared_with": [], "pass_stands": {"answer": "no", "reason": "no_result"}},
  {"block_id": "c-copy", "ref": "dispatch://INFRA-7159/artifact/verification-md#b-c-copy", "issue_key": "INFRA-7159",
   "artifact_id": "079e3c3b-55de-4241-a198-cf35b8b848e0", "text": "The copy holds production's dump scaled to the counts of the root's R1.",
   "when": "before_merge", "surface": "cli", "run": "Dump production and restore it at multiple 10.", "negative_control": "A copy at multiple 1 fails.",
   "serves": ["dispatch://INFRA-7159/spec#b-r-copy"], "version": 33, "sha256": "80095abcd22982ccf034f9c3e41d86250ed0b1c025f803e40870ec9356eb73fa",
   "results": [],
   "compared_with": [
     {"kind": "pull_request", "repo": "example/infra", "commit": "562a7b06f3b1d7d1124e33a99a6a2ca862ea17ea", "pull_request": 13773,
      "learned_at": {"at": "2026-12-21T18:43:48.662231Z", "kind": "read_at"}},
     {"kind": "pull_request", "commit": "7a18325f34ad544cae8842c1ef4daab36d62340d", "pull_request": 6800,
      "learned_at": {"at": "2026-12-21T17:55:32.683242Z", "kind": "read_at"}}],
   "pass_stands": {"answer": "no", "subjects": [
     {"basis": {"kind": "pull_request", "repo": "example/infra", "commit": "562a7b06f3b1d7d1124e33a99a6a2ca862ea17ea", "pull_request": 13773,
       "learned_at": {"at": "2026-12-21T18:43:48.662231Z", "kind": "read_at"}}, "answer": "no", "reason": "no_result"},
     {"basis": {"kind": "pull_request", "commit": "7a18325f34ad544cae8842c1ef4daab36d62340d", "pull_request": 6800,
       "learned_at": {"at": "2026-12-21T17:55:32.683242Z", "kind": "read_at"}}, "answer": "no", "reason": "no_result"}]}},
  {"block_id": "c-series", "ref": "dispatch://INFRA-7159/artifact/verification-md#b-c-series", "issue_key": "INFRA-7159",
   "artifact_id": "079e3c3b-55de-4241-a198-cf35b8b848e0", "text": "The series reads every step.", "when": "before_merge", "surface": "cli",
   "run": "Run the series.", "negative_control": "A step left out fails.", "serves": ["dispatch://INFRA-7159/spec#b-r-series"], "version": 3,
   "sha256": "294733e40405e2cb74facd42ae66e936486b1d60fbbc0645907ab7826d1280a3",
   "results": [{"id": "cf9e312d-46b9-4920-9a70-f616a9dfc117", "check_block_id": "c-series", "role": "tester", "verdict": "pass",
     "commit_sha": "49cc2b3c2a89cca0ef62178d07f92131919a1908"}],
   "compared_with": [], "pass_stands": {"answer": "yes", "roles": ["tester"]}}]}`

// bedResultsWith answers bedResults with edit applied to its check c-copy.
func bedResultsWith(t *testing.T, edit func(check map[string]any)) string {
	t.Helper()
	var results map[string]any
	if err := json.Unmarshal([]byte(bedResults), &results); err != nil {
		t.Fatal(err)
	}
	for _, c := range results["checks"].([]any) {
		if check := c.(map[string]any); check["block_id"] == "c-copy" {
			edit(check)
		}
	}
	raw, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runBed runs continuation-run.sh bed with a kubectl answering fixtures, a dispatch answering results
// and a gcloud that answers bedDisks and copies each file it is given into an uploads directory,
// under env; it answers the uploads directory, the command's output and its exit status.
func runBed(t *testing.T, fixtures map[string]string, results string, env []string, args ...string) (string, string, int) {
	t.Helper()
	answers := t.TempDir()
	var cases, disks strings.Builder
	n := 0
	for _, set := range []struct {
		answers map[string]string
		into    *strings.Builder
	}{{fixtures, &cases}, {bedDisks, &disks}} {
		for call, answer := range set.answers {
			n++
			file := filepath.Join(answers, "answer-"+strconv.Itoa(n))
			if err := os.WriteFile(file, []byte(answer), 0o600); err != nil {
				t.Fatal(err)
			}
			set.into.WriteString("  " + shellword.Word(call) + ") cat " + shellword.Word(file) + " ;;\n")
		}
	}
	resultsFile := filepath.Join(answers, "results.json")
	if err := os.WriteFile(resultsFile, []byte(results), 0o600); err != nil {
		t.Fatal(err)
	}
	uploads := t.TempDir()
	tools := writeFakeTools(t, map[string]string{
		"kubectl":  "case \"$*\" in\n" + cases.String() + "  *) echo \"fake kubectl: no answer for: $*\" >&2; exit 1 ;;\nesac\n",
		"dispatch": "[ \"$*\" = 'results --issue INFRA-7159 --json' ] || exit 1\ncat " + shellword.Word(resultsFile) + "\n",
		"gcloud": "if [ \"$1 $2 $3\" = 'compute disks list' ]; then\n  shift 3\n  case \"$*\" in\n" + disks.String() + "  *) exit 1 ;;\n  esac\n  exit 0\nfi\n" +
			"[ \"$1 $2 $3\" = 'storage cp --quiet' ] || exit 1\nprintf '%s\\n' \"$5\" >>" + shellword.Word(filepath.Join(uploads, "destinations")) + "\ncp \"$4\" " + shellword.Word(uploads) + "/\n",
	})
	cmd := exec.Command("bash", append([]string{continuationRunScript, "bed"}, args...)...)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + tools + ":" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}, env...)...)
	out, err := cmd.CombinedOutput()
	status := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return uploads, string(out), status
}

// TestTheContinuationBedRecordsWhatTheJobCannotRead holds continuation-run.sh bed, the submitter's
// record of the run's bed: from the Job's pod on a node, the node's instance type, machine family,
// zone and compute class, each claim's volume, storage class and the type, size, IOPS and
// throughput of its disk where its class's type is dynamic, the cluster's storage
// classes as kubectl prints them, and INFRA-7159's check c-copy as `dispatch results --json` gives
// it, with whether a pass of it stands, into bed.json and bed.txt in the run's prefix of the bucket.
// A reading that names no check c-copy, or gives it no pass_stands.answer, ends with 1, and a Job
// whose pod has no node yet, and a run with no name, with 2, each copying nothing.
func TestTheContinuationBedRecordsWhatTheJobCannotRead(t *testing.T) {
	env := []string{"CONTINUATION_BUCKET=gs://example-bucket/out/infra-7641", "CONTINUATION_RUN=cost-22"}
	uploads, out, status := runBed(t, bedFixtures, bedResults, env, "infra-7641-cost-x7k2p")
	if status != 0 {
		t.Fatalf("bed exited %d:\n%s", status, out)
	}
	destinations, err := os.ReadFile(filepath.Join(uploads, "destinations"))
	if err != nil || string(destinations) != "gs://example-bucket/out/infra-7641/cost-22/bed.json\ngs://example-bucket/out/infra-7641/cost-22/bed.txt\n" {
		t.Errorf("bed copied to %q (%v), want bed.json and bed.txt in the run's prefix", destinations, err)
	}
	raw, err := os.ReadFile(filepath.Join(uploads, "bed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bed struct {
		Run  string                           `json:"run"`
		Pod  struct{ Name, StartTime string } `json:"pod"`
		Node struct {
			Name          string `json:"name"`
			InstanceType  string `json:"instance_type"`
			MachineFamily string `json:"machine_family"`
			Zone          string `json:"zone"`
			ComputeClass  string `json:"compute_class"`
		} `json:"node"`
		Volumes []struct {
			Volume, Claim, Capacity string
			PV                      string `json:"persistent_volume"`
			StorageClass            string `json:"storage_class"`
			ClassType               string `json:"class_type"`
			Disk                    struct {
				Type                  string `json:"type"`
				SizeGB                int    `json:"size_gb"`
				ProvisionedIOPS       int    `json:"provisioned_iops"`
				ProvisionedThroughput int    `json:"provisioned_throughput"`
			} `json:"disk"`
		} `json:"volumes"`
		StorageClasses []struct {
			Name       string            `json:"name"`
			Parameters map[string]string `json:"parameters"`
			Default    bool              `json:"default"`
		} `json:"storage_classes"`
		Copy struct {
			Check      string          `json:"check"`
			PassStands string          `json:"pass_stands"`
			Reading    json.RawMessage `json:"reading"`
		} `json:"infra_7159_copy"`
	}
	if err := json.Unmarshal(raw, &bed); err != nil {
		t.Fatalf("bed.json: %v\n%s", err, raw)
	}
	if bed.Run != "cost-22" || bed.Pod.Name != "infra-7641-cost-x7k2p-bbbbb" || bed.Node.Name != "gke-c4d-1" || bed.Node.InstanceType != "c4d-highmem-32" ||
		bed.Node.MachineFamily != "c4d" || bed.Node.Zone != "us-central1-a" || bed.Node.ComputeClass != "build-nosandbox-c4d" {
		t.Errorf("bed.json names the run %s, the pod %s and the node %+v, want cost-22, the pod on a node and its c4d-highmem-32 in us-central1-a of build-nosandbox-c4d",
			bed.Run, bed.Pod.Name, bed.Node)
	}
	var volumes []string
	for _, v := range bed.Volumes {
		volumes = append(volumes, fmt.Sprintf("%s %s %s %s %s %s %s %d %d %d", v.Volume, v.Claim, v.Capacity, v.PV, v.StorageClass, v.ClassType,
			v.Disk.Type, v.Disk.SizeGB, v.Disk.ProvisionedIOPS, v.Disk.ProvisionedThroughput))
	}
	if want := []string{
		"scratch infra-7641-cost-x7k2p-bbbbb-scratch 60Gi pvc-1111 build-scratch dynamic hyperdisk-balanced 60 3600 290",
		"pgdata infra-7641-cost-x7k2p-bbbbb-pgdata 200Gi pvc-2222 build-scratch dynamic hyperdisk-balanced 200 4200 440",
	}; !reflect.DeepEqual(volumes, want) {
		t.Errorf("bed.json's volumes are %q, want %q", volumes, want)
	}
	if len(bed.StorageClasses) != 2 || bed.StorageClasses[1].Name != "premium-rwo" || bed.StorageClasses[1].Parameters["type"] != "pd-ssd" || !bed.StorageClasses[1].Default {
		t.Errorf("bed.json's storage classes are %+v, want build-scratch and premium-rwo, the default, of pd-ssd", bed.StorageClasses)
	}
	var results struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal([]byte(bedResults), &results); err != nil {
		t.Fatal(err)
	}
	var copyCheck, reading map[string]any
	for _, check := range results.Checks {
		if check["block_id"] == "c-copy" {
			copyCheck = check
		}
	}
	if err := json.Unmarshal(bed.Copy.Reading, &reading); err != nil || bed.Copy.Check != "c-copy" || bed.Copy.PassStands != "no" || !reflect.DeepEqual(reading, copyCheck) {
		t.Errorf("bed.json's INFRA-7159 record is the check %s, a pass standing %q, read as %s (%v); want c-copy's object of the results alone, a pass not standing",
			bed.Copy.Check, bed.Copy.PassStands, bed.Copy.Reading, err)
	}
	wantCopy := "dispatch://INFRA-7159, its check c-copy: a pass stands: no\n" +
		"  The check's words: The copy holds production's dump scaled to the counts of the root's R1.\n" +
		"  example/infra#13773 at 562a7b06f3b1d7d1124e33a99a6a2ca862ea17ea: no, no_result\n" +
		"  #6800 at 7a18325f34ad544cae8842c1ef4daab36d62340d: no, no_result\n" +
		"  Results recorded: 0\n\nkubectl get storageclass:\n"
	text, err := os.ReadFile(filepath.Join(uploads, "bed.txt"))
	if err != nil || !strings.Contains(string(text), "node: instance type c4d-highmem-32") ||
		!strings.Contains(string(text), "premium-rwo     pd.csi.storage.gke.io") || !strings.Contains(string(text), wantCopy) {
		t.Errorf("bed.txt is %q (%v), want the node's instance type, kubectl get storageclass and c-copy's lines %q", text, err, wantCopy)
	}

	for _, tc := range []struct{ name, results, why string }{
		{"no check c-copy", bedResultsWith(t, func(check map[string]any) { check["block_id"] = "c-copy-sizing" }), "names no check c-copy"},
		{"no pass_stands.answer", bedResultsWith(t, func(check map[string]any) { delete(check["pass_stands"].(map[string]any), "answer") }),
			"gives the check c-copy no pass_stands.answer"},
	} {
		uploads, out, status = runBed(t, bedFixtures, tc.results, env, "infra-7641-cost-x7k2p")
		if _, err := os.Stat(filepath.Join(uploads, "destinations")); status != 1 || !strings.Contains(out, tc.why) || err == nil {
			t.Errorf("bed over a reading of INFRA-7159 with %s exited %d and copied %v:\n%s\nwant 1, naming it, nothing copied", tc.name, status, err == nil, out)
		}
	}

	unscheduled := map[string]string{"-n builds get pods -l batch.kubernetes.io/job-name=infra-7641-cost-x7k2p -o json": `{"items": [
		{"metadata": {"name": "infra-7641-cost-x7k2p-aaaaa", "creationTimestamp": "2026-12-21T08:00:00Z"}, "spec": {}, "status": {"phase": "Pending"}}]}`}
	uploads, out, status = runBed(t, unscheduled, bedResults, env, "infra-7641-cost-x7k2p")
	if _, err := os.Stat(filepath.Join(uploads, "destinations")); status != 2 || !strings.Contains(out, "has a node yet") || err == nil {
		t.Errorf("bed over a pod with no node exited %d and copied %v:\n%s\nwant 2, nothing copied", status, err == nil, out)
	}
	_, out, status = runBed(t, bedFixtures, bedResults, []string{"CONTINUATION_BUCKET=gs://example-bucket/out/infra-7641", "CONTINUATION_RUN="}, "infra-7641-cost-x7k2p")
	if status != 2 || !strings.Contains(out, "CONTINUATION_RUN=''") {
		t.Errorf("bed with no run's name exited %d:\n%s\nwant 2, naming CONTINUATION_RUN", status, out)
	}
}

// TestTheContinuationCopyRunsTheLimitedCallerAndTheWritePhases runs continuation-run.sh's copy mode
// (run_copy) with its builds, its Dispatch, curl, psql, continuation-cost and the stack's loadgen
// faked: it starts the stack, whose listener the copy's Dispatch reads its route roster from, and
// gives that Dispatch the copy's URL, its agent token and the listener's bearer in its environment
// alone; it builds issues_rank_list_order again on the copy; it mints the caller's token and the
// limited caller's, makes continuation-limited a restricted member of the copy's largest project
// by the one statement the seed's limited_caller sends for person-2 on P01, with the login, the
// project and the lister as psql variables, times that project's list with the limited caller's
// groups and the checkpoints read from pg_control, records the run's updates of issues as the
// counters' growth across the timed phases, runs the write phases on that project's issues once
// the judge gave a verdict, and puts checkpoint_timeout and max_wal_size back as
// postgresql.auto.conf held them; and no command line holds the copy's password, which psql reads
// from a passfile, the agent token or the listener's bearer.
func TestTheContinuationCopyRunsTheLimitedCallerAndTheWritePhases(t *testing.T) {
	definitions := scriptDefinitions(t, continuationRunScript)
	work := t.TempDir()
	tools := writeFakeTools(t, map[string]string{
		"psql": `printf 'psql %s\n' "$*" >>"$TEST_WORK/calls.log"
[ -z "${PGPASSFILE:-}" ] || cp "$PGPASSFILE" "$TEST_WORK/passfile"
login=""
for arg; do case $arg in login=*) login=${arg#login=} ;; esac; done
if [ -n "$login" ]; then cat >"$TEST_WORK/member-$login.sql"; else [ -t 0 ] || cat >>"$TEST_WORK/calls.log"; fi
case "$*" in
  *"select project_key from issues"*) echo INFRA ;;
  *pg_file_settings*) printf 'checkpoint_timeout\t\nmax_wal_size\t2GB\n' ;;
  *n_tup_upd*) if [ -f "$TEST_WORK/out/cost.log" ]; then printf '1100\t1090\n'; else printf '100\t95\n'; fi ;;
esac
`,
		"stack.sh": `printf 'stack.sh %s\n' "$*" >>"$TEST_WORK/calls.log"
echo 'continuation-writes: done'
`,
		// The server's environment holds HOME, $TEST_WORK/dispatch-home, and none of the test's.
		"envoy-dispatch": "env >\"$HOME/../dispatch-env\"\nexec sleep 30\n",
	})
	script := definitions + `
set +E
trap - ERR
mode=copy work=$TEST_WORK out=$TEST_WORK/out bucket=gs://example-bucket/out/infra-7641/copy-1 caller=copy-caller cpus=2 node=gke-node-1
src=$TEST_WORK/src head_commit=0123456789abcdef0123456789abcdef01234567
syncer="" own_dispatch="" cost_rc=0 writes_rc=0
sync_outputs() { :; }
sleep() { :; }
env() {
  printf 'env %s\n' "$*" >>"$TEST_WORK/calls.log"
  command env "$@"
}
pg_bin=$TEST_TOOLS
mkdir -p "$out" "$src/packages/envoy/internal/dispatch/store/migrations"
printf 'create index concurrently issues_rank_list_order on issues (rank);\n' >"$src/packages/envoy/internal/dispatch/store/migrations/20261218234549_issues_rank_list_order.up.sql"
setup_stack() {
  LOADTEST_ROOT=$work/root stack_json=$work/stack.json lt=$work/lt
  mkdir -p "$LOADTEST_ROOT/bin" "$lt"
  cp "$TEST_TOOLS/envoy-dispatch" "$LOADTEST_ROOT/bin/envoy-dispatch"
  cp "$TEST_TOOLS/stack.sh" "$lt/stack.sh"
  printf '{"ports": {"dispatch": 1, "listener": 7}, "listener_token": "listener-bearer"}' >"$stack_json"
}
curl() {
  local who=""
  printf 'curl %s\n' "$*" >>"$work/calls.log"
  [[ $* != *healthz* || -f $work/dispatch-env ]] || return 7
  while (($#)); do
    case $1 in -H) [[ $2 != X-Dispatch-User:* ]] || who=${2#X-Dispatch-User: }; shift ;; esac
    shift
  done
  if [ -n "$who" ]; then printf '{"token": "token-of-%s"}' "$who"; else echo '{}'; fi
}
measure_cost() {
  printf 'measure_cost %s\n' "$*" >>"$work/calls.log"
  echo 'continuation-judge: PASS' >"$out/cost.log"
}
gcloud() { :; }
cgroup_reading() { echo fixture; }
copy_logs() { :; }
limited_caller 5432
run_copy
`
	cmd := exec.Command("bash", writeIssueListHarness(t, t.TempDir(), script))
	copyURL := (&url.URL{Scheme: "postgres", User: url.UserPassword("postgres", "pw:of-the-copy"), Host: "db.internal.example:5432", Path: "/dispatch"}).String()
	cmd.Env = append(os.Environ(), "TEST_WORK="+work, "TEST_TOOLS="+tools, "CONTINUATION_DATABASE_URL="+copyURL)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "continuation-run: copy pass") {
		t.Fatalf("run_copy: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(work, "calls.log"))
	if err != nil {
		t.Fatal(err)
	}
	calls := string(raw)
	for _, want := range []string{
		"stack.sh start",
		"-d postgres://postgres@db.internal.example:5432/dispatch -q -A -F \t -P footer=off -f " + work + "/sql/rank-index-build.sql",
		"X-Dispatch-User: copy-caller",
		"X-Dispatch-User: continuation-limited",
		`-v login=person-2 -v project=P01 -v added_by={"kind": "user", "id": "person-0"}`,
		`-v login=continuation-limited -v project=INFRA -v added_by={"kind": "user", "id": "copy-caller"}`,
		"measure_cost http://127.0.0.1:1 " + work + "/secrets/pg-url " + work + "/secrets/token copy-caller " + work + "/out/dispatch.log -project INFRA -limited-token-file " + work + "/secrets/limited -limited-caller continuation-limited -checkpoint-poll",
		"stack.sh loadgen continuation-writes -url http://127.0.0.1:1 -pg-file " + work + "/secrets/pg-url -project INFRA -out " + work + "/out/writes -node gke-node-1",
		"-c alter system reset checkpoint_timeout -c alter system set max_wal_size = '2GB' -c select pg_reload_conf()",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("the copy run made no call holding %q:\n%s", want, calls)
		}
	}
	if writes, restore := strings.Index(calls, "loadgen continuation-writes"), strings.Index(calls, "alter system reset checkpoint_timeout"); writes < 0 || restore < writes {
		t.Errorf("the copy run put the settings back at %d, before the write phases at %d:\n%s", restore, writes, calls)
	}
	environ, err := os.ReadFile(filepath.Join(work, "dispatch-env"))
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := os.ReadFile(filepath.Join(work, "secrets", "agent-token"))
	for _, want := range []string{
		"\nDATABASE_URL=" + copyURL + "\n",
		"\nENVOY_URL=http://127.0.0.1:7\n",
		"\nENVOY_TOKEN=listener-bearer\n",
		"\nENVOY_ACCOUNT_TOKEN_FILE=" + work + "/root/run/dispatch-listener-token\n",
		"\nDISPATCH_AGENT_TOKEN=" + strings.TrimSpace(string(agent)) + "\n",
	} {
		if len(strings.TrimSpace(string(agent))) < 16 || !strings.Contains("\n"+string(environ), want) {
			t.Errorf("the copy's Dispatch ran with an environment holding no %q:\n%s", strings.TrimSpace(want), environ)
		}
	}
	for _, secret := range []string{"of-the-copy", "listener-bearer", strings.TrimSpace(string(agent))} {
		if strings.Contains(calls, secret) {
			t.Errorf("a command line of the copy run holds %q:\n%s", secret, calls)
		}
	}
	if passfile, err := os.ReadFile(filepath.Join(work, "passfile")); err != nil || string(passfile) != "*:*:*:*:pw\\:of-the-copy\n" {
		t.Errorf("psql read the passfile %q (%v), want the copy's password for any host", passfile, err)
	}
	if updates, err := os.ReadFile(filepath.Join(work, "out", "issues-updates.tsv")); err != nil || string(updates) != "updates\theap_only\theap_only_percent\n1000\t995\t99.50\n" {
		t.Errorf("issues-updates.tsv holds %q (%v), want the 1000 updates and 995 heap-only ones of the timed phases", updates, err)
	}
	seed, seedErr := os.ReadFile(filepath.Join(work, "member-person-2.sql"))
	copied, copyErr := os.ReadFile(filepath.Join(work, "member-continuation-limited.sql"))
	if seedErr != nil || copyErr != nil || string(seed) != string(copied) ||
		!strings.Contains(string(copied), "insert into project_access (project_key, principal_kind, principal, added_by, added_at)") ||
		!strings.Contains(string(copied), "values (:'project', 'person', :'login', :'added_by'::jsonb, now())") {
		t.Errorf("limited_caller sent %q (%v) and copy_limited_caller %q (%v), want one statement of the variables login, project and added_by",
			seed, seedErr, copied, copyErr)
	}
	if err := filepath.WalkDir(filepath.Join(work, "out"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "of-the-copy") {
			t.Errorf("%s, which goes to the bucket, holds the copy's password (%v)", path, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
