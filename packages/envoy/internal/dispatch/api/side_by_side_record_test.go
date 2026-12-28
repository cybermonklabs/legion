package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sideBySideKeys holds the key of each broker caller the process made, by its JWK coordinates, so
// that the recorder can hand the run the key a recorded DPoP proof was signed with.
var sideBySideKeys = struct {
	sync.Mutex
	byID map[string]*ecdsa.PrivateKey
}{byID: map[string]*ecdsa.PrivateKey{}}

func keepSideBySideKey(key *ecdsa.PrivateKey) {
	sideBySideKeys.Lock()
	defer sideBySideKeys.Unlock()
	sideBySideKeys.byID[sideBySideKeyID(key.X.FillBytes(make([]byte, 32)), key.Y.FillBytes(make([]byte, 32)))] = key
}

func sideBySideKeyID(x, y []byte) string {
	return base64.RawURLEncoding.EncodeToString(x) + "." + base64.RawURLEncoding.EncodeToString(y)
}

// proofKeyID reads the key a DPoP proof names in its header's JWK.
func proofKeyID(proof string) (string, error) {
	header, _, _ := strings.Cut(proof, ".")
	decoded, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return "", fmt.Errorf("read the DPoP proof's header: %w", err)
	}
	var named struct {
		JWK struct{ X, Y string } `json:"jwk"`
	}
	if err := json.Unmarshal(decoded, &named); err != nil || named.JWK.X == "" {
		return "", fmt.Errorf("the DPoP proof's header names no key: %v", err)
	}
	return named.JWK.X + "." + named.JWK.Y, nil
}

// TestSideBySideRecord records, with -side-by-side-record, every request the drives of the mounts
// the run selected send, on the capture's worlds (one of the reads and one of the writes for each
// of callerServers): each mount on each server that sends it (callerServer.sends) as each kind of
// caller (capturedCallers), as the capture sends them (callerRun.answers), and on the writes world
// of the default server each step of the v2 tour (tourSteps) as the caller its request names. Each
// request a drive's Setup sends before its own is recorded too, in order, each with its server's
// answer, from which the run learns which id each served world made in place of the recorder's.
//
// Once a world is built, before any drive runs, it writes the world (sidebyside.WorldFile) and waits
// for the run to copy its database (sidebyside.ClonedFile): that copy is the seed. It then adds the
// change log to its own database and settles after each request. The rows a drive's Setup writes
// through the store between two requests it records as a line the run replays on each side
// (sidebyside.Request.Replay). It writes the record and serves the worlds' fakes, which the served
// worlds call, until standard input closes.
//
//nolint:paralleltest // it reads a flag and writes the process's key registry, and runs alone in the side-by-side run's process
func TestSideBySideRecord(t *testing.T) {
	if *sideBySideRecord == "" {
		t.Skip("the side-by-side run's record mode runs only with -" + sidebyside.RecordFlag)
	}
	dir := *sideBySideRecord
	var selection sidebyside.Selection
	readSideBySide(t, filepath.Join(dir, sidebyside.SelectionFile), &selection)
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	service, iap := newServiceTokenIssuer(t), newCallerIAP(t)
	file, err := os.Create(filepath.Join(dir, sidebyside.RequestsFile))
	if err != nil {
		t.Fatalf("create the requests file: %v", err)
	}
	progress, err := os.OpenFile(filepath.Join(dir, sidebyside.ProgressFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open the progress file: %v", err)
	}
	testcleanup.Add(t, func() { _ = progress.Close() })
	note := func(format string, args ...any) { _, _ = fmt.Fprintf(progress, format+"\n", args...) }
	serverLog, err := os.Create(filepath.Join(dir, sidebyside.ServerLogFile))
	if err != nil {
		t.Fatalf("create the server log: %v", err)
	}
	testcleanup.Add(t, func() { _ = serverLog.Close() })
	logs := slog.New(sidebyside.ServerLog(serverLog))
	record := sidebyside.Record{Form: sidebyside.Form, Keys: map[string]string{}}
	steps := map[string][]tourStep{}
	for _, step := range tourSteps() {
		if slices.Contains(selection.Mounts, step.route()) {
			steps[step.route()] = append(steps[step.route()], step)
		}
	}
	worlds := 0
	for _, server := range callerServers {
		for _, reads := range []bool{true, false} {
			var sent []callerMount
			for _, mount := range mounts {
				if slices.Contains(selection.Mounts, mount.name()) && server.sends(mount) && (mount.method == http.MethodGet) == reads {
					sent = append(sent, mount)
				}
			}
			tour := !reads && server == callerServer{} && len(steps) > 0
			if len(sent) == 0 && !tour {
				continue
			}
			name := "writes, " + server.String()
			if reads {
				name = "reads, " + server.String()
			}
			note("world %s: start", name)
			var world *callerWorld
			if reads {
				world = newCallerReads(t, server, service, iap, logs)
			} else {
				world = newCallerWrites(t, server, service, iap, logs)
			}
			rec := world.recordSideBySide(t, name, server, !reads, dir, worlds, file)
			worlds++
			for _, mount := range sent {
				note("drive %s: %s", name, mount.name())
				if !t.Run(name+": "+mount.name(), func(t *testing.T) {
					rec.drive(t, mount.name(), "", mount.writes())
					rec.callers(t, world, mount, requests[mount.name()])
					if pair, held := callerVisibilityPairs[mount.name()]; held {
						if err := rec.pair(t, world, mount, pair); err != nil {
							t.Error(err)
						}
					}
				}) {
					record.Unbuilt = append(record.Unbuilt, sidebyside.Unbuilt{World: name, Mount: mount.name(),
						Reason: "its drive failed: the recorder's log names the failure"})
				}
				rec.end(t)
			}
			if tour {
				for _, route := range slices.Sorted(maps.Keys(steps)) {
					for _, step := range steps[route] {
						note("drive %s: %s step %s", name, route, step.Name)
						if !t.Run(name+": "+step.name(), func(t *testing.T) {
							rec.drive(t, route, step.Name, step.Method != http.MethodGet)
							rec.sendStep(t, world.tour, step)
						}) {
							record.Unbuilt = append(record.Unbuilt, sidebyside.Unbuilt{World: name, Mount: route, Step: step.Name,
								Reason: "its tour step failed: the recorder's log names the failure"})
						}
						rec.end(t)
					}
				}
			}
			record.Worlds = append(record.Worlds, rec.world)
			note("world %s: end", name)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close the requests file: %v", err)
	}
	sideBySideKeys.Lock()
	for id, key := range sideBySideKeys.byID {
		encoded, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("encode a broker caller's key: %v", err)
		}
		record.Keys[id] = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
	}
	sideBySideKeys.Unlock()
	writeSideBySide(t, filepath.Join(dir, sidebyside.RecordFile), record)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Errorf("read standard input to its end: %v", err)
	}
}

// sideBySideRecording records each request a world's servers serve while a drive runs: the drive,
// the Setup request it is or the caller of the drive's own request, and the answer.
type sideBySideRecording struct {
	world    sidebyside.World
	lines    *json.Encoder
	database sidebyside.Querier
	settle   func(t *testing.T)
	logged   sidebyside.ChangeCursor
	t        *testing.T
	mount    string
	step     string
	writes   bool
	caller   string
	setups   int
	own      bool
	// answered is the recorder's own answer to the last request it served that was no socket.
	answered *sidebyside.Answer
}

// recordSideBySide writes the built world for the run, waits until the run has copied its database,
// adds the change log to it, and from then on records each request its servers serve. Before it
// writes the world it mints the personal tokens the callers present, so the seed holds them.
func (w *callerWorld) recordSideBySide(t *testing.T, name string, server callerServer, writes bool, dir string, k int, written io.Writer) *sideBySideRecording {
	t.Helper()
	for _, scopes := range [][]string{nil, {model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}} {
		w.personalToken(t, scopes...)
	}
	sideBySideSettle(t, w.served, w.database)
	encoded, err := json.Marshal(w.fakes)
	if err != nil {
		t.Fatalf("encode the fakes of %s: %v", name, err)
	}
	var fakes map[string]string
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatalf("decode the fakes of %s: %v", name, err)
	}
	rec := &sideBySideRecording{
		world: sidebyside.World{
			Name: name, Writes: writes, Hooks: server.hooks, IssueCreateScope: server.issueCreateScope, Public: server.public,
			Database: w.database.Pool.Config().ConnConfig.Database, Fakes: fakes, AppKey: w.appKey, Origin: testServerURL,
		},
		lines: json.NewEncoder(written),
	}
	rec.settle = func(t *testing.T) { sideBySideSettle(t, w.served, w.database) }
	writeSideBySide(t, filepath.Join(dir, sidebyside.WorldFile(k)), rec.world)
	cloned := filepath.Join(dir, sidebyside.ClonedFile(k))
	testwait.Until(t, "the run's copy of the database of "+name, func() (bool, bool) {
		_, err := os.Stat(cloned)
		return err == nil, err == nil
	})
	logPool, err := pgxpool.New(t.Context(), w.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("connect to the database of %s: %v", name, err)
	}
	testcleanup.Add(t, logPool.Close)
	rec.database = logPool
	if _, err := sidebyside.InstallChangeLog(t.Context(), rec.database); err != nil {
		t.Fatalf("add the change log to %s: %v", name, err)
	}
	if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	if writes {
		for _, kind := range []capturedCaller{{id: sidebyside.SignInCookie}, {id: sidebyside.SignInIAP}} {
			w.forCaller(t, callerMount{method: http.MethodPut, pattern: "/api/v2/going-runs/{id}/plan-review"}, kind)
		}
	}
	w.handler = rec.handler(w.handler, "")
	if w.tour != nil {
		w.tour.handler = w.handler
	}
	if w.drive != nil {
		w.drive.rig.handler = w.handler
	}
	listener := httptest.NewServer(w.handler)
	testcleanup.Add(t, listener.Close)
	w.listener = listener
	for name, signIn := range w.signIns {
		signIn.handler = rec.handler(signIn.handler, name)
	}
	return rec
}

// drive starts a drive: the requests until the next drive are its Setup's and its own.
func (rec *sideBySideRecording) drive(t *testing.T, mount, step string, writes bool) {
	rec.t, rec.mount, rec.step, rec.writes = t, mount, step, writes
	rec.caller, rec.setups, rec.own = "", 0, false
}

// setup starts the Setup of the drive's request as caller, and own the request itself.
func (rec *sideBySideRecording) setup(caller string) {
	rec.caller, rec.setups, rec.own = caller, 0, false
}
func (rec *sideBySideRecording) sends(caller string) { rec.caller, rec.own = caller, true }

// end records what the drive's Setup wrote through the store after its last request.
func (rec *sideBySideRecording) end(t *testing.T) {
	rec.replayOutside(t)
	rec.t = nil
}

// replayOutside records the rows the change log holds that no request wrote, since the last
// request, as a line the run replays on each side at this place (sidebyside.Request.Replay): the
// rows a drive's Setup wrote through the store, which the served worlds would otherwise lack. The
// rows of the tables each server's own process writes on its own clock are not replayed.
func (rec *sideBySideRecording) replayOutside(t *testing.T) {
	rows, err := rec.logged.Next(t.Context(), rec.database)
	if err != nil {
		t.Errorf("read the recorder's change log: %v", err)
		return
	}
	rows = slices.DeleteFunc(rows, func(row sidebyside.Change) bool {
		_, own := sidebyside.ProcessTables[row.Table]
		return own
	})
	if len(rows) == 0 {
		return
	}
	if err := rec.lines.Encode(sidebyside.Request{World: rec.world.Name, Mount: rec.mount, Step: rec.step, Caller: rec.caller,
		Setup: rec.setups, Replay: rows}); err != nil {
		t.Errorf("write a replay: %v", err)
	}
}

// handler serves next and records each request it serves while a drive runs.
func (rec *sideBySideRecording) handler(next http.Handler, server string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := rec.t
		if t == nil {
			next.ServeHTTP(w, r)
			return
		}
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		if !upgrade {
			rec.replayOutside(t)
		}
		var body []byte
		if r.Body != nil {
			read, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the body of %s %s: %v", r.Method, r.URL, err)
			}
			body = read
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		header := r.Header.Clone()
		request := sidebyside.Request{
			World: rec.world.Name, Mount: rec.mount, Step: rec.step, Caller: rec.caller, Server: server,
			Method: r.Method, Target: r.URL.RequestURI(), Host: r.Host, Body: body, Socket: upgrade,
			Writes: r.Method != http.MethodGet || (rec.own && rec.writes),
		}
		if !rec.own {
			rec.setups++
			request.Setup = rec.setups
		}
		if proof := header.Get("DPoP"); proof != "" {
			id, err := proofKeyID(proof)
			if err != nil {
				t.Errorf("%s %s: %v", r.Method, r.URL, err)
			}
			request.DPoPKey = id
			header.Del("DPoP")
		}
		request.Header = header
		if upgrade {
			next.ServeHTTP(w, r)
		} else {
			tee := &sideBySideTee{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(tee, r)
			request.Answer = &sidebyside.Answer{Status: tee.status, Header: w.Header().Clone(), Body: tee.body.Bytes()}
			rec.answered = request.Answer
		}
		if err := rec.lines.Encode(request); err != nil {
			t.Errorf("write a request: %v", err)
		}
		if upgrade {
			return
		}
		rec.settle(t)
		if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
			t.Errorf("read the recorder's change log: %v", err)
		}
	})
}

// sideBySideTee keeps a copy of what a handler writes.
type sideBySideTee struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	wrote  bool
}

func (tee *sideBySideTee) WriteHeader(status int) {
	if !tee.wrote {
		tee.status, tee.wrote = status, true
	}
	tee.ResponseWriter.WriteHeader(status)
}

func (tee *sideBySideTee) Write(p []byte) (int, error) {
	tee.wrote = true
	tee.body.Write(p)
	return tee.ResponseWriter.Write(p)
}

func (tee *sideBySideTee) Flush() {
	if flusher, ok := tee.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (tee *sideBySideTee) Unwrap() http.ResponseWriter { return tee.ResponseWriter }

// callers sends the mount's request as each kind of caller, as the capture does
// (callerRun.answers): a write's request built afresh after a caller's write spent its target.
func (rec *sideBySideRecording) callers(t *testing.T, w *callerWorld, mount callerMount, request callerRequest) {
	t.Helper()
	build := request(t, w, mount)
	var built callerBuilt
	untouched := false
	for _, kind := range capturedCallers {
		if kind.only != nil && !slices.Contains(kind.only, mount.name()) {
			continue
		}
		if untouched {
			built.send = built.send.rekeyed()
		} else {
			rec.setup(kind.id)
			built = build(t)
		}
		selected, bound := w.forCaller(t, mount, kind)
		sending := kind.present(t, selected, built.send, built.target)
		rec.sends(kind.id)
		reply := selected.send(t, bound, sending)
		untouched = !mount.writes() || reply.leavesItsTarget()
	}
}

// pair sends the mount's visibility pair (callerVisibilityPairs) after its other callers: the
// pair's seed is a Setup of the pair's kind, and its request is sent as the caller who may see the
// row and then as the one who may not. The recorder keeps the pair only where the base answers the
// two otherwise: a pair answered alike shows no rule, so it is an error.
func (rec *sideBySideRecording) pair(t *testing.T, w *callerWorld, mount callerMount, pair callerVisibilityPair) error {
	t.Helper()
	rec.setup(pair.kind)
	sees, hidden, send := pair.seed(t, w)
	var answers [2]*sidebyside.Answer
	for at, caller := range []callerPairCaller{sees, hidden} {
		rec.sends(caller.name)
		rec.answered = nil
		w.send(t, mount, caller.present(t, w, send))
		answers[at] = rec.answered
	}
	if answers[0] == nil || answers[1] == nil {
		return fmt.Errorf("the visibility pair of %s was not answered as both its callers", mount.name())
	}
	if answers[0].Status == answers[1].Status && bytes.Equal(answers[0].Body, answers[1].Body) {
		return fmt.Errorf("the visibility pair of %s answered %s and %s alike, %d %s, so it shows no rule on who may see the row",
			mount.name(), sees.name, hidden.name, answers[0].Status, cutBody(string(answers[0].Body)))
	}
	return nil
}

// sendStep sends a v2 tour step's request after its Setup, as the caller its request names.
func (rec *sideBySideRecording) sendStep(t *testing.T, tour *routeTour, step tourStep) {
	t.Helper()
	if step.SetupIsolated != nil {
		t.Skip("the step sets up a tour of its own, whose world the run does not serve")
	}
	route := tour.stepRoute(t, step)
	rec.setup("")
	request := step.Setup(t, tour)
	rec.sends(tourCallerName(request.As))
	tour.send(t, route, request, "")
}

func tourCallerName(as tourCaller) string {
	switch {
	case as.Token != "" && as.Broker != nil:
		return "a broker token"
	case as.Token != "":
		return "a bearer token"
	case as.Cookie != nil:
		return "a sign-in cookie"
	case as.Login != "":
		return "the person " + as.Login
	}
	return "no credential"
}

// A step's Setup can give back what it changed in a cleanup of the step's subtest, so its write
// lands after the step's request, once the subtest ends: the recorder records that write as a
// replay after the request, in the step's name, so each side gets it at the same place.
func TestTheRecorderReplaysAStepsCleanupWriteAfterItsRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `create table side_by_side_marks (id int primary key, mark text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sidebyside.InstallChangeLog(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	rec := &sideBySideRecording{world: sidebyside.World{Name: "writes"}, lines: json.NewEncoder(&written), database: database.Pool,
		settle: func(*testing.T) {}}
	if _, err := rec.logged.Next(ctx, rec.database); err != nil {
		t.Fatal(err)
	}
	served := httptest.NewServer(rec.handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := database.Pool.Exec(r.Context(), `insert into side_by_side_marks values (1, 'the request')`); err != nil {
			t.Errorf("the request's write: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
	}), ""))
	testcleanup.Add(t, served.Close)
	t.Run("a step", func(t *testing.T) {
		rec.drive(t, "POST /marks", "a step", true)
		rec.setup("")
		testcleanup.Add(t, func() {
			if _, err := database.Pool.Exec(context.Background(), `insert into side_by_side_marks values (2, 'given back')`); err != nil {
				t.Errorf("the step's cleanup write: %v", err)
			}
		})
		rec.sends("the person alice")
		response, err := served.Client().Post(served.URL+"/marks", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	})
	rec.end(t)
	var lines []sidebyside.Request
	for decoder := json.NewDecoder(&written); decoder.More(); {
		var line sidebyside.Request
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode a recorded line: %v", err)
		}
		lines = append(lines, line)
	}
	if len(lines) != 2 || lines[0].Answer == nil || lines[0].Answer.Status != http.StatusCreated || len(lines[0].Replay) != 0 {
		t.Fatalf("the recorder wrote %+v, want the step's request answered 201, then one replay", lines)
	}
	replay := lines[1]
	if replay.Mount != "POST /marks" || replay.Step != "a step" || len(replay.Replay) != 1 ||
		replay.Replay[0].Table != "side_by_side_marks" || !strings.Contains(string(replay.Replay[0].New), `"given back"`) {
		t.Fatalf("the recorder's line after the request is %+v, want the step's replay of the cleanup's one row", replay)
	}
}

// A route's visibility pair is sent after its other callers, as the caller who may see the row and
// then as the one who may not: the recorder keeps both requests, each with its answer, and the pair
// passes where the base answered the two otherwise; a pair answered alike shows no rule and fails.
func TestTheRecorderKeepsAVisibilityPairWhoseTwoAnswersDiffer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := sidebyside.InstallChangeLog(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	const seen = `{"snippet":{"lines":["seen"]}}`
	for _, test := range []struct {
		name, hidden string
		alike        bool
	}{
		{"answered otherwise", `{"snippet":null}`, false},
		{"answered alike", seen, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var written bytes.Buffer
			rec := &sideBySideRecording{world: sidebyside.World{Name: "reads"}, lines: json.NewEncoder(&written), database: database.Pool,
				settle: func(*testing.T) {}}
			if _, err := rec.logged.Next(ctx, rec.database); err != nil {
				t.Fatal(err)
			}
			world := &callerWorld{handler: rec.handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := seen
				if r.Header.Get("X-Pair-Caller") == "hidden" {
					body = test.hidden
				}
				_, _ = io.WriteString(w, body)
			}), "")}
			present := func(who string) func(*testing.T, *callerWorld, callerSend) *http.Request {
				return func(t *testing.T, _ *callerWorld, send callerSend) *http.Request {
					request := send.request(t, "", "")
					request.Header.Set("X-Pair-Caller", who)
					return request
				}
			}
			pair := callerVisibilityPair{kind: "cookie", seed: func(*testing.T, *callerWorld) (callerPairCaller, callerPairCaller, callerSend) {
				return callerPairCaller{name: "the caller who sees the row", present: present("sees")},
					callerPairCaller{name: "the caller who does not", present: present("hidden")},
					callerSend{method: http.MethodGet, target: "/rows/7"}
			}}
			mount := callerMount{method: http.MethodGet, pattern: "/rows/{id}"}
			rec.drive(t, mount.name(), "", false)
			err := rec.pair(t, world, mount, pair)
			rec.end(t)
			if (err != nil) != test.alike {
				t.Fatalf("the pair answered %v, want an error %v", err, test.alike)
			}
			var callers []string
			for decoder := json.NewDecoder(&written); decoder.More(); {
				var line sidebyside.Request
				if err := decoder.Decode(&line); err != nil {
					t.Fatalf("decode a recorded line: %v", err)
				}
				if line.Mount != mount.name() || line.Setup != 0 || line.Answer == nil {
					t.Fatalf("the recorder wrote %+v, want the pair's own request with its answer", line)
				}
				callers = append(callers, line.Caller)
			}
			if !slices.Equal(callers, []string{"the caller who sees the row", "the caller who does not"}) {
				t.Fatalf("the recorder wrote the callers %q, want the pair's two", callers)
			}
		})
	}
}
