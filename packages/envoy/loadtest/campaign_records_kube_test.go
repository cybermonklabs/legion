package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	recordsTestCampaign = "c1a2b"
	recordsTestPod      = "0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37"
)

const fakeRecordsKubectl = `#!/usr/bin/env bash
d=$FAKE_RECORDS_CLUSTER
fault=$(cat "$d/fault" 2>/dev/null)
said=${*//$'\n'/ }
printf '%s\n' "${said:0:220}" >>"$d/log"
[ "$1 $2" = "-n example" ] || { echo "wrong namespace: $1 $2" >&2; exit 1; }
shift 2
take() { [ "$fault" = "$1" ] && rm -f "$d/fault"; }
case "$1 $2" in
"get pvc") [ ! -f "$d/pvc.$3.json" ] || cat "$d/pvc.$3.json" ;;
"get pod")
  [ -f "$d/pod.$3.json" ] || exit 0
  if [ "$*" = "get pod $3 --ignore-not-found -o name" ]; then echo "pod/$3"; else cat "$d/pod.$3.json"; fi
  sed -i 's/"status":"False"/"status":"True"/' "$d/pod.$3.json" ;;
"create -f")
  body=$(cat)
  name=$(sed -n 's/^  name: //p' <<<"$body" | head -n1)
  if grep -q '^kind: PersistentVolumeClaim$' <<<"$body"; then
    [ ! -f "$d/pvc.$name.json" ] || { echo 'AlreadyExists' >&2; exit 1; }
    printf '%s\n' "$body" >"$d/claim.yaml"
    annotations=$(awk '/^  annotations:/{a=1;next} /^[a-z]/{a=0} a{i=index($0,": "); printf "%s\"%s\": %s", s, substr($0,5,i-5), substr($0,i+2); s=","}' <<<"$body")
    printf '{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"%s","namespace":"example","uid":"uid-1","resourceVersion":"7","labels":{"dispatch-loadtest/role":"campaign-records"},"annotations":{%s}}}\n' "$name" "$annotations" >"$d/pvc.$name.json"
    mkdir -p "$d/root"
  else
    [ ! -f "$d/pod.$name.json" ] || { echo 'AlreadyExists' >&2; exit 1; }
    printf '%s\n' "$body" >"$d/pod.yaml"
    echo pod >>"$d/pods-made"
    echo '{"metadata":{},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"False"}]}}' >"$d/pod.$name.json"
  fi ;;
"delete pod")
  [[ " $* " = *" --wait=false "* ]] || { echo 'Error from server (Forbidden): pods is forbidden: cannot watch' >&2; exit 1; }
  rm -f "$d/pod.$3.json" ;;
"delete --raw")
  cat >"$d/delete-options"
  name=${3##*/}
  rm -rf "$d/pvc.$name.json" "$d/root" ;;
exec*)
  shift
  [ "$1" != -i ] || shift
  pod=$1
  if take lose-pod; then rm -f "$d/pod.$pod.json"; fi
  [ -f "$d/pod.$pod.json" ] || { echo "Error from server (NotFound): pods \"$pod\" not found" >&2; exit 1; }
  while [ "$1" != -- ]; do shift; done
  shift
  cmd=("$@")
  cmd[4]=$d/root
  if take lose-answer; then "${cmd[@]}" >/dev/null; echo 'error: stream lost' >&2; exit 1; fi
  if take cut-input; then head -c 1500 | "${cmd[@]}"; exit; fi
  if [ "$fault" = full ]; then PATH=$d/full:$PATH "${cmd[@]}"; exit; fi
  if take truncate; then "${cmd[@]}" | head -c 1500; exit; fi
  "${cmd[@]}" ;;
*) echo "unexpected $*" >&2; exit 1 ;;
esac
`

func init() { campaignKubeLook = time.Millisecond }

type recordsCluster struct {
	t    *testing.T
	dir  string
	kube kubeCampaignRecords
}

func newRecordsCluster(t *testing.T) *recordsCluster {
	t.Helper()
	c := &recordsCluster{t: t, dir: t.TempDir(), kube: kubeCampaignRecords{namespace: "example", campaign: recordsTestCampaign}}
	bin := t.TempDir()
	recordsTestWrite(t, filepath.Join(bin, "kubectl"), fakeRecordsKubectl, 0o755)
	recordsTestWrite(t, filepath.Join(c.dir, "full", "tar"), "#!/bin/sh\ncat >/dev/null\necho 'tar: blobs/x: Cannot write: No space left on device' >&2\nexit 2\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RECORDS_CLUSTER", c.dir)
	t.Setenv("POD_UID", recordsTestPod)
	return c
}

func recordsTestWrite(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func (c *recordsCluster) fault(name string) {
	c.t.Helper()
	recordsTestWrite(c.t, filepath.Join(c.dir, "fault"), name, 0o644)
}

func (c *recordsCluster) read(name string) string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *recordsCluster) stored() campaignRecordsManifest {
	c.t.Helper()
	var m campaignRecordsManifest
	if err := json.Unmarshal([]byte(c.read("root/manifest.json")), &m); err != nil {
		c.t.Fatalf("the claim's manifest %q: %v", c.read("root/manifest.json"), err)
	}
	return m
}

func (c *recordsCluster) blobs() []string {
	c.t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.dir, "root", "blobs"))
	if err != nil {
		c.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (c *recordsCluster) campaign(state string) *campaignRecords {
	c.t.Helper()
	recordsTestWrite(c.t, filepath.Join(state, campaignStateFile), `{"schema":"`+campaignSchema+`","id":"`+recordsTestCampaign+`"}`+"\n", 0o644)
	recordsTestWrite(c.t, filepath.Join(state, "inputs", "table.json"), "{}\n", 0o600)
	owner := campaignRecordsOwner{Campaign: recordsTestCampaign, Issue: "EXAMPLE-2", StateDir: state, Image: "example.invalid/loadtest" + testRecordsDigest}
	if err := c.kube.Make(context.Background(), owner); err != nil {
		c.t.Fatal(err)
	}
	r := newCampaignRecords(context.Background(), c.kube, state, recordsTestCampaign)
	if err := r.save(); err != nil {
		c.t.Fatal(err)
	}
	return r
}

const testRecordsDigest = "@sha256:0000000000000000000000000000000000000000000000000000000000000000"

func TestCampaignRecordsClaimNamesItsCampaignAndNoRun(t *testing.T) {
	c := newRecordsCluster(t)
	state := filepath.Join(t.TempDir(), `sta"te`)
	c.campaign(state)
	claim, pod := c.read("claim.yaml"), c.read("pod.yaml")
	for what, text := range map[string]string{"claim": claim, "pod": pod} {
		for _, want := range []string{"  name: " + recordsTestCampaign + "-records\n", "app.kubernetes.io/part-of: dispatch-loadtest\n", "dispatch-loadtest/role: campaign-records\n"} {
			if !strings.Contains(text, want) {
				t.Errorf("the records' %s holds no %q:\n%s", what, want, text)
			}
		}
		if strings.Contains(text, "dispatch-loadtest/run") || strings.Contains(text, "__") {
			t.Errorf("the records' %s carries a run label or an unfilled field:\n%s", what, text)
		}
	}
	if want := "    dispatch-loadtest/creator-pod: \"" + recordsTestPod + "\"\n"; !strings.Contains(claim, want) {
		t.Errorf("the records' claim holds no %q:\n%s", want, claim)
	}
	for _, want := range []string{"automountServiceAccountToken: false", "restartPolicy: Never", "claimName: " + recordsTestCampaign + "-records", "image: \"example.invalid/loadtest"} {
		if !strings.Contains(pod, want) {
			t.Errorf("the records' pod holds no %q:\n%s", want, pod)
		}
	}
	owner, err := c.kube.Owner(context.Background())
	if want := (campaignRecordsOwner{Campaign: recordsTestCampaign, Issue: "EXAMPLE-2", StateDir: state, Image: "example.invalid/loadtest" + testRecordsDigest}); err != nil || owner != want {
		t.Errorf("the claim names its owner %+v (%v), want %+v", owner, err, want)
	}
}

func TestCampaignRecordsNeedTheUIDOfThePodThatMakesThem(t *testing.T) {
	c := newRecordsCluster(t)
	for _, uid := range []string{"", "example-pod", recordsTestPod + "\"\n  labels: {}"} {
		t.Setenv("POD_UID", uid)
		err := c.kube.Make(t.Context(), campaignRecordsOwner{Campaign: recordsTestCampaign, Issue: "EXAMPLE-2", StateDir: "/example/state", Image: "example.invalid/loadtest" + testRecordsDigest})
		if err == nil || !strings.Contains(err.Error(), "POD_UID") || c.read("log") != "" {
			t.Errorf("records made with the pod's UID %q ended with %v and called %q, want a refusal that names POD_UID and no call", uid, err, c.read("log"))
		}
	}
}

func TestCampaignRecordsSendOnlyWhatTheClaimLacksAndDropWhatNoManifestNames(t *testing.T) {
	c := newRecordsCluster(t)
	state := filepath.Join(t.TempDir(), "state")
	r := c.campaign(state)
	first := c.stored()
	kept := first.Files["inputs/table.json"]
	if first.Generation != 1 || len(first.Files) != 2 || kept.Mode != 0o600 || kept.Size != 3 {
		t.Fatalf("the first write stored %+v, want generation 1 with both files", first)
	}
	blob := filepath.Join(c.dir, "root", "blobs", kept.SHA256)
	before, err := os.Stat(blob)
	if err != nil {
		t.Fatal(err)
	}
	old := first.Files[campaignStateFile].SHA256
	recordsTestWrite(t, filepath.Join(state, campaignStateFile), `{"changed":true}`, 0o644)
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	next := c.stored()
	after, err := os.Stat(blob)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("the unchanged file's blob was sent again (%v)", err)
	}
	if next.Generation != 2 || next.Writer != first.Writer || slices.Contains(c.blobs(), old) || len(c.blobs()) != 2 {
		t.Errorf("the second write stored %+v with blobs %v, want generation 2 and no blob %s", next, c.blobs(), old)
	}
	table := filepath.Join(state, "inputs", "table.json")
	for _, text := range []string{"[]\n", "{}\n"} {
		recordsTestWrite(t, table, text, 0o600)
		if err := r.save(); err != nil || c.stored().Files["inputs/table.json"].SHA256 != campaignRecordsSHA([]byte(text)) {
			t.Errorf("a file rewritten at once with as many bytes, %q, was not stored (%v)", text, err)
		}
	}
	calls := strings.Count(c.read("log"), " exec ")
	if err := r.save(); err != nil || strings.Count(c.read("log"), " exec ") != calls || c.stored().Generation != 4 {
		t.Errorf("a save that changed nothing wrote to the claim (%v)", err)
	}
}

func TestCampaignRecordsWriteGoesOnAfterALostPodALostAnswerOrACutInput(t *testing.T) {
	for _, fault := range []string{"lose-pod", "lose-answer", "cut-input"} {
		t.Run(fault, func(t *testing.T) {
			c := newRecordsCluster(t)
			state := filepath.Join(t.TempDir(), "state")
			r := c.campaign(state)
			recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), strings.Repeat("more ", 900), 0o644)
			c.fault(fault)
			if err := r.save(); err != nil {
				t.Fatalf("the write after %s ended with %v", fault, err)
			}
			if m := c.stored(); m.Generation != 2 || len(m.Files) != 3 || len(c.blobs()) != 3 {
				t.Errorf("after %s the claim holds %+v and blobs %v, want generation 2 once with three files", fault, m, c.blobs())
			}
			if made := strings.Count(c.read("pods-made"), "pod"); made != map[string]int{"lose-pod": 2, "lose-answer": 1, "cut-input": 1}[fault] {
				t.Errorf("after %s the helper pod was made %d times", fault, made)
			}
			recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "less", 0o644)
			if err := r.save(); err != nil || c.stored().Generation != 3 {
				t.Errorf("the next write ended with %v at %+v, want generation 3", err, c.stored())
			}
		})
	}
}

func TestCampaignRecordsRecogniseTheirOwnUnacknowledgedWriteAndNoOthers(t *testing.T) {
	c := newRecordsCluster(t)
	state := filepath.Join(t.TempDir(), "state")
	r := c.campaign(state)
	unseen := *r
	recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "landed", 0o644)
	if err := unseen.save(); err != nil {
		t.Fatal(err)
	}
	recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "next", 0o644)
	if err := r.save(); err != nil || c.stored().Generation != 3 {
		t.Fatalf("the save after its own unacknowledged write ended with %v at generation %d, want 3", err, c.stored().Generation)
	}
	other := newCampaignRecords(context.Background(), c.kube, state, recordsTestCampaign)
	if err := other.adopt(); err != nil {
		t.Fatal(err)
	}
	if err := other.save(); err != nil {
		t.Fatal(err)
	}
	held := c.read("root/manifest.json")
	recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "by the refused one", 0o644)
	for range 2 {
		if err := r.save(); !errors.Is(err, errCampaignRecordsTaken) || c.read("root/manifest.json") != held {
			t.Fatalf("the campaign whose records another took ended with %v, want it refused and the claim unchanged", err)
		}
	}
}

func TestCampaignRecordsWriteFailsWithoutItsClaimOrRoom(t *testing.T) {
	t.Run("a missing claim is never made again", func(t *testing.T) {
		c := newRecordsCluster(t)
		state := filepath.Join(t.TempDir(), "state")
		r := c.campaign(state)
		if err := os.Remove(filepath.Join(c.dir, "pvc."+recordsTestCampaign+"-records.json")); err != nil {
			t.Fatal(err)
		}
		c.fault("lose-pod")
		recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "more", 0o644)
		if err := r.save(); !errors.Is(err, errCampaignRecordsLost) || !strings.Contains(err.Error(), recordsTestCampaign+"-records") {
			t.Errorf("a save with no claim ended with %v, want its records named as lost", err)
		}
		if strings.Count(c.read("log"), "create -f") != 2 {
			t.Errorf("the write made the claim or a pod again:\n%s", c.read("log"))
		}
	})
	t.Run("a full claim keeps its last records", func(t *testing.T) {
		c := newRecordsCluster(t)
		state := filepath.Join(t.TempDir(), "state")
		r := c.campaign(state)
		held := c.read("root/manifest.json")
		c.fault("full")
		recordsTestWrite(t, filepath.Join(state, "inputs", "more.json"), "more", 0o644)
		if err := r.save(); err == nil || !strings.Contains(err.Error(), "No space left on device") || c.read("root/manifest.json") != held {
			t.Errorf("a save on a full claim ended with %v, want its reason and the last manifest kept", err)
		}
	})
}

func TestCampaignRecordsRestoreWholeOrNotAtAll(t *testing.T) {
	restore := func(c *recordsCluster, dir string) error {
		return restoreCampaignRecords(context.Background(), c.kube, recordsTestCampaign, dir, func(string, campaignRecordsMarker) error { return nil })
	}
	left := func(t *testing.T, dir string) {
		t.Helper()
		entries, err := os.ReadDir(filepath.Dir(dir))
		if err != nil || len(entries) != 0 {
			t.Errorf("the refused restore left %v (%v)", entries, err)
		}
	}
	t.Run("whole", func(t *testing.T) {
		c := newRecordsCluster(t)
		state := filepath.Join(t.TempDir(), "state")
		c.campaign(state)
		want, err := os.ReadFile(filepath.Join(state, campaignStateFile))
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "restored")
		if err := restore(c, out); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(out, campaignStateFile))
		info, statErr := os.Stat(filepath.Join(out, "inputs", "table.json"))
		if err != nil || string(got) != string(want) || statErr != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the restore gave %q (%v) and the table %v (%v), want the stored bytes and modes", got, err, info, statErr)
		}
	})
	for name, change := range map[string]func(*recordsCluster){
		"corrupt blob": func(c *recordsCluster) {
			recordsTestWrite(c.t, filepath.Join(c.dir, "root", "blobs", c.stored().Files["inputs/table.json"].SHA256), "{!\n", 0o644)
		},
		"missing blob": func(c *recordsCluster) {
			if err := os.Remove(filepath.Join(c.dir, "root", "blobs", c.stored().Files["inputs/table.json"].SHA256)); err != nil {
				c.t.Fatal(err)
			}
		},
		"truncated answer": func(c *recordsCluster) { c.fault("truncate") },
		"no records yet": func(c *recordsCluster) {
			if err := os.Remove(filepath.Join(c.dir, "root", "manifest.json")); err != nil {
				c.t.Fatal(err)
			}
		},
		"a path outside": func(c *recordsCluster) {
			recordsTestWrite(c.t, filepath.Join(c.dir, "root", "manifest.json"), strings.Replace(c.read("root/manifest.json"), `"inputs/table.json"`, `"../table.json"`, 1), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newRecordsCluster(t)
			c.campaign(filepath.Join(t.TempDir(), "state"))
			change(c)
			out := filepath.Join(t.TempDir(), "restored")
			if err := restore(c, out); err == nil {
				t.Errorf("a restore with a %s succeeded", name)
			}
			left(t, out)
		})
	}
}
