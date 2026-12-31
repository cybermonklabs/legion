//go:build testhooks

package app_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/requiredmembers"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var requiredMembersServer = flag.String("server-bin", "", "Dispatch binary whose served document and request behavior are exercised")
var requiredMembersShare = flag.String("share", "", "exercise the part <k>/<n> of the operations, for a run in n parts")
var requiredMembersHistoryKit = flag.String("mismatch-history-kit", "", "kit commit above which mismatch-file additions are refused")
var requiredMembersHistoryRoot = flag.String("mismatch-history-root", "", "checkout with the kit's actual git history")

type memberHTTP struct {
	binary     string
	document   []byte
	seed       string
	prepared   map[string]*callerfixture.Prepared
	samples    map[string]requiredmembers.Sample
	choosing   sync.Mutex
	chosen     map[string]*sync.Once
	configure  func(*testing.T) callerfixture.ProcessConfig
	servers    atomic.Int64
	requests   atomic.Int64
	processes  chan struct{}
	presenting sync.Mutex
	// unjudged holds the required members that no answer of a whole run judges.
	unjudged []string
	judging  sync.Mutex
}

// memberRequests sends the requests of the operation that t is the test of.
type memberRequests struct {
	*memberHTTP
	t *testing.T
}

func (fixture *memberHTTP) Document(context.Context) ([]byte, error) { return fixture.document, nil }

// neverSucceeds names each operation that takes no request of this test, with the reason.
var neverSucceeds = map[string]string{
	"GET /api/v2/request-keys/{key}/received":    "it answers 200 only while the same server still reads the body of another request",
	"POST /api/v2/agents/{session_id}/artifacts": "an upload in JSON is a document, and an agent's conversation holds files alone",
	"POST /api/v2/artifacts/{id}/restores":       "no document is restored yet, so its handler holds refusals alone",
}

func (fixture *memberHTTP) NeverSucceeds(operation requiredmembers.Operation) string {
	return neverSucceeds[operation.Name()]
}

func (fixture *memberHTTP) Unjudged(operation requiredmembers.Operation, members []string) {
	fixture.judging.Lock()
	defer fixture.judging.Unlock()
	for _, member := range members {
		fixture.unjudged = append(fixture.unjudged, operation.Name()+"\t"+member)
	}
}

// Prepare answers the operation's admitted request, sent as the first of its callers whom the handler answers 2xx,
// or else as the first whom it does not deny.
func (fixture memberRequests) Prepare(ctx context.Context, operation requiredmembers.Operation) (requiredmembers.Sample, error) {
	name := operation.Name()
	prepared := fixture.prepared[name]
	if prepared == nil {
		return requiredmembers.Sample{}, fmt.Errorf("no admitted fixture was prepared for %s", name)
	}
	var problem error
	fixture.chosen[name].Do(func() {
		if len(prepared.Callers) == 1 {
			return
		}
		var admitted *callerfixture.CapturedCaller
		for sample := range fixture.Callers(operation) {
			var status int
			problem = errors.Join(problem, fixture.Serve(ctx, func(send requiredmembers.Send) error {
				answer, err := send(requiredmembers.Request{Operation: operation, Sample: sample})
				status = answer.Status
				return err
			}))
			if status/100 == 2 {
				return
			}
			if admitted == nil && status != http.StatusForbidden && status != http.StatusNotFound && status < http.StatusInternalServerError {
				caller := prepared.Caller
				admitted = &caller
			}
		}
		prepared.Caller = prepared.Callers[0]
		if admitted != nil {
			prepared.Caller = *admitted
		}
		fixture.take(fixture.t, name)
	})
	return fixture.sampleOf(operation), problem
}

// sampleOf is the operation's admitted request as the chosen caller sends it. A request that needs no body still
// states the operation's content type, since the server asks it of every write.
func (fixture *memberHTTP) sampleOf(operation requiredmembers.Operation) requiredmembers.Sample {
	fixture.choosing.Lock()
	defer fixture.choosing.Unlock()
	sample := fixture.samples[operation.Name()]
	sample.Type = cmp.Or(sample.Type, operation.MediaType)
	return sample
}

// take reads the prepared request as its caller sends it.
func (fixture *memberHTTP) take(t *testing.T, name string) {
	t.Helper()
	prepared := fixture.prepared[name]
	fixture.presenting.Lock()
	target, contentType, body, header := prepared.Sample(t)
	fixture.presenting.Unlock()
	sample := requiredmembers.Sample{Target: target, Type: contentType, Body: body, Header: header, Members: map[string]any{}, Kinds: prepared.Kinds}
	if actor := prepared.Actor(); actor != nil {
		sample.Members["actor"] = actor
	}
	fixture.choosing.Lock()
	defer fixture.choosing.Unlock()
	fixture.samples[name] = sample
}

func (fixture *memberHTTP) processConfiguration(t *testing.T) callerfixture.ProcessConfig {
	t.Helper()
	config := fixture.configure(t)
	config.Control = callerfixture.NewProcessControl(t)
	return config
}

func (fixture memberRequests) Callers(operation requiredmembers.Operation) iter.Seq[requiredmembers.Sample] {
	return func(yield func(requiredmembers.Sample) bool) {
		name := operation.Name()
		prepared := fixture.prepared[name]
		for _, caller := range prepared.Callers {
			prepared.Caller = caller
			fixture.take(fixture.t, name)
			if !yield(fixture.sampleOf(operation)) {
				return
			}
		}
	}
}

func (fixture memberRequests) Serve(_ context.Context, use func(requiredmembers.Send) error) error {
	fixture.processes <- struct{}{}
	defer func() { <-fixture.processes }()
	var problem error
	passed := fixture.t.Run(fmt.Sprintf("server-%04d", fixture.servers.Add(1)), func(t *testing.T) {
		databaseURL := storetest.CopyOf(t, fixture.seed)
		server := callerfixture.StartProcess(t, fixture.binary, databaseURL, fixture.processConfiguration(t))
		t.Logf("boot=%s release=%s person-answers-implemented=%t receipt=%s", server.BootFinished.Sub(server.BootStarted), server.ReleaseBuild,
			server.PersonAnswersPass, server.PassReceipt.Format(time.RFC3339Nano))
		problem = use(func(request requiredmembers.Request) (requiredmembers.Answer, error) {
			return fixture.send(t, server, request)
		})
		server.Close(t)
	})
	if !passed {
		return errors.New("a request to a restored server failed")
	}
	return problem
}

func (fixture *memberHTTP) send(t *testing.T, server *callerfixture.ProcessServer, request requiredmembers.Request) (requiredmembers.Answer, error) {
	t.Helper()
	fixture.requests.Add(1)
	name := request.Operation.Name()
	prepared := fixture.prepared[name]
	answer := requiredmembers.Answer{BootStarted: server.BootStarted, BootFinished: server.BootFinished}
	fixture.presenting.Lock()
	sent := prepared.Request(t, request.Operation.Method, request.Sample.Target, request.Sample.Type, request.Sample.Body, request.Sample.Header)
	fixture.presenting.Unlock()
	preserveMemberHeaderDeletion(sent, request)
	answer.Status, answer.Header, answer.Body, answer.Started, answer.Finished = server.Do(t, sent)
	answer.Reached = callerfixture.ProcessReached(answer.Status, answer.Body)
	var err error
	answer.QuestionMapState, err = server.QuestionMapState(t.Context(), answer.Header)
	if err != nil {
		t.Fatalf("%s (%s), caller %s: authenticate the question-map state: %v", name, request.Operation.MediaType, prepared.Caller.Id, err)
	}
	if !answer.Reached {
		return answer, fmt.Errorf("%s, caller %s: pre-handler refusal %d %s", name, prepared.Caller.Id, answer.Status, answer.Body)
	}
	if answer.Status >= http.StatusBadRequest {
		t.Logf("%s, caller %s: refused %d %.400s", name, prepared.Caller.Id, answer.Status, answer.Body)
	}
	if answer.Status >= http.StatusInternalServerError {
		answer.Fault = fmt.Sprintf("%d %s", answer.Status, answer.Body)
	}
	t.Logf("%s: status=%d caller=%s request=%s", name, answer.Status, prepared.Caller.Id, answer.Finished.Sub(answer.Started))
	return answer, nil
}

func preserveMemberHeaderDeletion(sent *http.Request, sample requiredmembers.Request) {
	for _, parameter := range sample.Operation.Parameters {
		if parameter.Required && parameter.In == "header" && strings.EqualFold(parameter.Name, contracts.IdempotencyKeyHeader) &&
			sample.Sample.Header.Get(parameter.Name) == "" {
			sent.Header.Del(parameter.Name)
		}
	}
}

func compareMemberAnswers(_ context.Context, operation requiredmembers.Operation, baseline, changed requiredmembers.Answer) (string, error) {
	comparison := sidebyside.NewComparisonContext()
	comparison.SetBootWindow(sidebyside.ComparisonBase, sidebyside.ComparisonWindow{Started: baseline.BootStarted, Finished: baseline.BootFinished})
	comparison.SetBootWindow(sidebyside.ComparisonHead, sidebyside.ComparisonWindow{Started: changed.BootStarted, Finished: changed.BootFinished})
	convert := func(answer requiredmembers.Answer) sidebyside.ComparisonAnswer {
		return sidebyside.ComparisonAnswer{Status: answer.Status, Header: answer.Header, Body: answer.Body,
			Started: answer.Started, Finished: answer.Finished, QuestionMapState: json.RawMessage(answer.QuestionMapState)}
	}
	differences, err := comparison.Answers(operation.Method+" "+operation.Path, convert(baseline), convert(changed))
	if err != nil {
		return "", err
	}
	var rows []string
	for _, difference := range differences {
		rows = append(rows, fmt.Sprintf("%s: %s != %s", difference.Where, difference.Base, difference.Head))
	}
	return strings.Join(rows, "\n"), nil
}

func TestTheServerEnforcesTheDocumentsRequiredMembers(t *testing.T) {
	if (*requiredMembersHistoryKit == "") != (*requiredMembersHistoryRoot == "") {
		t.Fatal("mismatch history requires both -mismatch-history-kit and -mismatch-history-root")
	}
	if *requiredMembersHistoryKit != "" {
		if err := requiredmembers.History(t.Context(), *requiredMembersHistoryRoot, *requiredMembersHistoryKit); err != nil {
			t.Fatal(err)
		}
	}
	if *updateFixtures && (*requiredMembersShare != "" || testing.Short()) {
		t.Fatal("-update writes the mismatches of every operation, so it takes no -share and no -test.short")
	}
	var allowed []string
	if !*updateFixtures {
		data, err := os.ReadFile("testdata/required-members-mismatches.txt")
		if err != nil {
			t.Fatalf("read the actual base capture: %v", err)
		}
		if allowed, err = requiredmembers.Allowed(data); err != nil {
			t.Fatal(err)
		}
	}
	binary := *requiredMembersServer
	if *updateFixtures && binary == "" {
		t.Fatal("-update requires -server-bin naming the actual base program")
	}
	if binary == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: "../../../cmd/dispatch", Flags: []string{"-tags", "testhooks"}})
	}
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	world := callerfixture.NewCallerMembers(t, callerfixture.CallerServer{Hooks: true}, service, iap, callerfixture.WithAdministrator(apitest.AccessAdmin))
	fixture := &memberHTTP{
		binary: binary, processes: make(chan struct{}, processesAtOnce), prepared: map[string]*callerfixture.Prepared{}, samples: map[string]requiredmembers.Sample{}, chosen: map[string]*sync.Once{},
		configure: world.ProcessConfigurations(t),
	}
	started := time.Now()
	world.Settle(t)
	clients := storetest.RequireClients(t, world.Database)
	if !t.Run("document", func(t *testing.T) {
		server := callerfixture.StartProcess(t, binary, storetest.Open(t).Pool.Config().ConnString(), fixture.processConfiguration(t))
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v2/openapi", nil)
		if err != nil {
			t.Fatal(err)
		}
		status, _, body, _, _ := server.Do(t, request)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v2/openapi: %d %s", status, body)
		}
		fixture.document = body
		server.Close(t)
	}) {
		return
	}
	operations, err := requiredmembers.Read(fixture.document)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatal("the actual server's document holds no request-body or required-parameter operation")
	}
	if *requiredMembersShare != "" && testing.Short() {
		operations = shortShareOf(t, operations)
	}
	mounts := callerfixture.CallerMounts(t)
	requests := callerfixture.CallerRequests(t, mounts)
	byName := map[string]callerfixture.CallerMount{}
	for _, mount := range mounts {
		byName[mount.Name()] = mount
	}
	t.Logf("served document census before fixture preparation: operation/media pairs=%d", len(operations))
	var uncovered []string
	formsCount, missingCount, unknownCount, serversOf := 0, 0, 0, map[string]int{}
	for _, operation := range operations {
		mounted, name := operation.Method+" "+operation.Path, operation.Name()
		mount, held := byName[mounted]
		if !held || requests[mounted] == nil {
			uncovered = append(uncovered, name+": no caller fixture")
			continue
		}
		prepared, err := world.Prepare(t, mount, operation.MediaType, requests[mounted])
		if err != nil {
			uncovered = append(uncovered, name+": "+err.Error())
			continue
		}
		fixture.prepared[name], fixture.chosen[name] = prepared, new(sync.Once)
		fixture.take(t, name)
		forms, err := operation.Forms(fixture.samples[name])
		if err != nil {
			uncovered = append(uncovered, name+": "+err.Error())
			continue
		}
		formsCount += len(forms)
		serversOf[operation.ID] += 1 + len(forms)
		for _, form := range forms {
			for _, mutation := range form.Mutations {
				if mutation.Kind == requiredmembers.Missing {
					missingCount++
				} else {
					unknownCount++
					serversOf[operation.ID]++
				}
			}
		}
	}
	t.Logf("required-members census: operation/media pairs=%d prepared requests=%d forms=%d required-deletions=%d unknown-members=%d uncovered=%d", len(operations), len(fixture.prepared), formsCount, missingCount, unknownCount, len(uncovered))
	for _, reason := range uncovered {
		t.Error(reason)
	}
	if len(uncovered) > 0 {
		return
	}
	world.Settle(t)
	fixture.configure = world.ProcessConfigurations(t)
	fixture.seed = clients.Restore(t, clients.Dump(t, world.Database))
	var mismatches []requiredmembers.Mismatch
	var identifiers []string
	exercised := operations
	if testing.Short() {
		if exercised, err = requiredmembers.ProveTogether(t.Context(), operations, memberRequests{fixture, t}, allowed); err != nil {
			t.Fatal(err)
		}
		t.Logf("required-members: one server proved %d of %d operation/media pairs in %s", len(operations)-len(exercised), len(operations), time.Since(started))
	}
	grouped := map[string][]requiredmembers.Operation{}
	for _, operation := range exercised {
		if grouped[operation.ID] == nil {
			identifiers = append(identifiers, operation.ID)
		}
		grouped[operation.ID] = append(grouped[operation.ID], operation)
	}
	slices.Sort(identifiers)
	exercise := func(t *testing.T, operations []requiredmembers.Operation) ([]requiredmembers.Mismatch, error) {
		compare := func(ctx context.Context, operation requiredmembers.Operation, baseline, changed requiredmembers.Answer) (string, error) {
			difference, err := compareMemberAnswers(ctx, operation, baseline, changed)
			if difference != "" {
				t.Logf("%s: an unknown member changes the answer: %s", operation.Name(), difference)
			}
			return difference, err
		}
		return requiredmembers.ExerciseOperations(t.Context(), operations, memberRequests{fixture, t}, compare)
	}
	if testing.Short() {
		exercise = func(t *testing.T, operations []requiredmembers.Operation) ([]requiredmembers.Mismatch, error) {
			return requiredmembers.ExerciseDeletions(t.Context(), operations, memberRequests{fixture, t}, allowed)
		}
	} else if *requiredMembersShare != "" {
		if identifiers, err = shareOf(*requiredMembersShare, identifiers, serversOf); err != nil {
			t.Fatal(err)
		}
	}
	var running sync.WaitGroup
	var collecting sync.Mutex
	for _, id := range identifiers {
		running.Go(func() {
			t.Run(id, func(t *testing.T) {
				observed, err := exercise(t, grouped[id])
				collecting.Lock()
				mismatches = append(mismatches, observed...)
				collecting.Unlock()
				for _, mismatch := range observed {
					t.Log(mismatch.String())
				}
				if err != nil {
					t.Error(err)
				}
			})
		})
	}
	running.Wait()
	t.Logf("required-members: %d operation/media pairs, %d forms, %d required deletions, %d unknown members, %d restored servers, %d HTTP requests, elapsed=%s",
		len(operations), formsCount, missingCount, unknownCount, fixture.servers.Load(), fixture.requests.Load(), time.Since(started))
	slices.Sort(fixture.unjudged)
	t.Logf("required-members: %d required members that no answer judges:\n%s", len(fixture.unjudged), strings.Join(fixture.unjudged, "\n"))
	if t.Failed() {
		return
	}
	if *updateFixtures {
		directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if directory == "" {
			t.Fatal("-update needs TEST_UNDECLARED_OUTPUTS_DIR; the source mismatch file is never rewritten")
		}
		path := filepath.Join(directory, "required-members-mismatches.txt")
		if err := os.WriteFile(path, requiredmembers.Capture(mismatches), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote the observed base mismatches to %s", path)
	} else {
		for _, mismatch := range requiredmembers.Unlisted(mismatches, allowed) {
			t.Error(mismatch.String())
		}
	}
	if *requiredMembersShare == "" || strings.HasPrefix(*requiredMembersShare, "1/") {
		t.Run("scratch", exerciseScratchRequiredMembers)
	}
}

// shortShareOf is the share of the operations that a short run exercises. It is taken before their fixtures are
// prepared, and each operation has about one server in such a run.
func shortShareOf(t *testing.T, operations []requiredmembers.Operation) []requiredmembers.Operation {
	t.Helper()
	servers := map[string]int{}
	for _, operation := range operations {
		servers[operation.ID]++
	}
	held, err := shareOf(*requiredMembersShare, slices.Sorted(maps.Keys(servers)), servers)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(slices.Clone(operations), func(operation requiredmembers.Operation) bool { return !slices.Contains(held, operation.ID) })
}

// shareOf is part k of n of the operations, for a share written k/n, with about as many servers in each part.
func shareOf(share string, operations []string, servers map[string]int) ([]string, error) {
	var part, parts int
	if _, err := fmt.Sscanf(share, "%d/%d", &part, &parts); err != nil || part < 1 || part > parts {
		return nil, fmt.Errorf("-share is %q, want <k>/<n> with k from 1 to n", share)
	}
	largest := slices.Clone(operations)
	slices.SortStableFunc(largest, func(a, b string) int { return servers[b] - servers[a] })
	loads := make([]int, parts)
	var held []string
	for _, operation := range largest {
		least := slices.Index(loads, slices.Min(loads))
		loads[least] += servers[operation]
		if least == part-1 {
			held = append(held, operation)
		}
	}
	slices.Sort(held)
	return held, nil
}

func TestEachOperationIsInOneShare(t *testing.T) {
	t.Parallel()
	operations, servers := []string{"a", "b", "c", "d", "e", "f", "g"}, map[string]int{"a": 9, "b": 1, "c": 1, "d": 4, "e": 4, "f": 1, "g": 1}
	var held []string
	for _, share := range []string{"1/3", "2/3", "3/3"} {
		part, err := shareOf(share, operations, servers)
		if err != nil {
			t.Fatal(err)
		}
		if len(part) == 0 {
			t.Errorf("the share %s holds no operation", share)
		}
		held = append(held, part...)
	}
	if slices.Sort(held); !slices.Equal(held, operations) {
		t.Errorf("the shares hold %v, want each of %v once", held, operations)
	}
	for _, share := range []string{"0/3", "4/3", "3", "a/b"} {
		if part, err := shareOf(share, operations, servers); err == nil {
			t.Errorf("the share %q is taken as %v, want it refused", share, part)
		}
	}
}

func TestTheCombinedWindowNamesCommitsTheConflictWorkerReads(t *testing.T) {
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	world := callerfixture.NewCallerMembers(t, callerfixture.CallerServer{Hooks: true}, service, iap, callerfixture.WithAdministrator(apitest.AccessAdmin))
	var base string
	if err := world.Database.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`, apitest.DriveWindowRepo).Scan(&base); err != nil {
		t.Fatalf("read the seeded merge-window base: %v", err)
	}
	var rawEntries []byte
	if err := world.Database.Pool.QueryRow(t.Context(), `select entries from merge_window_queues where repo = $1`, apitest.DriveWindowRepo).Scan(&rawEntries); err != nil {
		t.Fatalf("read the seeded merge-window queue: %v", err)
	}
	var entries []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
		Group  string `json:"group"`
	}
	if err := json.Unmarshal(rawEntries, &entries); err != nil {
		t.Fatalf("decode the seeded merge-window queue: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("seeded merge-window queue has %d entries, want 3", len(entries))
	}
	const name = "GET /api/v2/repositories/{owner}/{repo}/forward-merge"
	mounts := callerfixture.CallerMounts(t)
	requests := callerfixture.CallerRequests(t, mounts)
	var mount callerfixture.CallerMount
	found := false
	for _, candidate := range mounts {
		if candidate.Name() == name {
			mount, found = candidate, true
			break
		}
	}
	if !found || requests[name] == nil {
		t.Fatalf("missing caller fixture for %s", name)
	}
	prepared, err := world.Prepare(t, mount, "", requests[name])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	selected, _ := prepared.World.ForCaller(t, mount, prepared.Caller)
	ask := func(label, target string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		selected.Handler.ServeHTTP(recorder, prepared.Request(t, http.MethodGet, target, "", nil, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s (%s): status %d, body %s", label, target, recorder.Code, recorder.Body.String())
		}
		var got struct {
			Read             bool     `json:"read"`
			Base             string   `json:"base"`
			ForwardMergeOnly bool     `json:"forward_merge_only"`
			BaseMergesOnly   bool     `json:"base_merges_only"`
			ConflictMerges   []string `json:"conflict_merges"`
			Reason           string   `json:"reason"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: decode forward-merge response: %v (%s)", label, err, recorder.Body.String())
		}
		if !got.Read {
			t.Fatalf("%s: read=false reason=%q body=%s", label, got.Reason, recorder.Body.String())
		}
		if got.Base != base {
			t.Fatalf("%s: base=%q, want seeded window base %q", label, got.Base, base)
		}
		if !got.ForwardMergeOnly || !got.BaseMergesOnly {
			t.Fatalf("%s: forward_merge_only=%t base_merges_only=%t, want both true (%s)", label, got.ForwardMergeOnly, got.BaseMergesOnly, recorder.Body.String())
		}
		if got.ConflictMerges == nil || len(got.ConflictMerges) != 0 {
			t.Fatalf("%s: conflict_merges=%#v, want empty non-nil slice", label, got.ConflictMerges)
		}
	}
	ask("prepared forward-merge uncached", prepared.Built.Send.Target)
	ask("prepared forward-merge cached", prepared.Built.Send.Target)
	for _, entry := range entries {
		to := entry.Group
		if to == "" {
			to = entry.Head
		}
		query := url.Values{"base": {"main"}, "from": {entry.Head}, "to": {to}}
		target := "/api/v2/repositories/" + apitest.DriveWindowRepo + "/forward-merge?" + query.Encode()
		ask(fmt.Sprintf("window entry %d", entry.Number), target)
	}
}
