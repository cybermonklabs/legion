// Package storeaudit attributes recorded requests from the generated evidence of the build that sent
// them, holds each build and report to one manifest, and compares the reports of paired runs.
package storeaudit

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/storesites"
)

// Frame is a recorded runtime frame, outward from the request's callee.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// Record is the attribution input of one confirmed request: its candidate's id, subject and native
// frames, and the last evidence of that candidate in its process's record file (MergeEvidence).
type Record struct {
	ID          uint64
	Subject     string
	Store       string
	Verb        storesites.Verb
	Frames      []Frame
	Evidence    *siterecord.Evidence
	Description string
}

// AttributionFiles are the build artifacts one root's attribution is bound to.
type AttributionFiles struct {
	Index    string
	Map      string
	Manifest string
	Original string
	Tagged   string
}

type callable struct {
	pkg, function string
}

type nativeOperation struct {
	callable
	method storesites.Method
}

// expression is an original call or callable value, by its position.
type expression struct {
	pkg    string
	origin storesites.Origin
}

func expressionOf(source storesites.Source) expression {
	return expression{source.Package, source.Origin}
}

type indexedSite struct {
	function    string
	keys        map[string]storesites.SiteKey
	verbs       []storesites.Verb
	role        storesites.Role
	nativeCalls []string
}

// Attributor holds the immutable lookups of one root's verified index and source map.
type Attributor struct {
	root, prelink string
	packages      map[string]bool
	sites         map[expression][]*indexedSite
	helpers       map[expression][]*storesites.HelperEntry
	bindings      map[storesites.Source][]storesites.Source
	entries       map[string]*storesites.GeneratedEntry
	calls         map[storesites.GeneratedPosition]*storesites.GeneratedApplication
	origins       map[string]*storesites.GeneratedOrigin
	// adapters are the positions that generated code runs at in an original callable's place, each with
	// the original expression it stands at.
	adapters map[storesites.GeneratedPosition]expression
	// recorded are the entries whose body records each of its own executions.
	recorded   map[string]bool
	native     map[callable]string
	wrappers   map[callable]string
	targets    map[callable]string
	operations map[string]nativeOperation
}

const (
	legacyAPI   = "github.com/nats-io/nats.go"
	modernAPI   = "github.com/nats-io/nats.go/jetstream"
	recorderAPI = "github.com/sjawhar/envoy/internal/siterecord"

	// The instrumenter names each generated position's original file under generatedRoot, and each
	// entry of its own wrappers, launchers and publication literals by adapterEntry.
	generatedRoot = "/storeaudit.generated/"
	adapterEntry  = "adapter-entry:"
	packageLevel  = "package-level"

	panicFrame = "runtime.gopanic"
)

// LoadAttributor reads the artifacts of one root and refuses any that the manifest does not bind to
// the original sources at sourceRoot and to both finished binaries.
func LoadAttributor(files AttributionFiles, sourceRoot string, list storesites.List, selection storesites.Selection) (*Attributor, error) {
	index, err := storesites.ReadIndex(files.Index, sourceRoot, list, selection)
	if err != nil {
		return nil, err
	}
	manifest, err := ReadBuildManifest(files.Manifest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(files.Map)
	if err != nil {
		return nil, fmt.Errorf("read generated source map: %w", err)
	}
	var generated storesites.GeneratedMap
	if err := decodeJSON(data, &generated); err != nil {
		return nil, fmt.Errorf("decode generated source map: %w", err)
	}
	if err := manifest.VerifyArtifacts(generated.Root, files.Index, files.Map, files.Original, files.Tagged); err != nil {
		return nil, err
	}
	return NewAttributor(index, &generated, manifest)
}

// NewAttributor prepares the lookups of generated's root from an index already verified against its
// sources (storesites.ReadIndex).
func NewAttributor(index *storesites.Index, generated *storesites.GeneratedMap, manifest *BuildManifest) (*Attributor, error) {
	if index == nil || index.Version != storesites.IndexVersion {
		return nil, fmt.Errorf("semantic index is missing or has an unsupported version")
	}
	if generated == nil {
		return nil, fmt.Errorf("generated source map is missing")
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	if err := manifest.verifyMap(*generated); err != nil {
		return nil, err
	}
	at := slices.IndexFunc(index.Roots, func(root storesites.RootDescriptor) bool { return root.Root == generated.Root })
	if at < 0 {
		return nil, fmt.Errorf("semantic index has no root %q", generated.Root)
	}
	out := &Attributor{
		root: generated.Root, prelink: generated.Prelink, packages: map[string]bool{},
		sites: map[expression][]*indexedSite{}, helpers: map[expression][]*storesites.HelperEntry{}, bindings: map[storesites.Source][]storesites.Source{},
		entries: map[string]*storesites.GeneratedEntry{}, calls: map[storesites.GeneratedPosition]*storesites.GeneratedApplication{},
		origins: map[string]*storesites.GeneratedOrigin{}, recorded: map[string]bool{}, adapters: map[storesites.GeneratedPosition]expression{},
		native: map[callable]string{}, wrappers: map[callable]string{}, targets: map[callable]string{}, operations: map[string]nativeOperation{},
	}
	for _, method := range storesites.Methods {
		receiver, wrapper := nativeReceiver(method)
		if receiver == "" {
			continue
		}
		call := method.Call()
		target := callable{method.Package, method.Type + "." + method.Name}
		out.operations[call] = nativeOperation{target, method}
		out.targets[target] = call
		out.native[callable{method.Package, "(*" + receiver + ")." + method.Name}] = call
		if wrapper != "" {
			out.wrappers[callable{recorderAPI, wrapper + "." + method.Name}] = call
			out.wrappers[callable{recorderAPI, "(*" + wrapper + ")." + method.Name}] = call
		}
	}
	for _, pkg := range index.Roots[at].Packages {
		out.packages[pkg] = true
	}
	for _, binding := range index.Roots[at].Interfaces {
		method := normal(binding.Method)
		for _, implementation := range binding.Implementations {
			out.bindings[method] = append(out.bindings[method], normal(implementation))
		}
	}
	if err := out.addSites(index); err != nil {
		return nil, err
	}
	if err := out.addMap(generated); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *Attributor) addSites(index *storesites.Index) error {
	for _, site := range index.Sites {
		if site.Package == "" || site.Function == "" || site.Call == "" || !validOrigin(site.Origin) || len(site.Keys) == 0 || len(site.Verbs) == 0 {
			return fmt.Errorf("semantic index has an incomplete obligation for %s %s %s", site.Package, site.Function, site.Call)
		}
		if site.Role != "" && site.Role != storesites.RoleObjectReceiver && site.Role != storesites.RoleObjectLink {
			return fmt.Errorf("semantic index has an invalid obligation role %q", site.Role)
		}
		if _, native := a.operations[site.Call]; len(site.NativeCalls) == 0 && (site.NativeAPI != "" || site.Role != "" || native) {
			return fmt.Errorf("semantic index lacks native operations for %s %s", site.Package, site.Function)
		}
		for _, call := range site.NativeCalls {
			operation, ok := a.operations[call]
			if !ok || operation.method.Package != site.NativeAPI {
				return fmt.Errorf("semantic index has an invalid native operation for %s %s", site.Package, site.Function)
			}
		}
		keys := make(map[string]storesites.SiteKey, len(site.Keys))
		for _, matched := range site.Keys {
			if matched.Package != site.Package || matched.Function != site.Function || matched.Call != site.Call {
				return fmt.Errorf("semantic index key %s does not belong to its origin", matched)
			}
			if previous, exists := keys[matched.Store]; exists && previous != matched {
				return fmt.Errorf("semantic index has ambiguous obligations for %s", matched.Store)
			}
			keys[matched.Store] = matched
		}
		at := expression{site.Package, site.Origin}
		a.sites[at] = append(a.sites[at], &indexedSite{function: canonicalFunction(site.Function), keys: keys, verbs: site.Verbs, role: site.Role, nativeCalls: site.NativeCalls})
	}
	for i := range index.Entries {
		helper := &index.Entries[i]
		if !validSource(helper.Source) || helper.Call == "" {
			return fmt.Errorf("semantic index has an incomplete helper entry %q", helper.Call)
		}
		for _, origin := range helper.Origins {
			if !validSource(origin) || !sameCallable(origin, helper.Source) {
				return fmt.Errorf("semantic index helper entry %s has a request of another function", helper.Call)
			}
			at := expressionOf(origin)
			a.helpers[at] = append(a.helpers[at], helper)
		}
	}
	return nil
}

func (a *Attributor) addMap(generated *storesites.GeneratedMap) error {
	for i := range generated.Entries {
		entry := &generated.Entries[i]
		// An adapter stands for the callable it applies, which for a nats.go method has no original place.
		adapter := strings.HasPrefix(entry.ID, adapterEntry)
		if entry.ID == "" || a.entries[entry.ID] != nil || entry.Source.Package == "" || entry.Source.Function == "" || !adapter && !validOrigin(entry.Source.Origin) {
			return fmt.Errorf("generated source map has an incomplete or repeated entry %q", entry.ID)
		}
		a.entries[entry.ID] = entry
	}
	named, stood, sends := map[string]bool{}, map[expression]bool{}, map[string]bool{}
	for i := range generated.Applications {
		call := &generated.Applications[i]
		if call.ID == "" || named[call.ID] || !validSource(call.Source) || a.entries[call.Entry] == nil || !validKind(call.Kind) {
			return fmt.Errorf("generated source map has an incomplete or repeated application %q", call.ID)
		}
		named[call.ID] = true
		if !strings.HasPrefix(call.Position.File, generatedRoot) || call.Position.Line < 1 || a.calls[call.Position] != nil {
			return fmt.Errorf("generated source map application %s has no position of its own", call.ID)
		}
		for _, implementation := range call.Implementations {
			if !slices.Contains(a.bindings[normal(call.Target)], normal(implementation)) {
				return fmt.Errorf("generated source map application %s has an implementation root %s does not bind", call.ID, a.root)
			}
		}
		a.calls[call.Position] = call
		if entry := a.entries[call.Entry]; strings.HasPrefix(entry.ID, adapterEntry) {
			at := expressionOf(call.Source)
			a.adapters[call.Position], a.adapters[entry.Position], stood[at] = at, at, true
		}
	}
	for i := range generated.Applications {
		call := &generated.Applications[i]
		target := callable{call.Target.Package, canonicalFunction(call.Target.Function)}
		// An interface can hold a connection, and only a call that can publish through one has an adapter.
		publishes := stood[expressionOf(call.Source)] && (call.Kind == storesites.ApplicationInterface || call.Kind == storesites.ApplicationDefer)
		if publishes || a.targets[target] != "" || rawTransport(target) || target == (callable{recorderAPI, "Raw"}) {
			sends[call.Entry] = true
		}
	}
	created := map[storesites.Source]bool{}
	for i := range generated.Origins {
		origin := &generated.Origins[i]
		if origin.ID == "" || a.origins[origin.ID] != nil || !validSource(origin.Source) || a.entries[origin.Entry] == nil || !validKind(origin.Kind) {
			return fmt.Errorf("generated source map has an incomplete or repeated origin %q", origin.ID)
		}
		a.origins[origin.ID] = origin
		if origin.Kind == storesites.ApplicationCallback {
			created[normal(origin.Target)] = true
		}
	}
	// The instrumenter places a body that records its executions, and a literal that records its
	// creation, which records its executions too only where it sends a request itself.
	for id, entry := range a.entries {
		if !strings.HasPrefix(id, adapterEntry) && entry.Position != (storesites.GeneratedPosition{}) {
			a.recorded[id] = sends[id] || !created[normal(entry.Source)]
		}
	}
	return nil
}

func validKind(kind storesites.ApplicationKind) bool {
	switch kind {
	case storesites.ApplicationDirect, storesites.ApplicationValue, storesites.ApplicationInterface,
		storesites.ApplicationGo, storesites.ApplicationDefer, storesites.ApplicationCallback:
		return true
	}
	return false
}

func nativeReceiver(method storesites.Method) (receiver, wrapper string) {
	switch method.Type {
	case "JetStreamManager", "JetStream", "KeyValueManager", "ObjectStoreManager", "StreamManager":
		if method.Package == legacyAPI {
			return "js", "recordedContext"
		}
		return "jetStream", "recordedJetStream"
	case "KeyValue":
		if method.Package == legacyAPI {
			return "kvs", "recordedKeyValue"
		}
		return "kvs", "recordedBucket"
	case "ObjectStore":
		return "obs", ""
	case "Stream":
		return "stream", "recordedStream"
	}
	return "", ""
}

func rawTransport(target callable) bool {
	if target.pkg != legacyAPI {
		return false
	}
	switch target.function {
	case "(*Conn).Request", "(*Conn).RequestWithContext", "(*Conn).RequestMsg", "(*Conn).RequestMsgWithContext",
		"(*Conn).Publish", "(*Conn).PublishRequest", "(*Conn).PublishMsg":
		return true
	}
	return false
}

func validOrigin(origin storesites.Origin) bool {
	return origin.Path != "" && origin.Line > 0 && origin.Column > 0
}

func validSource(source storesites.Source) bool {
	return source.Package != "" && source.Function != "" && validOrigin(source.Origin)
}

func normal(source storesites.Source) storesites.Source {
	source.Function = canonicalFunction(source.Function)
	return source
}

func sameCallable(first, second storesites.Source) bool {
	return first.Package == second.Package && canonicalFunction(first.Function) == canonicalFunction(second.Function)
}

var (
	literalSuffix   = regexp.MustCompile(`\.func([0-9]+)\b`)
	literalFrame    = regexp.MustCompile(`\.[0-9]+$`)
	compilerWrapper = regexp.MustCompile(`\.(gowrap|deferwrap)[0-9]+$`)
	// rangeBody is how the compiler names the closure it makes of a range-over-func loop's body,
	// which source declares in the function that holds the loop.
	rangeBody = regexp.MustCompile(`-range[0-9]+`)
)

func canonicalFunction(function string) string {
	if strings.Contains(function, "[") {
		var out strings.Builder
		depth := 0
		for _, ch := range function {
			switch ch {
			case '[':
				depth++
			case ']':
				if depth > 0 {
					depth--
				}
			default:
				if depth == 0 {
					out.WriteRune(ch)
				}
			}
		}
		function = out.String()
	}
	return literalSuffix.ReplaceAllString(function, ".$1")
}

func (a *Attributor) frameCallable(function string) callable {
	slash := strings.LastIndexByte(function, '/')
	dot := strings.IndexByte(function[slash+1:], '.')
	if dot < 0 {
		return callable{}
	}
	pkg, name := function[:slash+1+dot], function[slash+1+dot+1:]
	pkg, err := url.PathUnescape(pkg)
	if err != nil {
		return callable{}
	}
	if pkg == "main" {
		pkg = a.root
	}
	return callable{pkg, canonicalFunction(name)}
}

func nativeEntry(function string) string {
	if dot := strings.Index(function, ")."); dot >= 0 {
		method := dot + 2
		if end := strings.IndexByte(function[method:], '.'); end >= 0 {
			return function[:method+end]
		}
	}
	return function
}

func compilerFrame(function string) bool {
	return strings.HasSuffix(function, "-fm") || compilerWrapper.MatchString(function)
}

func requestFrame(frame callable) bool {
	return frame.pkg == legacyAPI || frame.pkg == modernAPI || frame.pkg == recorderAPI
}

// pastRequest is the index of the first frame outside the nats.go and recorder frames that a request
// was sent through.
func (a *Attributor) pastRequest(frames []Frame) int {
	for i, frame := range frames {
		if !compilerFrame(frame.Function) && !requestFrame(a.frameCallable(frame.Function)) {
			return i
		}
	}
	return len(frames)
}

// nativeRequest reads the frames a request was sent through: their callables, the register's method
// that its caller applied and whether it is a raw observation. They are evidence apart from the
// generated map: a mapped expression proves no operation, API or role.
func (a *Attributor) nativeRequest(frames []Frame) (through []callable, native string, raw bool) {
	for _, frame := range frames {
		current := a.frameCallable(frame.Function)
		if !requestFrame(current) {
			continue
		}
		// Scope capture can repeat recorder wrappers without adding a native invocation.
		if current.pkg != recorderAPI {
			through = append(through, current)
			if call := a.native[callable{current.pkg, nativeEntry(current.function)}]; call != "" {
				native = call
			}
			continue
		}
		raw = raw || current.function == "Raw"
		if call := a.wrappers[current]; call != "" && native != "" && a.operations[call].method.Package == a.operations[native].method.Package {
			native = call
		}
	}
	return through, native, raw
}

func objectRole(nativeAPI string, verb storesites.Verb, frames []callable) (storesites.Role, bool) {
	if verb != storesites.VerbInfo && verb != storesites.VerbMsgGet {
		return "", false
	}
	recursive := "(*obs).Get"
	if nativeAPI == modernAPI {
		recursive = "(*obs).get"
	}
	depth := 0
	for _, frame := range frames {
		if frame.pkg == nativeAPI && frame.function == recursive {
			depth++
		}
	}
	if depth == 0 {
		return "", false
	}
	if verb == storesites.VerbInfo || depth > 1 {
		return storesites.RoleObjectLink, true
	}
	return storesites.RoleObjectReceiver, true
}

// Attribute resolves the confirmed requests of one process start to the obligations that each one's
// own evidence proves. The descriptions it returns are of requests that no listed site sent. A
// request whose evidence is missing or conflicts fails the whole call, with no keys.
func (a *Attributor) Attribute(mainPackage string, records []Record) (map[storesites.SiteKey]bool, []string, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("semantic index is required for attribution")
	}
	if mainPackage != a.root {
		return nil, nil, fmt.Errorf("the source map of root %q attributes no request of %q", a.root, mainPackage)
	}
	reached := map[storesites.SiteKey]bool{}
	attempts, publications := map[uint64]bool{}, map[uint64]bool{}
	named := startRecords{map[uint64]siterecord.Application{}, map[uint64]siterecord.FrameSegment{}, map[uint64]siterecord.AncestryJoin{}}
	var unlisted []string
	for i := range records {
		record := &records[i]
		sent, err := a.prove(record)
		if err == nil {
			err = named.add(record.Evidence)
		}
		if err == nil && sent.publication != nil {
			if attempts[sent.publication.Attempt] || publications[sent.publication.ID] {
				err = fmt.Errorf("another request already used raw attempt %d or its publication %d", sent.publication.Attempt, sent.publication.ID)
			}
			attempts[sent.publication.Attempt], publications[sent.publication.ID] = true, true
		}
		if err == nil && len(sent.keys) == 0 && sent.foreign {
			err = fmt.Errorf("its native operation is none that the site it ran sends")
		}
		if err != nil {
			return nil, nil, fmt.Errorf("attribute candidate %d on %s: %w", record.ID, record.Store, err)
		}
		if len(sent.keys) > 0 {
			maps.Copy(reached, sent.keys)
			continue
		}
		description := record.Description
		if description == "" {
			description = fmt.Sprintf("%s on %v", record.Store, record.Frames)
		}
		if !slices.Contains(unlisted, description) {
			unlisted = append(unlisted, description)
		}
	}
	return reached, unlisted, nil
}

// request is the proof of one confirmed request.
type request struct {
	a           *Attributor
	n           *ancestry
	record      *Record
	native      string
	publication *siterecord.Publication
	role        storesites.Role
	roleKnown   bool
	keys        map[storesites.SiteKey]bool
	// foreign is whether the request ran a listed site that sends another native operation.
	foreign bool
	visited map[helperRun]bool
}

type helperRun struct {
	segment uint64
	frame   int
	helper  expression
}

// activation is one execution of a mapped callable, or, with no entry, of the native request.
type activation struct {
	entry   *storesites.GeneratedEntry
	segment *siterecord.FrameSegment
	frame   int
	// call is the expression the frame was running, nil where a callable was only created there.
	call *storesites.GeneratedApplication
	// record is the innermost application open at the frame.
	record *siterecord.Application
	// natives are the native requests an application of the same request can have started in. Another
	// one belongs to a request that this one was sent from inside of.
	natives [2]uint64
}

// invoked is a callable value's origin with the application that ran it.
type invoked struct {
	origin *storesites.GeneratedOrigin
	record *siterecord.Application
}

func (a *Attributor) prove(record *Record) (*request, error) {
	n, err := a.ancestryOf(record.Evidence)
	if err != nil {
		return nil, err
	}
	stack := n.segments[n.Segment]
	if join := n.detached[stack.ID]; join != nil {
		if join.Ancestor != n.Application {
			return nil, fmt.Errorf("its listing was sent for another application")
		}
		stack = n.segments[join.To]
	}
	live := make([]Frame, len(stack.Frames))
	for i, frame := range stack.Frames {
		live[i] = Frame{Function: frame.Function, File: frame.File, Line: frame.Line}
	}
	// The stacks its goroutine adopted follow the live one in the candidate's frames, and a wrapper's
	// own frame can repeat before it, so the two compare from the first frame that applied the request.
	first, sent := a.pastRequest(live), a.pastRequest(record.Frames)
	if applied := record.Frames[sent:]; len(applied) < len(live)-first || !slices.Equal(applied[:len(live)-first], live[first:]) {
		return nil, fmt.Errorf("its frames are not those of its evidence")
	}
	nativeFrames := live[:first]
	// A detached listing needs both its sending goroutine and the API call that captured it.
	if physical := n.segments[n.Segment]; physical != stack {
		nativeFrames = make([]Frame, len(physical.Frames), len(physical.Frames)+first)
		for i, frame := range physical.Frames {
			nativeFrames[i] = Frame{Function: frame.Function, File: frame.File, Line: frame.Line}
		}
		nativeFrames = append(nativeFrames, live[:first]...)
	}
	through, native, raw := a.nativeRequest(nativeFrames)
	recordedThrough, recordedNative, recordedRaw := a.nativeRequest(record.Frames[:sent])
	if recordedNative != native || recordedRaw != raw || !slices.Equal(recordedThrough, through) {
		return nil, fmt.Errorf("its native frames are not those of its evidence")
	}
	r := &request{a: a, n: n, record: record, native: native, keys: map[storesites.SiteKey]bool{}, visited: map[helperRun]bool{}}
	start := activation{segment: stack, frame: first - 1, record: n.applications[n.Application], natives: [2]uint64{n.Native, n.PreviousNative}}
	if raw {
		r.native = ""
		if r.publication, err = n.publication(record.Subject); err != nil {
			return nil, err
		}
		start.segment, start.frame, start.record = n.segments[r.publication.Segment], 0, n.applications[r.publication.Application]
		if !a.adapterFrame(start.segment.Frames[0]) {
			return nil, fmt.Errorf("raw attempt %d has a publication that no generated adapter recorded", n.Attempt)
		}
		return r, r.ascend(start)
	}
	switch {
	case n.Native == 0 || native == "":
		return nil, fmt.Errorf("it has no native request evidence")
	case !slices.Contains(a.operations[native].method.Verbs, record.Verb):
		return nil, fmt.Errorf("%s sends no %s", native, record.Verb)
	}
	r.role, r.roleKnown = objectRole(a.operations[native].method.Package, record.Verb, through)
	return r, r.ascend(start)
}

// ascend follows the expressions that applied callee.
func (r *request) ascend(callee activation) error {
	origins, caller, err := r.invocation(callee)
	if err != nil {
		return err
	}
	if caller != nil {
		if _, err := r.outside(*caller); err != nil {
			return err
		}
		if err := r.follow(caller.call.Source, func() (activation, error) { return *caller, nil }); err != nil {
			return err
		}
	}
	for _, applied := range origins {
		if caller != nil && expressionOf(applied.origin.Source) == expressionOf(caller.call.Source) {
			continue
		}
		err := r.follow(applied.origin.Source, func() (activation, error) { return r.captured(applied, callee.natives) })
		if err != nil {
			return err
		}
	}
	return nil
}

// follow credits the site at source, an expression that ran this request, and goes on to the calls of
// each helper whose own store or subject source passed on. owner is the activation that evaluated
// source.
func (r *request) follow(source storesites.Source, owner func() (activation, error)) error {
	if err := r.credit(source); err != nil {
		return err
	}
	for _, helper := range r.a.helpers[expressionOf(source)] {
		passed, err := r.passes(helper)
		if err != nil {
			return err
		}
		if !passed {
			continue
		}
		at, err := owner()
		if err != nil {
			return err
		}
		definition, err := r.definition(at, helper.Source)
		if err != nil {
			return err
		}
		run := helperRun{definition.segment.ID, definition.frame, expressionOf(helper.Source)}
		if r.visited[run] {
			continue
		}
		r.visited[run] = true
		if err := r.ascend(definition); err != nil {
			return err
		}
	}
	return nil
}

func (r *request) credit(source storesites.Source) error {
	for _, site := range r.a.sites[expressionOf(source)] {
		if site.function != canonicalFunction(source.Function) {
			return fmt.Errorf("the source map and the index name different functions at %s:%d", source.Origin.Path, source.Origin.Line)
		}
		key, listed := site.keys[r.record.Store]
		if !listed || !slices.Contains(site.verbs, r.record.Verb) {
			continue
		}
		if !r.sentThrough(site.nativeCalls) {
			r.foreign = true
			continue
		}
		played, err := r.plays(site.role)
		if err != nil {
			return err
		}
		if !played {
			continue
		}
		r.keys[key] = true
	}
	return nil
}

// passes is whether this request is one that helper sends for its caller. A helper that takes its
// whole subject names no verb of its own.
func (r *request) passes(helper *storesites.HelperEntry) (bool, error) {
	if helper.Subject {
		return true, nil
	}
	if !slices.Contains(helper.Verbs, r.record.Verb) || !r.sentThrough(helper.NativeCalls) {
		return false, nil
	}
	return r.plays(helper.Role)
}

func (r *request) plays(role storesites.Role) (bool, error) {
	if role == "" {
		return true, nil
	}
	if r.publication == nil && !r.roleKnown {
		return false, fmt.Errorf("it has no native evidence of its object role")
	}
	return role == r.role, nil
}

func (r *request) sentThrough(calls []string) bool {
	return len(calls) == 0 || slices.Contains(calls, r.native)
}

// definition is the activation of helper that at runs in: at itself, or, for a literal, the
// activation that created it, since a literal can run after its creator returned and beside another
// activation of the same function.
func (r *request) definition(at activation, helper storesites.Source) (activation, error) {
	for normal(at.entry.Source) != normal(helper) {
		if !sameCallable(at.entry.Source, helper) {
			return activation{}, fmt.Errorf("%s ran a request of helper %s", at.entry.Source.Function, helper.Function)
		}
		record, err := r.outside(at)
		if err != nil {
			return activation{}, err
		}
		if record != nil && record.Origin != "" && r.n.joins[record.ID] != nil {
			created := invoked{r.a.origins[record.Origin], record}
			if r.leads(created.origin.Target, nil, created.origin.Signature, at, nil) == nil {
				if at, err = r.captured(created, at.natives); err != nil {
					return activation{}, err
				}
				continue
			}
		}
		_, caller, err := r.invocation(at)
		if err != nil {
			return activation{}, err
		}
		if caller == nil || normal(caller.call.Target) != normal(at.entry.Source) {
			return activation{}, fmt.Errorf("a literal of helper %s ran with no evidence of its creation", helper.Function)
		}
		at = *caller
	}
	return at, nil
}

// outside is the innermost application open where at was applied.
func (r *request) outside(at activation) (*siterecord.Application, error) {
	if at.entry == nil {
		return at.record, nil
	}
	if at.record != nil && at.record.Entry == at.entry.ID {
		own, err := at.own()
		if err != nil {
			return nil, err
		}
		// The callers of one execution stay what they were when it recorded itself.
		entered := r.n.segments[at.record.Segment]
		if !slices.EqualFunc(entered.Frames[1:], at.segment.Frames[own+1:], sameCaller) {
			return nil, fmt.Errorf("application %d is of another execution of %s", at.record.ID, at.entry.Source.Function)
		}
		return r.n.applications[at.record.Parent], nil
	}
	if r.a.recorded[at.entry.ID] {
		return nil, fmt.Errorf("%s ran with no application of its own", at.entry.Source.Function)
	}
	return at.record, nil
}

// invocation is how at was applied: the origin of each callable value that led to it, inner to outer,
// and the activation whose expression applied it. There is no caller where code outside the module
// applied it, or a caller that belongs to another native request.
func (r *request) invocation(at activation) ([]invoked, *activation, error) {
	record, err := r.outside(at)
	if err != nil {
		return nil, nil, err
	}
	frame, adapters, err := r.outward(at)
	if err != nil {
		return nil, nil, err
	}
	frames := at.segment.Frames
	var call *storesites.GeneratedApplication
	inModule := false
	if frame < len(frames) {
		if inModule, err = r.a.moduleFrame(frames[frame]); err != nil {
			return nil, nil, err
		}
		if inModule {
			call = r.a.calls[positionOf(frames[frame])]
		}
	}
	direct := call != nil && call.Kind != storesites.ApplicationGo && call.Kind != storesites.ApplicationDefer && call.Target != (storesites.Source{}) &&
		r.leads(call.Target, call.Implementations, call.Signature, at, nil) == nil
	var origins []invoked
	for !direct && record != nil && record.Origin != "" {
		applied := invoked{r.a.origins[record.Origin], record}
		if r.leads(applied.origin.Target, r.a.bindings[normal(applied.origin.Target)], applied.origin.Signature, at, origins) != nil {
			break
		}
		if applied.origin.Kind == storesites.ApplicationValue && !slices.Contains(adapters, expressionOf(applied.origin.Source)) {
			return nil, nil, fmt.Errorf("origin %s ran with no frame of its own", applied.origin.ID)
		}
		origins = append(origins, applied)
		if applied.origin.Kind == storesites.ApplicationDefer || applied.origin.Kind == storesites.ApplicationGo && r.n.joins[record.ID] != nil {
			caller, err := r.captured(applied, at.natives)
			if err != nil {
				return nil, nil, err
			}
			if caller.call == nil || caller.call.Kind != applied.origin.Kind || expressionOf(caller.call.Source) != expressionOf(applied.origin.Source) {
				return nil, nil, fmt.Errorf("origin %s was not captured at its own %s statement", applied.origin.ID, applied.origin.Kind)
			}
			return origins, r.unlessCrossed(caller), nil
		}
		record = r.n.applications[record.Parent]
	}
	if frame == len(frames) {
		caller, err := r.launch(at, origins)
		if err != nil || caller == nil {
			return origins, nil, err
		}
		return origins, r.unlessCrossed(*caller), nil
	}
	if !inModule {
		switch frames[frame].Function {
		case panicFrame, "runtime.deferreturn", "runtime.Goexit":
			return nil, nil, fmt.Errorf("a deferred call ran with no evidence of its statement")
		}
		return origins, nil, nil
	}
	if call == nil {
		return nil, nil, fmt.Errorf("frame %s at %s:%d is not in the source map", frames[frame].Function, frames[frame].File, frames[frame].Line)
	}
	caller := activation{entry: r.a.entries[call.Entry], segment: at.segment, frame: frame, call: call, record: record, natives: at.natives}
	if !r.a.runs(frames[frame], caller.entry) {
		return nil, nil, fmt.Errorf("frame %s is at a call of %s", frames[frame].Function, caller.entry.Source.Function)
	}
	if len(adapters) > 0 && len(origins) == 0 && call.Target == (storesites.Source{}) {
		return nil, nil, fmt.Errorf("the value called at %s:%d ran with no origin", call.Source.Origin.Path, call.Source.Origin.Line)
	}
	if err := r.leads(call.Target, call.Implementations, call.Signature, at, origins); err != nil {
		return nil, nil, fmt.Errorf("the call at %s:%d: %w", call.Source.Origin.Path, call.Source.Origin.Line, err)
	}
	return origins, r.unlessCrossed(caller), nil
}

// own is the index of the frame of at's own function. The compiler runs the body of a range-over-func
// loop in a closure, further in than the function that holds the loop.
func (at activation) own() (int, error) {
	frames, frame := at.segment.Frames, at.frame
	for loop := frames[frame].Function; compilerRange(loop); {
		loop = loop[:strings.LastIndex(loop, "-range")]
		for frame++; frame < len(frames) && frames[frame].Function != loop; frame++ {
		}
		if frame == len(frames) {
			return 0, fmt.Errorf("a loop body of %s ran with no frame of its function", at.entry.Source.Function)
		}
	}
	return frame, nil
}

// outward is the index of the next original frame outside at, and the expression that each adapter
// between them, code that the instrumenter generated, stands at.
func (r *request) outward(at activation) (frame int, adapters []expression, err error) {
	frames := at.segment.Frames
	frame = at.frame
	switch {
	case at.entry != nil:
		if frame, err = at.own(); err != nil {
			return 0, nil, err
		}
	case r.publication != nil:
		adapters = append(adapters, r.a.adapters[positionOf(frames[frame])])
	}
	for frame++; frame < len(frames); frame++ {
		if compilerFrame(frames[frame].Function) {
			continue
		}
		// An adapter deferred into a panic recovers it, and raises it again around the callable it applies.
		if frames[frame].Function == panicFrame && frame+1 < len(frames) && r.a.adapterFrame(frames[frame+1]) {
			continue
		}
		if !r.a.adapterFrame(frames[frame]) {
			return frame, adapters, nil
		}
		if r.a.calls[positionOf(frames[frame])] == nil {
			return 0, nil, fmt.Errorf("adapter frame %s:%d has no mapped inward call", frames[frame].File, frames[frame].Line)
		}
		adapters = append(adapters, r.a.adapters[positionOf(frames[frame])])
	}
	return frame, adapters, nil
}

// unlessCrossed is nil for a caller that was already running when another native request, one this
// request was sent from inside of, began.
func (r *request) unlessCrossed(caller activation) *activation {
	if record := caller.record; record != nil && record.Entry == caller.entry.ID && !slices.Contains(caller.natives[:], record.Native) {
		return nil
	}
	return &caller
}

// leads refuses a target that is not what at runs. A target the source does not name, a call of a
// function value, runs what the value's origin names; where no origin was recorded it is held to the
// value's type. An empty signature is one that mentions a type parameter.
func (r *request) leads(target storesites.Source, implementations []storesites.Source, signature string, at activation, inner []invoked) error {
	if target == (storesites.Source{}) {
		var ran string
		switch {
		case len(inner) > 0:
			ran = inner[len(inner)-1].origin.Signature
		case at.entry == nil:
			return fmt.Errorf("the native request ran through a value with no origin")
		default:
			ran = at.entry.Signature
		}
		if signature != "" && ran != "" && signature != ran {
			return fmt.Errorf("a value of type %s ran as %s", signature, ran)
		}
		return nil
	}
	if at.entry == nil {
		if !r.sends(target, implementations) {
			return fmt.Errorf("%s %s is not the native operation that sent the request", target.Package, target.Function)
		}
		return nil
	}
	ran := normal(at.entry.Source)
	if normal(target) != ran && !slices.ContainsFunc(implementations, func(implementation storesites.Source) bool { return normal(implementation) == ran }) {
		return fmt.Errorf("%s %s ran %s %s", target.Package, target.Function, ran.Package, ran.Function)
	}
	return nil
}

// sends is whether target, which the module applied, is the native operation of this request. A
// module interface over the connection has no native implementation in the index, so its method is
// held to the publication's.
func (r *request) sends(target storesites.Source, implementations []storesites.Source) bool {
	applied := callable{target.Package, canonicalFunction(target.Function)}
	if r.publication != nil {
		return (applied.pkg != legacyAPI || rawTransport(applied)) && strings.HasSuffix(applied.function, "."+r.publication.Method)
	}
	if call := r.a.targets[applied]; call != "" {
		return call == r.native
	}
	return slices.ContainsFunc(implementations, func(implementation storesites.Source) bool {
		return r.a.targets[callable{implementation.Package, canonicalFunction(implementation.Function)}] == r.native
	})
}

// captured is the activation that evaluated applied's callable, or that launched or deferred it, on
// the stack the recorder saved there.
func (r *request) captured(applied invoked, natives [2]uint64) (activation, error) {
	join := r.n.joins[applied.record.ID]
	if join == nil {
		return activation{}, fmt.Errorf("origin %s ran with no evidence of where it was made", applied.origin.ID)
	}
	at, err := r.standing(join, r.a.entries[applied.origin.Entry], natives)
	if err != nil {
		return activation{}, fmt.Errorf("origin %s: %w", applied.origin.ID, err)
	}
	return at, nil
}

// launch is the go statement that started at's goroutine, of the callers that goroutine adopted. The
// bus hands its own goroutines their callers, so an adopted stack can also be of another launch.
func (r *request) launch(at activation, origins []invoked) (*activation, error) {
	var launched *activation
	for i := range r.n.Joins {
		join := &r.n.Joins[i]
		if join.Kind != adoptJoin || join.From != at.segment.ID {
			continue
		}
		caller, err := r.standing(join, nil, at.natives)
		if err != nil || caller.call == nil || caller.call.Kind != storesites.ApplicationGo ||
			r.leads(caller.call.Target, caller.call.Implementations, caller.call.Signature, at, origins) != nil {
			continue
		}
		if launched != nil && (launched.segment != caller.segment || launched.record != caller.record) {
			return nil, fmt.Errorf("goroutine stack %d adopted two launches of what it ran", at.segment.ID)
		}
		launched = &caller
	}
	return launched, nil
}

// standing is the activation at the inner end of the stack join captured: entry's, or, with none
// given, that of the call the frame was running.
func (r *request) standing(join *siterecord.AncestryJoin, entry *storesites.GeneratedEntry, natives [2]uint64) (activation, error) {
	segment := r.n.segments[join.To]
	for frame, current := range segment.Frames {
		if compilerFrame(current.Function) || r.a.adapterFrame(current) || r.a.frameCallable(current.Function).pkg == recorderAPI {
			continue
		}
		call := r.a.calls[positionOf(current)]
		if call != nil && entry == nil {
			entry = r.a.entries[call.Entry]
		}
		if entry == nil || call != nil && call.Entry != entry.ID || !strings.HasPrefix(current.File, generatedRoot) || !r.a.runs(current, entry) {
			break
		}
		ancestor := r.n.applications[join.Ancestor]
		if ancestor != nil && !slices.Contains(natives[:], ancestor.Native) {
			natives = [2]uint64{ancestor.Native, ancestor.Native}
		}
		return activation{entry: entry, segment: segment, frame: frame, call: call, record: ancestor, natives: natives}, nil
	}
	return activation{}, fmt.Errorf("captured stack %d does not start where the source map says", join.To)
}

func positionOf(frame siterecord.LogicalFrame) storesites.GeneratedPosition {
	return storesites.GeneratedPosition{File: frame.File, Line: frame.Line}
}

func (a *Attributor) adapterFrame(frame siterecord.LogicalFrame) bool {
	_, adapter := a.adapters[positionOf(frame)]
	return adapter
}

// sameCaller is whether two frames, each at its own depth of a stack, are at one call.
func sameCaller(a, b siterecord.LogicalFrame) bool {
	a.Index = b.Index
	return a == b
}

func compilerRange(function string) bool {
	at := strings.LastIndex(function, "-range")
	return at >= 0 && rangeBody.FindString(function[at:]) == function[at:]
}

// moduleFrame is whether frame runs the module's code. The build compiles all of it from generated
// sources, so module code at any other position is a frame the source map cannot explain.
func (a *Attributor) moduleFrame(frame siterecord.LogicalFrame) (bool, error) {
	if strings.HasPrefix(frame.File, generatedRoot) {
		return true, nil
	}
	ran := a.frameCallable(frame.Function)
	if ran.pkg != recorderAPI && a.packages[ran.pkg] {
		return false, fmt.Errorf("frame %s at %s:%d is module code outside the generated sources", frame.Function, frame.File, frame.Line)
	}
	return false, nil
}

// runs is whether frame can be an execution of entry. The compiler names a literal for the function
// it was inlined into, so only its position tells which literal it is.
func (a *Attributor) runs(frame siterecord.LogicalFrame, entry *storesites.GeneratedEntry) bool {
	ran := a.frameCallable(frame.Function)
	name := rangeBody.ReplaceAllString(ran.function, "")
	return literalFrame.MatchString(name) ||
		ran.pkg == entry.Source.Package && (name == canonicalFunction(entry.Source.Function) || name == "init" && entry.Source.Function == packageLevel)
}
