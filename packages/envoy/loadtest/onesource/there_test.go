package onesource_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	fakeKubectl = `#!/usr/bin/env bash
F=${0%/*}
[ "$1 $2" = "-n somewhere" ] || { echo "no namespace" >&2; exit 1; }
shift 2
if [ -s "$F/trouble" ]; then
  echo "$*" >>"$F/troubled"; [ ! -e "$F/partly" ] || echo '{"data":'
  head -n 1 "$F/trouble" >&2; sed -i 1d "$F/trouble"; exit 1
fi
[ ! -e "$F/forbidden" ] || { echo "Error from server (Forbidden): a-planted-word" >&2; exit 1; }
up() { [ -e "$F/up" ]; }
case $1 in
get)
  if [ "$2" = pods ]; then
    case $4 in
    dispatch-loadtest/run=a-run,dispatch-loadtest/role=runner) echo runner-0 ;;
    dispatch-loadtest/run=a-run,dispatch-loadtest/deployment=*) ! up || echo "${4##*=}-0" ;;
    esac
  elif grep -qxs Forbidden "$F/$2/$3"; then echo "Error from server (Forbidden): a-planted-word" >&2; exit 1
  elif [ -e "$F/$2/$3" ]; then cat "$F/$2/$3"
  else echo "Error from server (NotFound): $2 \"$3\" a-planted-word" >&2; exit 1; fi ;;
apply) object=$(cat); printf %s "$object" >"$F/configmap/$(jq -r .metadata.name <<<"$object")" ;;
delete) rm -f "$F/$2/$3" ;;
scale) echo "scale ${*:4}" >>"$F/verbs"; rm -f "$F/up" ;;
wait) ;;
exec)
  shift; [ "$1" != -i ] || shift
  pod=$1; shift 4
  if [[ -e "$F/late" && "$*" = *setsid* ]]; then
    rm "$F/late"; "$@"; echo "Unable to connect to the server" >&2; exit 1
  fi
  [ "$pod" = runner-0 ] && exec "$@"
  up || { echo "Error from server (NotFound): pods" >&2; exit 1; }
  if [ "$2" = server-log-read ]; then exec cat "$F/root/log"; fi
  args=("$@")
  args=("${args[@]//\/usr\/local\/bin\//"$F/root/usr/local/bin/"}")
  args=("${args[@]//\/proc\/1\//"$F/root/"}")
  args=("${args[@]/#cd \/ /"cd $F/root "}")
  if [ "$1" = cat ] && [ -s "$F/cuts" ]; then
    sed -i 1d "$F/cuts"; "${args[@]}" | head -c 5; exit
  fi
  exec "${args[@]}" ;;
esac
`
	fakeCluster = `#!/usr/bin/env bash
F=${0%/*}
echo "$*" >>"$F/verbs"
case $1 in
start | rollout)
  touch "$F/up"
  [ -e "$F/silent" ] || echo '{"message":"dispatch: version pass deferred"}' >>"$F/root/log" ;;
up) echo '{"data": {"run": "a-run"}}' >"$F/configmap/lock" ;;
replay-mix) rm -f "$F/up" ;;
down) rm -f "$F/up" "$F/configmap/lock" ;;
esac
`
	publicList = `{"data": {"public-projects.json": "{}"}}`
	lostLock   = `{"data": {"run": "a-lost-run", "issue": "TEST-1", "holder-pod": "a-pod", "holder-uid": "a-uid"}}`
)

type cluster struct {
	*onesource.There
	dir, password string
	database      *pgx.ConnConfig
	out           *bytes.Buffer

	silence func()

	mu    sync.Mutex
	asked []onesource.Asking
}

func (c *cluster) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(c.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o700)); err != nil {
		t.Fatal(err)
	}
}

func (c *cluster) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func passwordOf(config *pgx.ConnConfig) string { return cmp.Or(config.Password, "a-planted-word") }

func secretOf(t *testing.T, config *pgx.ConnConfig, without string) string {
	t.Helper()
	data := map[string][]byte{
		"name": []byte("a-clone"), "address": fmt.Appendf(nil, "%s:%d", config.Host, config.Port),
		"user": []byte(config.User), "password": []byte(passwordOf(config)), "copy_id": []byte("copy-one"), "tier": []byte("machine-a"),
	}
	delete(data, without)
	raw, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func inCluster(t *testing.T) *cluster {
	t.Helper()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	dir := t.TempDir()
	c := &cluster{dir: dir, password: passwordOf(config), database: config, out: &bytes.Buffer{}}
	log := onesource.NewLog(c.out, time.Now)
	c.There = &onesource.There{
		Log: log, Out: c.out, Dir: filepath.Join(dir, "logs"), Deferred: 50 * time.Millisecond, Expected: onesource.Expected{Bare: true}, LookEvery: time.Millisecond,
		StillPublic: func(context.Context, string, string, time.Time) error { return nil }, Issue: "TEST-1", UID: "this-pod",
		Cluster: onesource.Cluster{
			Script: []string{filepath.Join(dir, "cluster.sh")}, Kubectl: []string{filepath.Join(dir, "kubectl")}, Namespace: "somewhere", Lock: "lock",
			Secrets: [2]string{"first-clone", "second-clone"}, Database: config.Database, SSLMode: "disable", Public: "public", Result: "result",
			Up: []string{"up", "{address}", "{clone}", "{secret}", "{image}"}, Start: []string{"start", "{public}"},
			Load: []string{"replay-mix", "{name}", "{warm}", "{hour}"}, Roll: []string{"rollout", "{commit}", "{image}", "{public}"}, Down: []string{"down"}, Lost: []string{"down", "--run", "{run}"},
			Images: map[onesource.Build]struct{ Commit, Image string }{onesource.Original: {"aaa", "image-a"}, onesource.Fill: {"fff", "image-f"}},
			API:    "dispatch", Worker: "dispatch-worker", Server: "http://servers", Window: "/steps/{name}/meta.json",
			Judge: []string{"cp", filepath.Join(dir, "report"), filepath.Join(dir, "judged-{name}")}, Report: filepath.Join(dir, "judged-{name}"),
			Attend: []string{"sh", "-c", `echo >>"$1/started"; touch "$1/attending"; while [ -e "$1/attending" ]; do sleep 0.05; done`, "sh", "{work}"}, Work: filepath.Join(dir, "work"),
			Without: []string{"EMBEDDER_"}, With: []string{"MADE=here"},
		},
	}
	for name, content := range map[string]string{
		"kubectl": fakeKubectl, "cluster.sh": fakeCluster, "logs/none": "", "configmap/public": publicList, "configmap/lock": lostLock,
		"secret/first-clone": secretOf(t, config, ""), "secret/second-clone": secretOf(t, config, "user"), "root/log": "", "verbs": "", "report": judgeReport,
		"root/usr/local/bin/envoy-dispatch": "#!/bin/sh\necho \"versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse\"\n", "root/var/run/secrets/chat/token": "a-planted-word",
		"root/environ":                "A=1\x00EMBEDDER_KEY=k\x00KUBERNETES_PORT=1\x00CERTS=/var/run/certs:/var/run/none\x00KEY=/var/run/secrets/chat/token\x00",
		"root/var/run/certs/chat.pem": "a certificate",
	} {
		c.write(t, name, content)
	}
	c.attended(t)
	return c
}

func (c *cluster) attended(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	var waiting sync.WaitGroup
	c.silence = func() { stop(); waiting.Wait() }
	t.Cleanup(c.silence)
	asks := filepath.Join(c.dir, "work", "first-clone", "asks")
	waiting.Go(func() {
		for n := 1; ctx.Err() == nil; {
			time.Sleep(time.Millisecond)
			raw, err := os.ReadFile(filepath.Join(asks, fmt.Sprintf("%d.asked", n)))
			var asking onesource.Asking
			if err != nil || json.Unmarshal(raw, &asking) != nil {
				continue
			}
			answer := onesource.Answered{Lines: fmt.Sprintf("measured %d\n", n)}
			switch asking.Do {
			case onesource.DoAlone:
				answer.Items = []onesource.Item{{Subject: "a list"}}
			case onesource.DoHour:
				answer.Hour = &onesource.Hour{Build: string(asking.Build)}
			case onesource.DoBeside:
				answer.Waits = &onesource.Waits{Writes: 7}
			}
			if asking.Do == onesource.DoHour || asking.Do == onesource.DoBeside {
				if _, err := os.Stat(filepath.Join(asks, fmt.Sprintf("%d.over", n))); err != nil {
					continue
				}
			}
			c.mu.Lock()
			c.asked = append(c.asked, asking)
			c.mu.Unlock()
			raw, _ = json.Marshal(answer)
			if err := onesource.Folder(asks).Put(ctx, fmt.Sprintf("%d.answered", n), raw); err != nil {
				t.Error(err)
			}
			n++
		}
	})
}

func TestARunInTheClusterMovesItsServersByTheCommandsAndMeasuresInTheOtherPod(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	c.Warm, c.Hourly, c.LoadWithin = 10*time.Minute, time.Hour, 20*time.Minute
	longest := time.Duration(0)
	c.StillPublic = func(_ context.Context, _, _ string, until time.Time) error {
		longest = max(longest, time.Until(until).Round(time.Minute))
		return nil
	}
	id, err := c.Clone(ctx, 1)
	if err != nil || id != "copy-one" {
		t.Fatalf("the clone is %q, %v", id, err)
	}
	c.write(t, "late", "")
	if err := c.Serve(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.ConnectConfig(ctx, c.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	mustExec(t, db, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (1, 'public', 'graph_tuples', $1, now()) on conflict do nothing`, onesource.ControlIndexes[0])
	if err := c.Drop(ctx, onesource.ControlIndexes); err != nil {
		t.Fatal(err)
	}
	items, err := c.Alone(ctx, onesource.Original)
	if err != nil || len(items) != 1 {
		t.Fatalf("alone without the indexes that the control dropped: %v, %v", items, err)
	}
	hour, err := c.Hour(ctx, onesource.Original, "one")
	if err != nil || hour.Broken != "" || len(hour.Numbers) != 2 {
		t.Fatalf("the hour: %+v, %v", hour, err)
	}
	waits, err := c.Roll(ctx, onesource.Fill)
	if err != nil || waits.Writes != 7 {
		t.Fatalf("the roll: %+v, %v", waits, err)
	}
	if err := errors.Join(c.Down(ctx), c.Down(ctx)); err != nil {
		t.Fatal(err)
	}

	if longest != 90*time.Minute {
		t.Errorf("the list of public projects has to hold for %v at the longest; want the whole load", longest)
	}
	secret := c.read(t, "secret/first-clone")
	var object struct{ Data struct{ Address []byte } }
	if err := json.Unmarshal([]byte(secret), &object); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(c.Dir, "public-projects.json")
	want := []string{
		"down --run a-lost-run", "up " + string(object.Data.Address) + " a-clone first-clone image-a", "start " + list, "scale dispatch dispatch-worker",
		"start " + list, "replay-mix one 10m0s 1h0m0s", "start " + list, "rollout fff image-f " + list, "down",
	}
	if got := strings.Split(strings.TrimSpace(c.read(t, "verbs")), "\n"); !slices.Equal(got, want) {
		t.Errorf("the commands are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if started := c.read(t, "work/first-clone/started"); started != "\n" {
		t.Errorf("the measuring started %d times; want once, also where the answer to its start was lost", len(started))
	}
	var deeds []string
	for _, one := range c.asked {
		deeds = append(deeds, strings.TrimSpace(string(one.Do)+" "+string(one.Build)))
	}
	if want := []string{"clone", "alone original", "learn original", "hour original", "beside"}; !slices.Equal(deeds, want) {
		t.Errorf("asked for %q; want %q", deeds, want)
	}
	if at := c.asked[3]; at.Window != "/steps/one/meta.json" || at.Server != "http://servers" || !strings.Contains(c.asked[0].Database, c.password+"@") {
		t.Errorf("the hour asks with %+v, and the clone has the address %q", at, c.asked[0].Database)
	}
	work := filepath.Join(c.dir, "work", "first-clone")
	files := filepath.Join(work, "files")
	settings := []string{"A=1", "CERTS=" + files + "/var/run/certs:" + files + "/var/run/none", "KEY=" + files + "/var/run/secrets/chat/token", "MADE=here", "DISPATCH_WEB_DIST=" + work + "/web"}
	if got := strings.Split(c.read(t, "work/first-clone/environment"), "\n"); !slices.Equal(got, settings) {
		t.Errorf("the settings are %q; want %q", got, settings)
	}
	for name, content := range map[string]string{
		"files/var/run/certs/chat.pem": "a certificate", "files/var/run/secrets/chat/token": "a-planted-word", "attending": "",
		"servers/original": c.read(t, "root/usr/local/bin/envoy-dispatch"), "servers/fill": c.read(t, "root/usr/local/bin/envoy-dispatch"),
	} {
		if got := c.read(t, "work/first-clone/"+name); got != content {
			t.Errorf("%s holds %q; want %q", name, got, content)
		}
	}
	if out := c.out.String(); strings.Contains(out, "planted") || !strings.Contains(out, "measured 5") {
		t.Errorf("the log lacks the measuring's lines or holds a secret: %s", out)
	}
}

func served(t *testing.T) (*cluster, context.Context) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(stop)
	c := inCluster(t)
	if _, err := c.Clone(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx); err != nil {
		t.Fatal(err)
	}
	return c, ctx
}

func TestARunEndsWhereTheMeasuringInTheOtherPodHasEnded(t *testing.T) {
	t.Parallel()
	c, ctx := served(t)
	c.silence()
	time.AfterFunc(300*time.Millisecond, func() { _ = os.Remove(filepath.Join(c.dir, "work/first-clone/attending")) })
	began := time.Now()
	if _, err := c.Alone(ctx, onesource.Original); err == nil || !strings.Contains(err.Error(), "the measuring in the other pod ended") {
		t.Errorf("without the measuring the run goes on: %v", err)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("the end was seen after %v", took)
	}
}

func TestAClusterThatDoesNotAnswerIsAskedAgainAndAnAnswerThatRefusesIsNot(t *testing.T) {
	t.Parallel()
	c, ctx := served(t)
	keeper := onesource.InConfigMap{There: c.There}
	c.write(t, "trouble", "Unable to connect to the server: a-planted-word\nError from server (ServiceUnavailable): a-planted-word\nerror: error dialing backend: a-planted-word\n")
	if err := keeper.Write(ctx, onesource.Record{First: &onesource.FirstHalf{Copy: "copy-one"}}); err != nil {
		t.Fatalf("after three times without an answer: %v", err)
	}
	if got, err := keeper.Read(ctx); err != nil || got.First == nil || got.First.Copy != "copy-one" {
		t.Errorf("the record that was sent again comes back as %+v, %v", got.First, err)
	}
	if asked := strings.Count(c.read(t, "troubled"), "apply"); asked != 3 {
		t.Errorf("asked %d times without an answer", asked)
	}
	if told := strings.Count(c.out.String(), "the cluster does not answer"); told != 1 || strings.Contains(c.out.String(), "planted") {
		t.Errorf("the trouble is told %d times: %s", told, c.out.String())
	}
	for _, refusal := range []string{"Error from server (Forbidden): connection refused", "connection refused\ncommand terminated with exit code 7", "a-planted-word"} {
		c.write(t, "troubled", "")
		c.write(t, "trouble", strings.ReplaceAll(refusal, "\n", " ")+"\nUnable to connect to the server\n")
		if err := keeper.Write(ctx, onesource.Record{}); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v; want the end", refusal, err)
		}
		if asked := strings.Count(c.read(t, "troubled"), "apply"); asked != 1 {
			t.Errorf("%s: asked %d times", refusal, asked)
		}
		c.write(t, "trouble", "")
	}
	c.write(t, "troubled", "")
	c.write(t, "partly", "")
	c.write(t, "trouble", strings.Repeat("Unable to connect to the server\n", 2))
	if got, err := keeper.Read(ctx); err == nil {
		t.Errorf("an answer that was cut off reads as %+v", got)
	}
	if asked := strings.Count(c.read(t, "troubled"), "get"); asked != 1 {
		t.Errorf("asked %d times for an answer whose first part is there; want once, since a second answer would stand behind it", asked)
	}
}

func TestTheServersOfALostPodAreTakenDownBeforeTheNextCloneIsThere(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	if err := c.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if verbs := c.read(t, "verbs"); verbs != "down --run a-lost-run\n" {
		t.Errorf("a program that started anew ran %q; want the end of the run that the lock names", verbs)
	}
	if err := c.Down(ctx); err != nil || strings.Count(c.read(t, "verbs"), "\n") != 1 {
		t.Errorf("without a lock there is nothing to end: %v, %q", err, c.read(t, "verbs"))
	}
}

func TestOnlyARunOfThisIssueWhosePodHasEndedIsTakenDown(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	if _, err := c.Clone(ctx, 1); err != nil {
		t.Fatal(err)
	}
	pod := func(uid, more, phase string) string {
		return fmt.Sprintf(`{"metadata": {"uid": %q%s}, "status": {"phase": %q}}`, uid, more, phase)
	}
	running := pod("a-uid", "", "Running")
	for _, one := range []struct{ name, lock, pod, says string }{
		{"another issue's run", strings.Replace(lostLock, "TEST-1", "TEST-2", 1), pod("another", "", "Running"), "a run of another issue"},
		{"a run of nobody", `{"data": {"run": "a-lost-run"}}`, pod("another", "", "Running"), "a run of another issue"},
		{"a run whose pod runs", lostLock, running, "still runs"},
		{"a run whose pod waits for a machine", lostLock, pod("a-uid", "", "Pending"), "still runs"},
		{"a pod that nobody can read", lostLock, "Forbidden\n", "the pod that holds the lock"},
		{"this pod's own run", strings.Replace(lostLock, "a-uid", "this-pod", 1), pod("this-pod", "", "Running"), ""},
		{"a pod that ended", lostLock, pod("a-uid", "", "Failed"), ""},
		{"a pod that came to its end", lostLock, pod("a-uid", "", "Succeeded"), ""},
		{"a pod that somebody deletes", lostLock, pod("a-uid", `, "deletionTimestamp": "2027-01-01T00:00:00Z"`, "Running"), ""},
		{"a pod that has another one's name", lostLock, pod("another", "", "Running"), ""},
	} {
		c.write(t, "verbs", "")
		c.write(t, "configmap/lock", one.lock)
		c.write(t, "pod/a-pod", one.pod)
		ended := c.Down(ctx)
		if one.says == "" {
			if got := c.read(t, "verbs"); ended != nil || got != "down --run a-lost-run\n" {
				t.Errorf("%s: %v, and the commands are %q; want its end", one.name, ended, got)
			}
			continue
		}
		for which, err := range map[string]error{"the end": ended, "the start": c.Serve(ctx)} {
			if err == nil || !strings.Contains(err.Error(), one.says) {
				t.Errorf("%s, %s: %v; want %q", one.name, which, err, one.says)
			}
		}
		if got := c.read(t, "verbs"); got != "" {
			t.Errorf("%s: the program ran %q; want nothing", one.name, got)
		}
	}
	if out := c.out.String(); !strings.Contains(out, `"issue":"TEST-2","run":"a-lost-run","pod":"a-pod"`) {
		t.Errorf("the log does not name the holder of the lock:\n%s", out)
	}
}

// Not parallel: it sets the environment.
func TestARunInTheClusterNeedsALockAndAnIssueOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	of := func(lock string) string {
		one, images := []string{"one"}, map[onesource.Build]struct{ Commit, Image string }{}
		for _, build := range []onesource.Build{onesource.Original, onesource.BeforeThem, onesource.Fill, onesource.Graph} {
			images[build] = struct{ Commit, Image string }{"aaa", "image"}
		}
		raw, err := json.Marshal(onesource.Cluster{
			Script: one, Kubectl: one, Namespace: "a", Lock: lock, Lost: one, Secrets: [2]string{"a", "b"}, Database: "a", SSLMode: "a", Public: "a", Result: "a", Up: one, Start: one,
			Load: one, Roll: one, Down: one, API: "a", Worker: "a", Server: "a", Window: "a", Judge: one, Report: "a", Attend: one, Work: "/work", Images: images,
		})
		path := filepath.Join(dir, lock)
		if err := errors.Join(err, os.WriteFile(path, raw, 0o600)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, one := range []struct{ issue, uid, lock, says string }{
		{"TEST-1", "a-uid", "dispatch-loadtest-lock", "the lock that the runs of every issue share"},
		{"", "a-uid", "own-dispatch-loadtest-lock", "needs LEGION_ISSUE and POD_UID"},
		{"TEST-1", "", "own-dispatch-loadtest-lock", "needs LEGION_ISSUE and POD_UID"},
	} {
		t.Setenv("LEGION_ISSUE", one.issue)
		t.Setenv("POD_UID", one.uid)
		fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
		err := onesource.RunLists(context.Background(), fs, func(fs *flag.FlagSet, args []string) error { return fs.Parse(args) }, onesource.Also{},
			[]string{"-dir", dir, "-skip-deletion", "-cluster-file", of(one.lock)}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), one.says) {
			t.Errorf("issue %q, pod %q, lock %q: %v; want %q", one.issue, one.uid, one.lock, err, one.says)
		}
	}
}

func TestServersThatDoNotLeaveTheOldVersionsAloneAreStopped(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	c.write(t, "silent", "")
	if _, err := c.Clone(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx); err == nil || !strings.Contains(err.Error(), "did not say that it leaves the old versions") {
		t.Errorf("a silent worker gives %v", err)
	}
	if verbs := c.read(t, "verbs"); !strings.HasSuffix(verbs, "\ndown\n") {
		t.Errorf("the servers still run after %q", verbs)
	}
}

func TestABuildInTheClusterThatRefusesAMigrationOfTheCopyEndsTheRun(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	if _, err := c.Clone(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx); err != nil {
		t.Fatal(err)
	}
	c.write(t, "root/usr/local/bin/envoy-dispatch", "#!/bin/sh\necho 'versions: schema_migrations records 3 versions'\necho 'versions: REFUSED'\n")
	if _, err := c.Roll(ctx, onesource.Fill); err == nil || !strings.Contains(err.Error(), "refuses a migration of the database") {
		t.Errorf("a build that refuses a migration gives %v", err)
	}
}

func TestAProgramThatComesInPartIsCarriedAgain(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	for _, one := range []struct {
		cuts string
		says string
	}{{"\n\n", ""}, {"\n\n\n", "did not come whole"}} {
		c := inCluster(t)
		c.write(t, "root/environ", "")
		c.write(t, "cuts", "\n"+one.cuts)
		if _, err := c.Clone(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if err := c.Serve(ctx); (err == nil) != (one.says == "") || err != nil && !strings.Contains(err.Error(), one.says) {
			t.Errorf("%d cuts: %v; want %q", len(one.cuts), err, one.says)
		}
	}
}

func TestARunWaitsForAListOfPublicProjectsAndEndsWithAProjectThatIsNotOne(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	if err := os.Remove(filepath.Join(c.dir, "configmap/public")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Clone(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var untils []time.Duration
	c.StillPublic = func(_ context.Context, _, list string, until time.Time) error {
		if raw, err := os.ReadFile(list); err != nil || string(raw) != "{}" {
			return fmt.Errorf("the list is %q: %w", raw, err)
		}
		untils = append(untils, time.Until(until).Round(time.Minute))
		if len(untils) < 3 {
			return onesource.ErrListTooOld
		}
		return onesource.NotPublic(4)
	}
	time.AfterFunc(300*time.Millisecond, func() { c.write(t, "configmap/public", publicList) })
	err := c.Serve(ctx)
	if err == nil || err.Error() != "projects of the clone that are not public in production now: 4" {
		t.Errorf("four projects that are not public give %v", err)
	}
	if want := []time.Duration{time.Hour, time.Hour, time.Hour}; !slices.Equal(untils, want) {
		t.Errorf("the list was looked at with %v; want %v", untils, want)
	}
	if verbs := c.read(t, "verbs"); strings.Contains(verbs, "start") {
		t.Errorf("the servers started: %q", verbs)
	}
	if told := strings.Count(c.out.String(), "waiting for a newer list"); told != 1 {
		t.Errorf("the wait is told %d times", told)
	}
}

func TestTheRecordStandsInAConfigMap(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	keeper := onesource.InConfigMap{There: c.There}
	if record, err := keeper.Read(ctx); err != nil || record.First != nil {
		t.Errorf("without a ConfigMap the record is %+v, %v", record, err)
	}
	want := onesource.Record{First: &onesource.FirstHalf{Copy: "copy-one", Faults: 3}}
	if err := keeper.Write(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := keeper.Read(ctx); err != nil || got.First == nil || got.First.Faults != 3 || got.First.Copy != "copy-one" {
		t.Errorf("the record comes back as %+v, %v", got.First, err)
	}
	if err := c.Rights(ctx); err != nil {
		t.Errorf("the rights: %v", err)
	}
	if left, err := filepath.Glob(filepath.Join(c.dir, "configmap", "*-try")); err != nil || len(left) != 0 {
		t.Errorf("the try of the rights leaves %q, %v", left, err)
	}
	c.write(t, "forbidden", "")
	if err := c.Rights(ctx); err == nil || !strings.Contains(err.Error(), "the cluster answers Forbidden") || strings.Contains(err.Error(), "planted") {
		t.Errorf("without a right the run ends with %v", err)
	}
	if err := os.Remove(filepath.Join(c.dir, "forbidden")); err != nil {
		t.Fatal(err)
	}
	c.write(t, "configmap/result", "a-planted-word")
	if _, err := keeper.Read(ctx); err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("a ConfigMap that is none gives %v", err)
	}
}

func TestACloneIsNamedByItsWholeSecret(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	if _, err := c.Clone(context.Background(), 2); err == nil || !strings.Contains(err.Error(), "lacks user") {
		t.Errorf("a Secret without a user gives %v", err)
	}
	c.MachineKey, c.Expected.Machine = "tier", "machine-b"
	if _, err := c.Clone(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "machine") {
		t.Errorf("another machine than the one expected gives %v", err)
	}
	c.Expected.Machine = "machine-a"
	if _, err := c.Clone(context.Background(), 1); err != nil {
		t.Errorf("the machine that was expected gives %v", err)
	}
	if !c.Answers(context.Background(), 1) || c.Answers(context.Background(), 2) {
		t.Error("the first clone answers and the second one has no login")
	}
	if err := os.Remove(filepath.Join(c.dir, "secret/second-clone")); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := c.Clone(ctx, 2); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(c.out.String(), "waiting for the clone") {
		t.Errorf("without a Secret the run does not wait: %v", err)
	}
}
