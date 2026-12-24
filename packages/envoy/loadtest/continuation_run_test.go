package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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

// continuationPGBinEnv names the runfiles path of the pinned PostgreSQL 18's bin/postgres, which
// the loadtest_test target supplies with the archive's tree; without it the copy tests take the
// host's Debian install, as the Job's image has it.
const continuationPGBinEnv = "LOADTEST_PG_POSTGRES"

// continuationPGBin is the directory of initdb, pg_ctl and psql for the copy tests. The archive's
// programs load its own libpq from lib/ beside bin/ (continuationPGEnv).
func continuationPGBin() (string, error) {
	rel, ok := os.LookupEnv(continuationPGBinEnv)
	if !ok {
		return "/usr/lib/postgresql/18/bin", nil
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", fmt.Errorf("%s=%q names no file of the test's runfiles", continuationPGBinEnv, rel)
	}
	return filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))), nil
}

func continuationPGEnv(bin string) []string {
	return append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(bin, "..", "lib"))
}

func continuationPostgres(t *testing.T) (string, string) {
	t.Helper()
	bin, err := continuationPGBin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "initdb")); err != nil {
		testdb.SkipOutsideCI(t, "the copy safety tests need PostgreSQL 18's initdb, pg_ctl and psql: %v", err)
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Env = continuationPGEnv(bin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	run("initdb", "-D", data, "-U", "postgres", "--auth=trust", "--no-locale")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	options := fmt.Sprintf("-h 127.0.0.1 -p %d -c unix_socket_directories='' -c max_replication_slots=10 -c wal_level=replica", port)
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o", options, "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("host all copy_credential 127.0.0.1/32 scram-sha-256\nhost all all 127.0.0.1/32 trust\nlocal all all trust\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("pg_ctl", "-D", data, "reload")
	return bin, fmt.Sprintf("postgresql://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
}

func continuationShellCommand(t *testing.T, bin, dsn, body string) (*exec.Cmd, string) {
	t.Helper()
	work := t.TempDir()
	pgfile := filepath.Join(work, "pg-url")
	if err := os.WriteFile(pgfile, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	migration, err := fs.ReadFile(store.Migrations(), "migrations/20261218234549_issues_rank_list_order.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrationDir := filepath.Join(work, "src", "packages", "envoy", "internal", "dispatch", "store", "migrations")
	if err := os.MkdirAll(migrationDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migrationDir, "20261218234549_issues_rank_list_order.up.sql"), migration, 0o600); err != nil {
		t.Fatal(err)
	}
	loadtestDir := filepath.Join(work, "src", "packages", "envoy", "loadtest")
	if err := os.MkdirAll(loadtestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loadtestDir, "continuation-writes-capabilities.sql"), []byte(writesCapabilitiesStatement), 0o600); err != nil {
		t.Fatal(err)
	}
	script := scriptDefinitions(t, continuationRunScript) + `
work=$TEST_WORK out=$TEST_WORK/out src=$TEST_WORK/src head_commit=fixture mode=copy
pg_bin=$TEST_PGBIN pgfile=$TEST_WORK/pg-url
syncer="" own_dispatch="" bucket=""
mkdir -p "$out"
upload() { :; }
` + body
	path := filepath.Join(work, "run.sh")
	common, err := os.ReadFile("job/run-common.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "run-common.sh"), common, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "bash", path)
	env := os.Environ()
	if pgBin, err := continuationPGBin(); err == nil {
		env = continuationPGEnv(pgBin)
	}
	cmd.Env = append(env, "TEST_WORK="+work, "TEST_PGBIN="+bin)
	return cmd, work
}

func runContinuationShell(t *testing.T, bin, dsn, body string) (string, error, string) {
	t.Helper()
	cmd, work := continuationShellCommand(t, bin, dsn, body)
	out, err := cmd.CombinedOutput()
	return string(out), err, work
}

func TestContinuationCopyPostgresSafety(t *testing.T) {
	t.Parallel()
	bin, dsn := continuationPostgres(t)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	execute := func(sql string) {
		t.Helper()
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	execute(`
create role copy_credential login password 'copy-secret:@/ %';
create role copy_probe login replication;
create table issues (rank text, created_at timestamptz, key text, project_key text, status text);
insert into issues select n::text, now(), 'P-' || n, 'P', 'open' from generate_series(1, 1000) n;
create index issues_rank_list_order on issues (rank, created_at, key collate "C") include (project_key, status);
create table schema_migrations (version bigint primary key);
insert into schema_migrations values (20261218234549);
create schema walinspect;
create extension pg_walinspect schema walinspect;
grant usage on schema walinspect to copy_probe;
alter schema public owner to postgres;
revoke create on schema public from public;
grant usage, create on schema public to copy_probe;
alter table issues owner to copy_probe;
create table events (key text);
grant select on events to copy_probe;
create table issue_list_times (key text primary key, updated_at timestamptz, closed_at timestamptz);
alter table issue_list_times owner to copy_probe;
grant pg_checkpoint, pg_read_all_stats to copy_probe;
revoke execute on function pg_catalog.pg_create_physical_replication_slot(name, boolean, boolean),
  pg_catalog.pg_current_wal_lsn(), pg_catalog.pg_stat_force_next_flush(), pg_catalog.pg_stat_clear_snapshot() from public;
grant execute on function pg_catalog.pg_create_physical_replication_slot(name, boolean, boolean),
  pg_catalog.pg_current_wal_lsn(), pg_catalog.pg_stat_force_next_flush(), pg_catalog.pg_stat_clear_snapshot() to copy_probe;
grant execute on function walinspect.pg_get_wal_records_info(pg_lsn, pg_lsn),
  walinspect.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) to copy_probe;
`)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	probe := *parsed
	probe.User = url.User("copy_probe")
	var servingOID uint32
	var servingDefinition, ledger string
	readServing := func() (uint32, string, string) {
		t.Helper()
		var oid uint32
		var definition, migrations string
		err := db.QueryRow(ctx, `select 'issues_rank_list_order'::regclass::oid,
  pg_get_indexdef('issues_rank_list_order'::regclass),
  (select string_agg(version::text, ',' order by version) from schema_migrations)`).Scan(&oid, &definition, &migrations)
		if err != nil {
			t.Fatal(err)
		}
		return oid, definition, migrations
	}
	servingOID, servingDefinition, ledger = readServing()
	assertServing := func() {
		t.Helper()
		oid, definition, migrations := readServing()
		if oid != servingOID || definition != servingDefinition || migrations != ledger {
			t.Fatalf("serving index or ledger changed: oid=%d definition=%q migrations=%q", oid, definition, migrations)
		}
		var disposable int
		if err := db.QueryRow(ctx, `select count(*) from pg_class where relname like 'zz_continuation_rank_%'`).Scan(&disposable); err != nil || disposable != 0 {
			t.Fatalf("disposable indexes left: %d (%v)", disposable, err)
		}
	}

	t.Run("credential URI forms", func(t *testing.T) {
		credential := *parsed
		credential.User = url.User("copy_credential")
		secret := strings.ReplaceAll(url.QueryEscape("copy-secret:@/ %"), "+", "%20")
		for _, query := range []string{
			"password=" + secret,
			"password=wrong&password=" + secret,
			"pass%77ord=" + secret,
			"sslpassword=unused-secret&password=" + secret,
			"sslpass%77ord=first-secret&sslpassword=last-secret&pass%77ord=" + secret,
			"sslpassword=first-secret&sslpass%77ord=last-secret&password=" + secret,
		} {
			credential.RawQuery = "sslmode=disable&" + query
			tools := writeFakeTools(t, map[string]string{"psql": "printf '%s\\0' \"$@\" >\"$TEST_WORK/argv\"\nprintf '%s' \"$PGSERVICEFILE\" >\"$TEST_WORK/service-path\"\nexec " + shellword.Word(filepath.Join(bin, "psql")) + " \"$@\"\n"})
			out, err, work := runContinuationShell(t, tools, credential.String(), `pgfile_psql "$pgfile" -qAt -c 'select current_user'`)
			if err != nil || strings.TrimSpace(out) != "copy_credential" {
				t.Fatalf("credential query did not authenticate: %v\n%s", err, out)
			}
			argv, err := os.ReadFile(filepath.Join(work, "argv"))
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"postgresql://", "password=", "pass%77ord=", "copy-secret", "unused-secret", "last-secret", secret} {
				if strings.Contains(string(argv), forbidden) {
					t.Errorf("psql argv contains credential material %q", forbidden)
				}
			}
			service, err := os.ReadFile(filepath.Join(work, "service-path"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(string(service)); !os.IsNotExist(err) {
				t.Fatalf("private libpq service file survived its psql call: %v", err)
			}
		}
		credential.User = url.UserPassword("copy_credential", "copy-secret:@/ %")
		credential.RawQuery = "sslmode=disable&connect_timeout=3&application_name=copy@uri"
		out, err, _ := runContinuationShell(t, bin, credential.String(), `pgfile_psql "$pgfile" -qAt -c "select current_user || ':' || current_setting('application_name')"`)
		if err != nil || strings.TrimSpace(out) != "copy_credential:copy@uri" {
			t.Fatalf("userinfo credential and URI options, an @ of a query value among them: %v\n%s", err, out)
		}
		credential.User = url.User("copy_credential")
		credential.RawQuery = "sslmode=disable&password=wrong-password"
		out, err, _ = runContinuationShell(t, bin, credential.String(), `pgfile_psql "$pgfile" -qAt -c 'select current_user'`)
		if err == nil || strings.Contains(out, "wrong-password") || strings.Contains(out, credential.String()) {
			t.Fatalf("wrong password: err=%v output=%q", err, out)
		}
		credential.RawQuery = "sslmode=disable&password=private%invalid"
		out, err, _ = runContinuationShell(t, bin, credential.String(), `pgfile_psql "$pgfile" -qAt -c 'select current_user'`)
		if err == nil || strings.Contains(out, "private") {
			t.Fatalf("malformed credential: err=%v output=%q", err, out)
		}
		// A second unencoded @ before the URL's path, a ? or # before its @, a / in a password (which
		// can leave a port that is no number), an encoded : in a user, or a query's user=, host= or
		// hostaddr= can put part of a credential into another field of libpq's reading, whose failed
		// connection would print it. The parser refuses each form below before psql runs, with a
		// status and a line of its own. Each URL's userinfo stays apart from its scheme, so no source
		// line holds a URL with a password; an empty userinfo is a URL without one.
		port := parsed.Port()
		copyURL := func(userinfo, rest string) string {
			if userinfo == "" {
				return "postgresql://" + rest
			}
			return "postgresql://" + userinfo + "@" + rest
		}
		for _, malformed := range [][2]string{
			{"copy_credential:FAKEPW", "LEAKPART.invalid@127.0.0.1:" + port + "/postgres?sslmode=disable"},
			{"copy_credential:FAKEPW/LEAKPART", "127.0.0.1:" + port + "/postgres?sslmode=disable"},
			{"copy_credential", "127.0.0.1:" + port + "/postgres?sslmode=disable&hostaddr=127.0.0.1%40LEAKPART"},
			{"copy%3ALEAKPART", "127.0.0.1:" + port + "/postgres?sslmode=disable"},
			{"copy_credential:FAKEPW", "LEAKPART:LEAKTAIL@127.0.0.1:" + port + "/postgres?sslmode=disable"},
			{"", "127.0.0.1:" + port + "?user=copy_credential&pass%77ord=FAKEPW@LEAKTAIL.invalid"},
			{"", "copy_credential:FAKEPW/postgres?sslmode=disable"},
			{"copy_credential:12?user=LEAKPART/FAKEPW", "127.0.0.1/postgres"},
			{"copy_credential:FAKEPW#LEAKPART", "127.0.0.1:" + port + "/postgres?sslmode=disable"},
			{"copy_credential:FAKEPW", "LEAKPART@127.0.0.1:" + port + "/postgres?sslmode=disable&host=127.0.0.1"},
		} {
			tools := writeFakeTools(t, map[string]string{"psql": ": >\"$TEST_WORK/psql-ran\"\nexec " + shellword.Word(filepath.Join(bin, "psql")) + " \"$@\"\n"})
			out, err, work := runContinuationShell(t, tools, copyURL(malformed[0], malformed[1]), `pgfile_psql "$pgfile" -qAt -c 'select current_user'`)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 65 || !strings.Contains(out, "refused before psql ran") || strings.Contains(out, "LEAK") || strings.Contains(out, "FAKEPW") {
				t.Errorf("a URL that puts part of a credential into another field: err=%v output=%q, want status 65, the refusal and no part of it", err, out)
			}
			if _, err := os.Stat(filepath.Join(work, "psql-ran")); !os.IsNotExist(err) {
				t.Errorf("psql ran on a URL that puts part of a credential into another field (%v)", err)
			}
		}
		// psql's and libpq's own diagnostics can quote any field of the URL, and a statement can hold
		// a credential, so a failed call prints none of them, only the step that called it.
		tools := writeFakeTools(t, map[string]string{"psql": ": >\"$TEST_WORK/psql-ran\"\nexec " + shellword.Word(filepath.Join(bin, "psql")) + " \"$@\"\n"})
		out, err, work := runContinuationShell(t, tools, copyURL("copy_credential", "LEAKHOST.invalid:"+port+"/postgres?sslmode=disable"), `
probe_step() { pgfile_psql "$pgfile" -qAt -c "select 'LEAKSTATEMENT'"; }
probe_step`)
		if _, statErr := os.Stat(filepath.Join(work, "psql-ran")); err == nil || statErr != nil || strings.Contains(out, "LEAK") || !strings.Contains(out, "probe_step") {
			t.Errorf("a failed psql call: err=%v (psql ran: %v) output=%q, want a failure that names its step and none of libpq's diagnostics or its statement", err, statErr == nil, out)
		}
	})

	t.Run("disposable concurrent index", func(t *testing.T) {
		execute(`create table index_builds (definition text);
create function capture_index_build() returns event_trigger language plpgsql as $$
begin
  insert into index_builds select pg_get_indexdef(objid) from pg_event_trigger_ddl_commands()
    where object_type = 'index';
end $$;
create event trigger capture_index_build on ddl_command_end when tag in ('CREATE INDEX') execute function capture_index_build();
grant insert on index_builds to copy_probe;`)
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "lock table issues in share mode"); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		type result struct {
			out, work string
			err       error
		}
		done := make(chan result, 1)
		cmd, work := continuationShellCommand(t, bin, probe.String(), `rank_index_build fixture pgfile_psql "$pgfile"`)
		go func() {
			out, err := cmd.CombinedOutput()
			done <- result{string(out), work, err}
		}()
		observer, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = observer.Close(ctx) }()
		deadline := time.Now().Add(15 * time.Second)
		for {
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select from pg_locks
  where relation = 'issues'::regclass and mode = 'ShareUpdateExclusiveLock' and not granted)`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case got := <-done:
				t.Fatalf("index build did not acquire the concurrent-build lock: %v\n%s", got.err, got.out)
			default:
			}
			if time.Now().After(deadline) {
				_ = tx.Rollback(ctx)
				t.Fatal("index build did not wait on the concurrent-build lock")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		got := <-done
		if got.err != nil {
			t.Fatalf("rank_index_build: %v\n%s", got.err, got.out)
		}
		var definition string
		if err := db.QueryRow(ctx, `select definition from index_builds`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(definition, ` ON public.issues USING btree (rank, created_at, key COLLATE "C") INCLUDE (project_key, status)`) {
			t.Fatalf("disposable index has the wrong shape: %s", definition)
		}
		raw, err := os.ReadFile(filepath.Join(got.work, "out", "rank-index-build.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 || lines[0] != "bytes\tbuild_ms\twal_bytes\tissues" {
			t.Fatalf("index report: %q", raw)
		}
		fields := strings.Split(lines[1], "\t")
		if len(fields) != 4 || fields[3] != "1000" {
			t.Fatalf("index figures: %q", fields)
		}
		for _, field := range fields[:3] {
			value, err := strconv.ParseFloat(field, 64)
			if err != nil || value <= 0 {
				t.Errorf("nonpositive or invalid index figure %q (%v)", field, err)
			}
		}
		assertServing()
		execute(`drop event trigger capture_index_build`)
		execute(`revoke pg_checkpoint from copy_probe`)
		out, err, _ := runContinuationShell(t, bin, probe.String(), `rank_index_build fixture pgfile_psql "$pgfile"`)
		if err == nil {
			t.Fatalf("index measurement succeeded without CHECKPOINT: %s", out)
		}
		assertServing()
		execute(`grant pg_checkpoint to copy_probe`)
	})

	// missingCapabilities runs the write phases' capability list as continuation-writes runs it,
	// on a session of its own as the login connURL names.
	missingCapabilities := func(t *testing.T, connURL string) []string {
		t.Helper()
		conn, err := pgx.Connect(ctx, connURL)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var missing []string
		if err := conn.QueryRow(ctx, writesMissingCapabilitiesStatement).Scan(&missing); err != nil {
			t.Fatal(err)
		}
		return missing
	}

	t.Run("the write phases' capability list names each one a login lacks", func(t *testing.T) {
		for _, tc := range []struct{ name, deny, restore string }{
			{"CHECKPOINT", "revoke pg_checkpoint from copy_probe", "grant pg_checkpoint to copy_probe"},
			{"physical replication slot (superuser or REPLICATION)", "alter role copy_probe noreplication", "alter role copy_probe replication"},
			{"EXECUTE on pg_create_physical_replication_slot(name, boolean, boolean) of pg_catalog", "revoke execute on function pg_catalog.pg_create_physical_replication_slot(name, boolean, boolean) from copy_probe", "grant execute on function pg_catalog.pg_create_physical_replication_slot(name, boolean, boolean) to copy_probe"},
			{"writable primary database", "alter role copy_probe set default_transaction_read_only = on", "alter role copy_probe reset default_transaction_read_only"},
			{"ownership of public.issues", "alter table issues owner to postgres; grant select on issues to copy_probe", "alter table issues owner to copy_probe"},
			{"ownership of public.issue_list_times", "alter table issue_list_times owner to postgres; grant select, insert, update on issue_list_times to copy_probe", "alter table issue_list_times owner to copy_probe"},
			{"SELECT on public.events", "revoke select on events from copy_probe", "grant select on events to copy_probe"},
			{"INSERT on public.issue_list_times", "revoke insert on issue_list_times from copy_probe", "grant insert on issue_list_times to copy_probe"},
			{"UPDATE on public.issue_list_times", "revoke update on issue_list_times from copy_probe", "grant update on issue_list_times to copy_probe"},
			{"pg_read_all_stats", "revoke pg_read_all_stats from copy_probe", "grant pg_read_all_stats to copy_probe"},
			{"EXECUTE on pg_current_wal_lsn() of pg_catalog", "revoke execute on function pg_catalog.pg_current_wal_lsn() from copy_probe", "grant execute on function pg_catalog.pg_current_wal_lsn() to copy_probe"},
			{"EXECUTE on pg_stat_force_next_flush() of pg_catalog", "revoke execute on function pg_catalog.pg_stat_force_next_flush() from copy_probe", "grant execute on function pg_catalog.pg_stat_force_next_flush() to copy_probe"},
			{"EXECUTE on pg_stat_clear_snapshot() of pg_catalog", "revoke execute on function pg_catalog.pg_stat_clear_snapshot() from copy_probe", "grant execute on function pg_catalog.pg_stat_clear_snapshot() to copy_probe"},
			{"EXECUTE on pg_get_wal_records_info(pg_lsn, pg_lsn) of pg_walinspect", "revoke execute on function walinspect.pg_get_wal_records_info(pg_lsn, pg_lsn) from copy_probe", "grant execute on function walinspect.pg_get_wal_records_info(pg_lsn, pg_lsn) to copy_probe"},
			{"EXECUTE on pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) of pg_walinspect", "revoke execute on function walinspect.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) from copy_probe", "grant execute on function walinspect.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) to copy_probe"},
			{"USAGE on the pg_walinspect schema", "revoke usage on schema walinspect from copy_probe", "grant usage on schema walinspect to copy_probe"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				execute(tc.deny)
				missing := missingCapabilities(t, probe.String())
				execute(tc.restore)
				if len(missing) != 1 || !strings.Contains(missing[0], tc.name) {
					t.Fatalf("the list named %q for a login that lacks %s alone", missing, tc.name)
				}
			})
		}
		if missing := missingCapabilities(t, probe.String()); len(missing) != 0 {
			t.Fatalf("the list named %q for a login that holds every capability", missing)
		}
	})

	t.Run("copy mode refuses a login that is not a superuser before any change", func(t *testing.T) {
		out, err, _ := runContinuationShell(t, bin, probe.String(), `copy_preflight "$pgfile"`)
		if err == nil || !strings.Contains(out, "superuser") || strings.Count(out, "copy is missing capability") != 1 {
			t.Fatalf("a login that holds every write capability but is no superuser: err=%v output=%q, want its one refusal", err, out)
		}
		assertServing()
	})

	t.Run("copy mode takes a superuser on a copy the head's migrations have not reached", func(t *testing.T) {
		out, err, _ := runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		if err != nil {
			t.Fatalf("a superuser on a migrated copy: %v\n%s", err, out)
		}
		execute(`alter table issue_list_times rename to issue_list_times_of_a_later_migration; drop extension pg_walinspect`)
		out, err, _ = runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		strict := missingCapabilities(t, dsn)
		beforeBoot, query := probe, probe.Query()
		query.Set("options", "-c continuation.preflight=before-boot")
		beforeBoot.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
		probeBeforeBoot := missingCapabilities(t, beforeBoot.String())
		execute(`alter table issue_list_times_of_a_later_migration rename to issue_list_times;
create extension pg_walinspect schema walinspect;
grant execute on function walinspect.pg_get_wal_records_info(pg_lsn, pg_lsn),
  walinspect.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) to copy_probe`)
		if err != nil {
			t.Fatalf("a superuser on a copy that has no issue_list_times or pg_walinspect yet: %v\n%s", err, out)
		}
		for _, want := range []string{"ownership of public.issue_list_times", "SELECT on public.issue_list_times", "INSERT on public.issue_list_times", "UPDATE on public.issue_list_times", "USAGE on the pg_walinspect schema", "EXECUTE on pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) of pg_walinspect"} {
			if !slices.Contains(strict, want) {
				t.Errorf("after the boot, the list named %q on a database without issue_list_times or pg_walinspect, want %q among them", strict, want)
			}
		}
		// pg_walinspect is no trusted extension, so CREATE in public lets a login make the tables a
		// migration makes, but not the extension.
		walinspectNeeds := []string{"EXECUTE on pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) of pg_walinspect", "EXECUTE on pg_get_wal_records_info(pg_lsn, pg_lsn) of pg_walinspect", "USAGE on the pg_walinspect schema"}
		if got := slices.Sorted(slices.Values(probeBeforeBoot)); !slices.Equal(got, walinspectNeeds) {
			t.Errorf("before the boot, the list named %q for a login that may create in public but is no superuser, want pg_walinspect's needs alone, %q", got, walinspectNeeds)
		}
		execute(`alter role postgres set default_transaction_read_only = on`)
		out, err, _ = runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		execute(`alter role postgres reset default_transaction_read_only`)
		if err == nil || !strings.Contains(out, "writable primary database") {
			t.Fatalf("a superuser whose sessions start read-only: err=%v output=%q, want the write phases' need named", err, out)
		}
		assertServing()
	})

	t.Run("copy mode refuses an installed pg_walinspect that lacks a function the write phases call", func(t *testing.T) {
		execute(`drop extension pg_walinspect; create extension pg_walinspect schema walinspect version '1.0'`)
		out, err, _ := runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		execute(`drop extension pg_walinspect; create extension pg_walinspect schema walinspect;
grant execute on function walinspect.pg_get_wal_records_info(pg_lsn, pg_lsn),
  walinspect.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) to copy_probe`)
		want := "copy is missing capability: EXECUTE on pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) of pg_walinspect"
		if err == nil || !strings.Contains(out, want) || strings.Count(out, "copy is missing capability") != 1 {
			t.Fatalf("a superuser on a copy whose pg_walinspect is version 1.0: err=%v output=%q, want the one refusal %q", err, out, want)
		}
		assertServing()
	})

	t.Run("settings restored after failure", func(t *testing.T) {
		execute(`alter system set max_wal_size = '2GB'`)
		execute(`alter system reset checkpoint_timeout`)
		out, err, _ := runContinuationShell(t, bin, dsn, `
set_end_traps
writes_settings_keep "$pgfile"
pgfile_psql "$pgfile" -q -c "alter system set checkpoint_timeout = '30min'" -c "alter system set max_wal_size = '16GB'" -c 'select pg_reload_conf()'
pgfile_psql "$pgfile" -qAt -c "select string_agg(setting, ',' order by name) from pg_file_settings where sourcefile like '%postgresql.auto.conf' and name in ('checkpoint_timeout', 'max_wal_size')"
false
`)
		if err == nil || !strings.Contains(out, "30min,16GB") {
			t.Fatalf("failure control did not reach changed settings: err=%v output=%s", err, out)
		}
		var maxWAL string
		var checkpointRows int
		if err := db.QueryRow(ctx, `select setting from pg_file_settings where name = 'max_wal_size' and sourcefile like '%postgresql.auto.conf'`).Scan(&maxWAL); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `select count(*) from pg_file_settings where name = 'checkpoint_timeout' and sourcefile like '%postgresql.auto.conf'`).Scan(&checkpointRows); err != nil {
			t.Fatal(err)
		}
		if maxWAL != "2GB" || checkpointRows != 0 {
			t.Fatalf("settings after failed run: max_wal_size=%q checkpoint_timeout rows=%d", maxWAL, checkpointRows)
		}
	})
}

func TestContinuationIssueUpdateCounters(t *testing.T) {
	t.Parallel()
	out, err, work := runContinuationShell(t, "", "", `
counters() { printf '1100\t1090\n'; }
sleep() { :; }
issues_updates $'100\t95' counters
`)
	if err != nil {
		t.Fatalf("issues_updates: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(work, "out", "issues-updates.tsv"))
	if err != nil || string(raw) != "updates\theap_only\theap_only_percent\n1000\t995\t99.50\n" {
		t.Fatalf("counter arithmetic: %q (%v)", raw, err)
	}
	out, err, _ = runContinuationShell(t, "", "", `
sleep() { :; }
counters() { printf '%s\t0\n' "$(date +%s%N)"; }
issues_counters counters
`)
	if err == nil {
		t.Fatalf("unsettled counters were reported as settled: %s", out)
	}
}

// TestContinuationRunnerForwardsShutdown runs each phase's loadgen through this tree's own stack.sh
// loadgen, under the stack's environment (its PATH leads with the stack's bin), and a TERM of the
// Job's shell reaches loadgen, waits for its cleanup and then for the tee of its output, so the
// log the run's end archives holds loadgen's last line even where the tee lags.
func TestContinuationRunnerForwardsShutdown(t *testing.T) {
	t.Parallel()
	tools := writeFakeTools(t, map[string]string{"loadgen": `
trap 'kill "$sleeper" 2>/dev/null || true; wait "$sleeper" 2>/dev/null || true; printf "%s\n" "$1" >"$LOADTEST_ROOT/../cleaned"; printf "loadgen cleaned up %s\n" "$1"; exit 0' TERM
printf '%s\n' "$PATH" >"$LOADTEST_ROOT/../path"
sleep 60 &
sleeper=$!
: >"$LOADTEST_ROOT/../out/ready"
wait "$sleeper"
`})
	lt, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"cost", "writes"} {
		t.Run(phase, func(t *testing.T) {
			out, err, work := runContinuationShell(t, "", "", `
export LOADTEST_ROOT=$work/root
lt=`+shellword.Word(lt)+`
mkdir -p "$LOADTEST_ROOT/bin" "$LOADTEST_ROOT/tmp" "$LOADTEST_ROOT/home"
cp `+shellword.Word(filepath.Join(tools, "loadgen"))+` "$LOADTEST_ROOT/bin/loadgen"
copy_logs() { cp -- "$out/`+phase+`.log" "$TEST_WORK/archived.log"; }
tee() { sleep 0.5; command tee "$@"; }
set_end_traps
trap on_stop TERM INT
(
  until [ -f "$out/ready" ]; do sleep 0.01; done
  kill -TERM "$$"
) &
logged_runner `+phase+` continuation-`+phase+`
`)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 143 {
				t.Fatalf("shutdown exited %v, want 143:\n%s", err, out)
			}
			cleaned, err := os.ReadFile(filepath.Join(work, "cleaned"))
			if err != nil || string(cleaned) != "continuation-"+phase+"\n" {
				t.Fatalf("runner cleanup did not finish before shutdown: %q (%v)\n%s", cleaned, err, out)
			}
			archived, err := os.ReadFile(filepath.Join(work, "archived.log"))
			if err != nil || !strings.Contains(string(archived), "loadgen cleaned up continuation-"+phase) {
				t.Errorf("the log the run's end archived holds %q (%v), want loadgen's last line", archived, err)
			}
			path, err := os.ReadFile(filepath.Join(work, "path"))
			if root, _ := filepath.EvalSymlinks(filepath.Join(work, "root")); err != nil || !strings.Contains(string(path), root+"/bin:") {
				t.Errorf("loadgen ran with PATH %q (%v), want stack.sh's, which leads with %s/bin", path, err, root)
			}
		})
	}
}

// TestContinuationRunnerHoldsAStopUntilBothChildrenStart sends the Job's shell a TERM in the one
// window logged_runner opens, after it holds TERM and before it records the tee's and the runner's
// process ids, by sending it from the trap call that opens the window. The stop waits until both
// children start, sends the runner its TERM only once the runner has exec'd, so the TERM is not
// lost with the shell's handler in the fork, and ends at once, with the tee ended and the run's end
// done, since the tee's FIFO has a writer from the start. A TERM that reaches the fork before its
// exec is a race, so the test runs the window ten times.
func TestContinuationRunnerHoldsAStopUntilBothChildrenStart(t *testing.T) {
	t.Parallel()
	tools := writeFakeTools(t, map[string]string{"loadgen": "exec sleep 60\n"})
	lt, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for try := 1; try <= 10; try++ {
		cmd, work := continuationShellCommand(t, "", "", `
export LOADTEST_ROOT=$work/root
lt=`+shellword.Word(lt)+`
mkdir -p "$LOADTEST_ROOT/bin" "$LOADTEST_ROOT/tmp" "$LOADTEST_ROOT/home"
cp `+shellword.Word(filepath.Join(tools, "loadgen"))+` "$LOADTEST_ROOT/bin/loadgen"
copy_logs() { : >"$TEST_WORK/logs-copied"; }
set_end_traps
trap on_stop TERM INT
trap() {
  builtin trap "$@"
  [ "$1" != 'stop_requested=true' ] || kill -TERM "$$"
}
logged_runner cost continuation-cost
`)
		cmd.WaitDelay = 2 * time.Second
		started := time.Now()
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 143 || time.Since(started) > 5*time.Second {
			t.Fatalf("try %d: a TERM inside logged_runner's start ended with %v after %s, want 143 at once:\n%s", try, err, time.Since(started), out)
		}
		if _, err := os.Stat(filepath.Join(work, "out", "cost.log")); err != nil {
			t.Fatalf("try %d: the stop came before the tee started: %v", try, err)
		}
		if _, err := os.Stat(filepath.Join(work, "logs-copied")); err != nil {
			t.Fatalf("try %d: the run's end did not copy the logs: %v", try, err)
		}
	}
}

// TestContinuationRunnerEndsWhereTheTeeDies: the runner writes through a write-only end of the
// FIFO, so where the tee is gone its writes fail and logged_runner returns its status, rather than
// the runner blocking on a full FIFO.
func TestContinuationRunnerEndsWhereTheTeeDies(t *testing.T) {
	t.Parallel()
	tools := writeFakeTools(t, map[string]string{"loadgen": ": >\"$LOADTEST_ROOT/../ran\"\nexec yes\n"})
	lt, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cmd, work := continuationShellCommand(t, "", "", `
export LOADTEST_ROOT=$work/root
lt=`+shellword.Word(lt)+`
mkdir -p "$LOADTEST_ROOT/bin" "$LOADTEST_ROOT/tmp" "$LOADTEST_ROOT/home"
cp `+shellword.Word(filepath.Join(tools, "loadgen"))+` "$LOADTEST_ROOT/bin/loadgen"
tee() { :; }
rc=0
logged_runner cost continuation-cost || rc=$?
printf 'logged_runner returned %s\n' "$rc"
`)
	cmd.WaitDelay = 2 * time.Second
	started := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "logged_runner returned ") || strings.Contains(string(out), "logged_runner returned 0\n") || time.Since(started) > 30*time.Second {
		t.Fatalf("a runner whose tee died ended with %v after %s, want logged_runner to return the runner's failed write at once:\n%s", err, time.Since(started), out)
	}
	if _, err := os.Stat(filepath.Join(work, "ran")); err != nil {
		t.Errorf("loadgen did not run, so its failed write was not what ended it: %v", err)
	}
}
