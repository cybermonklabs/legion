package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const continuationRunScript = "job/continuation-run.sh"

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

var bedDisks = map[string]string{
	"--project example-project --filter=name=pvc-1111 AND zone:us-central1-a --format=json": `[{"name": "pvc-1111", "type": "https://www.googleapis.com/compute/v1/projects/example-project/zones/us-central1-a/diskTypes/hyperdisk-balanced", "sizeGb": "60", "provisionedIops": "3600", "provisionedThroughput": "290"}]`,
	"--project example-project --filter=name=pvc-2222 AND zone:us-central1-a --format=json": `[{"name": "pvc-2222", "type": "https://www.googleapis.com/compute/v1/projects/example-project/zones/us-central1-a/diskTypes/hyperdisk-balanced", "sizeGb": "200", "provisionedIops": "4200", "provisionedThroughput": "440"}]`,
}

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

const continuationPGBinEnv = "LOADTEST_PG_POSTGRES"

func continuationPGBin() (string, error) {
	value, ok := os.LookupEnv(continuationPGBinEnv)
	if !ok {
		return "/usr/lib/postgresql/18/bin", nil
	}
	path := filepath.FromSlash(value)
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" && filepath.IsAbs(path) {
		return filepath.Dir(path), nil
	}
	if root == "" || !filepath.IsLocal(path) {
		return "", fmt.Errorf("%s=%q names no file of the test's runfiles", continuationPGBinEnv, value)
	}
	return filepath.Dir(filepath.Join(root, path)), nil
}

func TestContinuationPGBinTakesARunfilesPathUnderBazelAndAnAbsolutePathOutsideIt(t *testing.T) {
	// Not parallel: t.Setenv of LOADTEST_PG_POSTGRES, RUNFILES_DIR and TEST_SRCDIR.
	runfiles := t.TempDir()
	for _, row := range []struct {
		name, runfiles, srcdir, value string
		unset                         bool
		want, refusal                 string
	}{
		{name: "unset", unset: true, want: "/usr/lib/postgresql/18/bin"},
		{name: "a runfiles path under TEST_SRCDIR", srcdir: runfiles, value: "postgres/bin/postgres", want: filepath.Join(runfiles, "postgres", "bin")},
		{name: "a runfiles path under RUNFILES_DIR", runfiles: runfiles, srcdir: "/elsewhere", value: "postgres/bin/postgres", want: filepath.Join(runfiles, "postgres", "bin")},
		{name: "an absolute path outside Bazel", value: "/opt/postgres/bin/postgres", want: "/opt/postgres/bin"},
		{name: "an absolute path under Bazel", srcdir: runfiles, value: "/opt/postgres/bin/postgres", refusal: "names no file of the test's runfiles"},
		{name: "a path that leaves the runfiles", srcdir: runfiles, value: "../postgres/bin/postgres", refusal: "names no file of the test's runfiles"},
		{name: "a relative path outside Bazel", value: "postgres/bin/postgres", refusal: "names no file of the test's runfiles"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("RUNFILES_DIR", row.runfiles)
			t.Setenv("TEST_SRCDIR", row.srcdir)
			t.Setenv(continuationPGBinEnv, row.value)
			if row.unset {
				if err := os.Unsetenv(continuationPGBinEnv); err != nil {
					t.Fatal(err)
				}
			}
			got, err := continuationPGBin()
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("continuationPGBin() = %q, %v; want a refusal naming %q", got, err, row.refusal)
				}
				return
			}
			if err != nil || got != row.want {
				t.Fatalf("continuationPGBin() = %q, %v; want %q", got, err, row.want)
			}
		})
	}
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
	options := fmt.Sprintf("-h 127.0.0.1 -p %d -c unix_socket_directories=''", port)
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o", options, "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("host all copy_credential 127.0.0.1/32 scram-sha-256\nhost all all 127.0.0.1/32 trust\nlocal all all trust\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("pg_ctl", "-D", data, "reload")
	return bin, fmt.Sprintf("postgresql://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
}

func scriptDefinitions(t *testing.T, path string) string {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "\nmode=${1:-}\n")
	if !found {
		t.Fatalf("%s holds no line mode=${1:-} to end its definitions", path)
	}
	return definitions
}

func continuationShellCommand(t *testing.T, bin, dsn, body string) (*exec.Cmd, string) {
	t.Helper()
	work := t.TempDir()
	pgfile := filepath.Join(work, "pg-url")
	if err := os.WriteFile(pgfile, []byte(dsn+"\n"), 0o600); err != nil {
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
create role copy_probe login;
create table issues (rank text, created_at timestamptz, key text, project_key text, status text);
insert into issues select n::text, now(), 'P-' || n, 'P', 'open' from generate_series(1, 1000) n;
create index issues_rank_list_order on issues (rank, created_at, key collate "C") include (project_key, status);
create table schema_migrations (version bigint primary key);
insert into schema_migrations values (1);
alter schema public owner to postgres;
revoke create on schema public from public;
grant usage, create on schema public to copy_probe;
alter table issues owner to copy_probe;
grant pg_checkpoint, pg_read_all_stats to copy_probe;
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
		elsewhere := filepath.Join(t.TempDir(), "pg_service.conf")
		if err := os.WriteFile(elsewhere, []byte("[elsewhere]\nhostaddr=127.0.0.2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, routing := range []string{
			"PGHOSTADDR=127.0.0.2",
			"PGTARGETSESSIONATTRS=standby",
			"PGSERVICE=elsewhere PGSERVICEFILE=" + shellword.Word(elsewhere),
		} {
			out, err, _ := runContinuationShell(t, bin, credential.String(), "export "+routing+"\n"+`pgfile_psql "$pgfile" -qAt -c 'select current_user'`)
			if err != nil || strings.TrimSpace(out) != "copy_credential" {
				t.Errorf("psql with %s exported did not read the URL's own server: %v\n%s", routing, err, out)
			}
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
		testwait.Eventually(t, "the index build to wait on the concurrent-build lock", func() bool {
			select {
			case got := <-done:
				t.Fatalf("index build did not acquire the concurrent-build lock: %v\n%s", got.err, got.out)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select from pg_locks
  where relation = 'issues'::regclass and mode = 'ShareUpdateExclusiveLock' and not granted
    and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting
		})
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

	t.Run("copy mode refuses a login that is not a superuser before any change", func(t *testing.T) {
		out, err, _ := runContinuationShell(t, bin, probe.String(), `copy_preflight "$pgfile"`)
		if err == nil || !strings.Contains(out, "superuser") || strings.Count(out, "copy is missing capability") != 1 {
			t.Fatalf("a login that holds every write capability but is no superuser: err=%v output=%q, want its one refusal", err, out)
		}
		assertServing()
	})

	t.Run("copy mode takes a superuser and refuses one whose sessions cannot write", func(t *testing.T) {
		out, err, _ := runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		if err != nil {
			t.Fatalf("a superuser on a writable primary: %v\n%s", err, out)
		}
		execute(`alter role postgres set default_transaction_read_only = on`)
		out, err, _ = runContinuationShell(t, bin, dsn, `copy_preflight "$pgfile"`)
		execute(`alter role postgres reset default_transaction_read_only`)
		if err == nil || !strings.Contains(out, "writable primary database") || strings.Count(out, "copy is missing capability") != 1 {
			t.Fatalf("a superuser whose sessions start read-only: err=%v output=%q, want that need named", err, out)
		}
		assertServing()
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
	out, err, work := runContinuationShell(t, "", "", `
export LOADTEST_ROOT=$work/root
lt=`+shellword.Word(lt)+`
mkdir -p "$LOADTEST_ROOT/bin" "$LOADTEST_ROOT/tmp" "$LOADTEST_ROOT/home"
cp `+shellword.Word(filepath.Join(tools, "loadgen"))+` "$LOADTEST_ROOT/bin/loadgen"
copy_logs() { cp -- "$out/cost.log" "$TEST_WORK/archived.log"; }
tee() { sleep 0.5; command tee "$@"; }
set_end_traps
trap on_stop TERM INT
(
  until [ -f "$out/ready" ]; do sleep 0.01; done
  kill -TERM "$$"
) &
logged_runner cost continuation-cost
`)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 143 {
		t.Fatalf("shutdown exited %v, want 143:\n%s", err, out)
	}
	cleaned, err := os.ReadFile(filepath.Join(work, "cleaned"))
	if err != nil || string(cleaned) != "continuation-cost\n" {
		t.Fatalf("runner cleanup did not finish before shutdown: %q (%v)\n%s", cleaned, err, out)
	}
	archived, err := os.ReadFile(filepath.Join(work, "archived.log"))
	if err != nil || !strings.Contains(string(archived), "loadgen cleaned up continuation-cost") {
		t.Errorf("the log the run's end archived holds %q (%v), want loadgen's last line", archived, err)
	}
	path, err := os.ReadFile(filepath.Join(work, "path"))
	if root, _ := filepath.EvalSymlinks(filepath.Join(work, "root")); err != nil || !strings.Contains(string(path), root+"/bin:") {
		t.Errorf("loadgen ran with PATH %q (%v), want stack.sh's, which leads with %s/bin", path, err, root)
	}
}

// TestContinuationRunnerGivesNoPassToATestBinaryThatExitsNonzero holds run_built_test to the exit of
// the binary beside its tests' lines: named tests that all print PASS before the binary
// exits 1, as a TestMain that fails its own check does, are no pass and no failure; an exit of 0 is a
// pass; and a named test that fails is a failure.
func TestContinuationRunnerGivesNoPassToATestBinaryThatExitsNonzero(t *testing.T) {
	t.Parallel()
	const names = `printf -- '--- %s: %s (0.00s)\n' PASS "$built_test" PASS "${built_test}Part2" "$last" "${built_test}Part3"`
	for _, c := range []struct{ name, last, exit, built string }{
		{"every test passes and the binary exits 0", "PASS", "0", "PASS"},
		{"every test passes and the binary exits 1", "PASS", "1", "PASS lines and an exit of 1"},
		{"a test fails", "FAIL", "1", "FAIL"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err, _ := runContinuationShell(t, "", "", `
upload() { :; }
tar() { :; }
start_test_pg() { :; }
stop_test_pg() { :; }
last=`+c.last+` test_db=unused test_timeout=1m src=$work/src
export built_test last
mkdir -p "$src/packages/envoy"
printf '#!/usr/bin/env bash\n%s\nexit `+c.exit+`\n' `+shellword.Word(names)+` >"$work/tests"
chmod +x "$work/tests"
go() { "$work/tests"; }
run_built_test
printf 'built: %s\n' "$built_verdict"
`)
			if err != nil {
				t.Fatalf("the functions ended with %v:\n%s", err, out)
			}
			if want := "built: " + c.built + "\n"; !strings.Contains(out, want) {
				t.Errorf("the run says\n%s\nwant %q", out, want)
			}
		})
	}
}

// TestContinuationRunnersExitIsItsVerdict holds the exit of a cost run to the last line of loadgen's
// judge: 0 for a pass, 3 for a failure, and 4 where there is no verdict or it contradicts loadgen's
// own exit. A negative control ends with 3 only where the growth of the largest list failed while
// every page answered its own issues.
func TestContinuationRunnersExitIsItsVerdict(t *testing.T) {
	t.Parallel()
	const (
		pass, fails = "continuation-judge: PASS", "continuation-judge: FAIL: first-issues: p95 301 ms is over 300 ms"
		grew        = `{"judge": {"growth": [{"list": "issues", "failures": ["712 key rows more"]}, {"list": "project"}]}}`
		grewWrong   = `{"judge": {"growth": [{"list": "issues", "failures": ["712 key rows more"]}]}, "wrong_pages": [{"form": "last-issues"}]}`
	)
	for _, c := range []struct {
		name, mode, log, summary string
		loadgen, exit            int
		says                     string
	}{
		{"a pass", "cost", pass, `{}`, 0, 0, "continuation-run: cost pass"},
		{"a failure", "cost", fails, `{}`, 1, 3, "continuation-run: cost fail: first-issues: p95 301 ms"},
		{"no verdict", "cost", "could not connect", `{}`, 1, 4, "gave no verdict: could not connect"},
		{"a pass loadgen denies", "cost", pass, `{}`, 1, 4, "exited 1 after a passing verdict"},
		{"a control that grew", "negative-control", fails, grew, 1, 3, "continuation-run: negative-control fail: first-issues"},
		{"a control that failed otherwise", "negative-control", fails, `{"judge": {"growth": [{"list": "issues"}]}}`, 1, 4, "did not fail the growth verdict"},
		{"a control that passed", "negative-control", pass, `{"judge": {"growth": [{"list": "issues"}]}}`, 0, 4, "did not fail the growth verdict"},
		{"a control with wrong pages", "negative-control", fails, grewWrong, 1, 4, "did not answer their own issues"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err, _ := runContinuationShell(t, "", "", `
stop_started() { :; }
copy_logs() { :; }
mode=`+c.mode+` cost_rc=`+strconv.Itoa(c.loadgen)+`
mkdir -p "$out/cost"
printf '%s\n' `+shellword.Word(c.log)+` >"$out/cost.log"
printf '%s\n' `+shellword.Word(c.summary)+` >"$out/cost/summary.json"
cost_verdict
`)
			exit := 0
			if ended := (*exec.ExitError)(nil); errors.As(err, &ended) {
				exit = ended.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if exit != c.exit || !strings.Contains(out, c.says) {
				t.Errorf("the run ends with %d and says\n%s\nwant %d and %q", exit, out, c.exit, c.says)
			}
		})
	}
}

// TestTheCopysRestrictedReaderGetsItsTokenOnACopyMeasuredBefore: Dispatch refuses the token of a
// restricted member that names no project, and a copy that an earlier run measured holds the reader
// as one. The stand-in refuses as Dispatch does, for a login that is restricted by then.
func TestTheCopysRestrictedReaderGetsItsTokenOnACopyMeasuredBefore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, before string }{
		{"a copy measured before", "continuation-limited"},
		{"a copy measured for the first time", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err, _ := runContinuationShell(t, "", "", `
caller=owner@example.com members=$work/members
printf '%s\n' `+shellword.Word(c.before)+` >"$members"
pgfile_psql() { cat >/dev/null; printf '%s\n' "$copy_limited" >>"$members"; }
curl() {
  local body="" login=""
  while (($# > 0)); do
    case $1 in
      -d) body=$2; shift ;;
      -H) case $2 in "X-Dispatch-User: "*) login=${2#*: } ;; esac; shift ;;
    esac
    shift
  done
  if grep -qx -- "$login" "$members" && jq -e '(.projects // []) == []' >/dev/null <<<"$body"; then return 22; fi
  jq -c --arg login "$login" '{token: ($login + " " + ((.projects // []) | join(",")))}' <<<"$body"
}
copy_limited_caller 1 unused P01 "$work/limited"
mint_token 1 "$caller" "$work/caller"
printf 'limited: %s\ncaller: %s\n' "$(<"$work/limited")" "$(<"$work/caller")"
grep -qx continuation-limited "$members" && echo restricted
`)
			if err != nil {
				t.Fatalf("the functions ended with %v:\n%s", err, out)
			}
			for _, want := range []string{"limited: continuation-limited P01\n", "caller: owner@example.com \n", "restricted\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("the run says\n%s\nwant %q", out, want)
				}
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
