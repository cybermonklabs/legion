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
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/generate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
// sends (callerServer.sends) as each kind of caller (capturedCallers), as the capture sends them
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
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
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

func recordSideBySideWorld(t *testing.T, dir string, building sideBySideWorld, selection sidebyside.Selection, sent []callerMount, steps map[string][]testserver.TourStep,
	requests map[string]callerRequest, record *sidebyside.Record) {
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
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	var world *callerWorld
	if building.reads {
		world = newCallerReads(t, building.server, service, iap, logs)
	} else {
		world = newCallerWrites(t, building.server, service, iap, logs)
	}
	rec := world.recordSideBySide(t, building, dir, written)
	record.World = &rec.world
	name := building.String()
	for _, mount := range sent {
		note("%s", mount.Name())
		if !t.Run(name+": "+mount.Name(), func(t *testing.T) {
			rec.drive(t, mount.Name(), "", mount.Writes())
			answers := rec.Callers(t, world, mount, requests[mount.Name()])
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
		rec.recordRefusals(t, world.tour, steps, record.Unbuilt, note)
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
	hooked := !building.reads && building.server.hooks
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
		case step.Unowned && !building.server.public:
			why = "no project holds the step's session, so only a world whose projects are public serves it"
		default:
			steps[step.Route()] = append(steps[step.Route()], step)
			continue
		}
		unsent = append(unsent, sidebyside.Unbuilt{World: building.String(), Mount: step.Route(), Step: step.Name, Reason: why})
	}
	return steps, unsent
}

func sideBySideSends(selection sidebyside.Selection, server callerServer, reads bool, mounts []callerMount) ([]callerMount, map[string]string) {
	var sent []callerMount
	unsent := map[string]string{}
	for _, mount := range mounts {
		if !slices.Contains(selection.Mounts, mount.Name()) || !server.sends(mount) || (mount.method == http.MethodGet) != reads {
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
	answered sidebyside.Answer
	opened   *sidebyside.Request
	unmade   []sidebyside.UnmadeFor

	sessionsWork bool
}

func (w *callerWorld) recordSideBySide(t *testing.T, building sideBySideWorld, dir string, written io.Writer) *sideBySideRecording {
	t.Helper()
	name, server := building.String(), building.server
	for _, scopes := range [][]string{nil, {model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}} {
		w.personalToken(t, scopes...)
	}
	w.endedTokens(t)
	sideBySideSettle(t, w.served, w.database)
	apitest.SeedExec(t, w.database, "the personal tokens' last uses cleared", `update agent_tokens set last_used_at = null`)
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
			Name: name, Writes: !building.reads, Hooks: server.hooks, IssueCreateScope: server.issueCreateScope, Public: server.public,
			Database: w.database.Pool.Config().ConnConfig.Database, Fakes: fakes, AppKey: w.appKey, Origin: apitest.TestServerURL, Armed: w.armed,
			Rooms: openSideBySideRooms(t, w.served), GitHubTokenKey: sideBySideTokenKey(),
			Unset: sideBySideUnset((*api.ServerDepsForTest(w.served))),
		},
		lines: json.NewEncoder(written),
		tags:  captureSideBySideQuestionMaps(w.served),
	}
	rec.settle = func(t *testing.T) { sideBySideSettle(t, w.served, w.database) }
	writeSideBySide(t, filepath.Join(dir, sidebyside.WorldFile), rec.world)
	cloned := filepath.Join(dir, sidebyside.ClonedFile)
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
	if !building.reads {
		for _, kind := range []capturedCaller{{id: generate.SignInCookie}, {id: generate.SignInIAP}} {
			w.forCaller(t, callerMount{method: http.MethodPut, pattern: "/api/v2/going-runs/{id}/plan-review"}, kind)
		}
	}
	w.note, w.handler, w.aroundSocket = rec.noteState, rec.Handler(w.handler, ""), rec.socket
	if w.tour != nil {
		w.tour.Note, w.tour.Secrets.Note, w.tour.Handler = rec.noteState, rec.noteState, w.handler
	}
	if w.drive != nil {
		w.drive.Rig.Handler = w.handler
	}
	for name, signIn := range w.signIns {
		rec.tags.Watch(signIn.served)
		signIn.handler = rec.Handler(signIn.handler, name)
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
func (rec *sideBySideRecording) sends(caller string) { rec.caller, rec.own = caller, true }

// end records what the drive's Setup wrote through the store after its last request.
func (rec *sideBySideRecording) End(t *testing.T) {
	rec.replayOutside(t)
	rec.t = nil
}

func (rec *sideBySideRecording) replayOutside(t *testing.T) {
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
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		if !upgrade {
			rec.replayOutside(t)
		}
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
		} else if rec.pad != nil {
			request.Body, request.Pad = rec.short, rec.pad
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

// socket records the request with which open opens a socket. The socket's handler runs on the
// listener's goroutine, which may not fail the test, so the rows around it are read here: open
// returns once the handler has.
func (rec *sideBySideRecording) socket(t *testing.T, open func()) {
	if rec.t == nil {
		open()
		return
	}
	rec.replayOutside(t)
	open()
	rec.served(t, *rec.opened)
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
// (callerRun.answers): a write's request built afresh after a caller's write spent its target. It
// answers what each caller was answered.
func (rec *sideBySideRecording) Callers(t *testing.T, w *callerWorld, mount callerMount, request callerRequest) map[string]sidebyside.Answer {
	t.Helper()
	answers := map[string]sidebyside.Answer{}
	build := w.builds(request(t, w, mount))
	var built callerBuilt
	untouched := false
	for _, kind := range capturedCallers {
		if kind.only != nil && !slices.Contains(kind.only, mount.Name()) {
			continue
		}
		if untouched {
			built.send = built.send.rekeyed()
		} else {
			rec.Setup(kind.id)
			built = build(t)
		}
		selected, bound := w.forCaller(t, mount, kind)
		sending := kind.present(t, selected, callerReleaseProof(t, mount, kind, built.send), built.target)
		rec.sends(kind.id)
		reply := selected.Send(t, bound, sending)
		untouched = !mount.Writes() || reply.leavesItsTarget()
		if mount.socket {
			rec.answered = sidebyside.Answer{Status: reply.status}
		}
		answers[kind.id] = rec.answered
	}
	return answers
}

func (rec *sideBySideRecording) sendSteps(t *testing.T, world *callerWorld, steps map[string][]testserver.TourStep, note func(format string, args ...any)) []sidebyside.Unbuilt {
	t.Helper()
	var unbuilt []sidebyside.Unbuilt
	for _, route := range slices.Sorted(maps.Keys(steps)) {
		for _, step := range steps[route] {
			note("%s step %s", route, step.Name)
			answered, why := 0, ""
			sent := t.Run(rec.world.Name+": "+step.NameMethod(), func(t *testing.T) {
				rec.drive(t, route, step.Name, step.Method != http.MethodGet)
				world.stopQueuedRuns(t)
				answered = rec.sendStep(t, world.tour, step)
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
		[]string{apitest.TourRecipient, apitest.InterruptTestSession}, tour.Project(t))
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
	served := httptest.NewServer(rec.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := database.Pool.Exec(r.Context(), `insert into side_by_side_marks values (1, 'the request')`); err != nil {
			t.Errorf("the request's write: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
	}), ""))
	testcleanup.Add(t, served.Close)
	t.Run("a step", func(t *testing.T) {
		rec.drive(t, "POST /marks", "a step", true)
		rec.Setup("")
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
	rec.End(t)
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

func recordStep(t *testing.T, schema string, serve func(database *store.Store) http.HandlerFunc,
	drive func(t *testing.T, rec *sideBySideRecording, send func(method, target string, body io.Reader))) []sidebyside.Request {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	if _, err := sidebyside.InstallChangeLog(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	rec := &sideBySideRecording{world: sidebyside.World{Name: "writes"}, lines: json.NewEncoder(&written), database: apitest.ConnectOwn(t, database),
		settle: func(*testing.T) {}}
	if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	handler := rec.Handler(serve(database), "")
	t.Run("a step", func(t *testing.T) {
		rec.drive(t, "POST /marks", "a step", false)
		drive(t, rec, func(method, target string, body io.Reader) {
			t.Helper()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, target, body))
			if response.Code >= http.StatusBadRequest {
				t.Errorf("%s %s: status=%d body=%s", method, target, response.Code, response.Body)
			}
		})
	})
	rec.End(t)
	var lines []sidebyside.Request
	for decoder := json.NewDecoder(&written); decoder.More(); {
		var line sidebyside.Request
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode a recorded line: %v", err)
		}
		lines = append(lines, line)
	}
	return lines
}

// A route that takes no body refuses a request that carries one, even an empty one, so the recorder
// hands its handler the request as it came: with no body where it had none.
func TestTheRecorderHandsItsHandlerARequestWithNoBodyAsItCame(t *testing.T) {
	t.Parallel()
	recordStep(t, "", func(*store.Store) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			going.RequireAbsentReversalBodyForTest(w, r)
		}
	}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
		send(http.MethodPut, "/reversal", nil)
	})
}

// A server writes a row as it opens a socket, such as the first use of the session that asks for it.
// Each side writes that row itself, so a Setup that held it would write it a second time.
func TestTheRecorderKeepsWhatASocketWroteOutOfTheNextSetup(t *testing.T) {
	t.Parallel()
	var marks func(mark int)
	lines := recordStep(t, `create table side_by_side_marks (id int primary key)`, func(database *store.Store) http.HandlerFunc {
		marks = func(mark int) {
			if _, err := database.Pool.Exec(t.Context(), `insert into side_by_side_marks values ($1)`, mark); err != nil {
				t.Errorf("write the mark %d: %v", mark, err)
			}
		}
		return func(http.ResponseWriter, *http.Request) {}
	}, func(t *testing.T, rec *sideBySideRecording, send func(string, string, io.Reader)) {
		marks(1)
		rec.socket(t, func() {
			opening := httptest.NewRequest(http.MethodGet, "/ws/marks", nil)
			opening.Header.Set("Upgrade", "websocket")
			rec.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { marks(2) }), "").ServeHTTP(httptest.NewRecorder(), opening)
		})
		marks(3)
		send(http.MethodGet, "/marks", nil)
	})
	var got []string
	for _, line := range lines {
		said := line.Target
		if line.Writes {
			said += " writes"
		}
		for _, row := range line.Replay {
			said += "replay " + string(row.New)
		}
		got = append(got, said)
	}
	if want := []string{`replay {"id":1}`, "/ws/marks writes", `replay {"id":3}`, "/marks"}; !slices.Equal(got, want) {
		t.Fatalf("the recorder wrote %q, want %q", got, want)
	}
}

// A read can write once it has answered, as a search stores its record. The recorder saw the row, so
// it marks the read as one that writes, and the run settles each side after it.
func TestTheRecorderMarksAReadThatWroteARow(t *testing.T) {
	t.Parallel()
	lines := recordStep(t, `create table side_by_side_marks (id int primary key)`, func(database *store.Store) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/search" {
				return
			}
			if _, err := database.Pool.Exec(r.Context(), `insert into side_by_side_marks values (1)`); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}
	}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
		send(http.MethodGet, "/search", nil)
		send(http.MethodGet, "/health", nil)
	})
	if len(lines) != 2 || !lines[0].Writes || lines[1].Writes {
		t.Fatalf("the recorder wrote %+v, want the search marked as a write and the health read not", lines)
	}
}

// A drive writes a row through the store, gives the fake secrets broker an answer, reads the id of a
// row a request wrote, and sets the answer back in its cleanup: the recorder writes the row, then the
// answer, then the request with the row whose id it names, then the answer set back.
func TestTheRecorderWritesWhatASetupSetAndReadInItsPlace(t *testing.T) {
	t.Parallel()
	secrets := apitest.NewTourSecretsBroker(t)
	var made string
	lines := recordStep(t, `create table side_by_side_marks (id uuid primary key default gen_random_uuid(), mark text not null)`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					return
				}
				if err := database.Pool.QueryRow(r.Context(), `insert into side_by_side_marks (mark) values ('the request') returning id::text`).Scan(&made); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(t *testing.T, rec *sideBySideRecording, send func(string, string, io.Reader)) {
			secrets.Note = rec.noteState
			send(http.MethodPost, "/marks", strings.NewReader(`{}`))
			if _, err := rec.database.Exec(t.Context(), `insert into side_by_side_marks (mark) values ('the store')`); err != nil {
				t.Fatal(err)
			}
			secrets.Answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []string{}})
			send(http.MethodGet, "/marks/"+made, nil)
			testcleanup.Add(t, func() { secrets.Answer(http.MethodGet, "/v1/pending", http.StatusNotFound, nil) })
		})
	if len(lines) != 5 || len(lines[1].Replay) != 1 || lines[2].State == nil || lines[2].State.Secret == nil || !lines[3].Sent() || lines[4].State == nil {
		t.Fatalf("the recorder wrote %+v, want a request, a replay, a state, a request, and the state the step's cleanup set back", lines)
	}
	if set := *lines[2].State.Secret; set.Path != "/v1/pending" || set.Status != http.StatusOK || set.Body != `{"pending":[]}` {
		t.Errorf("the state sets %+v, want the broker's answer to GET /v1/pending", set)
	}
	if names := lines[3].Names; len(names) != 1 || names[0].Value != made || names[0].Table != "side_by_side_marks" || !strings.Contains(string(names[0].Row), "the request") {
		t.Errorf("the read names %+v, want the row %s the first request wrote", names, made)
	}
}

// A server writes a personal token's use at most once a minute, so on two sides it falls to two
// requests. Once a request wrote it, the recorder puts it past the run, for the run to replay.
func TestTheRecorderHoldsATokensUseOnceARequestWroteIt(t *testing.T) {
	t.Parallel()
	lines := recordStep(t, `insert into agent_tokens (owner, name, token_hash, prefix, scopes) values ('alice', 'probe', '\x01', 'probeprb', '{}')`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if _, err := database.Pool.Exec(r.Context(), `update agent_tokens `+core.AgentTokenUseForTest, []byte{1}); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
			send(http.MethodGet, "/first", nil)
			send(http.MethodGet, "/second", nil)
		})
	if len(lines) != 3 || !lines[0].Writes || len(lines[1].Replay) != 1 || lines[2].Writes {
		t.Fatalf("the recorder wrote %+v, want the first use, its hold as a replay, and a second request that writes nothing", lines)
	}
	var held struct {
		Used time.Time `json:"last_used_at"`
	}
	if err := json.Unmarshal(lines[1].Replay[0].New, &held); err != nil || time.Until(held.Used) < apitest.PastTheRun/2 {
		t.Errorf("the replay holds the last use at %v (%v), want it past the run", held.Used, err)
	}
	if !slices.ContainsFunc(lines[1].Clock, func(deadline sidebyside.ClockTime) bool {
		at, err := time.Parse(deadline.Layout, deadline.Text)
		return err == nil && at.Equal(held.Used)
	}) {
		t.Errorf("the replay marks the deadlines %+v, want the held use %v among them", lines[1].Clock, held.Used)
	}
}

// The recorder puts its search_items in the order they were written before a search, as the run does
// on each side, so a recorded search names the items a side's own does.
func TestTheRecorderSearchesItsItemsInTheOrderTheyWereWritten(t *testing.T) {
	t.Parallel()
	var first string
	recordStep(t, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search)
		select 'issue', 'A-' || n, '2026-12-27T10:00:00Z'::timestamptz + n * interval '1 second', 'issue', 'A-' || n, 'A toured issue', 'A toured issue', ''
		from generate_series(9, 1, -1) n`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if err := database.Pool.QueryRow(r.Context(), `select id from search_items order by ctid limit 1`).Scan(&first); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
			send(http.MethodGet, "/api/v2/search-results?q=toured+issue", nil)
		})
	if first != "A-1" {
		t.Errorf("the first item in the table is %s once the recorder searched, want A-1, the first written", first)
	}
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

// A world's server answers alike on both sides for a part that it is built without, whatever a head
// did to that part, so the recording names each.
func TestTheRecordingNamesThePartsItsServerIsBuiltWithout(t *testing.T) {
	t.Parallel()
	_, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{"alice"}})
	bare := sideBySideUnset(deps)
	for _, part := range []string{"SpecForm", "Answerer", "Files"} {
		if !slices.Contains(bare, part) {
			t.Errorf("a server without %s names %q as unset", part, bare)
		}
	}
	for _, held := range []string{"Admins", "Docs", "Store", "Clock", "SearchHedgeAfter"} {
		if slices.Contains(bare, held) {
			t.Errorf("a server names %s among what it has unset, %q", held, bare)
		}
	}
	deps.SpecForm = *testserver.SpecFormOn(t, "ACME-1", apitest.TestOrigins, deps.Docs)
	if formed := sideBySideUnset(deps); slices.Contains(formed, "SpecForm") {
		t.Errorf("a server with a spec's root names SpecForm among what it has unset, %q", formed)
	}
}

// A relation that names the run a write was made for is stored only by a write sent within a run,
// which no step of the tour is.
func TestTheRecorderSendsAWriteWithinARunToo(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := withinRuns(testserver.WrittenSteps())
	for _, sent := range []struct {
		step   string
		status int
	}{
		{"POST /api/v2/issues/{key}/comments: within a run", http.StatusCreated},
		{"POST /api/v2/issues/{key}/parent-approvals: within a run", http.StatusCreated},
		{"PUT /api/v2/issues/{key}/workflow/waits/{id}: within a run", http.StatusOK},
	} {
		at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == sent.step })
		if at < 0 {
			t.Errorf("no step is %q", sent.step)
			continue
		}
		request := steps[at].Setup(t, tour)
		response := tour.Send(t, tour.StepRoute(t, steps[at]), request, "")
		if response.Code != sent.status {
			t.Errorf("%s: %d %s, want %d", sent.step, response.Code, response.Body.String(), sent.status)
			continue
		}
		var marks int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
			graphstore.TupleChangedByRun, graphstore.KindInteraction, request.Header.Get(contracts.GoingRunHeader)).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d relations name its run", sent.step, marks)
		if strings.HasPrefix(sent.step, "POST /api/v2/issues/{key}/comments") && marks != 1 {
			t.Errorf("%s: %d relations name its run, want 1", sent.step, marks)
		}
	}
}
