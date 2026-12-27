//go:build storeaudit

package siterecord

import (
	"os"
	"reflect"
	"runtime"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
)

// Connection is the native connection type used by generated publication adapters.
type Connection = nats.Conn

// Message is the native message type used by generated publication adapters.
type Message = nats.Msg

type rawAttempt struct {
	id         uint64
	activation uint64
	owner      uint64
	conn       *nats.Conn
	subject    string
	candidate  *candidate
	native     *nativeScope
	restore    func()
	decided    bool
	ended      bool
}

func beginNative(kind string) (*nativeScope, func()) {
	id := goroutine()
	executions.Lock()
	state := executions.by[id]
	native := &nativeScope{id: nextEvidence.Add(1), owner: id, kind: kind, before: state.native}
	state.native = native
	setExecution(id, state)
	executions.Unlock()
	return native, func() {
		executions.Lock()
		native.ended = true
		state := executions.by[id]
		for state.native != nil && state.native.owner == id && state.native.ended {
			state.native = state.native.before
		}
		setExecution(id, state)
		executions.Unlock()
	}
}

func installAttempt(r *candidate, conn *nats.Conn, subject string, s *scope) {
	state := currentExecution()
	activation := applicationID(state.application)
	if activation == 0 || r == nil {
		s.release()
		return
	}
	attempt := &rawAttempt{id: s.attempt, activation: activation, owner: goroutine(), conn: conn, subject: subject, candidate: r, native: s.native, restore: s.release}
	executions.Lock()
	executions.attempts[activation] = append(executions.attempts[activation], attempt)
	executions.Unlock()
	r.attempt = attempt
}

func endAttempt(r *candidate) {
	if r == nil || r.attempt == nil {
		return
	}
	attempt := r.attempt
	executions.Lock()
	attempt.ended = true
	attempts := executions.attempts[attempt.activation]
	for i, held := range attempts {
		if held == attempt {
			attempts = append(attempts[:i], attempts[i+1:]...)
			break
		}
	}
	if len(attempts) == 0 {
		delete(executions.attempts, attempt.activation)
	} else {
		executions.attempts[attempt.activation] = attempts
	}
	executions.Unlock()
	attempt.restore()
}

func connectedNative(current, target *nativeScope) bool {
	for current != nil {
		if current == target {
			return true
		}
		if current.kind != "raw" {
			return false
		}
		current = current.before
	}
	return false
}

func selectedAttempts(state execution, owner uint64) []*rawAttempt {
	for app := executionApplication(state); app != nil; app = app.parent {
		var active []*rawAttempt
		occupied := false
		for _, attempt := range executions.attempts[app.wire.ID] {
			if !attempt.ended && attempt.owner == owner && connectedNative(state.native, attempt.native) {
				occupied = true
				if !attempt.decided {
					active = append(active, attempt)
				}
			}
		}
		if occupied {
			return active
		}
	}
	return nil
}

func nativeMethod(method string) bool {
	switch method {
	case "Publish", "PublishRequest", "PublishMsg", "Request", "RequestMsg", "RequestWithContext", "RequestMsgWithContext":
		return true
	}
	return false
}

type promotedReceiver struct {
	pointer uintptr
	held    reflect.Value
	valid   bool
}

func embeddedField(value reflect.Value, path []int) reflect.Value {
	for _, index := range path {
		for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
			value = value.Elem()
		}
		if value.Kind() != reflect.Struct || index < 0 || index >= value.NumField() || !value.Type().Field(index).Anonymous {
			return reflect.Value{}
		}
		value = value.Field(index)
	}
	return value
}

func nativeReceiver(value reflect.Value) promotedReceiver {
	native := reflect.TypeFor[*nats.Conn]()
	if value.IsValid() && value.Type() == native.Elem() && value.CanAddr() {
		value = value.Addr()
	}
	if !value.IsValid() || value.Type() != native {
		return promotedReceiver{}
	}
	held := value.Convert(native)
	return promotedReceiver{pointer: held.Pointer(), held: held, valid: true}
}

// CapturePromotedReceiver snapshots the native endpoint of a typed promotion path.
// Capture it where Go loads the receiver: when a method value is saved, or after a direct call's arguments are evaluated.
// A path that ends at an embedded interface needs CaptureDispatchedReceiver.
func CapturePromotedReceiver(receiver any, fieldPath []int) any {
	return nativeReceiver(embeddedField(reflect.ValueOf(receiver), fieldPath))
}

type promotion struct {
	receiver reflect.Type
	method   string
}

var promotions = struct {
	sync.RWMutex
	by map[promotion][]int
}{by: map[promotion][]int{}}

func promotes(receiver reflect.Type, fieldPath []int) bool {
	for _, index := range fieldPath {
		if receiver.Kind() == reflect.Pointer {
			receiver = receiver.Elem()
		}
		if receiver.Kind() != reflect.Struct || index < 0 || index >= receiver.NumField() || !receiver.Field(index).Anonymous {
			return false
		}
		receiver = receiver.Field(index).Type
	}
	native := reflect.TypeFor[*nats.Conn]()
	return len(fieldPath) > 0 && (receiver == native || receiver == native.Elem() || receiver.Kind() == reflect.Interface)
}

// RegisterNativePromotion records the embedded fields that promote a publication method in one exact type.
// witness is either a reflect.Type or a nil pointer to the type, so a type and a pointer to it have separate registrations.
// fieldPath ends at the native connection or at an embedded interface that dispatches again.
// A type that declares the method, or promotes one that another type declares, must not be registered:
// that method's own publication would then lose its Raw attempt to the outer call.
// A registration without that proof, or a second path for one type and method, invalidates the binding.
func RegisterNativePromotion(witness any, method string, fieldPath []int) bool {
	receiver, reflected := witness.(reflect.Type)
	if !reflected {
		if pointer := reflect.TypeOf(witness); pointer != nil && pointer.Kind() == reflect.Pointer {
			receiver = pointer.Elem()
		}
	}
	if receiver != nil && nativeMethod(method) && promotes(receiver, fieldPath) {
		key := promotion{receiver, method}
		promotions.Lock()
		held, registered := promotions.by[key]
		if !registered {
			promotions.by[key] = slices.Clone(fieldPath)
		}
		promotions.Unlock()
		if !registered || slices.Equal(held, fieldPath) {
			return true
		}
	}
	sourceMaps.Lock()
	defer sourceMaps.Unlock()
	sourceMaps.invalid = true
	return false
}

type dispatchedReceiver struct {
	held   reflect.Value
	method string
}

// CaptureDispatchedReceiver snapshots the dynamic value on which an interface method is called.
// staticPath leads from receiver to an embedded interface and is nil for the interface itself.
// The value's promoted fields are read by NativePromotedPublication, as Go reads them when the method runs.
func CaptureDispatchedReceiver(receiver any, staticPath []int, method string) any {
	value := embeddedField(reflect.ValueOf(receiver), staticPath)
	if value.Kind() == reflect.Interface {
		value = value.Elem()
	}
	return dispatchedReceiver{held: value, method: method}
}

func (dispatched dispatchedReceiver) endpoint() promotedReceiver {
	value := dispatched.held
	for value.IsValid() {
		if endpoint := nativeReceiver(value); endpoint.valid {
			return endpoint
		}
		promotions.RLock()
		fieldPath, registered := promotions.by[promotion{value.Type(), dispatched.method}]
		promotions.RUnlock()
		if !registered {
			break
		}
		value = embeddedField(value, fieldPath)
		if value.Kind() == reflect.Interface {
			value = value.Elem()
		}
	}
	return promotedReceiver{}
}

// NativePublication snapshots evaluated native operands before the original call.
// Its restoration must be deferred around that call, including panic and Goexit.
func NativePublication(conn *nats.Conn, subject, method string) func() {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return func() {}
	}
	return nativePublication(conn, promotedReceiver{}, subject, method, callers(1))
}

// NativePromotedPublication records a native call reached through embedded fields.
// A statically captured endpoint uses nil fieldPath and is never resolved through its holder again.
// A dispatched receiver without a registered native connection records nothing:
// its method's own instrumented body publishes, or Go returns the nil receiver's error or panic.
func NativePromotedPublication(receiver any, fieldPath []int, subject, method string) func() {
	if os.Getenv(sitesVariable) == "" {
		return func() {}
	}
	var endpoint promotedReceiver
	switch receiver := receiver.(type) {
	case promotedReceiver:
		endpoint = receiver
	case dispatchedReceiver:
		if endpoint = receiver.endpoint(); endpoint.pointer == 0 {
			return func() {}
		}
	default:
		endpoint = nativeReceiver(embeddedField(reflect.ValueOf(receiver), fieldPath))
	}
	return nativePublication(nil, endpoint, subject, method, callers(1))
}

func nativePublication(conn *nats.Conn, endpoint promotedReceiver, subject, method string, pcs []uintptr) func() {
	owner := goroutine()
	executions.Lock()
	state := executions.by[owner]
	attempts := selectedAttempts(state, owner)
	for _, attempt := range attempts {
		attempt.decided = true
	}
	executions.Unlock()
	var activation publicationActivation
	armPublication(&activation, nil)
	native, restore := beginNative("publication")
	end := restore
	restore = func() {
		disarmPublication(&activation)
		end()
	}
	if endpoint.held.IsValid() {
		end := restore
		restore = func() {
			end()
			runtime.KeepAlive(endpoint.held)
		}
	}
	if len(attempts) == 0 {
		return restore
	}
	segment := logicalSegment(pcs, "publication")
	path := newEvidence(segment, state, native.id, nativeID(native.before))
	var direct uint64
	if conn != nil {
		direct = connectionFor(conn).id
	}
	publication := Publication{ID: nextEvidence.Add(1), Native: native.id, Segment: segment.ID,
		Application: path.Application, Subject: subject, Method: method, Connection: direct}
	for _, attempt := range attempts {
		actual := publication
		actual.Attempt = attempt.id
		matches := attempt.conn == conn
		if conn == nil {
			matches = endpoint.valid && endpoint.pointer != 0 && endpoint.pointer == reflect.ValueOf(attempt.conn).Pointer()
		}
		switch {
		case len(attempts) > 1:
			actual.Refusal = "ambiguous_raw_activation"
		case !nativeMethod(method):
			actual.Refusal = "unknown_native_method"
		case conn == nil && !endpoint.valid:
			actual.Refusal = "invalid_promoted_receiver"
		case !matches:
			actual.Refusal = "connection_mismatch"
		case attempt.subject != subject:
			actual.Refusal = "subject_mismatch"
		default:
			if conn == nil {
				actual.Connection = attempt.candidate.evidence.Connection
			}
			actual.Matched = true
			requests.Lock()
			activation.candidate = attempt.candidate
			requests.Unlock()
		}
		proof := appendEvidence(attempt.candidate.evidence, path)
		proof.Publication = &actual
		write(attempt.candidate.path, record{ID: attempt.candidate.id, Event: "evidence", Evidence: proof})
	}
	return restore
}
