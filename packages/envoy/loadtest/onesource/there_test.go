package onesource_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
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
    [ "$5 $6 $7" = "--field-selector=status.phase=Running -o json" ] || { echo "error: a-planted-word" >&2; exit 1; }
    there=
    case $4 in
    dispatch-loadtest/run=a-run,dispatch-loadtest/role=runner) there=runner-0 ;;
    dispatch-loadtest/run=a-run,dispatch-loadtest/deployment=*) ! up || there=${4##*=}-0 ;;
    esac
    jq -n --arg there "$there" '{items: ([{metadata: {name: "a-pod-that-goes", deletionTimestamp: "2027-01-14T07:00:00Z"}}] + [select($there != "") | {metadata: {name: $there}}])}'
  elif grep -qxs Forbidden "$F/$2/$3"; then echo "Error from server (Forbidden): a-planted-word" >&2; exit 1
  elif [ -e "$F/$2/$3" ]; then cat "$F/$2/$3"
  else echo "Error from server (NotFound): $2 \"$3\" a-planted-word" >&2; exit 1; fi ;;
apply) object=$(cat); printf %s "$object" >"$F/configmap/$(jq -r .metadata.name <<<"$object")" ;;
delete) rm -f "$F/$2/$3"; [ ! -e "$F/$2/$3-next" ] || mv "$F/$2/$3-next" "$F/$2/$3" ;;
scale) echo "scale ${*:4}" >>"$F/verbs"; [ "$4" != dispatch ] || rm -f "$F/up" ;;
patch)
  [ -e "$F/$2/$3" ] || { echo "Error from server (NotFound): $2 \"$3\" a-planted-word" >&2; exit 1; }
  jq --argjson more "$7" '. * $more' "$F/$2/$3" >"$F/patched" && mv "$F/patched" "$F/$2/$3" ;;
wait) [[ "$*" = *'!batch.kubernetes.io/job-name'* ]] || { echo "error: timed out waiting for the condition on pods/the-ended-migration-of-the-same-deployment" >&2; exit 1; } ;;
exec)
  shift; [ "$1" != -i ] || shift
  pod=$1; shift 4
  if [ "$pod" = postgres-0 ]; then
    echo "$*" >>"$F/asked-of-postgres"
    if [[ "$*" == *postmaster.pid* ]]; then
      sh -c "$3" sh "$F/data" || exit
      [ ! -e "$F/pod/postgres-0-next" ] || mv "$F/pod/postgres-0-next" "$F/pod/postgres-0"
      exit 0
    fi
    [ ! -e "$F/keeps" ] || { echo "a-planted-word" >&2; exit 1; }
    exit 0
  fi
  if [[ -e "$F/late" && "$*" = *setsid* ]]; then
    rm "$F/late"; "$@"; echo "Unable to connect to the server" >&2; exit 1
  fi
  [ "$pod" = runner-0 ] && exec "${@/#\/etc\/hosts/"$F/hosts"}"
  up || { echo "Error from server (NotFound): pods" >&2; exit 1; }
  if [ "$2" = server-log-read ]; then exec jq -c --arg since "${*: -1}" 'select(.time >= $since)' "$F/root/log"; fi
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
  [ ! -e "$F/runs-it-already" ] || exit 0
  now=$(date -u +%FT%TZ)
  echo '{"time":"'"$now"'","message":"dispatch: built an owed index","index":"public.an_index","table":"public.graph_tuples","took":"2s"}' >"$F/root/log"
  [ -e "$F/silent" ] || echo '{"time":"'"$now"'","message":"dispatch: version pass deferred"}' >>"$F/root/log" ;;
up) echo '{"data": {"run": "a-run"}}' >"$F/configmap/lock" ;;
replay-mix) rm -f "$F/up"; [ ! -e "$F/no-load" ] || { echo "a-planted-word" >&2; exit 7; } ;;
down) rm -f "$F/up" "$F/configmap/lock" ;;
esac
`
	readyAt    = "2027-01-14T07:00:00Z"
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
		"user": []byte(config.User), "password": []byte(passwordOf(config)), "copy_id": []byte("copy-one"), "ready_at": []byte(readyAt), "tier": []byte("machine-a"),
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
			Secrets: [2]string{"first-clone", "second-clone"}, Database: config.Database, SSLMode: "disable", Public: "public", Results: [2]string{"first-result", "second-result"},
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
		"kubectl": fakeKubectl, "cluster.sh": fakeCluster, "logs/none": "", "hosts": "127.0.0.1\tlocalhost\n10.0.0.1 accounts.example # one-source-lists\n", "pod/dispatch-0": "10.0.0.2 accounts.example\n10.0.0.3 files.example store.example\n", "configmap/public": publicList, "configmap/lock": lostLock,
		"secret/first-clone": secretOf(t, config, ""), "secret/second-clone": secretOf(t, config, "user"), "root/log": "", "verbs": "", "report": judgeReport,
		"root/usr/local/bin/envoy-dispatch": "#!/bin/sh\necho \"versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse\"\n", "root/var/run/secrets/chat/token": "a-planted-word",
		"root/environ":                "A=1\x00EMBEDDER_KEY=k\x00KUBERNETES_PORT=1\x00CERTS=/var/run/certs:/var/run/none\x00KEY=/var/run/secrets/chat/token\x00",
		"root/var/run/certs/chat.pem": "a certificate",
	} {
		c.write(t, name, content)
	}
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	mustExec(t, conn, `update search_upkeep_state set activated_at = now()`)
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
				answer.Hour = &onesource.Hour{Build: string(asking.Build), From: judgedFrom, To: judgedTo}
			case onesource.DoBeside:
				answer.Waits = &onesource.Waits{Writes: 7}
				if err := onesource.Folder(asks).Put(ctx, fmt.Sprintf("%d.writing", n), nil); err != nil {
					t.Error(err)
				}
			case onesource.DoHeld:
				answer.Held = &onesource.Before{Queues: map[string]int64{"embedding_queue": 3}}
			case onesource.DoChanged:
				answer.Changed = []onesource.ItemOf{{Subject: "a list", Item: "#1"}}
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
	clone, err := c.Clone(ctx, 1, "")
	if err != nil || clone.Name != "a-clone" || clone.Copy != "copy-one" || clone.Ready.Format(time.RFC3339) != readyAt {
		t.Fatalf("the clone is %+v, %v", clone, err)
	}
	c.write(t, "late", "")
	if err := c.Serve(ctx, onesource.Original); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.ConnectConfig(ctx, c.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	mustExec(t, db, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (1, 'public', 'graph_tuples', $1, now()) on conflict do nothing`, onesource.ControlIndexes[0])
	oldEvents(t, db, 9, []int64{5}, []int64{12})
	c.Range = 4
	if err := c.Drop(ctx, onesource.ControlIndexes); err != nil {
		t.Fatal(err)
	}
	items, err := c.Alone(ctx, onesource.Original, onesource.Pass{})
	if err != nil || len(items) != 1 {
		t.Fatalf("alone without the indexes that the control dropped: %v, %v", items, err)
	}
	hour, err := c.Hour(ctx, onesource.Original, "one")
	if err != nil || hour.Broken != "" || len(hour.Numbers) != 3 {
		t.Fatalf("the hour: %+v, %v", hour, err)
	}
	held, err := c.Held(ctx)
	if err != nil || held.Queues["embedding_queue"] != 3 {
		t.Fatalf("what the clone holds: %+v, %v", held, err)
	}
	mustExec(t, db, `update key_fills set started_at = now(), done_at = now(); insert into key_fills (table_name, started_at, done_at) values ('an_old_step', now(), now()), ('a_new_step', null, null)`)
	waits, err := c.Roll(ctx, onesource.Original, onesource.Fill)
	if err != nil || waits.Writes != 7 {
		t.Fatalf("the roll: %+v, %v", waits, err)
	}
	if got := c.Unfilled(); len(got) != 1 || !slices.Equal(got[onesource.Fill], []string{"a_new_step"}) {
		t.Errorf("the steps of the key fill that nobody filled are %v; want the new one of the later build", got)
	}
	changed, err := c.Changed(ctx, held)
	if err != nil || len(changed) != 1 || changed[0].Item != "#1" {
		t.Fatalf("what the roll changed: %+v, %v", changed, err)
	}
	if err := errors.Join(c.Down(ctx), c.Down(ctx)); err != nil {
		t.Fatal(err)
	}

	if said := c.out.String(); strings.Count(said, `"what":"the indexes that the worker has to build","missing":0`) != 4 || !strings.Contains(said, `"what":"an index that the worker built","index":"an_index","table":"graph_tuples","took":2000`) {
		t.Errorf("after one of its four starts the program does not say that each index stands, or how long the worker took: %s", said)
	}
	if said := c.out.String(); strings.Count(said, `"what":"the rows of the search for the text files","missing":0`) != 4 {
		t.Errorf("after one of its four starts the program does not say that each text file has its row: %s", said)
	}
	if said := c.out.String(); strings.Count(said, `"what":"the copying of the delivery of the old events","done":true,"events":1,"still_without":0`) != 1 {
		t.Errorf("the program does not say that it copied the one old event once: %s", said)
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
		"start " + list, "scale dispatch-worker", "replay-mix one 10m0s 1h0m0s", "start " + list, "rollout fff image-f " + list, "down",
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
	if want := []string{"clone", "learn original", "alone original", "hour original", "held", "beside", "changed"}; !slices.Equal(deeds, want) {
		t.Errorf("asked for %q; want %q", deeds, want)
	}
	if at := c.asked[3]; at.Window != "/steps/one/meta.json" || at.Server != "http://servers" || !strings.Contains(c.asked[0].Database, c.password+"@") {
		t.Errorf("the hour asks with %+v, and the clone is %+v", at, c.asked[0])
	}
	if at := c.asked[6]; at.Server != "http://servers" || at.Held == nil || at.Held.Queues["embedding_queue"] != 3 {
		t.Errorf("what changed is asked with %+v", at)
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
	if hosts, want := c.read(t, "hosts"), "127.0.0.1\tlocalhost\n10.0.0.2 accounts.example # one-source-lists\n10.0.0.3 files.example store.example # one-source-lists\n"; hosts != want {
		t.Errorf("the pod that measures knows the hosts %q; want %q, those of the server's pod in place of the last ones", hosts, want)
	}
	if pages, err := os.ReadDir(filepath.Join(work, "web")); err != nil || len(pages) != 0 {
		t.Errorf("the servers of the measuring get the web pages %v, %v; want none, since no migrate step stored them and a server waits for those it has", pages, err)
	}
	if out := c.out.String(); strings.Contains(out, "planted") || !strings.Contains(out, "measured 7") {
		t.Errorf("the log lacks the measuring's lines or holds a secret: %s", out)
	}
}

func served(t *testing.T) (*cluster, context.Context) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(stop)
	c := inCluster(t)
	if _, err := c.Clone(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx, onesource.Original); err != nil {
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
	if _, err := c.Alone(ctx, onesource.Original, onesource.Pass{}); err == nil || !strings.Contains(err.Error(), "the measuring in the other pod ended") {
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
	if err := keeper.Write(ctx, firstOf("copy-one")); err != nil {
		t.Fatalf("after three times without an answer: %v", err)
	}
	if got, err := keeper.Read(ctx); err != nil || got[0] == nil || got[0].Clone.Copy != "copy-one" || got[1] != nil {
		t.Errorf("the record that was sent again comes back as %+v, %v", got[0], err)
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
		if err := keeper.Write(ctx, firstOf("copy-one")); err == nil || strings.Contains(err.Error(), "planted") {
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
	if _, err := c.Clone(ctx, 1, ""); err != nil {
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
		for which, err := range map[string]error{"the end": ended, "the start": c.Serve(ctx, onesource.Original)} {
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
	of := func(lock, postgres string) string {
		one, images := []string{"one"}, map[onesource.Build]struct{ Commit, Image string }{}
		for _, build := range []onesource.Build{onesource.Original, onesource.BeforeThem, onesource.Fill, onesource.Graph} {
			images[build] = struct{ Commit, Image string }{"aaa", "image"}
		}
		raw, err := json.Marshal(onesource.Cluster{
			Postgres: postgres, MachineKey: "machine", Script: one, Kubectl: one, Namespace: "a", Lock: lock, Lost: one, Secrets: [2]string{"a", "b"}, Database: "a", SSLMode: "require", Public: "a", Results: [2]string{"a", "b"}, Up: one, Start: one,
			Load: one, Roll: one, Down: one, API: "a", Worker: "b", Server: "a", Window: "a", Judge: one, Report: "a", Attend: one, Work: "/work", Images: images,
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
			[]string{"-dir", dir, "-skip-deletion", "-cluster-file", of(one.lock, "")}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), one.says) {
			t.Errorf("issue %q, pod %q, lock %q: %v; want %q", one.issue, one.uid, one.lock, err, one.says)
		}
	}
	t.Setenv("POD_UID", "a-uid")
	for _, one := range []struct {
		postgres string
		trial    bool
		logs     map[string]string
	}{{"", false, onesource.SilentLogs}, {"postgres-0", false, onesource.SilentServer}, {"postgres-0", true, onesource.SilentServer}} {
		there, err := onesource.ThereOf("-dir", dir, "-skip-deletion", "-masked", "-runs", "30", "-hour", "1h", "-warm", "10m", fmt.Sprintf("-trial=%t", one.trial),
			"-expect-machine", "a", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-cluster-file", of("own-dispatch-loadtest-lock", one.postgres))
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(there.Expected.Logs, one.logs) || there.Whole == one.trial {
			t.Errorf("with the database in the pod %q and a trial %v, the log has to be %v, and the clone to be whole %v", one.postgres, one.trial, there.Expected.Logs, there.Whole)
		}
	}
}

func TestServersThatDoNotLeaveTheOldVersionsAloneAreStopped(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	c := inCluster(t)
	c.write(t, "silent", "")
	if _, err := c.Clone(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx, onesource.Original); err == nil || !strings.Contains(err.Error(), "did not say that it leaves the old versions") {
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
	if _, err := c.Clone(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx, onesource.Original); err != nil {
		t.Fatal(err)
	}
	c.write(t, "root/usr/local/bin/envoy-dispatch", "#!/bin/sh\necho 'versions: schema_migrations records 3 versions'\necho 'versions: REFUSED'\n")
	if _, err := c.Roll(ctx, onesource.Original, onesource.Fill); err == nil || !strings.Contains(err.Error(), "refuses a migration of the database") {
		t.Errorf("a build that refuses a migration gives %v", err)
	}
}

func TestARollWaitsForTheWordOfTheWorkerThatRunsAfterIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file string
		there      bool
	}{
		{"the image runs already, so the worker stays and has said it before", "runs-it-already", true},
		{"another worker comes and is silent", "silent", false},
	} {
		in := inCluster(t)
		if _, err := in.Clone(t.Context(), 1, ""); err != nil {
			t.Fatal(err)
		}
		if err := in.Serve(t.Context(), onesource.Original); err != nil {
			t.Fatal(err)
		}
		in.write(t, c.file, "")
		for began := time.Now().Unix(); time.Now().Unix() == began; {
			time.Sleep(time.Millisecond)
		}
		_, err := in.Roll(t.Context(), onesource.Original, onesource.Fill)
		if (err == nil) != c.there || err != nil && (!strings.Contains(err.Error(), "did not say that it leaves the old versions") || strings.Contains(err.Error(), "no such pod")) {
			t.Errorf("%s: the roll says %v", c.name, err)
		}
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
		if _, err := c.Clone(ctx, 1, ""); err != nil {
			t.Fatal(err)
		}
		if err := c.Serve(ctx, onesource.Original); (err == nil) != (one.says == "") || err != nil && !strings.Contains(err.Error(), one.says) {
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
	if _, err := c.Clone(ctx, 1, ""); err != nil {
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
	err := c.Serve(ctx, onesource.Original)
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
	if record, err := keeper.Read(ctx); err != nil || record != (onesource.Record{}) {
		t.Errorf("without a ConfigMap the record is %+v, %v", record, err)
	}
	if err := keeper.Write(ctx, firstOf("copy-one")); err != nil {
		t.Fatal(err)
	}
	if got, err := keeper.Read(ctx); err != nil || got[0] == nil || got[0].Clone.Copy != "copy-one" || got[1] != nil {
		t.Errorf("the record comes back as %+v, %v", got[0], err)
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
	c.write(t, "configmap/first-result", "a-planted-word")
	if _, err := keeper.Read(ctx); err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("a ConfigMap that is none gives %v", err)
	}
}

func TestACloneIsNamedByItsWholeSecret(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	if _, err := c.Clone(ctx, 2, ""); err == nil || !strings.Contains(err.Error(), "lacks user") {
		t.Errorf("a Secret without a user gives %v", err)
	}
	c.MachineKey, c.Expected.Machine = "tier", "machine-b"
	if clone, err := c.Clone(ctx, 1, ""); err != nil || clone.Machine != "machine-a" {
		t.Errorf("the clone is %+v, %v", clone, err)
	}
	if err := c.Fair(ctx); err == nil || !strings.Contains(err.Error(), "machine") {
		t.Errorf("another machine than the one expected gives %v", err)
	}
	c.Expected.Machine = "machine-a"
	if err := c.Fair(ctx); err != nil {
		t.Errorf("the machine that was expected gives %v", err)
	}
	c.write(t, "secret/first-clone", strings.Replace(secretOf(t, c.database, ""), base64.StdEncoding.EncodeToString([]byte(readyAt)), base64.StdEncoding.EncodeToString([]byte("a-planted-word")), 1))
	if _, err := c.Clone(ctx, 1, ""); err == nil || !strings.Contains(err.Error(), "when its copy was ready") || strings.Contains(err.Error(), "planted") {
		t.Errorf("a Secret whose copy was ready at no time gives %v", err)
	}
}

func TestTheFileThatRepairsRowsRunsWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	db, err := pgx.ConnectConfig(ctx, c.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	mustExec(t, db, `create table public.spoiled (id int primary key, word text); insert into public.spoiled select n, 'a planted word' from generate_series(1, 5) n;
		create table public.beside (id int);
		create function public.noted() returns trigger language plpgsql as $$ begin insert into public.beside values (new.id); return null; end $$;
		create trigger noted after update on public.spoiled for each row execute function public.noted()`)
	if _, err := c.Clone(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	for _, one := range []struct {
		name, file string
		changed    map[string]int64
		left       int
		says       string
	}{
		{"its last statement fails", "-- rows public.spoiled=5 public.beside=any\nupdate public.spoiled set word = 'repaired'; insert into public.spoiled values (1, 'another planted word')", nil, 5, "23505"},
		{"it names no rows", "update public.spoiled set word = 'repaired'", nil, 5, "the first line"},
		{"it changes one row too many", "-- rows public.spoiled=2 public.beside=any\nupdate public.spoiled set word = 'repaired' where id < 4", nil, 5, "other rows than"},
		{"it changes one row too few", "-- rows public.spoiled=4 public.beside=any\nupdate public.spoiled set word = 'repaired' where id < 4", nil, 5, "other rows than"},
		{"its trigger changes a table that it does not name", "-- rows public.spoiled=3\nupdate public.spoiled set word = 'repaired' where id < 4", nil, 5, "other rows than"},
		{"it changes another table alone", "-- rows public.spoiled=3\ninsert into public.beside values (1)", nil, 5, "other rows than"},
		{"it ends its transaction", "-- rows public.spoiled=2 public.beside=2\nupdate public.spoiled set word = 'repaired' where id < 3; rollback", nil, 5, "ended its transaction itself"},
		{"a block changes rows that no answer counts", "-- rows public.spoiled=1\ndo $$ begin delete from public.spoiled where id > 3; end $$", nil, 5, "other rows than"},
		{"each statement succeeds", "-- rows public.spoiled=4 public.beside=3\nselect count(*) from public.spoiled; update public.spoiled set word = 'repaired' where id < 4; delete from public.spoiled where id = 5;", map[string]int64{"public.spoiled": 4, "public.beside": 3}, 1, ""},
		{"a second run finds nothing to do", "-- rows public.spoiled=4 public.beside=3\nupdate public.spoiled set word = 'repaired' where id < 4 and word <> 'repaired'", map[string]int64{"public.spoiled": 0, "public.beside": 0}, 1, ""},
		{"it finds nothing to do and a trigger fills its table all the same", "-- rows public.spoiled=4 public.beside=any\ninsert into public.beside values (1)", map[string]int64{"public.spoiled": 0, "public.beside": 1}, 1, ""},
	} {
		changed, err := c.Repair(ctx, one.file)
		var left int
		if err := db.QueryRow(ctx, `select count(*) from public.spoiled where word = 'a planted word'`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(changed, one.changed) || left != one.left || (err == nil) != (one.says == "") || err != nil && (strings.Contains(err.Error(), "planted") || !strings.Contains(err.Error(), one.says)) {
			t.Errorf("%s: it changed %v, %v, and %d rows are as before; want %v, %q and %d", one.name, changed, err, left, one.changed, one.says, one.left)
		}
		if err != nil && !onesource.CanBeAnswered(err) {
			t.Errorf("%s: no other file can repair the rows after %v", one.name, err)
		}
	}
}

func TestACloneThatIsGoneIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	if first, second := c.Stands(ctx, 1), c.Stands(ctx, 2); first != nil || second == nil || errors.Is(second, onesource.ErrGone) {
		t.Errorf("the first clone answers and the second one has no login: %v, %v", first, second)
	}
	gone := func(half int) {
		if err := os.Remove(filepath.Join(c.dir, "secret", []string{"first-clone", "second-clone"}[half-1])); err != nil {
			t.Fatal(err)
		}
	}
	gone(1)
	if err := c.Stands(ctx, 1); !errors.Is(err, onesource.ErrGone) {
		t.Errorf("a clone whose Secret went stands by %v", err)
	}
	if _, err := c.Clone(ctx, 1, ""); !errors.Is(err, onesource.ErrGone) {
		t.Errorf("without the first clone and with the second one the first half goes on: %v", err)
	}
	gone(2)
	for half, seen := range map[int]string{1: "copy-one", 2: "copy-two"} {
		if _, err := c.Clone(ctx, half, seen); !errors.Is(err, onesource.ErrGone) {
			t.Errorf("half %d goes on without the clone that an earlier pod has seen: %v", half, err)
		}
	}
	if strings.Contains(c.out.String(), "waiting for the clone") {
		t.Error("the run waited for a clone that is gone")
	}
	for half := 1; half <= 2; half++ {
		c.out.Reset()
		waits, stop := context.WithCancel(ctx)
		looks := 0
		c.Clock = func() time.Time {
			if looks++; looks == 2 {
				stop()
			}
			return time.Now()
		}
		if _, err := c.Clone(waits, half, ""); !errors.Is(err, context.Canceled) || !strings.Contains(c.out.String(), "waiting for the clone") {
			t.Errorf("half %d does not wait for a clone that nobody has seen yet: %v", half, err)
		}
		stop()
	}
}

func TestTheWaitForACloneEndsAtItsLatestHour(t *testing.T) {
	t.Parallel()
	c, ctx := inCluster(t), t.Context()
	for _, secret := range []string{"first-clone", "second-clone"} {
		if err := os.Remove(filepath.Join(c.dir, "secret", secret)); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	c.Tell = 2 * time.Second
	c.Awaited = [2]onesource.Awaited{{From: began.Add(2 * time.Second), By: began.Add(7 * time.Second)}, {From: began, By: began}}
	for half, want := range map[int][2]int{1: {1, 3}, 2: {1, 0}} {
		now := began.Add(-time.Second)
		c.Clock = func() time.Time { now = now.Add(time.Second); return now }
		c.out.Reset()
		if _, err := c.Clone(ctx, half, ""); !errors.Is(err, onesource.ErrGone) || !strings.Contains(err.Error(), "before its latest hour") {
			t.Errorf("half %d ends its wait with %v", half, err)
		}
		early, late := strings.Count(c.out.String(), `"after_its_hour":false`), strings.Count(c.out.String(), `"after_its_hour":true`)
		if early != want[0] || late != want[1] {
			t.Errorf("half %d says %d times before its hour and %d times after it that it waits; want %d and %d", half, early, late, want[0], want[1])
		}
	}
}

func TestAReportOfAnotherBuildBreaksItsHour(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	c.Warm, c.Hourly, c.LoadWithin = 10*time.Minute, time.Hour, 20*time.Minute
	if _, err := c.Clone(t.Context(), 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(t.Context(), onesource.Original); err != nil {
		t.Fatal(err)
	}
	const another = "the judge's report is that of another build"
	byCommit, byDigest := judgeReport, strings.Replace(judgeReport, `"server_commit": "aaa"`, `"server_commit": "", "server_image_digest": "sha256:0123"`, 1)
	for _, one := range []struct{ report, commit, image, broken string }{
		{byCommit, "aaa", "image-a", ""},
		{byCommit, "bbb", "image-a", another},
		{byDigest, "aaa", "image-a", another},
		{byDigest, "aaa", "image@sha256:0123", ""},
	} {
		c.Images[onesource.Original] = struct{ Commit, Image string }{one.commit, one.image}
		c.write(t, "report", one.report)
		if hour, err := c.Hour(t.Context(), onesource.Original, "one"); err != nil || hour.Broken != one.broken {
			t.Errorf("the build is %s of %s: %q, %v; want %q", one.commit, one.image, hour.Broken, err, one.broken)
		}
	}
}

func TestEachBuildIsLearntOnceWhileNoServerOfItRuns(t *testing.T) {
	t.Parallel()
	c, ctx := served(t)
	for _, name := range []string{"one", "two"} {
		if hour, err := c.Hour(ctx, onesource.Original, name); err != nil || hour.Broken != "" {
			t.Fatalf("the hour %s: %+v, %v", name, hour, err)
		}
	}
	list := "start " + filepath.Join(c.Dir, "public-projects.json")
	verbs := strings.Split(strings.TrimSpace(c.read(t, "verbs")), "\n")
	if want := []string{list, "scale dispatch dispatch-worker", list, "replay-mix one 0s 0s", list, "replay-mix two 0s 0s"}; !slices.Equal(verbs[2:], want) {
		t.Errorf("the commands are\n%s\nwant\n%s", strings.Join(verbs[2:], "\n"), strings.Join(want, "\n"))
	}
}

func firstOf(copied string, broke ...string) onesource.Record {
	return onesource.Record{&onesource.Half{Clone: onesource.Cloned{Copy: copied}, Broke: broke}, nil}
}

func TestARecordThatOneConfigMapCannotHoldStandsInParts(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	parts := func() (sets string, many int) {
		found, err := filepath.Glob(filepath.Join(c.dir, "configmap", "first-result-part-*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range found {
			if set := strings.Split(strings.TrimPrefix(filepath.Base(one), "first-result-part-"), "-")[0]; !strings.Contains(sets, set) {
				sets += set
			}
			if info, err := os.Stat(one); err != nil || info.Size() > 4<<20/3 {
				t.Errorf("%s is too large for the cluster: %v, %v", filepath.Base(one), info.Size(), err)
			}
		}
		return sets, len(found)
	}
	var sets []string
	for n := range 3 {
		random := make([]byte, 2_000_000)
		_, _ = rand.Read(random)
		long := base64.StdEncoding.EncodeToString(random)
		if err := (onesource.InConfigMap{There: c.There}).Write(ctx, firstOf("copy-one", long)); err != nil {
			t.Fatal(err)
		}
		set, many := parts()
		sets = append(sets, set)
		if many != 3 {
			t.Errorf("the record %d stands in %d parts of the sets %q; want three of one set", n, many, set)
		}
		anew := onesource.InConfigMap{There: &onesource.There{Cluster: c.Cluster, Log: c.Log, LookEvery: time.Millisecond}}
		if got, err := anew.Read(ctx); err != nil || got[0] == nil || !slices.Equal(got[0].Broke, []string{long}) {
			t.Fatalf("the record %d does not come back whole: %v", n, err)
		}
		c.There = anew.There
	}
	if want := []string{"2", "1", "2"}; !slices.Equal(sets, want) {
		t.Errorf("the records stand in the sets %q; want %q, so that a pod that dies between them leaves the last one whole", sets, want)
	}
	c.write(t, "configmap/first-result-part-2-2", c.read(t, "configmap/first-result-part-2-1"))
	if _, err := (onesource.InConfigMap{There: c.There}).Read(ctx); err == nil || !strings.Contains(err.Error(), "do not belong together") {
		t.Errorf("parts of two records read as one: %v", err)
	}
	if err := (onesource.InConfigMap{There: c.There}).Write(ctx, firstOf("copy-one")); err != nil {
		t.Fatal(err)
	}
	if set, many := parts(); many != 0 {
		t.Errorf("%d parts of the set %q are left behind a record that needs none", many, set)
	}
}

func TestACloneWhoseWorkersStillOweItWorkIsNotMeasured(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	c.Upkept = time.Millisecond
	if _, err := c.Clone(t.Context(), 1, ""); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.ConnectConfig(t.Context(), c.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	oldEvents(t, db, 9, []int64{5}, []int64{12})
	c.Range = 4
	for _, one := range []struct {
		name, sql string
		whole     bool
		wants     string
	}{
		{"the old events have no delivery, and nothing may copy them", "select", true, "the old events of this clone have no delivery yet"},
		{"the servers never began the upkeep of the search", "update search_upkeep_state set activated_at = null", false, onesource.ErrUnkept.Error()},
		{"nothing is owed", "update search_upkeep_state set activated_at = now(); update event_delivery_rollout set seeded = true", true, ""},
	} {
		mustExec(t, db, one.sql)
		if c.Whole = one.whole; c.Down(t.Context()) != nil {
			t.Fatal("the servers of the last try do not go")
		}
		if err := c.Serve(t.Context(), onesource.Original); (err == nil) != (one.wants == "") || err != nil && !strings.Contains(err.Error(), one.wants) {
			t.Errorf("%s: the server serves with %v; want %q", one.name, err, one.wants)
		}
	}
}

func TestAnHourWhoseLoadFailedIsBroken(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	c.Hourly = time.Hour
	if _, err := c.Clone(t.Context(), 1, ""); err != nil {
		t.Fatal(err)
	}
	c.write(t, "no-load", "")
	hour, err := c.Hour(t.Context(), onesource.Original, "one")
	if err != nil || !strings.HasPrefix(hour.Broken, "the command of the load") || strings.Contains(hour.Broken, "a-planted-word") {
		t.Errorf("the load ended with 7, and the hour says %q, %v", hour.Broken, err)
	}
}

func TestTheDatabaseIsThereAgainOnceItsServerIsAnotherOne(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	if _, err := c.Clone(t.Context(), 1, ""); err != nil {
		t.Fatal(err)
	}
	c.Postgres = "postgres-0"
	c.write(t, "pod/postgres-0", "a-container")
	c.write(t, "pod/postgres-0-next", "another-container")
	serves := func() *exec.Cmd {
		t.Helper()
		server := exec.CommandContext(t.Context(), "sleep", "50")
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		c.write(t, "data/postmaster.pid", fmt.Sprintf("%d\n/data\n", server.Process.Pid))
		return server
	}
	server := serves()
	if err := c.Anew(t.Context()); err != nil {
		t.Errorf("with another server in the pod the database is not there: %v", err)
	}
	var ended *exec.ExitError
	if err := server.Wait(); !errors.As(err, &ended) || ended.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
		t.Errorf("the process that the database names as its server ended with %v; want SIGINT, at which PostgreSQL shuts down at once and in order", err)
	}
	asked, err := os.ReadFile(filepath.Join(c.dir, "asked-of-postgres"))
	if ends, forgets := strings.Index(string(asked), "postmaster.pid"), strings.Index(string(asked), "iflag=nocache"); err != nil || ends < 0 || forgets < ends {
		t.Errorf("the pod was asked for %q, %v; want the end of the server and then its files out of the memory", asked, err)
	}
	if err := c.Anew(t.Context()); err == nil || !strings.Contains(err.Error(), "ending the server of the database") {
		t.Errorf("no process is there that the database names, and the start says %v", err)
	}
	serves()
	c.write(t, "keeps", "")
	c.write(t, "pod/postgres-0-next", "a-third-container")
	if err := c.Anew(t.Context()); err == nil || strings.Contains(err.Error(), "a-planted-word") {
		t.Errorf("the machine keeps the files of the database in memory, and the start says %v", err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	if err := c.Anew(ctx); err == nil {
		t.Error("the old server counts as a new start of the database")
	}
}

func TestOneSecretForBothHalvesIsOneClone(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	if err := os.Remove(filepath.Join(c.dir, "secret/first-clone")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Clone(t.Context(), 1, ""); !errors.Is(err, onesource.ErrGone) {
		t.Errorf("with the second clone alone the first one counts as %v", err)
	}
	c.write(t, "secret/first-clone", secretOf(t, c.database, ""))
	c.Secrets[1] = c.Secrets[0]
	for half := 1; half <= 2; half++ {
		if clone, err := c.Clone(t.Context(), half, ""); err != nil || clone.Name != "a-clone" {
			t.Errorf("half %d gets the clone %+v, %v", half, clone, err)
		}
	}
	if _, ran, err := c.Tables(t.Context()); err != nil || ran {
		t.Errorf("a fresh clone counts as one on which a half ran: %v, %v", ran, err)
	}
	if err := c.Keep(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if tables, ran, err := c.Tables(t.Context()); err != nil || !ran || len(tables) == 0 {
		t.Errorf("after the first half the clone counts as fresh: %v, %v, with %d tables", ran, err, len(tables))
	}
}

func TestARecordOfAnotherCopyGetsAnotherName(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	keeper := onesource.InConfigMap{There: c.There}
	if err := keeper.Write(ctx, firstOf("copy-one")); err != nil {
		t.Fatal(err)
	}
	stored := c.read(t, "configmap/first-result")
	if err := keeper.Aside(ctx, 1, "Copy_One 2027"); err != nil {
		t.Fatal(err)
	}
	if got, err := keeper.Read(ctx); err != nil || got != (onesource.Record{}) {
		t.Errorf("the record of another copy still counts: %+v, %v", got[0], err)
	}
	if got := c.read(t, "configmap/first-result-copy-one-2027"); got != strings.Replace(stored, `"first-result"`, `"first-result-copy-one-2027"`, 1) {
		t.Errorf("under its other name the record is %q; want %q", got, stored)
	}
}

func TestAPodThatLivesSaysSoBesideItsRecord(t *testing.T) {
	t.Parallel()
	c := inCluster(t)
	ctx := context.Background()
	keeper := onesource.InConfigMap{There: c.There}
	at := time.Date(2027, 1, 14, 8, 0, 0, 0, time.UTC)
	if err := keeper.Beat(ctx, at); err != nil {
		t.Errorf("before the first record the sign of life gives %v", err)
	}
	if err := errors.Join(keeper.Write(ctx, firstOf("copy-one")), keeper.Beat(ctx, at)); err != nil {
		t.Fatal(err)
	}
	var object struct{ Data map[string]string }
	if err := json.Unmarshal([]byte(c.read(t, "configmap/first-result")), &object); err != nil || object.Data["alive_at"] != at.Format(time.RFC3339) {
		t.Errorf("the ConfigMap says %q, %v", object.Data["alive_at"], err)
	}
	if got, err := keeper.Read(ctx); err != nil || got[0] == nil || got[0].Clone.Copy != "copy-one" {
		t.Errorf("the record comes back as %+v, %v", got[0], err)
	}
}

func TestTheCloneKeepsTheStatisticsOfItsStartAndOneSetForEachRound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := inCluster(t)
	if _, err := c.Clone(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.ConnectConfig(ctx, c.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	if err := errors.Join(c.Keep(ctx, false), c.Keep(ctx, true)); err != nil {
		t.Fatal(err)
	}
	var sets []int32
	if err := db.QueryRow(ctx, `select array_agg(distinct set order by set) from kept_statistics.relations`).Scan(&sets); err != nil || !slices.Equal(sets, []int32{0, 1, 2, 3}) {
		t.Errorf("the clone keeps the statistics %v, %v; want those of the start and one set for each round", sets, err)
	}
}
