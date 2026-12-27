package roleservice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type controlCallbackStore struct {
	rolelease.Bucket
	list func(context.Context, ...string) (rolelease.Listing, error)
}

func (s controlCallbackStore) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	return s.list(ctx, filters...)
}

func controlCallbackRig(t *testing.T) (*engineRig, native.RoleControlStartRequest) {
	t.Helper()
	r := newEngineRig(t)
	r.e.cfg.ControlLimit = 8
	id := "callback-control-one"
	hash := rolelease.ControlKeyHash(id)
	key := controlCallbackKey(t, rolelease.KindAdmission, 1, "", hash)
	command := `{"verb":"release","role":"INFRA.reviewer"}`
	lease, err := r.e.leaseRead(t.Context(), 1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	route, err := r.e.legacyRoute(t.Context(), 1, testRole, lease)
	if err != nil {
		t.Fatal(err)
	}
	_, batch, err := rolelease.AdmitControl(key, rolelease.ControlRequest{
		ID: id, Command: command, Digest: rolelease.ControlCommandDigest(command),
		Owner: rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession},
		Scope: []string{"INFRA"}, Role: testRole, AttemptID: "original-attempt",
	}, route)
	if err != nil {
		t.Fatal(err)
	}
	controlCallbackApply(t, r, batch)
	read, _ := r.store.Peek(key)
	_, batch, err = rolelease.ClaimControlDispatch(key, read, r.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	controlCallbackApply(t, r, batch)
	return r, native.RoleControlStartRequest{
		Generation: 1, Role: testRole, Project: "INFRA", Kind: "control", OperationID: hash,
		ExecutorAttempt: "connection-one", Instance: "proc-one", AdmissionKey: key, Authority: completionAuthority(),
	}
}

func controlCallbackKey(t *testing.T, kind rolelease.Kind, generation uint64, role, id string) string {
	t.Helper()
	info := rolelease.KeyInfo{Kind: kind, Generation: generation, Role: role}
	if kind == rolelease.KindAdmission {
		info.IDHash = id
	} else {
		info.OperationID = id
	}
	key, err := rolelease.FormatKey(info)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func controlCallbackApply(t *testing.T, r *engineRig, batch rolelease.Batch) {
	t.Helper()
	if _, err := r.store.Apply(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
}

func controlCallbackRecord(t *testing.T, r *engineRig, key string) (rolelease.Entry, rolelease.ControlRecord) {
	t.Helper()
	read, found := r.store.Peek(key)
	if !found || read.Deleted {
		t.Fatalf("CONTROL admission missing: %+v", read)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil || record.Control == nil {
		t.Fatalf("CONTROL admission = %+v, %v", record, err)
	}
	return read, *record.Control
}

func controlCallbackHead(t *testing.T, r *engineRig, generation uint64) (rolelease.Entry, rolelease.ControlHead) {
	t.Helper()
	key := controlCallbackKey(t, rolelease.KindControlHead, generation, testRole, "")
	read, found := r.store.Peek(key)
	if !found || read.Deleted {
		t.Fatalf("CONTROL head missing: %+v", read)
	}
	head, err := rolelease.DecodeControlHead(key, read.Value)
	if err != nil {
		t.Fatal(err)
	}
	return read, head
}

func controlCallbackPutHead(t *testing.T, r *engineRig, head rolelease.ControlHead) {
	t.Helper()
	key := controlCallbackKey(t, rolelease.KindControlHead, 1, testRole, "")
	value, err := rolelease.EncodeControlHead(key, head)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, value)
}

func controlCallbackPutOperation(t *testing.T, r *engineRig, operation rolelease.ControlOperation) rolelease.Entry {
	t.Helper()
	key := controlCallbackKey(t, rolelease.KindControlOperation, 1, testRole, operation.ID)
	value, err := rolelease.EncodeControlOperation(key, operation)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, value)
	read, _ := r.store.Peek(key)
	return read
}

func controlCallbackSnapshot(t *testing.T, r *engineRig) rolelease.Listing {
	t.Helper()
	listing, err := r.store.Bucket.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

func controlCallbackUnchanged(t *testing.T, r *engineRig, before rolelease.Listing) {
	t.Helper()
	if after := controlCallbackSnapshot(t, r); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused/unavailable callback changed durable records: before=%+v after=%+v", before, after)
	}
}

func controlCallbackStart(t *testing.T, r *engineRig, request native.RoleControlStartRequest) {
	t.Helper()
	answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("start = %+v, %v", answer, err)
	}
}

func controlCallbackResult(request native.RoleControlStartRequest) native.RoleControlResultRequest {
	return native.RoleControlResultRequest{
		Generation: request.Generation, Role: request.Role, Project: request.Project, Kind: request.Kind,
		OperationID: request.OperationID, ExecutorAttempt: request.ExecutorAttempt, Instance: request.Instance,
		AdmissionKey: request.AdmissionKey, AttemptID: "original-attempt", Result: `{"released":true}`, Authority: request.Authority,
	}
}

func TestControlCallbackStartAtomicAndNeverReauthorizes(t *testing.T) {
	r, request := controlCallbackRig(t)
	_, admitted := controlCallbackRecord(t, r, request.AdmissionKey)
	controlCallbackStart(t, r, request)
	_, head := controlCallbackHead(t, r, 1)
	_, record := controlCallbackRecord(t, r, request.AdmissionKey)
	opKey := controlCallbackKey(t, rolelease.KindControlOperation, 1, testRole, request.OperationID)
	read, found := r.store.Peek(opKey)
	if !found || read.Deleted {
		t.Fatal("accepted start has no durable operation")
	}
	op, err := rolelease.DecodeControlOperation(opKey, read.Value)
	wantExecutor := rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-one", Process: "proc-one"}
	if err != nil || op.ID != request.OperationID || op.Kind != rolelease.ControlOperationCaller || op.Executor != "connection-one" || head.Open != 1 || record.State != rolelease.ControlStarted || record.StartedBy == nil || *record.StartedBy != wantExecutor || record.StartedAt.IsZero() {
		t.Fatalf("accepted start lacks exact durable claims: head=%+v operation=%+v record=%+v err=%v", head, op, record, err)
	}
	if record.Owner != admitted.Owner || record.Command != admitted.Command || record.Digest != admitted.Digest || record.AttemptID != "original-attempt" || !slices.Equal(record.Scope, admitted.Scope) {
		t.Fatalf("start changed original request: before=%+v after=%+v", admitted, record)
	}
	writes := r.journal.Of(rolelease.WriteControlStart)
	if len(writes) != 1 || !slices.Equal(writes[0].Keys, []string{"ctl.1.INFRA.reviewer", opKey, request.AdmissionKey}) {
		t.Fatalf("start did not commit head/operation/admission in one batch: %+v", writes)
	}
	before := controlCallbackSnapshot(t, r)
	answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome == "accepted" {
		t.Fatalf("duplicate start authorized a second legacy act: %+v, %v", answer, err)
	}
	controlCallbackUnchanged(t, r, before)
}

func TestControlCallbackRacedStartAuthorizesExactlyOneAct(t *testing.T) {
	r, request := controlCallbackRig(t)
	acts := 0
	r.store.beforeApply = func(batch rolelease.Batch) error {
		if !slices.Contains(batch.Kinds, rolelease.WriteControlStart) {
			return nil
		}
		r.store.beforeApply = nil
		rival := request
		rival.ExecutorAttempt, rival.Instance = "connection-two", "proc-two"
		answer, err := r.e.HandleControlStart(t.Context(), r.listener(), rival)
		if err != nil || answer.Outcome != "accepted" {
			t.Fatalf("racing winner = %+v, %v", answer, err)
		}
		acts++
		return nil
	}
	answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Outcome == "accepted" {
		acts++
	}
	_, record := controlCallbackRecord(t, r, request.AdmissionKey)
	_, head := controlCallbackHead(t, r, 1)
	if acts != 1 || record.StartedBy == nil || record.StartedBy.Process != "proc-two" || head.Open != 1 || len(r.journal.Of(rolelease.WriteControlStart)) != 1 {
		t.Fatalf("raced starts authorize %d acts: head=%+v record=%+v", acts, head, record)
	}
}

func TestControlCallbackCapClosedAndUnknownEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		head rolelease.ControlHead
		kind string
		want string
	}{
		{name: "at cap", head: rolelease.ControlHead{Open: 8}, want: "unavailable"},
		{name: "above current cap", head: rolelease.ControlHead{Open: 9}, want: "unavailable"},
		{name: "move closed", head: rolelease.ControlHead{Closed: strings.Repeat("c", 32)}, want: "closed"},
		{name: "maintenance move closed", head: rolelease.ControlHead{Closed: strings.Repeat("c", 32)}, kind: "renewal", want: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, request := controlCallbackRig(t)
			for i := range tc.head.Open {
				controlCallbackPutOperation(t, r, rolelease.ControlOperation{ID: fmt.Sprintf("%032x", i+1), Kind: rolelease.ControlOperationRenewal, Executor: fmt.Sprintf("connection-%d", i)})
			}
			controlCallbackPutHead(t, r, tc.head)
			if tc.kind != "" {
				request.Kind, request.OperationID, request.AdmissionKey = tc.kind, strings.Repeat("e", 32), ""
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
			if err != nil || answer.Outcome != tc.want {
				t.Fatalf("start = %+v, %v; want %s", answer, err, tc.want)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
	for _, evidence := range []string{"missing", "unknown", "error"} {
		t.Run("clearing end "+evidence, func(t *testing.T) {
			r, request := controlCallbackRig(t)
			controlCallbackStart(t, r, request)
			request.Kind, request.OperationID, request.AdmissionKey, request.Clears = "clearing_reset", strings.Repeat("b", 32), "", request.OperationID
			if evidence != "missing" {
				r.e.cfg.ControlEnded = func(context.Context, rolelease.Entry, rolelease.ControlOperation) (bool, error) {
					if evidence == "error" {
						return true, errors.New("end evidence unavailable")
					}
					return false, nil
				}
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
			if err != nil || answer.Outcome != "unavailable" {
				t.Fatalf("unknown end authorized clearing: %+v, %v", answer, err)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackClearingUsesReservedSlotAndExactCountedKey(t *testing.T) {
	r, request := controlCallbackRig(t)
	var ended rolelease.Entry
	for i := range 8 {
		read := controlCallbackPutOperation(t, r, rolelease.ControlOperation{ID: fmt.Sprintf("%032x", i+1), Kind: rolelease.ControlOperationRenewal, Executor: fmt.Sprintf("old-connection-%d", i)})
		if i == 0 {
			ended = read
		}
	}
	controlCallbackPutHead(t, r, rolelease.ControlHead{Open: 8})
	r.e.cfg.ControlEnded = func(ctx context.Context, read rolelease.Entry, operation rolelease.ControlOperation) (bool, error) {
		actual, found := r.store.Peek(read.Key)
		if !found || actual.Revision != read.Revision || !slices.Equal(actual.Value, read.Value) || operation.Executor == "" {
			t.Fatalf("end evidence not bound to exact stored operation: %+v %+v", read, operation)
		}
		return true, nil
	}
	request.Kind, request.OperationID, request.AdmissionKey = "clearing_reset", strings.Repeat("b", 32), ""
	request.Clears = strings.Repeat("0", 31) + "1"
	controlCallbackStart(t, r, request)
	_, head := controlCallbackHead(t, r, 1)
	if head.Open != 8 || head.Clearing != request.OperationID {
		t.Fatalf("clearing consumed ordinary capacity: %+v", head)
	}
	result := controlCallbackResult(request)
	result.AttemptID = ""
	answer, err := r.e.HandleControlResult(t.Context(), r.listener(), result)
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("clearing result = %+v, %v", answer, err)
	}
	_, head = controlCallbackHead(t, r, 1)
	cleared, found := r.store.Peek(ended.Key)
	if head.Open != 7 || head.Clearing != "" || !found || !cleared.Deleted {
		t.Fatalf("clearing did not delete exactly one counted key: head=%+v cleared=%+v", head, cleared)
	}
}

func TestControlCallbackStartRejectsForgeryBeforeEffects(t *testing.T) {
	for _, name := range []string{"outer kind", "effective kind", "principal", "read only", "named scope", "delegated", "empty instance", "maintenance admission", "wrong admission", "wrong role", "wrong project", "admitted only", "closed admission", "malformed admission"} {
		t.Run(name, func(t *testing.T) {
			r, request := controlCallbackRig(t)
			caller := r.listener()
			want := "refused"
			switch name {
			case "outer kind":
				caller.Outer.Kind = "session"
			case "effective kind":
				caller.Effective.Kind = "session"
			case "principal":
				caller.Effective.Identity = "listener-two"
			case "read only":
				caller.Effective.Scope.ReadOnly = true
			case "named scope":
				caller.Effective.Scope = native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}}
			case "delegated":
				request.Authority.Delegated = &native.VerifiedDelegatedCaller{Kind: "session", Identity: testSession, Session: testSession, Scope: r.caller.Effective.Scope}
			case "empty instance":
				request.Instance = ""
			case "maintenance admission":
				request.Kind, request.OperationID = "renewal", strings.Repeat("e", 32)
			case "wrong admission":
				request.AdmissionKey = "adm.1." + strings.Repeat("f", 64)
			case "wrong role":
				request.Role = "INFRA.other"
			case "wrong project":
				request.Project = "OTHER"
			case "admitted only", "closed admission":
				_, record := controlCallbackRecord(t, r, request.AdmissionKey)
				record.DispatchedAt = time.Time{}
				record.State = rolelease.ControlAdmitted
				if name == "closed admission" {
					record.State, record.ClosedBy, want = rolelease.ControlNeverExecuted, strings.Repeat("c", 32), "closed"
				}
				value, err := rolelease.EncodeAdmissionRecord(request.AdmissionKey, rolelease.AdmissionRecord{Control: &record})
				if err != nil {
					t.Fatal(err)
				}
				r.store.Put(request.AdmissionKey, value)
			case "malformed admission":
				r.store.Put(request.AdmissionKey, []byte(`{"CONTROL":{}}`))
				want = "unavailable"
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlStart(t.Context(), caller, request)
			if err != nil || answer.Outcome != want {
				t.Fatalf("forged start = %+v, %v; want %s", answer, err, want)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackStartRejectsIncompleteOrLaggingListing(t *testing.T) {
	for _, fault := range []string{"malformed operation", "missing operation", "lagging listing", "lagging entry", "malformed head", "head missing from listing", "unreadable head", "unconfirmed admission absence"} {
		t.Run(fault, func(t *testing.T) {
			r, request := controlCallbackRig(t)
			old := controlCallbackPutOperation(t, r, rolelease.ControlOperation{ID: strings.Repeat("a", 32), Kind: rolelease.ControlOperationRenewal, Executor: "old-connection"})
			controlCallbackPutHead(t, r, rolelease.ControlHead{Open: 1})
			headKey := "ctl.1.INFRA.reviewer"
			switch fault {
			case "malformed operation":
				r.store.Put(old.Key, []byte(`{"id":"broken"}`))
			case "malformed head":
				r.store.Put(headKey, []byte(`{"open":-1}`))
			case "unreadable head":
				r.store.Unreadable(headKey, true)
			case "unconfirmed admission absence":
				r.store.NotFoundOnce(request.AdmissionKey)
				r.store.Unreadable(request.AdmissionKey, true)
			default:
				r.e.cfg.Store = controlCallbackStore{Bucket: r.store, list: func(ctx context.Context, filters ...string) (rolelease.Listing, error) {
					listing, err := r.store.Bucket.List(ctx, filters...)
					switch fault {
					case "missing operation":
						listing.Entries = slices.DeleteFunc(listing.Entries, func(read rolelease.Entry) bool { return read.Key == old.Key })
					case "head missing from listing":
						listing.Entries = slices.DeleteFunc(listing.Entries, func(read rolelease.Entry) bool { return read.Key == headKey })
					case "lagging listing":
						listing.LastSequence = 1
					case "lagging entry":
						for i := range listing.Entries {
							listing.Entries[i].UpTo = 1
						}
					}
					return listing, err
				}}
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
			if err != nil || answer.Outcome != "unavailable" {
				t.Fatalf("%s authorized start: %+v, %v", fault, answer, err)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackResultAtomicExactAndIdempotent(t *testing.T) {
	r, start := controlCallbackRig(t)
	controlCallbackStart(t, r, start)
	request := controlCallbackResult(start)
	answer, err := r.e.HandleControlResult(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("result = %+v, %v", answer, err)
	}
	_, head := controlCallbackHead(t, r, 1)
	read, record := controlCallbackRecord(t, r, request.AdmissionKey)
	opKey := controlCallbackKey(t, rolelease.KindControlOperation, 1, testRole, request.OperationID)
	op, found := r.store.Peek(opKey)
	if head.Open != 0 || !found || !op.Deleted || record.State != rolelease.ControlDone || record.Result != `{"released":true}` {
		t.Fatalf("accepted result lost cleanup or exact result: head=%+v op=%+v record=%+v", head, op, record)
	}
	writes := r.journal.Of(rolelease.WriteControlResult)
	if len(writes) != 1 || !slices.Equal(writes[0].Keys, []string{request.AdmissionKey, "ctl.1.INFRA.reviewer", opKey}) {
		t.Fatalf("result not one atomic admission/head/delete batch: %+v", writes)
	}
	before := controlCallbackSnapshot(t, r)
	answer, err = r.e.HandleControlResult(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("same result retry = %+v, %v", answer, err)
	}
	controlCallbackUnchanged(t, r, before)
	request.Result = `{"released":false}`
	answer, err = r.e.HandleControlResult(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome != "refused" {
		t.Fatalf("changed real result = %+v, %v", answer, err)
	}
	controlCallbackUnchanged(t, r, before)
	r.gen.beforeRight = func() { r.gen.ended = true }
	request.Result = record.Result
	answer, err = r.e.HandleControlResult(t.Context(), r.listener(), request)
	if err != nil || answer.Outcome != "unavailable" {
		t.Fatalf("duplicate acknowledged after loss of right-to-answer at revision %d: %+v, %v", read.Revision, answer, err)
	}
}

func TestControlCallbackResultRejectsForgedAssociation(t *testing.T) {
	for _, name := range []string{"principal", "outer principal", "instance", "attempt", "role", "kind", "admission", "maintenance admission", "unstarted"} {
		t.Run(name, func(t *testing.T) {
			r, start := controlCallbackRig(t)
			if name != "unstarted" {
				controlCallbackStart(t, r, start)
			}
			request, caller := controlCallbackResult(start), r.listener()
			switch name {
			case "principal":
				caller.Outer.Identity, caller.Effective.Identity = "listener-two", "listener-two"
			case "outer principal":
				caller.Outer.Identity = "listener-two"
			case "instance":
				request.Instance = "proc-two"
			case "attempt":
				request.AttemptID = "another-attempt"
			case "role":
				request.Role = "INFRA.other"
			case "kind":
				request.Kind, request.AdmissionKey, request.AttemptID = "renewal", "", ""
			case "admission":
				request.AdmissionKey = "adm.1." + strings.Repeat("f", 64)
			case "maintenance admission":
				request.Kind, request.OperationID = "renewal", strings.Repeat("e", 32)
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlResult(t.Context(), caller, request)
			if err != nil || answer.Outcome != "refused" {
				t.Fatalf("forged %s result = %+v, %v", name, answer, err)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackLateResultWritesOnlyServingGenerationAdmission(t *testing.T) {
	for _, process := range []string{"proc-one", "proc-restarted"} {
		t.Run(process, func(t *testing.T) {
			r, start := controlCallbackRig(t)
			controlCallbackStart(t, r, start)
			oldRead, _ := controlCallbackRecord(t, r, start.AdmissionKey)
			_, uncertain, err := rolelease.RecordControlUncertain(start.AdmissionKey, oldRead)
			if err != nil {
				t.Fatal(err)
			}
			controlCallbackApply(t, r, uncertain)
			oldRead, _ = controlCallbackRecord(t, r, start.AdmissionKey)
			copiedKey := controlCallbackKey(t, rolelease.KindAdmission, 2, "", start.OperationID)
			r.store.Put(copiedKey, oldRead.Value)
			opKey := controlCallbackKey(t, rolelease.KindControlOperation, 1, testRole, start.OperationID)
			op, _ := r.store.Peek(opKey)
			controlCallbackApply(t, r, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteDrainDelete}, rolelease.DeleteOp(opKey, op.Revision)))
			r.gen.state.Copy.Body.Generation, r.gen.state.Copy.Token = 2, "version-two"
			before := controlCallbackSnapshot(t, r)
			request := controlCallbackResult(start)
			request.ExecutorAttempt, request.Instance = "replacement-connection", process
			answer, err := r.e.HandleControlResult(t.Context(), r.listener(), request)
			if process != "proc-one" {
				if err != nil || answer.Outcome != "refused" {
					t.Fatalf("new process wrote old result: %+v, %v", answer, err)
				}
				controlCallbackUnchanged(t, r, before)
				return
			}
			if err != nil || answer.Outcome != "accepted" {
				t.Fatalf("original-process late result = %+v, %v", answer, err)
			}
			_, record := controlCallbackRecord(t, r, copiedKey)
			oldAfter, _ := controlCallbackRecord(t, r, start.AdmissionKey)
			if record.State != rolelease.ControlDone || record.Result != request.Result || oldAfter.Revision != oldRead.Revision || !slices.Equal(oldAfter.Value, oldRead.Value) {
				t.Fatalf("late result wrote wrong generation: old=%+v copied=%+v", oldAfter, record)
			}
			writes := r.journal.Of(rolelease.WriteControlResult)
			if len(writes) != 1 || !slices.Equal(writes[0].Keys, []string{copiedKey}) {
				t.Fatalf("stale ctl discarded admission-only batch or touched ctl: %+v", writes)
			}
		})
	}
}

func TestControlCallbackRecordedProcessResultOnReplacementConnectionClosesOperation(t *testing.T) {
	r, start := controlCallbackRig(t)
	controlCallbackStart(t, r, start)
	result := controlCallbackResult(start)
	result.ExecutorAttempt = "replacement-connection"
	opKey := controlCallbackKey(t, rolelease.KindControlOperation, 1, testRole, start.OperationID)
	answer, err := r.e.HandleControlResult(t.Context(), r.listener(), result)
	if err != nil || answer.Outcome != "accepted" {
		t.Fatalf("original process replacement-connection result = %+v, %v", answer, err)
	}
	_, head := controlCallbackHead(t, r, 1)
	op, found := r.store.Peek(opKey)
	_, record := controlCallbackRecord(t, r, start.AdmissionKey)
	if !found || !op.Deleted || head.Open != 0 || record.State != rolelease.ControlDone || record.Result != result.Result {
		t.Fatalf("recorded process's result left its operation counted or lost the result: head=%+v op=%+v record=%+v", head, op, record)
	}
	writes := r.journal.Of(rolelease.WriteControlResult)
	if len(writes) != 1 || !slices.Equal(writes[0].Keys, []string{start.AdmissionKey, "ctl.1.INFRA.reviewer", opKey}) {
		t.Fatalf("result is not one admission/head/delete batch: %+v", writes)
	}
}

func TestControlCallbackMaintenanceCannotBorrowAnotherListenerOrProcess(t *testing.T) {
	for _, name := range []string{"principal", "process"} {
		t.Run(name, func(t *testing.T) {
			r, request := controlCallbackRig(t)
			request.Kind, request.OperationID, request.AdmissionKey = "renewal", strings.Repeat("e", 32), ""
			controlCallbackStart(t, r, request)
			result, caller := controlCallbackResult(request), r.listener()
			result.AttemptID = ""
			if name == "principal" {
				caller.Outer.Identity, caller.Effective.Identity = "listener-two", "listener-two"
			} else {
				result.Instance = "proc-two"
			}
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlResult(t.Context(), caller, result)
			if err != nil || answer.Outcome != "refused" {
				t.Fatalf("maintenance borrowed recorded connection through %s: %+v, %v", name, answer, err)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackNeverAcknowledgesUncommittedOrEndedAttempt(t *testing.T) {
	for _, phase := range []string{"start", "result"} {
		for _, fault := range []string{"full", "lost answer", "ended before write", "ended after write"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				r, request := controlCallbackRig(t)
				if phase == "result" {
					controlCallbackStart(t, r, request)
				}
				before := controlCallbackSnapshot(t, r)
				switch fault {
				case "full":
					r.store.SetMaxBytes(r.store.StoredBytes() + 1)
				case "lost answer":
					r.store.LoseNextAnswer()
				case "ended before write":
					r.cancel()
				case "ended after write":
					r.gen.beforeRight = func() { r.gen.ended = true }
				}
				var answer native.RoleCompletionAnswer
				var err error
				if phase == "start" {
					answer, err = r.e.HandleControlStart(t.Context(), r.listener(), request)
				} else {
					answer, err = r.e.HandleControlResult(t.Context(), r.listener(), controlCallbackResult(request))
				}
				if err != nil || answer.Outcome != "unavailable" {
					t.Fatalf("%s %s = %+v, %v", phase, fault, answer, err)
				}
				if fault == "full" || fault == "ended before write" {
					controlCallbackUnchanged(t, r, before)
				}
				if phase == "start" && fault == "lost answer" {
					answer, err = r.e.HandleControlStart(t.Context(), r.listener(), request)
					if err != nil || answer.Outcome == "accepted" {
						t.Fatalf("lost start ACK permitted another act: %+v, %v", answer, err)
					}
				}
			})
		}
	}
}

func TestControlCallbackResultSurvivesCallerCancellationAtFullStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, start := controlCallbackRig(t)
		controlCallbackStart(t, r, start)
		store := "KV_" + rolelease.LeaseBucket
		rooms := map[string]int64{store: 0}
		clk := retryEngine(t, r, rooms)
		r.store.beforeApply = func(rolelease.Batch) error { return rolelease.ErrStoreFull }
		ctx, cancel := context.WithCancel(t.Context())
		result := controlCallbackResult(start)
		answer, err := r.e.HandleControlResult(ctx, r.listener(), result)
		if err != nil || answer.Outcome != "unavailable" {
			t.Fatalf("full-store result = %+v, %v", answer, err)
		}
		cancel()
		synctest.Wait()
		_, record := controlCallbackRecord(t, r, start.AdmissionKey)
		if record.State != rolelease.ControlStarted {
			t.Fatalf("unacknowledged result changed admission: %+v", record)
		}
		r.store.beforeApply = nil
		rooms[store] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		_, record = controlCallbackRecord(t, r, start.AdmissionKey)
		_, head := controlCallbackHead(t, r, 1)
		if record.State != rolelease.ControlDone || record.Result != result.Result || head.Open != 0 {
			t.Fatalf("accepted real result lost with caller: record=%+v head=%+v", record, head)
		}
		r.cancel()
		synctest.Wait()
	})
}

func TestControlCallbackStartRejectsUnconfiguredOrInvalidLimit(t *testing.T) {
	for _, limit := range []uint64{0, 1001} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			r, request := controlCallbackRig(t)
			r.e.cfg.ControlLimit = limit
			before := controlCallbackSnapshot(t, r)
			answer, err := r.e.HandleControlStart(t.Context(), r.listener(), request)
			if err != nil || answer.Outcome != "unavailable" {
				t.Fatalf("limit %d authorized start: %+v, %v", limit, answer, err)
			}
			controlCallbackUnchanged(t, r, before)
		})
	}
}

func TestControlCallbackStartConfirmsTransientNotFoundBeforeCreatingHead(t *testing.T) {
	r, request := controlCallbackRig(t)
	controlCallbackPutHead(t, r, rolelease.ControlHead{})
	r.store.NotFoundOnce("ctl.1.INFRA.reviewer")
	r.store.NotFoundOnce(request.AdmissionKey)
	controlCallbackStart(t, r, request)
	_, head := controlCallbackHead(t, r, 1)
	if head.Open != 1 || len(r.journal.Of(rolelease.WriteControlStart)) != 1 {
		t.Fatalf("transient absence lost or repeated start: %+v", head)
	}
}
