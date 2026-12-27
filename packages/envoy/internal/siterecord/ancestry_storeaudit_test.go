//go:build storeaudit

package siterecord

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func bindRecorderTest(t *testing.T) {
	t.Helper()
	sourceMaps.Lock()
	binding, invalid := sourceMaps.binding, sourceMaps.invalid
	sourceMaps.binding, sourceMaps.invalid = Binding{}, false
	sourceMaps.Unlock()
	root, prelink := Root, Prelink
	Root, Prelink = "recorder-fixture", "recorder-prelink"
	t.Cleanup(func() {
		Root, Prelink = root, prelink
		sourceMaps.Lock()
		sourceMaps.binding, sourceMaps.invalid = binding, invalid
		sourceMaps.Unlock()
	})
	if !RegisterSourceMap(Binding{}) {
		t.Fatal("the linked fixture identity was refused")
	}
}

func latestEvidence(t *testing.T, path string) (map[uint64]*Evidence, map[uint64]string) {
	t.Helper()
	proofs := map[uint64]*Evidence{}
	ends := map[uint64]string{}
	for _, event := range recorderLines(t, path) {
		switch event.Event {
		case "candidate", "evidence":
			proofs[event.ID] = event.Evidence
		case "confirmed", "dropped":
			ends[event.ID] = event.Event
		default:
			t.Fatalf("unexpected event %q", event.Event)
		}
	}
	return proofs, ends
}

func nativeTestRequest(t *testing.T, ctx context.Context, conn *nats.Conn, subject string) {
	t.Helper()
	defer NativePublication(conn, subject, "RequestWithContext")()
	if _, err := conn.RequestWithContext(ctx, subject, nil); err != nil {
		t.Fatal(err)
	}
}

func TestNestedRawAttemptsOwnTheirActualPublications(t *testing.T) {
	for _, row := range []struct {
		name, inner, actual string
		withhold            bool
	}{
		{"equal subjects", "outer", "outer", false},
		{"different subjects", "inner", "inner", false},
		{"inner mismatch", "inner", "outer", false},
		{"inner publication withheld", "inner", "inner", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			path := recorderFile(t)
			ctx := testwait.Context(t)
			defer Enter("outer-entry")()
			outer := Raw(ctx, conn, "$JS.API.STREAM.INFO.outer")
			var inner Request
			func() {
				defer Enter("inner-entry")()
				inner = Raw(ctx, conn, "$JS.API.STREAM.INFO."+row.inner)
				if row.withhold {
					if _, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+row.actual, nil); err != nil {
						t.Fatal(err)
					}
				} else {
					nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO."+row.actual)
				}
				inner.Answered()
				inner.Returned(nil)
			}()
			nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.outer")
			outer.Answered()
			outer.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			wantInner := "confirmed"
			if row.withhold || row.inner != row.actual {
				wantInner = "dropped"
			}
			if len(proofs) != 2 || ends[inner.candidate.id] != wantInner || ends[outer.candidate.id] != "confirmed" {
				t.Fatalf("independent confirmations: proofs %v, ends %v, want inner %s and outer confirmed", proofs, ends, wantInner)
			}
			out, in := proofs[outer.candidate.id], proofs[inner.candidate.id]
			if out == nil || out.Publication == nil || !out.Publication.Matched || out.Publication.Attempt != out.Attempt {
				t.Fatalf("outer publication lost or borrowed: %+v", out)
			}
			if in == nil || in.Native == out.Native || in.Attempt == out.Attempt || in.PreviousNative != out.Native {
				t.Fatalf("nested native identities: outer %+v, inner %+v", out, in)
			}
			if row.withhold {
				if in.Publication != nil {
					t.Fatalf("withheld native evidence invented: %+v", in)
				}
			} else if in.Publication == nil || in.Publication.Matched != (row.inner == row.actual) || in.Publication.ID == out.Publication.ID {
				t.Fatalf("inner publication ownership: %+v", in)
			}
		})
	}
}

func TestRawSameActivationIsAmbiguousAndReceivesNoConfirmation(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	defer Enter("ambiguous-entry")()
	ctx := testwait.Context(t)
	first := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	second := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.same")
	second.Answered()
	second.Returned(nil)
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.same")
	first.Answered()
	first.Returned(nil)
	proofs, ends := latestEvidence(t, path)
	for _, request := range []Request{first, second} {
		proof := proofs[request.candidate.id]
		if ends[request.candidate.id] != "dropped" || proof == nil || proof.Publication == nil || proof.Publication.Matched || proof.Publication.Refusal != "ambiguous_raw_activation" {
			t.Fatalf("ambiguity must refuse publication and confirmation: %+v, %v", proof, ends)
		}
	}
}

func TestRawPublicationIsSingleUseAndConnectionBound(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	other, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	defer Enter("retry-entry")()
	ctx := testwait.Context(t)
	first := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	nativeTestRequest(t, ctx, other, "$JS.API.STREAM.INFO.same")
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.same")
	first.Answered()
	first.Returned(nil)
	second := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.same")
	second.Answered()
	second.Returned(nil)
	proofs, ends := latestEvidence(t, path)
	a, b := proofs[first.candidate.id], proofs[second.candidate.id]
	if a == nil || a.Publication == nil || a.Publication.Matched || a.Publication.Refusal != "connection_mismatch" {
		t.Fatalf("a later matching call repaired a consumed mismatch: %+v", a)
	}
	if b == nil || b.Publication == nil || !b.Publication.Matched || a.Attempt == b.Attempt || a.Publication.ID == b.Publication.ID {
		t.Fatalf("retry did not get fresh proof: first %+v, second %+v", a, b)
	}
	if ends[first.candidate.id] != "dropped" || ends[second.candidate.id] != "confirmed" || first.candidate.receipt.Load() != nil {
		t.Fatalf("a consumed mismatch borrowed retry confirmation: %v", ends)
	}
}

func TestEvidenceCanFollowPhysicalConfirmation(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	defer Enter("late-entry")()
	ctx := testwait.Context(t)
	raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.late")
	func() {
		defer NativePublication(conn, "$JS.API.STREAM.INFO.late", "RequestWithContext")()
		if _, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO.late", nil); err != nil {
			t.Fatal(err)
		}
	}()
	raw.Answered()
	raw.Returned(nil)
	lines := recorderLines(t, path)
	if len(lines) != 3 || lines[0].Event != "candidate" || lines[1].Event != "evidence" || lines[2].Event != "confirmed" {
		t.Fatalf("native evidence ordering: %+v", lines)
	}
	late := Raw(ctx, conn, "$JS.API.STREAM.INFO.later")
	late.Answered()
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.later")
	late.Returned(nil)
	lines = recorderLines(t, path)
	if len(lines) != 6 || lines[3].Event != "candidate" || lines[4].Event != "dropped" || lines[5].Event != "evidence" || lines[5].ID != late.candidate.id || !lines[5].Evidence.Publication.Matched {
		t.Fatalf("an early Answered must drop without suppressing later independent publication evidence: %+v", lines)
	}
}

func TestApplicationAncestryRestoresAcrossAdoptionPanicAndGoexit(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	var creation Token
	func() {
		defer Enter("creator")()
		creation = Capture()
	}()
	for range 2 {
		func() {
			defer Invoke("saved-origin", creation)()
			defer Enter("callback")()
			r := Raw(context.Background(), conn, "$JS.API.STREAM.INFO.child")
			r.Dropped()
		}()
	}
	func() {
		defer Enter("parent")()
		parent := Spawn()
		done := make(chan struct{})
		go func() {
			defer close(done)
			func() {
				defer parent.Adopt()()
				defer Enter("child")()
				r := Raw(context.Background(), conn, "$JS.API.STREAM.INFO.adopted")
				r.Dropped()
			}()
			if currentExecution().application != nil {
				t.Error("adoption leaked a completed application")
			}
		}()
		<-done
	}()
	func() {
		defer func() {
			if recover() != "kept" {
				t.Error("cleanup changed the panic")
			}
		}()
		defer Enter("panicking")()
		panic("kept")
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if currentExecution().application != nil {
				t.Error("Goexit leaked an application")
			}
		}()
		defer Enter("goexit")()
		runtime.Goexit()
	}()
	<-done
	if currentExecution().application != nil {
		t.Fatal("scope cleanup left ancestry active")
	}
	proofs, _ := latestEvidence(t, path)
	var invocationIDs []uint64
	for _, proof := range proofs {
		for _, app := range proof.Applications {
			if app.Origin == "saved-origin" {
				invocationIDs = append(invocationIDs, app.ID)
			}
		}
		for _, segment := range proof.Segments {
			if !segment.Complete || len(segment.Frames) == 0 {
				t.Fatalf("incomplete logical segment: %+v", segment)
			}
			for i, frame := range segment.Frames {
				if frame.Index != i {
					t.Fatalf("frame index gap: %+v", segment)
				}
			}
		}
		if len(proof.Joins) == 0 {
			t.Fatalf("captured ancestry has no explicit join: %+v", proof)
		}
	}
	if len(invocationIDs) != 2 || invocationIDs[0] == invocationIDs[1] {
		t.Fatalf("saved callable reused an invocation: %v", invocationIDs)
	}
}

func TestSourceMapBindingRejectsAConflictingRoot(t *testing.T) {
	bindRecorderTest(t)
	if _, valid := currentBinding(); !valid {
		t.Fatal("the matching source binding was refused")
	}
	if RegisterSourceMap(Binding{Root: "another-root", Prelink: "recorder-prelink"}) {
		t.Fatal("cross-root registration was accepted")
	}
	if _, valid := currentBinding(); valid {
		t.Fatal("conflicting binding retained generated evidence")
	}
}

func TestLegacyNilPanicRefusal(t *testing.T) {
	if mode := os.Getenv("SITERECORD_NIL_CHILD"); mode != "" {
		if err := os.Setenv("GODEBUG", "panicnil=1"); err != nil {
			panic(err)
		}
		if mode != "mode-only" {
			func() {
				defer func() { _ = recover() }()
				panic(nil)
			}()
		}
		if mode == "clearenv" {
			os.Clearenv()
		} else if err := os.Unsetenv("GODEBUG"); err != nil {
			panic(err)
		}
		RelayNilRecover()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"mode-only", "restored", "clearenv", "no-path"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "refusal.jsonl")
			env := slices.DeleteFunc(os.Environ(), func(value string) bool {
				return strings.HasPrefix(value, sitesVariable+"=") || strings.HasPrefix(value, "SITERECORD_NIL_CHILD=") || strings.HasPrefix(value, "GODEBUG=")
			})
			env = append(env, "SITERECORD_NIL_CHILD="+mode)
			if mode != "no-path" {
				env = append(env, sitesVariable+"="+path)
			}
			cmd := exec.CommandContext(testwait.Context(t), exe, "-test.run=^TestLegacyNilPanicRefusal$")
			cmd.Env = env
			output, runErr := cmd.CombinedOutput()
			if mode == "mode-only" {
				if runErr != nil {
					t.Fatalf("mode without a legacy panic refused: %v\n%s", runErr, output)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("mode-only refusal record: %v", err)
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != 86 {
				t.Fatalf("legacy panic did not stop evidence with its terminal refusal: %v\n%s", runErr, output)
			}
			if mode != "no-path" {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var event record
				if err := json.Unmarshal(data, &event); err != nil || event.Event != "legacy_nil_panic" {
					t.Fatalf("terminal refusal: %s, %v", data, err)
				}
			}
		})
	}
}

func TestAdoptedChildrenKeepIndependentRawAttempts(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	ctx := testwait.Context(t)
	defer Enter("parent-entry")()
	parent := Raw(ctx, conn, "$JS.API.STREAM.INFO.shared")
	ancestry := Spawn()
	done := make(chan uint64, 1)
	go func() {
		defer ancestry.Adopt()()
		defer Enter("child-entry")()
		nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.shared")
		child := Raw(ctx, conn, "$JS.API.STREAM.INFO.shared")
		nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.shared")
		child.Answered()
		child.Returned(nil)
		done <- child.candidate.id
	}()
	childID := testwait.Receive(t, "child's independent request", done)
	proofs, _ := latestEvidence(t, path)
	if proofs[parent.candidate.id].Publication != nil {
		t.Fatal("a child publication consumed its parent's physical attempt")
	}
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.shared")
	parent.Answered()
	parent.Returned(nil)
	proofs, ends := latestEvidence(t, path)
	outer, inner := proofs[parent.candidate.id], proofs[childID]
	if ends[parent.candidate.id] != "confirmed" || ends[childID] != "confirmed" || outer.Publication == nil || inner.Publication == nil || !outer.Publication.Matched || !inner.Publication.Matched || outer.Publication.ID == inner.Publication.ID {
		t.Fatalf("parent and child shared request proof: parent %+v, child %+v, ends %v", outer, inner, ends)
	}
}

func TestReturnedCreatorHasNoLiveAttemptInItsChild(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	var creation Token
	func() {
		defer Enter("returned-creator")()
		creation = Capture()
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer Invoke("returned-child", creation)()
		defer Enter("child-entry")()
		ctx := testwait.Context(t)
		child := Raw(ctx, conn, "$JS.API.STREAM.INFO.child")
		nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.child")
		child.Answered()
		child.Returned(nil)
	}()
	testwait.Receive(t, "returned creator's child", done)
	proofs, ends := latestEvidence(t, path)
	if len(proofs) != 1 {
		t.Fatalf("creation alone recorded a request: %v", proofs)
	}
	for id, proof := range proofs {
		if ends[id] != "confirmed" || proof.Publication == nil || !proof.Publication.Matched || len(proof.Joins) == 0 {
			t.Fatalf("child lacks its independent connected request: %+v, %v", proof, ends)
		}
	}
}

func TestAdoptionKeepsItsNativeBoundaryAfterParentReturn(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	ctx := testwait.Context(t)
	var token Token
	var boundary uint64
	func() {
		defer Enter("parent-entry")()
		native, end := beginNative("native")
		defer end()
		boundary = native.id
		token = Spawn()
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer token.Adopt()()
		defer Enter("child-entry")()
		for range 2 {
			raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.child")
			nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.child")
			raw.Answered()
			raw.Returned(nil)
		}
	}()
	testwait.Receive(t, "child requests after parent return", done)
	proofs, ends := latestEvidence(t, path)
	if len(proofs) != 2 {
		t.Fatalf("child candidates %d, want two", len(proofs))
	}
	for id, proof := range proofs {
		if proof.PreviousNative != boundary || ends[id] != "confirmed" || proof.Publication == nil || !proof.Publication.Matched {
			t.Fatalf("inherited boundary disappeared after an earlier child request: %+v, %v", proof, ends)
		}
	}
}

type reentrantRecorderContext struct {
	context.Context
	method string
	call   func()
}

func (ctx *reentrantRecorderContext) reenter(method string) {
	if ctx.method == method && ctx.call != nil {
		call := ctx.call
		ctx.call = nil
		call()
	}
}

func (ctx *reentrantRecorderContext) Err() error {
	ctx.reenter("Err")
	return ctx.Context.Err()
}

func (ctx *reentrantRecorderContext) Deadline() (time.Time, bool) {
	ctx.reenter("Deadline")
	return ctx.Context.Deadline()
}

type reentrantRecorderIsError struct{ call func() }

func (*reentrantRecorderIsError) Error() string { return "reentrant Is" }

func (err *reentrantRecorderIsError) Is(target error) bool {
	if err.call != nil {
		call := err.call
		err.call = nil
		call()
	}
	return target == context.Canceled
}

type reentrantRecorderUnwrapError struct{ call func() }

func (*reentrantRecorderUnwrapError) Error() string { return "reentrant Unwrap" }

func (err *reentrantRecorderUnwrapError) Unwrap() error {
	if err.call != nil {
		call := err.call
		err.call = nil
		call()
	}
	return context.Canceled
}

func TestRecorderApplicationMethodsMayReenter(t *testing.T) {
	const variable = "SITERECORD_REENTRY_CHILD"
	if mode := os.Getenv(variable); mode != "" {
		_, uri := testnats.Start(t)
		conn, _ := tracedConnection(t, uri)
		js := tracedContext(t, conn)
		path := recorderFile(t)
		base := testwait.Context(t)
		called := false
		nested := func() {
			called = true
			if _, err := js.StreamInfo("inner", nats.Context(base)); !errors.Is(err, nats.ErrStreamNotFound) {
				t.Fatalf("nested request returned %v, want not found", err)
			}
		}
		subject := "$JS.API.STREAM.INFO.outer"
		switch mode {
		case "open-Err", "open-Deadline", "gate-Err", "gate-Deadline":
			callback := nested
			var released chan struct{}
			if strings.HasPrefix(mode, "gate-") {
				if err := os.WriteFile(path+".gate", nil, 0o600); err != nil {
					t.Fatal(err)
				}
				released = make(chan struct{})
				go func() {
					defer close(released)
					awaitHeld(t, path, 0)
					if err := os.Remove(path + ".gate"); err != nil {
						t.Error(err)
					}
				}()
				callback = func() {
					lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Close()
					if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
						t.Fatalf("application context method ran under the gate's shared lock: %v", err)
					}
					if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
						t.Fatal(err)
					}
					nested()
				}
			}
			_, method, _ := strings.Cut(mode, "-")
			ctx := &reentrantRecorderContext{Context: base, method: method, call: callback}
			defer Enter("reentrant-raw")()
			raw := Raw(ctx, conn, subject)
			if released != nil {
				testwait.Receive(t, "the held gate to release", released)
			}
			nativeTestRequest(t, base, conn, subject)
			raw.Answered()
			raw.Returned(nil)
		case "inspect-Err", "inspect-Deadline":
			ctx := &reentrantRecorderContext{Context: base, method: strings.TrimPrefix(mode, "inspect-")}
			raw := Raw(ctx, conn, subject)
			ctx.call = nested
			Closing(conn)
			if called {
				t.Fatal("Closing evaluated an application context method")
			}
			raw.Dropped()
			nested()
			if unsettled(connectionFor(conn)) {
				t.Fatal("the dropped candidate remained pending")
			}
		case "return-Is", "return-Unwrap":
			defer Enter("reentrant-return")()
			raw := Raw(base, conn, subject)
			nativeTestRequest(t, base, conn, subject)
			call := nested
			if mode == "return-Is" {
				raw.Returned(&reentrantRecorderIsError{call: call})
			} else {
				raw.Returned(&reentrantRecorderUnwrapError{call: call})
			}
			if called {
				t.Fatal("the recorder evaluated an application error method")
			}
			nested()
		default:
			t.Fatalf("unknown child mode %q", mode)
		}
		if !called {
			t.Fatal("the application method was not evaluated")
		}
		candidates, ends := awaitEnded(t, path)
		if len(candidates) != 2 || len(ends) != 2 {
			t.Fatalf("candidates %+v ended %v, want two terminal requests", candidates, ends)
		}
		for _, candidate := range candidates {
			want := "confirmed"
			if candidate.Subject == subject && strings.HasPrefix(mode, "inspect-") {
				want = "dropped"
			}
			if ends[candidate.ID] != want {
				t.Errorf("%s ended %q, want %s", candidate.Subject, ends[candidate.ID], want)
			}
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"open-Err", "open-Deadline", "gate-Err", "gate-Deadline", "inspect-Err", "inspect-Deadline", "return-Is", "return-Unwrap"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRecorderApplicationMethodsMayReenter$")
			cmd.Env = append(os.Environ(), variable+"="+mode)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("application callback did not finish its nested request: %v\n%s", err, output)
			}
		})
	}
}

func captureRecorderRecursion(depth int, deferred func(Token)) Token {
	defer Enter("recursive-entry")()
	if depth > 0 {
		return captureRecorderRecursion(depth-1, deferred)
	}
	token := Capture()
	if deferred != nil {
		defer deferred(token)
	}
	return token
}

func TestFiniteRecursiveDeferredAncestryRemainsComplete(t *testing.T) {
	for _, mode := range []string{"active recursion", "returned recursion", "adopted recursion"} {
		t.Run(mode, func(t *testing.T) {
			bindRecorderTest(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			path := recorderFile(t)
			ctx := testwait.Context(t)
			invoke := func(token Token) {
				if mode == "adopted recursion" {
					defer token.Adopt()()
					defer Enter("deferred-entry")()
				} else {
					defer Invoke("deferred-origin", token)()
				}
				raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.deep")
				nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.deep")
				raw.Answered()
				raw.Returned(nil)
			}
			if mode == "active recursion" {
				captureRecorderRecursion(160, invoke)
			} else {
				invoke(captureRecorderRecursion(160, nil))
			}
			wantJoins := 1
			if mode == "adopted recursion" {
				wantJoins = 3
			}
			proofs, ends := latestEvidence(t, path)
			if len(proofs) != 1 {
				t.Fatalf("proofs %d, want one", len(proofs))
			}
			for id, proof := range proofs {
				if ends[id] != "confirmed" || proof == nil || !proof.Valid || proof.Publication == nil || !proof.Publication.Matched {
					t.Fatalf("finite ancestry lost request proof: %+v, %v", proof, ends)
				}
				recursive, origins := 0, 0
				for _, application := range proof.Applications {
					if application.Entry == "recursive-entry" {
						recursive++
					}
					if application.Origin == "deferred-origin" || application.Entry == "deferred-entry" {
						origins++
					}
				}
				if recursive != 161 || origins != 1 || len(proof.Joins) != wantJoins {
					t.Fatalf("ancestry has %d recursive entries, %d invocations and %d joins, want 161, 1 and %d", recursive, origins, len(proof.Joins), wantJoins)
				}
				for _, segment := range proof.Segments {
					if !segment.Complete || len(segment.Frames) == 0 {
						t.Fatalf("finite capture became incomplete: %+v", segment)
					}
					for index, frame := range segment.Frames {
						if frame.Index != index {
							t.Fatalf("finite capture lost ordered frames: %+v", segment)
						}
					}
				}
			}
		})
	}
}
