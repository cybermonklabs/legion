package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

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

// bedResults is `dispatch results --issue INFRA-7159` with c-copy between two other checks.
const bedResults = `Checks of INFRA-7159:

- c-copy (before_merge). Compared with the heads of 2 open pull requests. A pass stands: no, as 0 of 2 heads read yes.
  The check's words: The copy holds production's dump scaled to the counts of the root's R1.
  No result is recorded for this check.

- c-series (before_merge). Compared with the heads of 2 open pull requests. A pass stands: yes, as 2 of 2 heads read yes.
`

// runBed runs continuation-run.sh bed with a kubectl answering fixtures, a dispatch answering
// bedResults and a gcloud that answers bedDisks and copies each file it is given into an uploads
// directory, under env; it answers the uploads directory, the command's output and its exit status.
func runBed(t *testing.T, fixtures map[string]string, env []string, args ...string) (string, string, int) {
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
			set.into.WriteString("  " + shellQuote(call) + ") cat " + shellQuote(file) + " ;;\n")
		}
	}
	uploads := t.TempDir()
	tools := writeFakeTools(t, map[string]string{
		"kubectl":  "case \"$*\" in\n" + cases.String() + "  *) echo \"fake kubectl: no answer for: $*\" >&2; exit 1 ;;\nesac\n",
		"dispatch": "[ \"$*\" = 'results --issue INFRA-7159' ] || exit 1\ncat <<'EOF'\n" + bedResults + "EOF\n",
		"gcloud": "if [ \"$1 $2 $3\" = 'compute disks list' ]; then\n  shift 3\n  case \"$*\" in\n" + disks.String() + "  *) exit 1 ;;\n  esac\n  exit 0\nfi\n" +
			"[ \"$1 $2 $3\" = 'storage cp --quiet' ] || exit 1\nprintf '%s\\n' \"$5\" >>" + shellQuote(filepath.Join(uploads, "destinations")) + "\ncp \"$4\" " + shellQuote(uploads) + "/\n",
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

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// TestTheContinuationBedRecordsWhatTheJobCannotRead holds continuation-run.sh bed, the submitter's
// record of the run's bed: from the Job's pod on a node, the node's instance type, machine family,
// zone and compute class, each claim's volume, storage class and the type, size, IOPS and
// throughput of its disk where its class's type is dynamic, the cluster's storage
// classes as kubectl prints them, and INFRA-7159's check c-copy with whether a pass of it stands,
// into bed.json and bed.txt in the run's prefix of the bucket. A Job whose pod has no node yet, and
// a run with no name, end with 2 and copy nothing.
func TestTheContinuationBedRecordsWhatTheJobCannotRead(t *testing.T) {
	env := []string{"CONTINUATION_BUCKET=gs://example-bucket/out/infra-7641", "CONTINUATION_RUN=cost-22"}
	uploads, out, status := runBed(t, bedFixtures, env, "infra-7641-cost-x7k2p")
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
			Check      string `json:"check"`
			PassStands string `json:"pass_stands"`
			Reading    string `json:"reading"`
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
	if bed.Copy.Check != "c-copy" || bed.Copy.PassStands != "no" || !strings.HasPrefix(bed.Copy.Reading, "- c-copy (before_merge)") ||
		!strings.Contains(bed.Copy.Reading, "No result is recorded") || strings.Contains(bed.Copy.Reading, "c-series") {
		t.Errorf("bed.json's INFRA-7159 record is %+v, want c-copy's lines alone, a pass not standing", bed.Copy)
	}
	text, err := os.ReadFile(filepath.Join(uploads, "bed.txt"))
	if err != nil || !strings.Contains(string(text), "node: instance type c4d-highmem-32") ||
		!strings.Contains(string(text), "premium-rwo     pd.csi.storage.gke.io") || !strings.Contains(string(text), "a pass stands: no") {
		t.Errorf("bed.txt is %q (%v), want the node's instance type, kubectl get storageclass and c-copy's standing", text, err)
	}

	unscheduled := map[string]string{"-n builds get pods -l batch.kubernetes.io/job-name=infra-7641-cost-x7k2p -o json": `{"items": [
		{"metadata": {"name": "infra-7641-cost-x7k2p-aaaaa", "creationTimestamp": "2026-12-21T08:00:00Z"}, "spec": {}, "status": {"phase": "Pending"}}]}`}
	uploads, out, status = runBed(t, unscheduled, env, "infra-7641-cost-x7k2p")
	if _, err := os.Stat(filepath.Join(uploads, "destinations")); status != 2 || !strings.Contains(out, "has a node yet") || err == nil {
		t.Errorf("bed over a pod with no node exited %d and copied %v:\n%s\nwant 2, nothing copied", status, err == nil, out)
	}
	_, out, status = runBed(t, bedFixtures, []string{"CONTINUATION_BUCKET=gs://example-bucket/out/infra-7641", "CONTINUATION_RUN="}, "infra-7641-cost-x7k2p")
	if status != 2 || !strings.Contains(out, "CONTINUATION_RUN=''") {
		t.Errorf("bed with no run's name exited %d:\n%s\nwant 2, naming CONTINUATION_RUN", status, out)
	}
}

// TestTheContinuationCopyRunsTheLimitedCallerAndTheWritePhases runs continuation-run.sh's copy mode
// (run_copy) with its builds, its Dispatch, curl, psql, continuation-cost and the stack's loadgen
// faked: it mints the caller's token and the limited caller's, makes continuation-limited a
// restricted member of the copy's largest project, times that project's list with the limited
// caller's groups, runs the write phases on that project's issues once the judge gave a verdict,
// and puts checkpoint_timeout and max_wal_size back as postgresql.auto.conf held them.
func TestTheContinuationCopyRunsTheLimitedCallerAndTheWritePhases(t *testing.T) {
	source, err := os.ReadFile(continuationRunScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	work := t.TempDir()
	tools := writeFakeTools(t, map[string]string{
		"psql": `printf 'psql %s\n' "$*" >>"$TEST_WORK/calls.log"
[ -t 0 ] || cat >>"$TEST_WORK/calls.log"
case "$*" in
  *"select project_key from issues"*) echo INFRA ;;
  *pg_file_settings*) printf 'checkpoint_timeout\t\nmax_wal_size\t2GB\n' ;;
esac
`,
		"stack.sh": `printf 'stack.sh %s\n' "$*" >>"$TEST_WORK/calls.log"
echo 'continuation-writes: done'
`,
		"envoy-dispatch": "exec sleep 30\n",
	})
	script := definitions + `
set +E
trap - ERR
mode=copy work=$TEST_WORK out=$TEST_WORK/out bucket=gs://example-bucket/out/infra-7641/copy-1 caller=copy-caller cpus=2 node=gke-node-1
syncer="" own_dispatch="" cost_rc=0 writes_rc=0
sync_outputs() { :; }
pg_bin=$TEST_TOOLS
mkdir -p "$out"
setup_stack() {
  LOADTEST_ROOT=$work/root stack_json=$work/stack.json lt=$work/lt
  mkdir -p "$LOADTEST_ROOT/bin" "$lt"
  cp "$TEST_TOOLS/envoy-dispatch" "$LOADTEST_ROOT/bin/envoy-dispatch"
  cp "$TEST_TOOLS/stack.sh" "$lt/stack.sh"
  printf '{"ports": {"dispatch": 1}}' >"$stack_json"
}
curl() {
  local who=""
  printf 'curl %s\n' "$*" >>"$work/calls.log"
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
run_copy
`
	cmd := exec.Command("bash", writeIssueListHarness(t, t.TempDir(), script))
	cmd.Env = append(os.Environ(), "TEST_WORK="+work, "TEST_TOOLS="+tools, "CONTINUATION_DATABASE_URL=postgres://postgres:secret@db.internal.example:5432/dispatch")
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
		"X-Dispatch-User: copy-caller",
		"X-Dispatch-User: continuation-limited",
		"-v login=continuation-limited -v project=INFRA",
		"insert into project_access (project_key, principal_kind, principal, added_by, added_at)",
		"measure_cost http://127.0.0.1:1 " + work + "/secrets/pg-url " + work + "/secrets/token copy-caller " + work + "/out/dispatch.log -project INFRA -limited-token-file " + work + "/secrets/limited -limited-caller continuation-limited",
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
	if err := filepath.WalkDir(filepath.Join(work, "out"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "secret") {
			t.Errorf("%s, which goes to the bucket, holds the copy's password (%v)", path, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
