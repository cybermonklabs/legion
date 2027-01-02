//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/generate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
// the run selected send on the world it selected (sideBySideWorlds): each mount the world's server
// sends (callerfixture.CallerServer.sends) as each kind of caller (callerfixture.CapturedCallers), as the capture sends them
// (callerRun.answers), and on the writes worlds that tour (sideBySideWorld.tours) each step of the
// v2 tour (tourSteps) as the caller its request names. Each request a drive's Setup sends before its
// own is recorded too, in order, each with its server's answer, from which the run learns which id
// each served world made in place of the recorder's.
//
// Once the world is built, before any drive runs, it writes the world (sidebyside.WorldFile) and waits
// for the run to copy its database (sidebyside.ClonedFile): that copy is the seed. It then adds the
// change log to its own database and settles after each request. What a drive's Setup sets between
// two requests, a row through the store (sidebyside.Request.Replay) or a value in its server's memory
// or in a fake (sidebyside.Request.State), it records as a line the run sets on each side. It writes
// the record and serves the world's fakes, which the served worlds call, until standard input closes.
//
//nolint:paralleltest // it reads a flag and writes the process's key registry, and runs alone in the side-by-side run's process
func TestSideBySideRecord(t *testing.T) {
	if *apitest.SideBySideRecord == "" {
		t.Skip("the side-by-side run's record mode runs only with -" + sidebyside.RecordFlag)
	}
	dir := *apitest.SideBySideRecord
	var selection sidebyside.Selection
	readSideBySide(t, filepath.Join(dir, sidebyside.SelectionFile), &selection)
	worlds := sideBySideWorlds()
	at := slices.IndexFunc(worlds, func(world sideBySideWorld) bool { return world.String() == selection.World })
	if at < 0 {
		t.Fatalf("the selection names the world %q, which is none of %v", selection.World, worlds)
	}
	building, name := worlds[at], selection.World
	mounts := callerfixture.CallerMounts(t)
	requests := callerfixture.CallerRequests(t, mounts)
	record := sidebyside.Record{Form: sidebyside.Form, Keys: map[string]string{}}
	steps, unsentSteps := sideBySideSteps(selection, building, withinRuns(testserver.WrittenSteps()))
	steps, unsentSteps = shareSteps(building, steps, unsentSteps)
	record.Unbuilt = append(record.Unbuilt, unsentSteps...)
	sent, unsent := sideBySideSends(selection, building.server, building.reads, mounts)
	sent = share(building, sent)
	for _, mount := range slices.Sorted(maps.Keys(unsent)) {
		record.Unbuilt = append(record.Unbuilt, sidebyside.Unbuilt{World: name, Mount: mount, Reason: unsent[mount]})
	}
	if len(sent) > 0 || len(steps) > 0 {
		recordSideBySideWorld(t, dir, building, selection, sent, steps, requests, &record)
	}
	apitest.SideBySideKeys.Lock()
	for id, key := range apitest.SideBySideKeys.ByID {
		encoded, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("encode a broker caller's key: %v", err)
		}
		record.Keys[id] = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
	}
	apitest.SideBySideKeys.Unlock()
	writeSideBySide(t, filepath.Join(dir, sidebyside.RecordFile), record)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Errorf("read standard input to its end: %v", err)
	}
}

func recordSideBySideWorld(t *testing.T, dir string, building sideBySideWorld, selection sidebyside.Selection, sent []callerfixture.CallerMount, steps map[string][]testserver.TourStep,
	requests map[string]callerfixture.CallerRequest, record *sidebyside.Record) {
	t.Helper()
	create := func(name string) *os.File {
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		testcleanup.Add(t, func() { _ = file.Close() })
		return file
	}
	written, progress := create(sidebyside.RequestsFile), create(sidebyside.ProgressFile)
	note := func(format string, args ...any) { _, _ = fmt.Fprintf(progress, format+"\n", args...) }
	logs := slog.New(generate.ServerLog(create(sidebyside.ServerLogFile)))
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	var world *callerfixture.CallerWorld
	if building.reads {
		world = callerfixture.NewCallerReads(t, building.server, service, iap, logs)
	} else {
		world = callerfixture.NewCallerWrites(t, building.server, service, iap, logs)
	}
	rec := callerWorldRecordSideBySide(world, t, building, dir, written)
	record.World = &rec.world
	name := building.String()
	for _, mount := range sent {
		note("%s", mount.Name())
		if !t.Run(name+": "+mount.Name(), func(t *testing.T) {
			rec.drive(t, mount.Name(), "", mount.Writes())
			answers := rec.Callers(t, world, mount, requests[mount.Name()], callerfixture.CapturedCallers())
			if building.generates() {
				rec.generate(t, world, mount, requests[mount.Name()], answers)
			}
			if plan := selection.Plan; plan != nil && building.mixes() {
				for _, route := range plan.Routes {
					if route.Name() == mount.Name() {
						rec.mix(t, world, mount, requests[mount.Name()], route, answers, mixRequests)
					}
				}
			}
		}) {
			record.Unbuilt = append(record.Unbuilt, sidebyside.Unbuilt{World: name, Mount: mount.Name(),
				Reason: "its drive failed: the recorder's log names the failure", Failed: true})
		}
		rec.End(t)
	}
	record.Unbuilt = append(record.Unbuilt, rec.sendSteps(t, world, steps, note)...)
	if building.tours() && !building.generates() {
		rec.recordRefusals(t, world.Tour, steps, record.Unbuilt, note)
	}
	record.Unmade = rec.unmade
	if err := written.Close(); err != nil {
		t.Fatalf("close the requests file: %v", err)
	}
}

var sideBySideUnsettled = func() map[string]string {
	unsettled := map[string]string{}
	for pattern, why := range map[string]string{
		"/api/v1/artifacts/{id}/_test/newer-content":  "its write leaves a document holding an element this build cannot read",
		"/api/v1/artifacts/{id}/_test/outside-schema": "its write leaves a document outside the Proof schema",
	} {
		why += ", which this build never settles, so no settle of its world after it would end"
		unsettled[http.MethodPost+" "+pattern], unsettled[http.MethodPost+" "+core.TestHookV2PatternForTest(pattern)] = why, why
	}
	return unsettled
}()

func sideBySideSteps(selection sidebyside.Selection, building sideBySideWorld, tour []testserver.TourStep) (map[string][]testserver.TourStep, []sidebyside.Unbuilt) {
	steps := map[string][]testserver.TourStep{}
	var unsent []sidebyside.Unbuilt
	hooked := !building.reads && building.server.Hooks
	for _, step := range tour {
		if step.Hook() && !hooked || !step.Hook() && !building.tours() || !slices.Contains(selection.Mounts, step.Route()) {
			continue
		}
		why := sideBySideUnsettled[step.Route()]
		switch {
		case why != "":
		case step.SetupIsolated != nil:
			why = "the step sets up a tour of its own, whose world the run does not serve"
		case step.Unserved != "":
			why = step.Unserved
		case step.Unowned && !building.server.Public:
			why = "no project holds the step's session, so only a world whose projects are public serves it"
		default:
			steps[step.Route()] = append(steps[step.Route()], step)
			continue
		}
		unsent = append(unsent, sidebyside.Unbuilt{World: building.String(), Mount: step.Route(), Step: step.Name, Reason: why})
	}
	return steps, unsent
}

func sideBySideSends(selection sidebyside.Selection, server callerfixture.CallerServer, reads bool, mounts []callerfixture.CallerMount) ([]callerfixture.CallerMount, map[string]string) {
	var sent []callerfixture.CallerMount
	unsent := map[string]string{}
	for _, mount := range mounts {
		if !slices.Contains(selection.Mounts, mount.Name()) || !callerServerSends(server, mount) || (mount.Method == http.MethodGet) != reads {
			continue
		}
		if why, unsettled := sideBySideUnsettled[mount.Name()]; unsettled {
			unsent[mount.Name()] = why
			continue
		}
		sent = append(sent, mount)
	}
	return sent, unsent
}

type sideBySideRecording struct {
	world    sidebyside.World
	lines    *json.Encoder
	database sidebyside.Querier
	times    map[string]bool
	settle   func(t *testing.T)
	logged   sidebyside.ChangeCursor
	namer    generate.Namer
	search   sidebyside.SearchOrder
	tags     *sideBySideQuestionMaps
	t        *testing.T
	mount    string
	step     string
	writes   bool
	caller   string
	setups   int
	own      bool
	kind     sidebyside.Kind
	detail   string
	pad      *sidebyside.Pad
	short    []byte
	form     *sidebyside.PathForm
	plain    string
	answered sidebyside.Answer
	ownWrote []string
	ownSeen  bool
	opened   *sidebyside.Request
	unmade   []sidebyside.UnmadeFor

	sessionsWork bool

	// leaves holds the kinds of generated request that another recording of the same route sends.
	leaves []sidebyside.Kind
}

func callerWorldRecordSideBySide(w *callerfixture.CallerWorld, t *testing.T, building sideBySideWorld, dir string, written io.Writer) *sideBySideRecording {
	t.Helper()
	name, server := building.String(), building.server
	for _, scopes := range [][]string{nil, {model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}} {
		w.PersonalToken(t, scopes...)
	}
	callerWorldEndedTokens(w, t)
	sideBySideSettle(t, w.Served, w.Database)
	apitest.SeedExec(t, w.Database, "the personal tokens' last uses cleared", `update agent_tokens set last_used_at = null`)
	encoded, err := json.Marshal(w.Fakes)
	if err != nil {
		t.Fatalf("encode the fakes of %s: %v", name, err)
	}
	var fakes map[string]string
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatalf("decode the fakes of %s: %v", name, err)
	}
	rec := &sideBySideRecording{
		world: sidebyside.World{
			Name: name, Writes: !building.reads, Hooks: server.Hooks, IssueCreateScope: server.IssueCreateScope, Public: server.Public,
			Database: w.Database.Pool.Config().ConnConfig.Database, Fakes: fakes, AppKey: w.AppKey, Origin: apitest.TestServerURL, Armed: w.Armed,
			Rooms: openSideBySideRooms(t, w.Served), GitHubTokenKey: sideBySideTokenKey(),
			Unset: sideBySideUnset((*api.ServerDepsForTest(w.Served))),
		},
		lines: json.NewEncoder(written),
		tags:  captureSideBySideQuestionMaps(w.Served),
	}
	rec.settle = func(t *testing.T) { sideBySideSettle(t, w.Served, w.Database) }
	writeSideBySide(t, filepath.Join(dir, sidebyside.WorldFile), rec.world)
	cloned := filepath.Join(dir, sidebyside.ClonedFile)
	testwait.Until(t, "the run's copy of the database of "+name, func() (bool, bool) {
		_, err := os.Stat(cloned)
		return err == nil, err == nil
	})
	logPool, err := pgxpool.New(t.Context(), w.Database.Pool.Config().ConnString())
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
	if !building.reads {
		for _, kind := range []callerfixture.CapturedCaller{{Id: generate.SignInCookie}, {Id: generate.SignInIAP}} {
			w.ForCaller(t, callerfixture.CallerMount{Method: http.MethodPut, Pattern: "/api/v2/going-runs/{id}/plan-review"}, kind)
		}
	}
	w.Note, w.Handler, w.SocketServed = rec.noteState, rec.Handler(w.Handler, ""), rec.socketServed
	if w.Tour != nil {
		w.Tour.Note, w.Tour.Secrets.Note, w.Tour.Handler = rec.noteState, rec.noteState, w.Handler
	}
	if w.Drive != nil {
		w.Drive.Rig.Handler = w.Handler
	}
	for name, signIn := range w.SignIns {
		rec.tags.Watch(signIn.Served)
		signIn.Handler = rec.Handler(signIn.Handler, name)
	}
	return rec
}

func (rec *sideBySideRecording) drive(t *testing.T, mount, step string, writes bool) {
	rec.t, rec.mount, rec.step, rec.writes = t, mount, step, writes
	rec.kind, rec.detail = sidebyside.KindCaller, ""
	if step != "" {
		rec.kind = sidebyside.KindStep
	}
	rec.caller, rec.setups, rec.own = "", 0, false
}

// setup starts the Setup of the drive's request as caller, and own the request itself.
func (rec *sideBySideRecording) Setup(caller string) {
	rec.caller, rec.setups, rec.own = caller, 0, false
}

func (rec *sideBySideRecording) sends(caller string) {
	rec.caller, rec.own, rec.ownWrote, rec.ownSeen = caller, true, nil, false
}

// end records what the drive's Setup wrote through the store after its last request.
func (rec *sideBySideRecording) End(t *testing.T) {
	rec.replayOutside(t)
	rec.t = nil
}

func (rec *sideBySideRecording) replayOutside(t *testing.T) {
	if rec.opened != nil {
		t.Errorf("%s opened a socket that its sender did not report served, so the recording lacks the request", rec.opened.Target)
		rec.opened = nil
	}
	rows, err := rec.logged.Next(context.WithoutCancel(t.Context()), rec.database)
	if err != nil {
		t.Errorf("read the recorder's change log: %v", err)
		return
	}
	rec.wrote(rows)
	rows = slices.DeleteFunc(rows, func(row sidebyside.Change) bool {
		_, own := sidebyside.ProcessTables[row.Table]
		return own
	})
	if len(rows) == 0 {
		return
	}
	if rec.times == nil {
		if rec.times, err = sidebyside.TimeColumns(context.WithoutCancel(t.Context()), rec.database); err != nil {
			t.Errorf("read which columns hold a time: %v", err)
		}
	}
	deadlines, err := sidebyside.DeadlinesOf(rows, rec.times, time.Now())
	if err != nil {
		t.Errorf("read the deadlines that the drive stored: %v", err)
	}
	rec.Write(t, sidebyside.Request{Replay: rows, Clock: deadlines})
	rec.namer.Wrote(slices.DeleteFunc(rows, func(row sidebyside.Change) bool { return row.Depth == 1 }))
}

func (rec *sideBySideRecording) wrote(rows []sidebyside.Change) {
	for _, row := range rows {
		rec.search.Wrote(row.Table)
	}
}

func (rec *sideBySideRecording) noteState(state sidebyside.State) {
	if rec.t == nil {
		return
	}
	rec.replayOutside(rec.t)
	rec.Write(rec.t, sidebyside.Request{State: &state})
}

// write writes a line that is no request, at the drive's place in the stream.
func (rec *sideBySideRecording) Write(t *testing.T, line sidebyside.Request) {
	line.World, line.Mount, line.Step, line.Caller, line.Setup = rec.world.Name, rec.mount, rec.step, rec.caller, rec.setups
	line.Names = rec.namer.Names(line)
	if err := rec.lines.Encode(line); err != nil {
		t.Errorf("write a line of the stream: %v", err)
	}
}

// handler serves next and records each request it serves while a drive runs.
func (rec *sideBySideRecording) Handler(next http.Handler, server string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := rec.t
		if t == nil {
			next.ServeHTTP(w, r)
			return
		}
		rec.replayOutside(t)
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		var body []byte
		if r.Body != nil && r.Body != http.NoBody {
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
		request.Kind, request.Detail = rec.kind, rec.detail
		if !rec.own {
			rec.setups++
			request.Setup = rec.setups
		} else {
			if rec.pad != nil {
				request.Body, request.Pad = rec.short, rec.pad
			}
			if rec.form != nil {
				if sent := rec.form.Of(rec.plain); sent != request.Target {
					t.Errorf("%s: %s arrives as %s, want %s, which is how a side writes it", rec.mount, rec.detail, request.Target, sent)
				}
				request.Target, request.Form = rec.plain, rec.form
			}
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
		request.Names, request.Clock = rec.namer.Names(request), clockTimesOf(t, request)
		if err := rec.search.Before(t.Context(), rec.database, request.Target); err != nil {
			t.Errorf("ready the recorder's search: %v", err)
		}
		if upgrade {
			rec.opened = &request
			next.ServeHTTP(w, r)
			return
		}
		tee := &sideBySideTee{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(tee, r)
		answered, err := sidebyside.PlainBody(w.Header(), tee.body.Bytes())
		if err != nil {
			t.Errorf("%s %s: %v", r.Method, r.URL, err)
		}
		request.Answer = &sidebyside.Answer{Status: tee.status, Header: w.Header().Clone(), Body: answered}
		if rec.tags != nil {
			aad, err := rec.tags.Answer(w.Header())
			if err != nil {
				t.Errorf("%s as %s: %v", rec.mount, rec.caller, err)
			}
			request.Answer.QuestionMapAAD = aad
		}
		rec.answered = *request.Answer
		rec.served(t, request)
	})
}

// socketServed writes the request that opened a socket. served can end the test, which only the test's
// own goroutine may do, so the socket's sender calls this once the socket's handler has returned.
func (rec *sideBySideRecording) socketServed(t *testing.T) {
	if rec.t == nil {
		return
	}
	if rec.opened == nil {
		t.Errorf("a socket is served that the recorder holds no request of")
		return
	}
	request := *rec.opened
	rec.opened = nil
	rec.served(t, request)
}

// served writes the request once the server is idle. The rows that the server wrote are the
// request's own: each side writes them itself, so the next Setup's replay must not hold them.
func (rec *sideBySideRecording) served(t *testing.T, request sidebyside.Request) {
	rec.settle(t)
	rows, err := rec.logged.Next(t.Context(), rec.database)
	if err != nil {
		t.Errorf("read the recorder's change log: %v", err)
	}
	rec.namer.Wrote(rows)
	rec.wrote(rows)
	if rec.own {
		rec.ownSeen = true
		for _, row := range rows {
			rec.ownWrote = append(rec.ownWrote, row.Table)
		}
	}
	request.Writes = request.Writes || slices.ContainsFunc(rows, func(row sidebyside.Change) bool {
		_, own := sidebyside.ProcessTables[row.Table]
		return !own
	})
	rec.holdTokenUses(t, rows)
	if err := rec.lines.Encode(request); err != nil {
		t.Errorf("write a request: %v", err)
	}
}

func (rec *sideBySideRecording) holdTokenUses(t *testing.T, rows []sidebyside.Change) {
	for _, row := range rows {
		if row.Op != "UPDATE" || row.Table != "agent_tokens" && row.Table != "agent_read_tokens" {
			continue
		}
		var before, after struct {
			ID   string  `json:"id"`
			Used *string `json:"last_used_at"`
		}
		if err := errors.Join(json.Unmarshal(row.Old, &before), json.Unmarshal(row.New, &after)); err != nil {
			t.Errorf("read a token's row: %v", err)
			continue
		}
		if after.Used == nil || before.Used != nil && *before.Used == *after.Used {
			continue
		}
		if _, err := rec.database.Exec(t.Context(), `update `+row.Table+` set last_used_at = now() + make_interval(secs => $2) where id = $1::uuid`,
			after.ID, apitest.PastTheRun.Seconds()); err != nil {
			t.Errorf("hold the last use of the token %s: %v", after.ID, err)
		}
	}
}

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
// (callerRun.answers): a write's request built afresh after a caller's write spent its target. A
// write the server refused with a 4xx spends no target when it wrote no row but those of
// sideBySideRefusalTables: the request's key and proof, which the next request does not repeat, and
// the queues of the relay and the search index, which a new target does not undo. The next caller
// then sends to the same target under a new Idempotency-Key. It answers what each caller was answered.
func (rec *sideBySideRecording) Callers(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, request callerfixture.CallerRequest, kinds []callerfixture.CapturedCaller) map[string]sidebyside.Answer {
	t.Helper()
	answers := map[string]sidebyside.Answer{}
	build := callerWorldBuilds(w, request(t, w, mount))
	var built callerfixture.CallerBuilt
	untouched := false
	for _, kind := range kinds {
		if kind.Only != nil && !slices.Contains(kind.Only, mount.Name()) {
			continue
		}
		if untouched {
			built.Send = callerSendRekeyed(built.Send)
		} else {
			rec.Setup(kind.Id)
			built = build(t)
		}
		selected, bound := w.ForCaller(t, mount, kind)
		sending := kind.Present(t, selected, callerReleaseProof(t, mount, kind, built.Send), built.Target)
		rec.sends(kind.Id)
		reply := selected.Send(t, bound, sending)
		untouched = !mount.Writes() || rec.leftItsTarget(reply)
		if mount.Socket {
			rec.answered = sidebyside.Answer{Status: reply.Status}
		}
		answers[kind.Id] = rec.answered
	}
	return answers
}

var sideBySideRefusalTables = []string{"dpop_proofs", "event_delivery_queue", "event_delivery_state", "request_keys", "search_items_queue"}

func (rec *sideBySideRecording) leftItsTarget(reply callerfixture.CallerReply) bool {
	if callerReplyLeavesItsTarget(reply) {
		return true
	}
	return reply.Status/100 == 4 && rec.ownSeen && !slices.ContainsFunc(rec.ownWrote, func(table string) bool {
		_, process := sidebyside.ProcessTables[table]
		return !process && !slices.Contains(sideBySideRefusalTables, table)
	})
}

func (rec *sideBySideRecording) sendSteps(t *testing.T, world *callerfixture.CallerWorld, steps map[string][]testserver.TourStep, note func(format string, args ...any)) []sidebyside.Unbuilt {
	t.Helper()
	var unbuilt []sidebyside.Unbuilt
	for _, route := range slices.Sorted(maps.Keys(steps)) {
		for _, step := range steps[route] {
			note("%s step %s", route, step.Name)
			answered, why := 0, ""
			sent := t.Run(rec.world.Name+": "+step.NameMethod(), func(t *testing.T) {
				rec.drive(t, route, step.Name, step.Method != http.MethodGet)
				callerWorldStopQueuedRuns(world, t)
				answered = rec.sendStep(t, world.Tour, step)
			})
			switch {
			case !sent:
				why = "its tour step failed: the recorder's log names the failure"
			case step.Status == 0 && answered/100 != 2:
				why = fmt.Sprintf("the write is refused with %d to the person whose run it is, so nothing it leaves names the run", answered)
			case step.Refused != nil:
				why = step.Refused(rec.answered.Body)
			}
			if why != "" {
				unbuilt = append(unbuilt, sidebyside.Unbuilt{World: rec.world.Name, Mount: route, Step: step.Name, Reason: why, Failed: !sent, Sent: sent})
			}
			rec.End(t)
		}
	}
	return unbuilt
}

// recordSessionsWork puts the sessions that the tour's steps address to work in a project of the tour.
// Where a world holds a private project, the server conceals from a sender each session that worked in
// no project the sender sees, and which requests a world was sent before its steps changes with the routes.
func recordSessionsWork(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "the work of the tour's sessions", `
		insert into session_projects (session_id, project_key) select session, $2 from unnest($1::text[]) session`,
		[]string{apitest.TourRecipient, apitest.InterruptTestSession, apitest.OtherInterruptTestSession}, tour.Project(t))
}

func (rec *sideBySideRecording) sendStep(t *testing.T, tour *testserver.RouteTour, step testserver.TourStep) int {
	t.Helper()
	route := tour.StepRoute(t, step)
	rec.Setup("")
	if !rec.sessionsWork {
		recordSessionsWork(t, tour)
		rec.sessionsWork = true
	}
	request := step.Setup(t, tour)
	rec.sends(tourCallerName(request.As))
	answered := tour.Send(t, route, request, "").Code
	if step.Status != 0 && answered != step.Status {
		t.Errorf("the step is answered %d, and it expects %d", answered, step.Status)
	}
	return answered
}

var sessionRoutes = []string{"POST /api/v2/issues/{key}/parent-approvals", "PUT /api/v2/issues/{key}/workflow/waits/{id}"}

// withinRuns adds, for each write, its route's first own step sent for an answer run
// (contracts.GoingRunHeader), and its first accepted one where the first is refused: only such a write
// names the run on what it changed. A run is its asker's alone, so the asker sends the write: alice,
// whose Status is 0, any answer, since a route can refuse a person; and on sessionRoutes the step's own
// session, which is answered as in the step.
func withinRuns(steps []testserver.TourStep) []testserver.TourStep {
	all, held, accepted := slices.Clone(steps), map[string]bool{}, map[string]bool{}
	for _, step := range steps {
		if step.Outside || step.Method == http.MethodGet || step.Hook() || step.SetupIsolated != nil ||
			held[step.Route()] && (accepted[step.Route()] || step.Status/100 != 2) {
			continue
		}
		held[step.Route()], accepted[step.Route()] = true, step.Status/100 == 2
		setup, own := step.Setup, slices.Contains(sessionRoutes, step.Route())
		step.Name = strings.TrimPrefix(step.Name+", within a run", ", ")
		if !own {
			step.Status = 0
		}
		step.Setup = func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			request := setup(t, tour)
			if !own {
				request.As = testserver.TourPerson("alice")
			}
			run := tour.GoingRequestOf(t, request.As)
			apitest.RunWindowAhead(t, tour.Database, run)
			header := http.Header{contracts.GoingRunHeader: {run}}
			maps.Copy(header, request.Header)
			request.Header = header
			return request
		}
		all = append(all, step)
	}
	return all
}

func tourCallerName(as testserver.TourCaller) string {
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

func sideBySideUnset(deps core.Deps) []string {
	var unset []string
	held := reflect.ValueOf(deps)
	for _, field := range reflect.VisibleFields(held.Type()) {
		switch {
		case !field.IsExported(), field.Anonymous, field.Type.Kind() == reflect.Func, field.Type == reflect.TypeFor[time.Duration](), field.Type == reflect.TypeFor[clock.Clock]():
		case held.FieldByIndex(field.Index).IsZero(), field.Name == "SpecForm" && len(core.SpecFormRootsForTest(&deps.SpecForm)) == 0:
			unset = append(unset, field.Name)
		}
	}
	return unset
}
