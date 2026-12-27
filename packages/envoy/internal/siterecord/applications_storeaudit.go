//go:build storeaudit

package siterecord

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Root is the binary root set by the declared link before package initialization.
var Root string

// Prelink is the canonical input identity set before transformed packages initialize.
var Prelink string

var nextEvidence atomic.Uint64

var sourceMaps = struct {
	sync.Mutex
	binding Binding
	invalid bool
	callers map[RequestCaller]bool
}{callers: map[RequestCaller]bool{}}

// RegisterSourceMap binds generated request positions to this linked binary.
// Empty fields use the identities supplied before dependent-package initialization.
func RegisterSourceMap(binding Binding, callers []RequestCaller) bool {
	if binding.Root == "" {
		binding.Root = Root
	}
	if binding.Prelink == "" {
		binding.Prelink = Prelink
	}
	sourceMaps.Lock()
	defer sourceMaps.Unlock()
	if binding.Root == "" || binding.Prelink == "" || Root != "" && Root != binding.Root || Prelink != "" && Prelink != binding.Prelink ||
		sourceMaps.binding != (Binding{}) && sourceMaps.binding != binding {
		sourceMaps.invalid = true
	}
	if sourceMaps.binding == (Binding{}) {
		sourceMaps.binding = binding
	}
	for _, caller := range callers {
		if caller.File == "" || caller.Line <= 0 || caller.Method != "RequestWithContext" {
			sourceMaps.invalid = true
		} else {
			sourceMaps.callers[caller] = true
		}
	}
	return !sourceMaps.invalid
}

func currentBinding() (Binding, bool) {
	sourceMaps.Lock()
	defer sourceMaps.Unlock()
	binding := sourceMaps.binding
	if binding.Root == "" {
		binding.Root = Root
	}
	if binding.Prelink == "" {
		binding.Prelink = Prelink
	}
	valid := !sourceMaps.invalid && binding.Root != "" && binding.Prelink != "" &&
		(Root == "" || Root == binding.Root) && (Prelink == "" || Prelink == binding.Prelink)
	return binding, valid
}

func mappedRequestCaller(location string) bool {
	fields := strings.Fields(location)
	if len(fields) == 0 {
		return false
	}
	file, number, ok := strings.Cut(fields[0], ":")
	if !ok {
		return false
	}
	line, err := strconv.Atoi(number)
	if err != nil {
		return false
	}
	sourceMaps.Lock()
	defer sourceMaps.Unlock()
	return !sourceMaps.invalid && sourceMaps.binding.Root != "" && sourceMaps.binding.Prelink != "" &&
		sourceMaps.callers[RequestCaller{File: file, Line: line, Method: "RequestWithContext"}]
}

type applicationNode struct {
	wire     Application
	segment  FrameSegment
	parent   *applicationNode
	creation *ancestry
	adoption *adoption
	depth    int
}

type ancestry struct {
	segment     FrameSegment
	pcs         []uintptr
	application *applicationNode
	adoption    *adoption
	native      *nativeScope
	depth       int
}

type adoption struct {
	kind        string
	captured    *ancestry
	application *applicationNode
}

type nativeScope struct {
	id     uint64
	owner  uint64
	ended  bool
	kind   string
	before *nativeScope
}

type execution struct {
	application *applicationNode
	adoption    *adoption
	native      *nativeScope
}

var executions = struct {
	sync.Mutex
	by       map[uint64]execution
	attempts map[uint64][]*rawAttempt
}{by: map[uint64]execution{}, attempts: map[uint64][]*rawAttempt{}}

func currentExecution() execution {
	id := goroutine()
	executions.Lock()
	defer executions.Unlock()
	return executions.by[id]
}

func setExecution(id uint64, state execution) {
	if state == (execution{}) {
		delete(executions.by, id)
	} else {
		executions.by[id] = state
	}
}

func applicationID(application *applicationNode) uint64 {
	if application == nil {
		return 0
	}
	return application.wire.ID
}

func nativeID(native *nativeScope) uint64 {
	if native == nil {
		return 0
	}
	return native.id
}

func executionApplication(state execution) *applicationNode {
	if state.application != nil {
		return state.application
	}
	if state.adoption != nil && state.adoption.captured != nil {
		return state.adoption.captured.application
	}
	return nil
}

func logicalSegment(pcs []uintptr, kind string) FrameSegment {
	return segmentOf(framesOf(pcs), kind)
}

func segmentOf(frames []frame, kind string) FrameSegment {
	segment := FrameSegment{ID: nextEvidence.Add(1), Kind: kind, Complete: true, Frames: make([]LogicalFrame, len(frames))}
	for i, frame := range frames {
		segment.Frames[i] = LogicalFrame{Index: i, Function: frame.Function, File: frame.File, Line: frame.Line}
	}
	return segment
}

const maxAncestryDepth = 128

func captured(state execution, pcs []uintptr, kind string) *ancestry {
	ancestor := &ancestry{segment: logicalSegment(pcs, kind), pcs: pcs, application: executionApplication(state), adoption: state.adoption, native: state.native, depth: 1}
	if ancestor.application != nil {
		ancestor.depth += ancestor.application.depth
	}
	if state.adoption != nil && state.adoption.captured != nil {
		ancestor.depth = max(ancestor.depth, state.adoption.captured.depth+1)
	}
	if ancestor.depth > maxAncestryDepth {
		ancestor.segment.Complete = false
		ancestor.application, ancestor.adoption, ancestor.native = nil, nil, nil
		ancestor.depth = 1
	}
	return ancestor
}

// Token carries immutable caller and application ancestry, never a physical candidate.
type Token struct{ ancestry *ancestry }

func captureToken(pcs []uintptr) Token {
	id := goroutine()
	executions.Lock()
	state := executions.by[id]
	executions.Unlock()
	return Token{ancestry: captured(state, pcs, "capture")}
}

// Capture retains creation ancestry without keeping its applications active.
func Capture() Token {
	if os.Getenv(sitesVariable) == "" {
		return Token{}
	}
	return captureToken(callers(1))
}

// Spawn retains the callers and application ancestry of a goroutine launch.
func Spawn() Token {
	if os.Getenv(sitesVariable) == "" {
		return Token{}
	}
	return captureToken(callers(1))
}

// Adopt installs token's immutable ancestry until the returned restoration runs.
func (token Token) Adopt() func() {
	if token.ancestry == nil {
		return func() {}
	}
	id := goroutine()
	executions.Lock()
	before := executions.by[id]
	after := before
	after.adoption = &adoption{kind: "adopt", captured: token.ancestry, application: before.application}
	after.native = token.ancestry.native
	setExecution(id, after)
	executions.Unlock()
	return func() {
		executions.Lock()
		setExecution(id, before)
		executions.Unlock()
	}
}

func adoptedCallers(state execution) []uintptr {
	if state.adoption == nil || state.adoption.captured == nil {
		return nil
	}
	var pcs []uintptr
	for held := state.adoption; held != nil && held.captured != nil; held = held.captured.adoption {
		pcs = append(pcs, held.captured.pcs...)
	}
	return pcs
}

func adopted() []uintptr {
	return adoptedCallers(currentExecution())
}

// Enter starts one execution of a transformed native-bearing function body.
func Enter(entry string) func() {
	if os.Getenv(sitesVariable) == "" {
		return func() {}
	}
	return beginApplication(entry, "", Token{}, callers(1))
}

// Invoke starts a fresh callable-origin invocation with its creation ancestry.
func Invoke(origin string, creation Token) func() {
	if os.Getenv(sitesVariable) == "" {
		return func() {}
	}
	return beginApplication("", origin, creation, callers(1))
}

func beginApplication(entry, origin string, creation Token, pcs []uintptr) func() {
	id := goroutine()
	binding, _ := currentBinding()
	segment := logicalSegment(pcs, "application")
	executions.Lock()
	before := executions.by[id]
	parent := executionApplication(before)
	if parent == nil && creation.ancestry != nil {
		parent = creation.ancestry.application
	}
	app := &applicationNode{wire: Application{ID: nextEvidence.Add(1), Parent: applicationID(parent), Entry: entry, Origin: origin,
		Segment: segment.ID, Native: nativeID(before.native), Root: binding.Root, Prelink: binding.Prelink},
		segment: segment, parent: parent, creation: creation.ancestry, adoption: before.adoption, depth: 1}
	if parent != nil {
		app.depth += parent.depth
	}
	if creation.ancestry != nil {
		app.depth = max(app.depth, creation.ancestry.depth+1)
	}
	if before.adoption != nil && before.adoption.captured != nil {
		app.depth = max(app.depth, before.adoption.captured.depth+1)
	}
	after := before
	after.application = app
	setExecution(id, after)
	executions.Unlock()
	return func() {
		executions.Lock()
		for _, attempt := range executions.attempts[app.wire.ID] {
			attempt.native.ended = true
			attempt.ended = true
		}
		delete(executions.attempts, app.wire.ID)
		restored := before
		for restored.native != nil && restored.native.owner == id && restored.native.ended {
			restored.native = restored.native.before
		}
		setExecution(id, restored)
		executions.Unlock()
	}
}

type evidenceBuilder struct {
	proof    *Evidence
	apps     map[uint64]bool
	segments map[uint64]bool
	joins    map[uint64]bool
}

func newEvidence(segment FrameSegment, state execution, native, previous uint64) *Evidence {
	binding, valid := currentBinding()
	proof := &Evidence{Version: EvidenceVersion, Root: binding.Root, Prelink: binding.Prelink, Valid: valid, Native: native,
		PreviousNative: previous, Segment: segment.ID, Application: applicationID(executionApplication(state))}
	builder := evidenceBuilder{proof: proof, apps: map[uint64]bool{}, segments: map[uint64]bool{}, joins: map[uint64]bool{}}
	builder.addSegment(segment)
	builder.addApplication(executionApplication(state))
	builder.addAdoption(state.adoption, segment.ID)
	return proof
}

func (builder *evidenceBuilder) addSegment(segment FrameSegment) {
	if builder.segments[segment.ID] {
		return
	}
	builder.segments[segment.ID] = true
	builder.proof.Segments = append(builder.proof.Segments, segment)
	if !segment.Complete {
		builder.proof.Valid = false
	}
}

func (builder *evidenceBuilder) addApplication(app *applicationNode) {
	if app == nil || builder.apps[app.wire.ID] {
		return
	}
	builder.apps[app.wire.ID] = true
	builder.addApplication(app.parent)
	builder.addSegment(app.segment)
	builder.proof.Applications = append(builder.proof.Applications, app.wire)
	builder.addAdoption(app.adoption, app.segment.ID)
	if app.creation != nil {
		builder.addAncestry(app.creation)
		builder.proof.Joins = append(builder.proof.Joins, AncestryJoin{ID: app.wire.ID, Kind: "creation", From: app.segment.ID,
			To: app.creation.segment.ID, Application: app.wire.ID, Ancestor: applicationID(app.creation.application)})
	}
}

func (builder *evidenceBuilder) addAncestry(ancestor *ancestry) {
	if ancestor == nil || builder.segments[ancestor.segment.ID] {
		return
	}
	builder.addSegment(ancestor.segment)
	builder.addApplication(ancestor.application)
	builder.addAdoption(ancestor.adoption, ancestor.segment.ID)
}

func (builder *evidenceBuilder) addAdoption(held *adoption, from uint64) {
	if held == nil || held.captured == nil || builder.joins[from] {
		return
	}
	builder.joins[from] = true
	builder.addAncestry(held.captured)
	builder.addApplication(held.application)
	builder.proof.Joins = append(builder.proof.Joins, AncestryJoin{ID: from, Kind: held.kind, From: from,
		To: held.captured.segment.ID, Application: applicationID(held.application), Ancestor: applicationID(held.captured.application)})
}

func appendEvidence(before, after *Evidence) *Evidence {
	merged := *before
	merged.Applications = append([]Application(nil), before.Applications...)
	merged.Segments = append([]FrameSegment(nil), before.Segments...)
	merged.Joins = append([]AncestryJoin(nil), before.Joins...)
	builder := evidenceBuilder{proof: &merged, apps: map[uint64]bool{}, segments: map[uint64]bool{}, joins: map[uint64]bool{}}
	for _, app := range before.Applications {
		builder.apps[app.ID] = true
	}
	for _, segment := range before.Segments {
		builder.segments[segment.ID] = true
	}
	for _, join := range before.Joins {
		builder.joins[join.ID] = true
	}
	for _, app := range after.Applications {
		if !builder.apps[app.ID] {
			merged.Applications = append(merged.Applications, app)
			builder.apps[app.ID] = true
		}
	}
	for _, segment := range after.Segments {
		builder.addSegment(segment)
	}
	for _, join := range after.Joins {
		if !builder.joins[join.ID] {
			merged.Joins = append(merged.Joins, join)
			builder.joins[join.ID] = true
		}
	}
	merged.Valid = merged.Valid && after.Valid && merged.Root == after.Root && merged.Prelink == after.Prelink
	return &merged
}
