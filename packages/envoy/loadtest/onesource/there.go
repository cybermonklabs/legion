package onesource

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cluster says how a run in the cluster starts, moves and stops its servers, all of it by the
// commands of cluster.sh. In each argument {name}, {warm}, {hour}, {address}, {clone}, {copy},
// {secret}, {commit}, {image} and {public} stand for those of the hour, of the clone, of the build and of the list of public projects.
type Cluster struct {
	Script     []string                                 `json:"script"`
	Kubectl    []string                                 `json:"kubectl"`
	Namespace  string                                   `json:"namespace"`
	Lock       string                                   `json:"lock"`
	Secrets    [2]string                                `json:"secrets"`
	MachineKey string                                   `json:"machine_key"`
	Database   string                                   `json:"database"`
	SSLMode    string                                   `json:"sslmode"`
	Public     string                                   `json:"public"`
	Results    [2]string                                `json:"results"`
	Up         []string                                 `json:"up"`
	Start      []string                                 `json:"start"`
	Load       []string                                 `json:"load"`
	Roll       []string                                 `json:"roll"`
	Down       []string                                 `json:"down"`
	Lost       []string                                 `json:"lost"`
	Postgres   string                                   `json:"postgres"`
	Images     map[Build]struct{ Commit, Image string } `json:"images"`
	API        string                                   `json:"api"`
	Worker     string                                   `json:"worker"`
	Server     string                                   `json:"server"`
	Window     string                                   `json:"window"`
	Judge      []string                                 `json:"judge"`
	Report     string                                   `json:"report"`
	Attend     []string                                 `json:"attend"`
	Work       string                                   `json:"work"`
	Without    []string                                 `json:"without"`
	With       []string                                 `json:"with"`
}

const (
	runLabel      = "dispatch-loadtest/run"
	runnerPods    = "dispatch-loadtest/role=runner"
	serverPods    = "dispatch-loadtest/deployment="
	ofNoJob       = "!batch.kubernetes.io/job-name"
	serverProgram = "/usr/local/bin/envoy-dispatch"
	lookForClone  = 30 * time.Second

	databaseWithin = time.Hour
	carryTries     = 3
	mounted        = "/var/run/"
	troubleFor     = 5 * time.Minute
	troubleEvery   = 5 * time.Second
	looksAtOnce    = 100
	sharedLock     = "dispatch-loadtest-lock"
)

var neverCarried = []string{"DATABASE_URL", "DISPATCH_PPROF_PORT", "KUBERNETES_"}

// Awaited is the time in which the clone of a half comes: from its planned hour on the log says again
// and again that it is missing, and after its latest hour the half fails.
type Awaited struct{ From, By time.Time }

// There is a rig whose servers and whose load are those of a run of cluster.sh.
type There struct {
	Cluster
	Log          *Log
	Out          io.Writer
	Dir          string
	Expected     Expected
	Unknown      []int64
	Restored     *Restored
	Settled      time.Duration
	Indexed      time.Duration
	CloseRepair  bool
	Apart        int
	Range        int64
	Whole        bool
	Upkept       time.Duration
	Warm, Hourly time.Duration
	LoadWithin   time.Duration
	Runs         int
	Deferred     time.Duration
	Looks        time.Duration
	StillPublic  func(ctx context.Context, address, list string, until time.Time) error
	Family       func(method, path string) Route
	LookEvery    time.Duration
	Tell         time.Duration
	Clock        func() time.Time
	Awaited      [2]Awaited
	Issue, UID   string

	clone   clone
	config  *pgx.ConnConfig
	picks   *Picks
	stored  [2]parts
	distant *Distant
	started bool
	serving bool
	build   Build
	since   time.Time
	ended   map[Build][]string
	carried map[Build]bool
	learnt  map[Build]bool
	dropped []string
	verbs   int
	run     string
}

type clone struct {
	name, address, user, password, id, secret, machine string
	ready                                              time.Time
}

func (c Cluster) complete(needed []Build) error {
	for _, one := range []struct {
		name  Word
		there bool
	}{
		{"script", len(c.Script) > 0}, {"kubectl", len(c.Kubectl) > 0}, {"namespace", c.Namespace != ""}, {"lock", c.Lock != ""}, {"lost", len(c.Lost) > 0},
		{"secrets", c.Secrets[0] != "" && c.Secrets[1] != ""}, {"database", c.Database != ""}, {"sslmode", c.SSLMode != ""},
		{"public", c.Public != ""}, {"results", c.Results[0] != "" && c.Results[1] != "" && c.Results[0] != c.Results[1]}, {"up", len(c.Up) > 0}, {"start", len(c.Start) > 0},
		{"load", len(c.Load) > 0}, {"roll", len(c.Roll) > 0}, {"down", len(c.Down) > 0}, {"api", c.API != ""}, {"worker", c.Worker != ""},
		{"server", c.Server != ""}, {"window", c.Window != ""}, {"judge", len(c.Judge) > 0}, {"report", c.Report != ""},
		{"attend", len(c.Attend) > 0}, {"work", path.IsAbs(c.Work)},
	} {
		if !one.there {
			return Refuse("-cluster-file lacks " + one.name)
		}
	}
	if c.Lock == sharedLock {
		return Refuse("-cluster-file names the lock that the runs of every issue share, so the program could not tell its own")
	}
	if c.API == c.Worker {
		return Refuse("-cluster-file names one deployment as the api and as the worker, and the control has to stop the workers alone")
	}
	for _, build := range needed {
		if image := c.Images[build]; image.Commit == "" || image.Image == "" {
			return Refuse("-cluster-file lacks the commit or the image of the build " + Word(build))
		}
	}
	return nil
}

var (
	refusedBy = regexp.MustCompile(`Error from server \((NotFound|Forbidden|AlreadyExists|Conflict)\)`)
	noAnswer  = regexp.MustCompile(`Unable to connect to the server|TLS handshake timeout|connection refused|connection reset|connection lost|i/o timeout|unexpected EOF|error dialing backend|etcdserver|` +
		`Error from server \((ServiceUnavailable|InternalError|TooManyRequests|Timeout|ServerTimeout)\)|Error from server: `)
	itsOwnEnd = regexp.MustCompile(`command terminated with exit code`)
)

type putOut struct {
	io.Writer
	n int
}

func (p *putOut) Write(b []byte) (int, error) {
	n, err := p.Writer.Write(b)
	p.n += n
	return n, err
}

type noKube string

func (n noKube) Error() string { return "the cluster answers " + string(n) }

func (t *There) kubectl(ctx context.Context, input io.ReadSeeker, output io.Writer, args ...string) error {
	args = slices.Concat(t.Kubectl[1:], []string{"-n", t.Namespace}, args)
	for end, told := time.Now().Add(troubleFor), false; ; told = true {
		cmd := exec.CommandContext(ctx, t.Kubectl[0], args...)
		var complaint bytes.Buffer
		out := &putOut{Writer: output}
		cmd.Stdout, cmd.Stderr = out, &complaint
		if input != nil {
			if _, err := input.Seek(0, io.SeekStart); err != nil {
				return Fail("kubectl", err)
			}
			cmd.Stdin = input
		}
		err := cmd.Run()
		if err == nil {
			return nil
		}
		if found := refusedBy.FindStringSubmatch(complaint.String()); found != nil {
			return failure{said: noKube(found[1]).Error(), cause: noKube(found[1])}
		}
		if stopped := ctx.Err(); stopped != nil {
			return Fail("kubectl", stopped)
		}
		if out.n > 0 || itsOwnEnd.Match(complaint.Bytes()) || !noAnswer.Match(complaint.Bytes()) || !time.Now().Before(end) {
			return Fail("kubectl", err)
		}
		if !told {
			t.Log.Say("the cluster does not answer, so the program asks again")
		}
		if err := pause(ctx, min(t.lookEvery(), troubleEvery)); err != nil {
			return Fail("kubectl", err)
		}
	}
}

func (t *There) got(ctx context.Context, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := t.kubectl(ctx, nil, &out, args...)
	return out.Bytes(), err
}

func notThere(err error) bool {
	var no noKube
	return errors.As(err, &no) && no == "NotFound"
}

// Rights writes, reads and deletes a ConfigMap and asks for both Secrets, which need not be there yet.
func (t *There) Rights(ctx context.Context) error {
	name := t.Results[max(t.Apart, 1)-1] + "-try"
	if err := t.put(ctx, name, map[string][]byte{"record": []byte("tried")}); err != nil {
		return Fail("writing a ConfigMap", err)
	}
	if _, err := t.got(ctx, "get", "configmap", name, "-o", "json"); err != nil {
		return Fail("reading a ConfigMap", err)
	}
	if _, err := t.got(ctx, "delete", "configmap", name, "--ignore-not-found"); err != nil {
		return Fail("deleting a ConfigMap", err)
	}
	for _, secret := range t.Secrets {
		if _, err := t.got(ctx, "get", "secret", secret, "-o", "name"); err != nil && !notThere(err) {
			return Fail("asking for the Secret "+Word(secret), err)
		}
	}
	if _, err := t.got(ctx, "get", "configmap", t.Public, "-o", "name"); err != nil && !notThere(err) {
		return Fail("asking for the list of the public projects", err)
	}
	return nil
}

func (t *There) put(ctx context.Context, name string, content map[string][]byte) error {
	object, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name, "namespace": t.Namespace},
		"binaryData": content,
	})
	if err != nil {
		return Fail("the ConfigMap", err)
	}
	return t.kubectl(ctx, bytes.NewReader(object), io.Discard, "apply", "--server-side", "--force-conflicts", "-f", "-")
}

// Clone waits for the Secret of the half. It is gone where an earlier pod has seen it, for the first
// half where that of the second clone is there already, and where its latest hour has passed.
func (t *There) Clone(ctx context.Context, half int, seen string) (Cloned, error) {
	secret := t.Secrets[half-1]
	awaits, clock := t.Awaited[half-1], t.Clock
	if clock == nil {
		clock = time.Now
	}
	for told := (time.Time{}); ; {
		found, err := t.read(ctx, secret)
		if err == nil {
			t.clone = found
			break
		}
		if !notThere(err) {
			return Cloned{}, Fail("the Secret "+Word(secret), err)
		}
		if seen != "" {
			return Cloned{}, ErrGone
		}
		if half == 1 && t.Apart == 0 && t.Secrets[0] != t.Secrets[1] {
			_, err := t.got(ctx, "get", "secret", t.Secrets[1], "-o", "name")
			if err == nil {
				return Cloned{}, ErrGone
			}
			if !notThere(err) {
				return Cloned{}, Fail("the Secret "+Word(t.Secrets[1]), err)
			}
		}
		now := clock()
		if !awaits.By.IsZero() && now.After(awaits.By) {
			return Cloned{}, errLate
		}
		if late := now.After(awaits.From); told.IsZero() || late && now.Sub(told) >= cmp.Or(t.Tell, lookAgain) {
			t.Log.Say("waiting for the clone", Name("secret", Word(secret)), Yes("after_its_hour", late))
			told = now
		}
		if err := pause(ctx, cmp.Or(t.LookEvery, lookForClone)); err != nil {
			return Cloned{}, err
		}
	}
	config, err := t.address(t.clone)
	if err != nil {
		return Cloned{}, err
	}
	t.config, t.picks, t.started, t.serving, t.build, t.carried, t.learnt, t.distant, t.dropped, t.ended = config, nil, false, false, "", map[Build]bool{}, nil, nil, nil, nil
	return Cloned{Name: t.clone.name, Copy: t.clone.id, Machine: t.clone.machine, Ready: t.clone.ready}, nil
}

// Copied is the copy of production that the clone of this half was made from, and nothing where its
// Secret is gone.
func (t *There) Copied(ctx context.Context, half int) (string, error) {
	found, err := t.read(ctx, t.Secrets[half-1])
	if notThere(err) {
		return "", nil
	}
	return found.id, err
}

func (t *There) read(ctx context.Context, secret string) (clone, error) {
	raw, err := t.got(ctx, "get", "secret", secret, "-o", "json")
	if err != nil {
		return clone{}, err
	}
	var object struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return clone{}, Refuse("the Secret of the clone is no object")
	}
	found, ready := clone{secret: secret}, ""
	said := map[string]*string{"name": &found.name, "address": &found.address, "user": &found.user, "password": &found.password, "copy_id": &found.id, "ready_at": &ready}
	if t.MachineKey != "" {
		said[t.MachineKey] = &found.machine
	}
	for key, to := range said {
		value, err := base64.StdEncoding.DecodeString(object.Data[key])
		if err != nil || len(value) == 0 {
			return clone{}, Refuse("the Secret of the clone lacks " + Word(key))
		}
		*to = string(value)
	}
	if found.ready, err = time.Parse(time.RFC3339, ready); err != nil {
		return clone{}, Refuse("the Secret of the clone does not say when its copy was ready")
	}
	return found, nil
}

func (t *There) address(c clone) (*pgx.ConnConfig, error) {
	return reach(c.address, c.user, c.password, t.Database, t.SSLMode)
}

func (t *There) on(ctx context.Context, do func(*pgx.Conn) error) error {
	return onDatabase(ctx, t.config, do)
}

// Stands says why the clone of the half cannot be reached, and ErrGone where its Secret is no more.
func (t *There) Stands(ctx context.Context, half int) error {
	found, err := t.read(ctx, t.Secrets[half-1])
	if notThere(err) {
		return ErrGone
	}
	if err != nil {
		return Fail("the Secret "+Word(t.Secrets[half-1]), err)
	}
	config, err := t.address(found)
	if err != nil {
		return err
	}
	return onDatabase(ctx, config, func(*pgx.Conn) error { return nil })
}

func (t *There) filled(args []string, build Build, more ...string) []string {
	fill := strings.NewReplacer(append([]string{
		"{address}", t.clone.address, "{clone}", t.clone.name, "{copy}", t.clone.id, "{secret}", t.clone.secret, "{public}", t.publicFile(),
		"{commit}", t.Images[build].Commit, "{image}", t.Images[build].Image,
	}, more...)...)
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = fill.Replace(arg)
	}
	return out
}

func (t *There) verb(name Word, args []string) (*Process, error) {
	t.verbs++
	args = append(slices.Clone(t.Script[1:]), args...)
	return Start(Word(fmt.Sprintf("%02d-", t.verbs))+name, t.Dir, t.Script[0], os.Environ(), args...)
}

func (t *There) call(ctx context.Context, name Word, args []string) error {
	process, err := t.verb(name, args)
	if err != nil {
		return err
	}
	return process.Wait(ctx)
}

// Serve starts the run's pods and then the build, which migrates the clone first.
func (t *There) Serve(ctx context.Context, build Build) error { return t.serve(ctx, build) }

func (t *There) serve(ctx context.Context, build Build) error {
	if !t.started {
		if err := t.up(ctx, build); err != nil {
			return err
		}
	}
	if t.serving && t.build == build {
		return nil
	}
	if t.build != "" && t.build != build {
		return Refuse("another build comes only by a roll")
	}
	if err := t.public(ctx, verbTakes); err != nil {
		return err
	}
	t.since = time.Now()
	if err := t.call(ctx, "start", t.filled(t.Start, build)); err != nil {
		return Fail("starting the servers", err)
	}
	t.serving, t.build = true, build
	if err := t.deferred(ctx); err != nil {
		return err
	}
	if err := t.searched(ctx); err != nil {
		return err
	}
	if t.distant == nil {
		if err := t.attend(ctx); err != nil {
			return err
		}
	}
	return t.carry(ctx, build)
}

func (t *There) up(ctx context.Context, build Build) error {
	if err := t.clear(ctx); err != nil {
		return err
	}
	t.started = true
	if err := t.call(ctx, "up", t.filled(t.Up, build)); err != nil {
		return Fail("starting the run's pods", err)
	}
	held, err := t.locked(ctx)
	if t.run = held.Run; err == nil && t.run == "" {
		err = Refuse("the run has no lock, so nobody knows its name")
	}
	return err
}

type lock struct {
	Run   string `json:"run"`
	Issue string `json:"issue"`
	Pod   string `json:"holder-pod"`
	UID   string `json:"holder-uid"`
}

func (t *There) locked(ctx context.Context) (lock, error) {
	raw, err := t.got(ctx, "get", "configmap", t.Lock, "-o", "json")
	if notThere(err) {
		return lock{}, nil
	}
	var object struct {
		Data lock `json:"data"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &object)
	}
	if err != nil {
		return lock{}, Fail("the lock of the run", err)
	}
	return object.Data, nil
}

func (t *There) runs(ctx context.Context, held lock) (bool, error) {
	raw, err := t.got(ctx, "get", "pod", held.Pod, "-o", "json")
	if notThere(err) {
		return false, nil
	}
	var pod struct {
		Metadata struct {
			UID     string     `json:"uid"`
			Deleted *time.Time `json:"deletionTimestamp"`
		} `json:"metadata"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &pod)
	}
	if err != nil {
		return false, Fail("the pod that holds the lock of the run", err)
	}
	return pod.Metadata.UID == held.UID && pod.Metadata.Deleted == nil && pod.Status.Phase != "Succeeded" && pod.Status.Phase != "Failed", nil
}

func (t *There) clear(ctx context.Context) error {
	held, err := t.locked(ctx)
	if err != nil || held == (lock{}) {
		return err
	}
	holder := []Field{ID("issue", held.Issue), Name("run", nameOf(held.Run)), Name("pod", nameOf(held.Pod))}
	if t.Issue == "" || held.Issue != t.Issue {
		t.Log.Say("the lock names a run of another issue", holder...)
		return Refuse("the lock names a run of another issue, which stays as it is")
	}
	if t.UID == "" || held.UID != t.UID {
		running, err := t.runs(ctx, held)
		if err != nil {
			return err
		}
		if running {
			t.Log.Say("the pod that holds the lock still runs", holder...)
			return Refuse("the pod that holds the lock still runs, so its run stays as it is")
		}
	}
	t.Log.Say("taking down what an earlier pod left", holder...)
	if err := t.call(context.WithoutCancel(ctx), "lost", t.filled(t.Lost, "", "{run}", held.Run)); err != nil {
		return Fail("taking down what an earlier pod left", err)
	}
	return nil
}

func (t *There) pods(ctx context.Context, which string) ([]string, error) {
	raw, err := t.got(ctx, "get", "pods", "-l", runLabel+"="+t.run+","+which, "--field-selector=status.phase=Running", "-o", "json")
	var found struct {
		Items []struct {
			Metadata struct {
				Name    string     `json:"name"`
				Deleted *time.Time `json:"deletionTimestamp"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &found)
	}
	if err != nil {
		return nil, Fail("the pods of the run", err)
	}
	var names []string
	for _, one := range found.Items {
		if one.Metadata.Deleted == nil {
			names = append(names, one.Metadata.Name)
		}
	}
	if len(names) == 0 {
		return nil, Refuse("no such pod of the run is running")
	}
	return names, nil
}

func (t *There) searched(ctx context.Context) error {
	looked := time.Now().Add(t.Looks)
	if err := t.on(ctx, func(db *pgx.Conn) error {
		keys, err := settling{
			Range: t.Range, Whole: t.Whole, Upkept: t.Upkept, Dropped: t.dropped, Owing: func(ctx context.Context) ([]string, error) { return t.owing(ctx, looked) },
			Wait: IndexWait{Still: indexedStill, Most: indexedMost, Repair: t.Indexed, Every: searchedEvery, Close: t.CloseRepair},
		}.end(ctx, t.Log, db)
		t.ended = endedBy(t.ended, t.build, keys)
		return err
	}); err != nil {
		return err
	}
	workers, err := t.pods(ctx, serverPods+t.Worker)
	if err != nil {
		return err
	}
	for _, worker := range workers {
		said, err := t.said(ctx, worker)
		if err != nil {
			return err
		}
		t.Log.built(linesWith(bytes.NewReader(said), indexBuilt))
	}
	return nil
}

func (t *There) owing(ctx context.Context, looked time.Time) ([]string, error) {
	workers, err := t.pods(ctx, serverPods+t.Worker)
	if err != nil {
		return nil, err
	}
	var logs [][][]byte
	for _, worker := range workers {
		said, err := t.said(ctx, worker)
		if err != nil {
			return nil, err
		}
		logs = append(logs, linesWith(bytes.NewReader(said), searchIndexes))
	}
	return SearchesOwed(logs, looked, time.Now()), nil
}

func (t *There) said(ctx context.Context, worker string) ([]byte, error) {
	said, err := t.got(ctx, "exec", worker, "-c", "envoy-dispatch", "--", "/opt/loadgen/loadgen", "server-log-read", "-dir", "/var/run/server-log", "-since-time", t.since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, Fail("the log of a worker", err)
	}
	return said, nil
}

func (t *There) deferred(ctx context.Context) error {
	workers, err := t.pods(ctx, serverPods+t.Worker)
	if err != nil {
		return err
	}
	for _, worker := range workers {
		for end := time.Now().Add(t.Deferred); ; {
			said, err := t.said(ctx, worker)
			if err != nil {
				return err
			}
			if bytes.Contains(said, []byte(passDeferred)) {
				break
			}
			if !time.Now().Before(end) {
				return errors.Join(Refuse("a worker did not say that it leaves the old versions of documents alone"), t.Down(ctx))
			}
			if err := pause(ctx, time.Second); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *There) inRunner(ctx context.Context, input io.ReadSeeker, script string, args ...string) ([]byte, error) {
	runner, err := t.pods(ctx, runnerPods)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = t.kubectl(ctx, input, &out, append([]string{"exec", "-i", runner[0], "-c", "runner", "--", "sh", "-c", script, "sh"}, args...)...)
	return out.Bytes(), err
}

func (t *There) work() string { return path.Join(t.Work, t.clone.secret) }

func (t *There) attend(ctx context.Context) error {
	work := t.work()
	if _, err := t.inRunner(ctx, nil, `umask 077 && rm -rf "$1" && mkdir -p "$1/asks" "$1/web" "$1/logs"`, work); err != nil {
		return Fail("the directory of the measuring", err)
	}
	if err := t.settings(ctx); err != nil {
		return err
	}
	args := t.filled(t.Attend, "", "{work}", work)
	if _, err := t.inRunner(ctx, nil, `w=$1; shift; `+alive+`; alive "$w/attendant.pid" || { setsid "$@" >"$w/logs/attendant.log" 2>&1 </dev/null & echo $! >"$w/attendant.pid"; }`, append([]string{work}, args...)...); err != nil {
		return Fail("starting the measuring", err)
	}
	t.distant = &Distant{Files: inPod{t, path.Join(work, "asks"), path.Join(work, "attendant.pid")}, Out: t.Out, Every: t.lookEvery()}
	_, err := t.distant.Ask(ctx, Asking{Do: DoClone, Database: t.config.ConnString(), Picks: t.picks}, nil)
	return err
}

func (t *There) settings(ctx context.Context) error {
	servers, err := t.pods(ctx, serverPods+t.API)
	if err != nil {
		return err
	}
	raw, err := t.got(ctx, "exec", servers[0], "-c", "envoy-dispatch", "--", "cat", "/proc/1/environ")
	if err != nil {
		return Fail("the settings of a server", err)
	}
	settings := slices.DeleteFunc(strings.Split(string(raw), "\x00"), func(one string) bool {
		name, _, _ := strings.Cut(one, "=")
		return name == "" || strings.ContainsAny(one, "\n") ||
			slices.ContainsFunc(slices.Concat(neverCarried, t.Without), func(without string) bool { return strings.HasPrefix(name, without) })
	})
	var named []string
	for _, one := range settings {
		_, value, _ := strings.Cut(one, "=")
		for _, file := range strings.Split(value, ":") {
			if strings.HasPrefix(file, mounted) && !slices.Contains(named, file) {
				named = append(named, file)
			}
		}
	}
	if err := t.carryNamed(ctx, servers[0], named); err != nil {
		return err
	}
	hosts, err := t.got(ctx, "get", "pod", servers[0], "-o", hostsOfTheServer)
	if err == nil {
		_, err = t.inRunner(ctx, bytes.NewReader(hosts), takesTheHosts, "/etc/hosts", "one-source-lists")
	}
	if err != nil {
		return Fail("the hosts that a server's pod knows by name", err)
	}
	for i, one := range settings {
		settings[i] = strings.ReplaceAll(one, mounted, path.Join(t.work(), "files")+mounted)
	}
	settings = slices.Concat(settings, t.With, []string{"DISPATCH_WEB_DIST=" + path.Join(t.work(), "web")})
	if _, err := t.inRunner(ctx, strings.NewReader(strings.Join(settings, "\n")), `umask 077 && cat >"$1/environment"`, t.work()); err != nil {
		return Fail("the settings of a server", err)
	}
	return nil
}

const (
	hostsOfTheServer = `jsonpath={range .spec.hostAliases[*]}{.ip} {.hostnames[*]}{"\n"}{end}`
	takesTheHosts    = `own=$(grep -v " # $2\$" "$1") && { printf '%s\n' "$own"; sed "/./s/\$/ # $2/"; } >"$1"`
)

func (t *There) carryNamed(ctx context.Context, pod string, named []string) error {
	if len(named) == 0 {
		return nil
	}
	relative := make([]string, len(named))
	for i, one := range named {
		relative[i] = strings.TrimPrefix(one, "/")
	}
	var err error
	for range carryTries {
		var packed []byte
		packed, err = t.got(ctx, append([]string{
			"exec", pod, "-c", "envoy-dispatch", "--", "sh", "-c",
			`cd / && for one; do shift; [ ! -e "$one" ] || set -- "$@" "$one"; done; exec tar -chf - -- "$@"`, "sh",
		}, relative...)...)
		if err == nil {
			_, err = t.inRunner(ctx, bytes.NewReader(packed), `umask 077 && mkdir -p "$1" && tar -xf - -C "$1"`, path.Join(t.work(), "files"))
		}
		if err == nil {
			return nil
		}
	}
	return Fail("the files that a server's settings name", err)
}

func (t *There) carry(ctx context.Context, build Build) error {
	if t.carried[build] {
		return nil
	}
	servers, err := t.pods(ctx, serverPods+t.API)
	if err != nil {
		return err
	}
	if err := t.carryFile(ctx, servers[0], serverProgram, path.Join(t.work(), "servers", string(build))); err != nil {
		return err
	}
	t.carried[build] = true
	return nil
}

func (t *There) carryFile(ctx context.Context, pod, from, to string) error {
	want, err := t.got(ctx, "exec", pod, "-c", "envoy-dispatch", "--", "sha256sum", from)
	if err != nil {
		return Fail("a file of a server's pod", err)
	}
	local := filepath.Join(t.Dir, "carried")
	defer func() { _ = os.Remove(local) }()
	for range carryTries {
		file, err := os.OpenFile(local, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
		if err != nil {
			return Fail("a file of a server's pod", err)
		}
		err = t.kubectl(ctx, nil, file, "exec", pod, "-c", "envoy-dispatch", "--", "cat", from)
		if err == nil {
			_, err = file.Seek(0, io.SeekStart)
		}
		var got []byte
		if err == nil {
			got, err = t.inRunner(ctx, file, `umask 077 && mkdir -p "${1%/*}" && cat >"$1" && chmod 700 "$1" && sha256sum "$1"`, to)
		}
		if err := errors.Join(err, file.Close()); err != nil {
			t.Log.Say("a file did not come whole into the pod that measures", Failure("why", err))
			continue
		}
		if len(got) >= 64 && len(want) >= 64 && bytes.Equal(got[:64], want[:64]) {
			return nil
		}
	}
	return Refuse("a file did not come whole into the pod that measures")
}

type inPod struct {
	*There
	dir string
	by  string
}

const alive = `alive() { p=$(cat "$1" 2>/dev/null) && [ -n "$p" ] && [ -n "$(tr -d '\0' 2>/dev/null <"/proc/$p/cmdline")" ]; }`

func (p inPod) Put(ctx context.Context, name string, content []byte) error {
	var err error
	for range carryTries {
		if _, err = p.inRunner(ctx, bytes.NewReader(content), `umask 077 && cat >"$1.next" && [ "$(wc -c <"$1.next")" -eq "$2" ] && mv "$1.next" "$1"`, path.Join(p.dir, name), fmt.Sprint(len(content))); err == nil {
			return nil
		}
	}
	return Fail("writing a file between the two pods", err)
}

const (
	noFile  = "none"
	nobody  = "nobody"
	getFile = alive + `; n=$3
		while [ ! -e "$1" ]; do
			[ -z "$2" ] || alive "$2" || [ -e "$1" ] || { echo ` + nobody + `; exit 0; }
			[ -e "$1" ] || { n=$((n - 1)); [ "$n" -gt 0 ] || { echo ` + noFile + `; exit 0; }; sleep 0.1; }
		done; wc -c <"$1" && cat "$1"`
)

// Get reads a file with its length in front, since a connection that drops ends like one that is done.
// Where by names the process that writes it, Get waits some seconds for the file in the pod itself, so
// that the cluster is not asked all the time, and says where that process is no more.
func (p inPod) Get(ctx context.Context, name string) ([]byte, bool, error) {
	var err error
	looks := 1
	if p.by != "" {
		looks = looksAtOnce
	}
	for range carryTries {
		var raw []byte
		raw, err = p.inRunner(ctx, nil, getFile, path.Join(p.dir, name), p.by, fmt.Sprint(looks))
		if err != nil {
			continue
		}
		head, content, _ := bytes.Cut(raw, []byte("\n"))
		switch string(head) {
		case noFile:
			return nil, false, nil
		case nobody:
			return nil, false, Refuse("the measuring in the other pod ended, whose own log says why")
		}
		if strings.TrimSpace(string(head)) == fmt.Sprint(len(content)) {
			return content, true, nil
		}
		err = Refuse("it came in part")
	}
	return nil, false, Fail("reading a file between the two pods", err)
}

// Use gives the run the items that an earlier one has chosen, or none.
func (t *There) Use(picks *Picks) { t.picks = picks }

// Picks are the items that the run measures.
func (t *There) Picks() *Picks { return t.picks }

// Fair refuses a clone on which a measurement would mean nothing.
func (t *There) Fair(ctx context.Context) error {
	expected := t.Expected
	expected.Given = cmp.Or(t.clone.machine, expected.Given)
	return t.on(ctx, func(db *pgx.Conn) error { return expected.Fair(ctx, t.Log, db) })
}

// Repair runs a file that repairs rows of the clone.
func (t *There) Repair(ctx context.Context, file string) (changed map[string]int64, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { changed, err = repair(ctx, t.Log, db, file); return err })
	return changed, err
}

// Now is the transaction that the database is at.
func (t *There) Now(ctx context.Context) (at string, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { at, err = Now(ctx, db); return err })
	return at, err
}

// Due counts what is old enough for the jobs of the servers.
func (t *There) Due(ctx context.Context, since string) (all []Due, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { all, err = DueWork(ctx, t.Log, db, since); return err })
	return all, err
}

// Behind gives the tables whose rows wait for a build's own work.
func (t *There) Behind(ctx context.Context) (all []Waiting, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { all, err = Behind(ctx, db); return err })
	return all, err
}

// Going counts the short answers that the clone holds.
func (t *There) Going(ctx context.Context) (rows int64, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { rows, err = StillGoing(ctx, db); return err })
	return rows, err
}

// Anew starts the database again inside its pod, which keeps its address, so that a build finds no page in
// memory that an earlier one has read: neither the server's own nor those that the machine keeps of its
// files. The checkpoint before it makes the end short: a server that has to recover starts to count from
// nothing.
func (t *There) Anew(ctx context.Context) error {
	began := time.Now()
	old, err := t.got(ctx, "get", "pod", t.Postgres, "-o", startOfTheDatabase)
	if err != nil {
		return Fail("the pod of the database", err)
	}
	var files string
	if err := t.on(ctx, func(db *pgx.Conn) error {
		if _, err := db.Exec(ctx, "checkpoint"); err != nil {
			return err
		}
		return db.QueryRow(ctx, "select current_setting('data_directory')").Scan(&files)
	}); err != nil {
		return Fail("a checkpoint", err)
	}
	if _, err := t.got(ctx, "exec", t.Postgres, "-c", "postgres", "--", "sh", "-c", endsTheDatabase, "sh", files); err != nil {
		return Fail("ending the server of the database", err)
	}
	for end := time.Now().Add(databaseWithin); ; {
		now, err := t.got(ctx, "get", "pod", t.Postgres, "-o", startOfTheDatabase)
		if err == nil && len(now) > 0 && !bytes.Equal(now, old) {
			err = t.on(ctx, func(db *pgx.Conn) error { return db.Ping(ctx) })
			if err == nil {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(end) {
			return Fail("the database does not come back", cmp.Or(err, error(Refuse("its server is the old one"))))
		}
		if err := pause(ctx, min(t.lookEvery(), troubleEvery)); err != nil {
			return err
		}
	}
	if _, err := t.got(ctx, "exec", t.Postgres, "-c", "postgres", "--", "sh", "-c", forgetsTheFiles, "sh", files); err != nil {
		return Fail("letting go of the files of the database", err)
	}
	t.Log.Say("the database started anew", Millis("took", time.Since(began)))
	return nil
}

const (
	startOfTheDatabase = `jsonpath={.status.containerStatuses[?(@.name=="postgres")].containerID}`
	endsTheDatabase    = `server=$(head -n 1 "$1/postmaster.pid") && kill -0 "$server" && { (sleep 1; kill -INT "$server") >/dev/null 2>&1 & }`
	forgetsTheFiles    = `find "$1" -type f -size +7k -exec sh -c 'for f; do dd if="$f" iflag=nocache count=0 status=none || [ ! -e "$f" ] || exit 1; done' sh {} +`
)

// Tables counts what has changed in each table of the clone, and says whether a half has run on it before.
func (t *There) Tables(ctx context.Context) (tables map[string]TableRows, ran bool, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { tables, ran, err = ChangedSoFar(ctx, db); return err })
	return tables, ran, err
}

// Faults compares a part of the comments, and every row of the smaller tables, with the graph.
func (t *There) Faults(ctx context.Context, percent int) (int64, error) {
	return Faults(ctx, t.Log, t.config, percent)
}

// Alone measures without any server of the run, so that no worker adds its pages. In the control the
// servers without a worker stay, since a start would bring the workers back.
func (t *There) Alone(ctx context.Context, build Build, pass Pass) ([]Item, error) {
	if err := t.on(ctx, func(db *pgx.Conn) error { return Whole(ctx, db, t.dropped...) }); err != nil {
		return nil, err
	}
	if t.distant == nil || !t.carried[build] {
		if err := t.serve(ctx, build); err != nil {
			return nil, err
		}
	}
	if len(t.dropped) == 0 {
		t.serving = false
		if err := t.quiet(ctx, t.API, t.Worker); err != nil {
			return nil, err
		}
	}
	answer, err := t.distant.Ask(ctx, Asking{Do: DoAlone, Build: build, Runs: t.Runs, Pass: pass}, nil)
	if answer.Picks != nil {
		t.picks = answer.Picks
	}
	return answer.Items, err
}

func (t *There) learn(ctx context.Context, build Build) error {
	if t.learnt[build] {
		return nil
	}
	if t.serving {
		t.serving = false
		if err := t.quiet(ctx, t.API, t.Worker); err != nil {
			return err
		}
	}
	if _, err := t.distant.Ask(ctx, Asking{Do: DoLearn, Build: build}, nil); err != nil {
		return err
	}
	if t.learnt == nil {
		t.learnt = map[Build]bool{}
	}
	t.learnt[build] = true
	return nil
}

func (t *There) quiet(ctx context.Context, names ...string) error {
	if _, err := t.got(ctx, append([]string{"scale", "deployment", "--replicas=0"}, names...)...); err != nil {
		return Fail("stopping the servers", err)
	}
	for _, name := range names {
		if _, err := t.got(ctx, "wait", "--for=delete", "pod", "-l", runLabel+"="+t.run+","+serverPods+name+","+ofNoJob, "--timeout=300s"); err != nil && !notThere(err) {
			return Fail("the end of the servers", err)
		}
	}
	return nil
}

// Hour runs the load, measures beside it and has it judged.
func (t *There) Hour(ctx context.Context, build Build, name string) (Hour, error) {
	if t.distant == nil || !t.carried[build] {
		if err := t.serve(ctx, build); err != nil {
			return Hour{}, err
		}
	}
	if err := t.learn(ctx, build); err != nil {
		return Hour{}, err
	}
	if err := t.serveAgain(ctx, build); err != nil {
		return Hour{}, err
	}
	if err := t.public(ctx, t.LoadWithin+t.Warm+t.Hourly); err != nil {
		return Hour{}, err
	}
	of := []string{"{name}", name, "{warm}", t.Warm.String(), "{hour}", longFor(name, t.Hourly).String()}
	in := func(text string) string { return t.filled([]string{text}, build, of...)[0] }
	var loaded error
	asks := time.Now()
	hour, err := withSpeed(ctx, t.Log, t.config, func() (Hour, error) {
		answer, err := t.distant.Ask(ctx, Asking{Do: DoHour, Build: build, Name: name, Server: t.Server, Window: in(t.Window)}, func(ctx context.Context) error {
			loaded = t.call(ctx, "load-"+Word(name), t.filled(t.Load, build, of...))
			return nil
		})
		if answer.Hour == nil {
			return Hour{From: asks}, errors.Join(err, Refuse("the hour gave nothing"))
		}
		return *answer.Hour, err
	})
	if t.serving = false; err != nil {
		return hour, err
	}
	hour.endedBy(ctx, "the command of the load", loaded)
	report, err := t.judged(ctx, t.filled(t.Judge, build, of...), in(t.Report))
	if ctx.Err() != nil {
		return hour, Fail("the hour", ctx.Err())
	}
	if err != nil {
		hour.Broken = cmp.Or(hour.Broken, said(err))
		return hour, nil
	}
	hour.With(t.Log, report, t.Family)
	if is := t.Images[build]; report.Commit != is.Commit && !strings.HasSuffix(is.Image, "@"+report.Digest) {
		t.Log.Say(anotherBuild, ID("commit", report.Commit), ID("the_build", is.Commit))
		hour.Broken = cmp.Or(hour.Broken, string(anotherBuild))
	}
	return hour, nil
}

func (t *There) serveAgain(ctx context.Context, build Build) error {
	if t.serving && t.build == build {
		return nil
	}
	if err := t.serve(ctx, build); err != nil || len(t.dropped) == 0 {
		return err
	}
	return t.Drop(ctx, t.dropped)
}

func (t *There) judged(ctx context.Context, judge []string, report string) (Judged, error) {
	files := inPod{t, path.Dir(report), ""}
	for range carryTries {
		if _, err := t.inRunner(ctx, nil, `exec "$@"`, judge...); err != nil {
			if !verdictIn(err) {
				return Judged{}, Fail("the judge", err)
			}
		}
		raw, there, err := files.Get(ctx, path.Base(report))
		if err != nil {
			return Judged{}, err
		}
		if there {
			return ReadJudged(raw)
		}
	}
	return Judged{}, Refuse("the judge wrote no report")
}

// Followed stops before a later build that refuses the follows of this clone.
func (t *There) Followed(ctx context.Context) error {
	return Followed(ctx, t.Log, t.config, t.Expected.Follows)
}

// Held asks the build that serves for the rows of each item.
func (t *There) Held(ctx context.Context) (Before, error) {
	if err := t.serve(ctx, t.build); err != nil {
		return Before{}, err
	}
	answer, err := t.distant.Ask(ctx, Asking{Do: DoHeld, Server: t.Server}, nil)
	if err != nil {
		return Before{}, err
	}
	if answer.Held == nil {
		return Before{}, Refuse("nobody says what the clone holds")
	}
	return *answer.Held, nil
}

// Unfilled names the steps of the key fill that the program counted as ended after a start of each build.
func (t *There) Unfilled() map[Build][]string { return t.ended }

// Changed asks the build that serves now.
func (t *There) Changed(ctx context.Context, before Before) ([]ItemOf, error) {
	if err := t.serve(ctx, t.build); err != nil {
		return nil, err
	}
	answer, err := t.distant.Ask(ctx, Asking{Do: DoChanged, Server: t.Server, Held: &before}, nil)
	return answer.Changed, err
}

// Roll moves the servers to a later build, which migrates the clone first, while somebody writes.
func (t *There) Roll(ctx context.Context, from, to Build) (Waits, error) {
	if err := t.serve(ctx, from); err != nil {
		return Waits{}, err
	}
	if err := t.public(ctx, verbTakes); err != nil {
		return Waits{}, err
	}
	answer, err := t.distant.Ask(ctx, Asking{Do: DoBeside, Server: t.Server}, func(ctx context.Context) error {
		return t.call(ctx, "roll-"+Word(to), t.filled(t.Cluster.Roll, to))
	})
	var waits Waits
	if answer.Waits != nil {
		waits = *answer.Waits
	}
	if err != nil {
		return waits, Fail("moving the servers to a later build", err)
	}
	t.build = to
	if err := t.deferred(ctx); err != nil {
		return waits, err
	}
	if err := errors.Join(t.searched(ctx), t.carry(ctx, to)); err != nil {
		return waits, err
	}
	return waits, t.knows(ctx)
}

func (t *There) knows(ctx context.Context) error {
	servers, err := t.pods(ctx, serverPods+t.API)
	if err != nil {
		return err
	}
	said, err := t.got(ctx, "exec", servers[0], "-c", "envoy-dispatch", "--", "sh", "-c", t.versions())
	if err != nil {
		return Fail("asking the build for the migrations that it knows", err)
	}
	return Known(t.Log, string(said), t.Unknown)
}

func (t *There) versions() string {
	return `esc() { printf %s "$1" | sed -e 's/\\/\\\\/g' -e "s/'/\\\\'/g"; }; [ -n "$DATABASE_URL" ] || export DATABASE_URL="host='$(esc "$DSN_HOST")' port='$(esc "$DSN_PORT")' user='$(esc "$DSN_USER")' password='$(esc "$DSN_PASSWORD")' dbname=` + t.Database + ` sslmode=` + t.SSLMode + `"; ` + serverProgram + ` versions 2>&1; exit 0`
}

// Settle waits until the worker has copied the old messages, where this build copies any.
func (t *There) Settle(ctx context.Context) error {
	return t.on(ctx, func(db *pgx.Conn) error { return Settle(ctx, t.Log, db, t.Settled, settledEvery) })
}

// Shut takes from everybody what a restore leaves open.
func (t *There) Shut(ctx context.Context) error {
	return t.on(ctx, func(db *pgx.Conn) error {
		if err := t.Expected.AtItsEnd(ctx, t.Log, db); err != nil {
			return err
		}
		return t.Restored.Shut(ctx, t.Log, db)
	})
}

// Analyze reads the statistics anew.
func (t *There) Analyze(ctx context.Context, vacuum bool) error {
	return t.on(ctx, func(db *pgx.Conn) error { return Freshen(ctx, db, vacuum) })
}

// Keep keeps the statistics in the clone, as they are at its start or one set for each round of part 3.
func (t *There) Keep(ctx context.Context, sets bool) error {
	return t.on(ctx, func(db *pgx.Conn) error {
		if sets {
			return KeepSets(ctx, db)
		}
		return KeepStart(ctx, db)
	})
}

// Drift says what the clone has otherwise than the kept statistics.
func (t *There) Drift(ctx context.Context) (drift Drift, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { drift, err = DriftFrom(ctx, db); return err })
	return drift, err
}

// Free ends each statement that an earlier try left behind. Nobody else works on the clone once its
// servers are down, and PostgreSQL goes on for a client that is gone.
func (t *There) Free(ctx context.Context) (ended int64, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { ended, err = freed(ctx, db, leftAfter); return err })
	return ended, err
}

// Indexes lists the indexes of the tables that this issue changes.
func (t *There) Indexes(ctx context.Context) (all []string, err error) {
	err = t.on(ctx, func(db *pgx.Conn) error { all, err = indexesOf(ctx, db); return err })
	return all, err
}

// Drop learns what the build sends while the indexes are there, and drops them once no worker runs.
func (t *There) Drop(ctx context.Context, indexes []string) error {
	if err := t.serve(ctx, t.build); err != nil {
		return err
	}
	if err := t.learn(ctx, t.build); err != nil {
		return err
	}
	if err := t.serve(ctx, t.build); err != nil {
		return err
	}
	if err := t.quiet(ctx, t.Worker); err != nil {
		return err
	}
	t.dropped = indexes
	return t.on(ctx, func(db *pgx.Conn) error { return drop(ctx, db, indexes) })
}

// Down removes the run's pods, and those that an earlier process of the program left, which only the
// lock still names.
func (t *There) Down(ctx context.Context) error {
	if !t.started {
		if t.run != "" {
			return nil
		}
		return t.clear(ctx)
	}
	t.started, t.serving, t.build, t.distant, t.carried, t.learnt, t.dropped = false, false, "", nil, map[Build]bool{}, nil, nil
	return t.call(context.WithoutCancel(ctx), "down", t.filled(t.Cluster.Down, ""))
}
