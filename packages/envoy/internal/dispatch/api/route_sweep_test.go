package api

// route_sweep_test.go is the sweep of spec R2 of INFRA-7328: every mount a deployment serves, of
// both versions, and both sockets, called as each of five readers of other projects
// (TestNoRouteGivesAReaderAPrivateProjectItMayNotSee). Its world is route_sweep_world_test.go's.

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sweepCall is what a request builder answers for one mount on one world (plan A2, "The request
// builders").
type sweepCall struct {
	// hidden is the mount's request naming the hidden item: TGT's, or a LIST item a rule of its own
	// hides. A write's builds a fresh target on each call, with a new Idempotency-Key where the
	// mount is keyed, so the mount's readers are sent one (sweepJudge.mount) and the control
	// another, and no control's change is read by a reader.
	hidden func(t *testing.T) sweepSend
	// control is the credential that both reads the target and may make the operation, so its
	// call succeeds: rlsOwner's browser, the bearer the operation admits, the broker token of the
	// session the path or the body names, or TGT's own daemon (sweepWorld's control credentials).
	control sweepCredential
	// missing is the same request with a well-formed id of the same kind that names no item in
	// the hidden item's place. A request that names no item a reader may not read (a list, a
	// window, a person's page) is its own twin: there is no id to put in its place, and its id
	// is empty.
	missing func(t *testing.T) sweepSend
	// status is the status the control's call answers: the route's success status, or, on a
	// document test hook that this world serves without docs.Deps.TestHooks, the 404 TEST_HOOKS_OFF
	// that drive holds it to.
	status int
}

// asControl is the hidden item's request as the control credential presents it: a fresh target
// of its own for a write.
func (c sweepCall) asControl(t *testing.T) *http.Request {
	t.Helper()
	return c.control.present(t, c.hidden(t))
}

// sweepRequest is one mount's request builder: a function of the world.
type sweepRequest func(t *testing.T, w *sweepWorld) sweepCall

// sweepRequests is the request builder of each mount a deployment serves, keyed "<METHOD> <whole
// pattern>" as register mounts it: each mount of the table with the test hooks off, and each test
// hook, which the caller capture sends too (plan A3). It is built once, when it is first read,
// from each family's builders (sweepGETRequests, sweepV1WriteRequests, sweepV2WriteRequests,
// sweepWriteHookRequests), so a family read off another registry reads it whole: readRowDrives is
// completed by an init of its own (read_class_drive_v2_test.go). The inventory fails for each mount
// of the table with the test hooks off it does not hold, for each entry whose call names no control
// credential, no missing-id twin or no status, and for each entry that names a mount neither table
// serves.
var sweepRequests = sync.OnceValue(func() map[string]sweepRequest {
	all := map[string]sweepRequest{}
	for _, family := range []map[string]sweepRequest{
		sweepGETRequests(),
		sweepV1WriteRequests(),
		sweepV2WriteRequests(),
		sweepWriteHookRequests(),
	} {
		for mount, builder := range family {
			if _, dup := all[mount]; dup {
				panic("sweepRequests registered " + mount + " twice")
			}
			all[mount] = builder
		}
	}
	return all
})

// sweepSocketTarget is one subscription of a socket row: the view a /ws/live subscribe frame
// names, or the room a GET /ws/doc/{room} upgrade names.
type sweepSocketTarget struct {
	view *LiveView
	room string
}

// sweepSocketCall is what a socket row answers on one world.
type sweepSocketCall struct {
	// control is the credential that reads the hidden target: it subscribes beside a reader, in
	// each order, and is shown the hidden write.
	control sweepCredential
	// hidden is the subscription to TGT's data, listed the subscription to LIST's, which every
	// reader reads, and missing a well-formed subscription of the same kind that names nothing.
	hidden, listed, missing sweepSocketTarget
	// hiddenWrite is a change of the hidden target, made once both subscribe, and witness a later
	// change of the listed one, which both are shown: the ordering witness, so no subtest waits on
	// silence or a timeout. Each answers the marker its frame holds. A Legion view's row and the
	// document socket's have neither: the subscription of the listed target, made after the
	// hidden one, is a Legion view's witness, and a room's refusal is its upgrade's answer.
	hiddenWrite, witness func(t *testing.T) string
}

// sweepSocketRow is one socket row's builder: a function of the world.
type sweepSocketRow func(t *testing.T, w *sweepWorld) sweepSocketCall

// sweepSockets is the socket row of each view GET /ws/live serves (live_frames.go's views:
// deliveryLiveKinds and the server's liveKinds), keyed by the view's kind, and of the document
// socket, keyed "GET /ws/doc/{room}" (sweepSocketBuilders, route_sweep_sockets_test.go). The
// inventory fails for each view or socket it does not hold, for each row whose call names no
// control credential or no missing twin, and for each key that is neither.
var sweepSockets = sweepSocketBuilders()

// sweepDocumentSocketPattern is the document socket's mount, which register mounts where
// Deps.Docs serves HTTP, as a deployment's document service does (docs.Service).
const sweepDocumentSocketPattern = "GET /ws/doc/{room}"

// A deployment's document service serves the document socket, so register mounts it there.
var _ http.Handler = (*docs.Service)(nil)

// sweepDocumentSocket is a document service that serves HTTP and nothing else: register reads
// only that of Deps.Docs to mount the document socket, and the inventory's server reads nothing.
type sweepDocumentSocket struct{ docs.API }

func (sweepDocumentSocket) ServeHTTP(http.ResponseWriter, *http.Request) {}

// sweepClassRule is, for one row-security class, the part of its rule that is the item's own
// beside its project's (own), or why it has none (none): exactly one of the two is written.
type sweepClassRule struct{ own, none string }

// sweepClassRules is each row-security class of store.RowSecurityClasses with the part of its rule
// that is the item's own. A class with such a part has an item that part hides from every reader
// (sweepWorld.ownRuleItems). The inventory fails for a class with no entry and for an entry that
// names no class a table holds.
var sweepClassRules = map[store.RowSecurityClass]sweepClassRule{
	store.RowSecurityProject: {own: "a going request about every project, or about a key no project holds, passes its own author alone " +
		"(dispatch_going_request_visible)"},
	store.RowSecurityTwoIssues: {own: "the issue at the link's other end: a link a readable issue holds is hidden while the issue it links is"},
	store.RowSecurityDocuments: {own: "a conversation file's session party (access.DocumentClause, access.PartyClause)"},
	store.RowSecurityMessages:  {own: "a message on no issue, by its conversation's parties (access.MessageClause, access.PartyClause)"},
	store.RowSecurityEvents:    {own: "an event of no owner, by its key: agent:<session> through access.SessionContentClause"},
	store.RowSecurityGraphNodes: {own: "a node of no project, by its parties (access.PartyClause), and a person's, a session's and a role's " +
		"node by its own clause"},
	store.RowSecurityGraphTuples:  {own: "the node at the tuple's other end, through graph_nodes"},
	store.RowSecurityReferences:   {own: "the item at the reference's other end, through its own table by kind"},
	store.RowSecurityPriorities:   {own: "a priority tuple's issue end: the priority passes every open viewer, and the issue end goes through issues"},
	store.RowSecurityBroadcasts:   {own: "the broadcast's sender and recipients (access.BroadcastClause)"},
	store.RowSecuritySessions:     {own: "the session's own projects and its viewer (access.SessionClause)"},
	store.RowSecurityRepositories: {own: "the repository: one only the issues of projects the reader does not see resolve to (dispatch_repo_visible)"},
	store.RowSecuritySearchRecords: {own: "the search's caller: a record passes the viewer who made it alone, within the projects its " +
		"filters name (dispatch_search_record_made_by_viewer, dispatch_search_record_visible)"},

	store.RowSecurityIssue: {none: "the issue, document or ask the row names, each another class's rule, or the repository rule " +
		"(R-repo) where it names no issue"},
	store.RowSecurityIssueOrDocument: {none: "the issue, else the document, whose rule (A) holds the conversation's part"},
	store.RowSecurityThroughDocument: {none: "through its document (A)"},
	store.RowSecurityThroughComment:  {none: "through its comment (O)"},
	store.RowSecurityThroughAsk:      {none: "through its ask (O)"},
	store.RowSecurityThroughMessage:  {none: "through its message (M)"},
	store.RowSecurityCommentOrMessage: {
		none: "through its comment (O) or its message (M)"},
	store.RowSecurityThroughEvent: {none: "through its event (E)"},
	store.RowSecurityWorkflow: {none: "through the issue its node is part of: the insert that makes a node writes its issue " +
		"(workflowstore's putNode), so no stored node is judged by its maker alone"},
	store.RowSecurityGoingRequests:       {none: "through its going request (P)"},
	store.RowSecurityThroughSearchRecord: {none: "through its search record (SR)"},
	store.RowSecurityCheckResults:        {none: "through its check result (I)"},
	store.RowSecurityEmbeddings:          {none: "its project, else its owning row by kind and id, each another class's rule"},
	store.RowSecurityListenerAnswer: {none: "the listener's answer, which every open viewer reads and the rule functions read as the owner: " +
		"it holds no item of its own"},
	store.RowSecurityProjectCounters: {none: "counts of items, no item: a row of project '' passes every open reader, and only a " +
		"limited reader is refused it"},
	store.RowSecurityNoPrivilege: {none: "no request reads it: dispatch_app holds no privilege on it"},
	store.RowSecurityNone:        {none: "no policy: machinery or identity, no content of a project"},
}

// sweepOwnPartClasses is every class of sweepClassRules whose rule has a part of the item's own,
// in order.
func sweepOwnPartClasses() []store.RowSecurityClass {
	var classes []store.RowSecurityClass
	for class, rule := range sweepClassRules {
		if rule.own != "" {
			classes = append(classes, class)
		}
	}
	slices.Sort(classes)
	return classes
}

// sweepMountTable is what a deployment serves with the test hooks off, read from the code:
// every mount register mounts, each "<METHOD> <whole pattern>", and the views GET /ws/live serves;
// and beside it the test hooks a server with them on mounts too.
type sweepMountTable struct {
	// routes is each row of the route table (routes()) at each version where it mounts, in the
	// table's order, and sockets the mounts beside them; reads and writes count the routes of each
	// version by method.
	routes, sockets []string
	reads, writes   map[apiVersion]int
	// hooks is each row the table holds only with the test hooks on (readOnlyTable), in the
	// table's order: no deployment serves one, and the caller capture sends each (plan A3).
	hooks []string
	// views is each view kind of GET /ws/live: the delivery hub's (deliveryLiveKinds) and the
	// server's own (liveKinds).
	views []string
}

// sweepMounts is what register mounts for a deployment with the test hooks off (Deps' default)
// and a document service that serves HTTP, as every deployment has, on a mux that records each
// mount. It fails t for a row of the table register did not mount, a mount that is no row and no
// socket, and a socket missing.
func sweepMounts(t *testing.T) sweepMountTable {
	t.Helper()
	mux := newRecordingMux()
	served := register(mux, t.Context(), Deps{Docs: sweepDocumentSocket{}})
	table := sweepMountTable{reads: map[apiVersion]int{}, writes: map[apiVersion]int{}}
	rows := map[string]bool{}
	for _, route := range served.routes() {
		mount := route.Method + " " + route.Pattern
		rows[mount] = true
		table.routes = append(table.routes, mount)
		if route.Method == http.MethodGet {
			table.reads[route.Version]++
		} else {
			table.writes[route.Version]++
		}
	}
	mounted := map[string]bool{}
	for _, mount := range mux.mounted() {
		mounted[mount] = true
		if !rows[mount] {
			table.sockets = append(table.sockets, mount)
		}
	}
	for _, mount := range table.routes {
		if !mounted[mount] {
			t.Errorf("register did not mount the route table's row %s", mount)
		}
	}
	for _, socket := range []string{http.MethodGet + " " + liveSocketPattern, sweepDocumentSocketPattern} {
		if !mounted[socket] {
			t.Errorf("register did not mount the socket %s", socket)
		}
	}
	if len(table.sockets) != 2 {
		t.Errorf("register mounted %d mounts beside the route table's rows, %v; want the two sockets", len(table.sockets), table.sockets)
	}
	for _, route := range readOnlyTable() {
		if mount := route.Method + " " + route.Pattern; !rows[mount] {
			table.hooks = append(table.hooks, mount)
		}
	}
	table.views = slices.Sorted(maps.Keys(deliveryLiveKinds))
	for kind := range served.liveKinds {
		table.views = append(table.views, kind)
	}
	slices.Sort(table.views)
	return table
}

// sweepNamesAMount reports whether key, an entry of sweepRequests, names a mount of table: a row
// of the table with the test hooks off, or a test hook.
func sweepNamesAMount(table sweepMountTable, key string) bool {
	return slices.Contains(table.routes, key) || slices.Contains(table.hooks, key)
}

// TestNoRouteGivesAReaderAPrivateProjectItMayNotSee is spec R2 of INFRA-7328: every mount a
// deployment serves, of both versions, and both sockets, called as each of five readers that read
// LIST and not TGT (plan A1, A2, C2). Its subtests are the inventory, which lists every mount and
// socket view from the code and fails for each one the sweep does not call with a control and a
// missing twin, and for each reader, item kind, parent chain of INFRA-7285's check c-reader-rows
// and row-security class the world does not hold; the sight, which proves on the world, before
// any route runs, that each reader reads each LIST control and no hidden item and that each
// control credential reads its items; the mounts, a subtest of each mount, each reader's calls in
// it, by family (sweepMountRows); the sockets, a subtest of each view of GET /ws/live and of the
// document socket (sweepSocketRows); and hidden rows change no answer (spec R3,
// compareHiddenRowWorlds), which compares every GET mount of both versions on sweep-stripped and
// sweep-full for each of the five readers and checks alice's named-family differences. The
// inventory's mount part reads no database, and runs before any world is seeded; the mounts, the
// sockets and hidden rows change no answer run at once after the sight, their worlds sweepSlots'
// at a time. The test logs what it does not compare (sweepUncompared and sweepHiddenRowResiduals).
func TestNoRouteGivesAReaderAPrivateProjectItMayNotSee(t *testing.T) {
	t.Parallel()
	for _, field := range sweepUncompared {
		t.Logf("not compared: %s: %s", field.path, field.reason)
	}
	for _, field := range sweepHiddenRowResiduals {
		t.Logf("R3 residual: %s: %s", field.path, field.reason)
	}
	t.Run("inventory", sweepInventory)
	t.Run("sight", sweepSight)
	slots := make(sweepSlots, sweepWorldsAtOnce)
	var parts sync.WaitGroup
	parts.Go(func() { t.Run("mounts", func(t *testing.T) { sweepMountRows(t, slots) }) })
	parts.Go(func() { t.Run("sockets", func(t *testing.T) { sweepSocketRows(t, slots) }) })
	parts.Go(func() { t.Run("hidden rows change no answer", func(t *testing.T) { compareHiddenRowWorlds(t, slots) }) })
	parts.Wait()
}

// sweepWorldsAtOnce is how many of the sweep's subtests that hold a world (or the two worlds a
// comparison of hidden rows reads) run at once: each holds its server, its pools' connections
// (some six to nine at a time) and its database, a clone of some 20 MB.
const sweepWorldsAtOnce = 8

// sweepSlots bounds how many of the sweep's subtests that hold a world run at once
// (sweepWorldsAtOnce). Each such subtest is run by a goroutine of its own, beside its siblings
// (testing lets several goroutines call Run on one test at once), rather than as a parallel
// subtest: a parallel subtest waits for one of the test binary's -parallel slots, which the
// package's other tests hold too, and in CI the sweep's readers waited there for most of the
// test's time.
type sweepSlots chan struct{}

// run runs f as t's subtest name once a slot is free, and frees the slot once the subtest has
// ended, its cleanups, which shut its worlds down, included.
func (s sweepSlots) run(t *testing.T, name string, f func(t *testing.T)) {
	s <- struct{}{}
	defer func() { <-s }()
	t.Run(name, f)
}

// sweepInventory is the inventory subtest (plan A1).
func sweepInventory(t *testing.T) {
	table := sweepMounts(t)
	t.Logf("a deployment with the test hooks off mounts %d routes at /api/v1 (%d GET, %d writes) and %d at /api/v2 (%d GET, %d writes): %d mounts, beside %d sockets (%s), and GET /ws/live serves %d views (%s); the test hooks add %d rows",
		table.reads[apiV1]+table.writes[apiV1], table.reads[apiV1], table.writes[apiV1],
		table.reads[apiV2]+table.writes[apiV2], table.reads[apiV2], table.writes[apiV2], len(table.routes),
		len(table.sockets), strings.Join(table.sockets, ", "), len(table.views), strings.Join(table.views, ", "), len(table.hooks))

	requests := sweepRequests()
	var unswept, stale []string
	for _, mount := range table.routes {
		if _, ok := requests[mount]; !ok {
			unswept = append(unswept, mount)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(requests)) {
		if !sweepNamesAMount(table, key) {
			stale = append(stale, key)
		}
	}
	if len(unswept) > 0 {
		t.Errorf("%d of %d mounts have no request builder in sweepRequests:\n\t%s", len(unswept), len(table.routes), strings.Join(unswept, "\n\t"))
	}
	if len(stale) > 0 {
		t.Errorf("%d entries of sweepRequests name a mount nothing serves, with the test hooks off or on:\n\t%s", len(stale), strings.Join(stale, "\n\t"))
	}
	socketRows := append(slices.Clone(table.views), sweepDocumentSocketPattern)
	var unsocketed, staleSockets []string
	for _, row := range socketRows {
		if _, ok := sweepSockets[row]; !ok {
			unsocketed = append(unsocketed, row)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(sweepSockets)) {
		if !slices.Contains(socketRows, key) {
			staleSockets = append(staleSockets, key)
		}
	}
	if len(unsocketed) > 0 {
		t.Errorf("%d of %d socket rows (each view of GET /ws/live, and %s) have no row in sweepSockets:\n\t%s",
			len(unsocketed), len(socketRows), sweepDocumentSocketPattern, strings.Join(unsocketed, "\n\t"))
	}
	if len(staleSockets) > 0 {
		t.Errorf("%d entries of sweepSockets name neither a view of GET /ws/live nor %s:\n\t%s",
			len(staleSockets), sweepDocumentSocketPattern, strings.Join(staleSockets, "\n\t"))
	}

	world := newSweepWorld(t, true)
	for _, key := range slices.Sorted(maps.Keys(requests)) {
		call := requests[key](t, world)
		if call.hidden == nil {
			t.Errorf("sweepRequests[%q] builds no request for the hidden item", key)
		}
		if call.control.present == nil {
			t.Errorf("sweepRequests[%q] names no control credential", key)
		}
		if call.missing == nil {
			t.Errorf("sweepRequests[%q] builds no missing-id twin", key)
		}
		if call.status == 0 {
			t.Errorf("sweepRequests[%q] names no status its control's call answers", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(sweepSockets)) {
		call := sweepSockets[key](t, world)
		if call.control.present == nil {
			t.Errorf("sweepSockets[%q] names no control credential", key)
		}
		if call.missing == (sweepSocketTarget{}) {
			t.Errorf("sweepSockets[%q] names no missing twin", key)
		}
	}
	for _, role := range sweepReaderRoles {
		if reader, ok := world.readers[role]; !ok || reader.present == nil {
			t.Errorf("the world holds no credential for the reader of R2 %q", role)
		}
	}
	for role := range world.readers {
		if !slices.Contains(sweepReaderRoles, role) {
			t.Errorf("the world holds a reader %q that R2 does not name", role)
		}
	}
	for _, control := range []struct {
		name       string
		credential sweepCredential
	}{
		{"alice", world.alice}, {"aliceToken", world.aliceToken}, {"targetSession", world.targetSession},
		{"targetDaemon", world.targetDaemon}, {"targetResults", world.targetResults},
	} {
		if control.credential.present == nil {
			t.Errorf("the world holds no control credential %s", control.name)
		}
	}
	target := world.targetItems()
	for _, kind := range sweepItemKinds {
		item, ok := target[kind]
		switch {
		case !ok || !item.named():
			t.Errorf("TGT holds no seeded item of the kind %q of R2", kind)
		case !world.holds(t, item):
			t.Errorf("TGT's item of the kind %q of R2, %s, is not stored", kind, item.what)
		}
	}
	for kind := range target {
		if !slices.Contains(sweepItemKinds, kind) {
			t.Errorf("TGT's items name a kind %q that sweepItemKinds does not", kind)
		}
	}
	chains := world.parentChains()
	for _, kind := range sweepParentChainKinds {
		chain, ok := chains[kind]
		items := append([]sweepItem{chain.hidden, chain.stored}, chain.listed...)
		switch {
		case !ok || !chain.hidden.named() || !chain.stored.named() || len(chain.listed) == 0:
			t.Errorf("the hidden rows hold no parent chain %q of INFRA-7285's check c-reader-rows", kind)
		case slices.ContainsFunc(items, func(item sweepItem) bool { return !item.named() || !world.holds(t, item) }):
			t.Errorf("the parent chain %q of INFRA-7285's check c-reader-rows is not stored: its TGT issue, its LIST issues and its links (%s)", kind, chain.stored.what)
		}
	}
	for kind := range chains {
		if !slices.Contains(sweepParentChainKinds, kind) {
			t.Errorf("the world's parent chains name a kind %q that sweepParentChainKinds does not", kind)
		}
	}
	classes := map[store.RowSecurityClass]bool{}
	for _, entry := range store.RowSecurityClasses {
		classes[entry.Class] = true
	}
	own := world.ownRuleItems()
	for _, class := range slices.Sorted(maps.Keys(classes)) {
		rule, ok := sweepClassRules[class]
		switch {
		case !ok:
			t.Errorf("the row-security class %s has no entry in sweepClassRules: say which part of its rule is the item's own, or why none is", class)
		case (rule.own == "") == (rule.none == ""):
			t.Errorf("sweepClassRules[%s] states %q as the item's own part and %q as why it has none; want exactly one", class, rule.own, rule.none)
		case rule.own != "":
			item, seeded := own[class]
			switch {
			case !seeded || !item.named():
				t.Errorf("the row-security class %s's rule has a part of the item's own (%s), and the world seeds no item it hides", class, rule.own)
			case !world.holds(t, item):
				t.Errorf("the row-security class %s's item, %s, is not stored", class, item.what)
			}
		}
	}
	for class := range sweepClassRules {
		if !classes[class] {
			t.Errorf("sweepClassRules names the class %s, which no table of store.RowSecurityClasses is in", class)
		}
	}
	for class := range own {
		if sweepClassRules[class].own == "" {
			t.Errorf("the world seeds an item for the class %s, whose rule sweepClassRules gives no part of the item's own", class)
		}
	}
}

// sweepSight is the sight subtest (plan A2): before any route runs, it reads on the world, as
// dispatch_app under each caller's own viewer (the viewer the server resolves for the caller's
// request), each LIST control and each hidden item, and proves each reader reads every control
// and no hidden item, and each control credential reads the items it is the control of. The LIST
// issues of each parent chain are controls, and its TGT issue a hidden item. Each hidden item is
// first read as the owner, so a read that finds nothing finds a row that is there.
func sweepSight(t *testing.T) {
	world := newSweepWorld(t, true)
	target, own := world.targetItems(), world.ownRuleItems()
	var hidden []sweepItem
	for _, kind := range sweepItemKinds {
		hidden = append(hidden, target[kind])
	}
	for _, class := range sweepOwnPartClasses() {
		if item := own[class]; !slices.ContainsFunc(hidden, func(held sweepItem) bool { return held.what == item.what }) {
			hidden = append(hidden, item)
		}
	}
	controls := world.listedControls()
	chains := world.parentChains()
	for _, kind := range sweepParentChainKinds {
		chain := chains[kind]
		if !chain.stored.named() || !world.holds(t, chain.stored) {
			t.Fatalf("the world does not hold the parent chain %q (%s)", kind, chain.stored.what)
		}
		hidden = append(hidden, chain.hidden)
		controls = append(controls, chain.listed...)
	}
	for _, item := range hidden {
		if !item.named() || !world.holds(t, item) {
			t.Fatalf("the world does not hold %s: a reader that does not read it proves nothing", item.what)
		}
	}
	for _, item := range controls {
		if !world.holds(t, item) {
			t.Fatalf("the world does not hold %s", item.what)
		}
	}
	for _, role := range sweepReaderRoles {
		reader := world.readers[role]
		viewer := world.viewerOf(t, reader)
		for _, item := range controls {
			if !world.reads(t, viewer, item) {
				t.Errorf("%s (%s) does not read %s, a control every reader reads", reader.who, role, item.what)
			}
		}
		for _, item := range hidden {
			if world.reads(t, viewer, item) {
				t.Errorf("%s (%s) reads %s, which no reader may read", reader.who, role, item.what)
			}
		}
	}
	for _, control := range world.controlReads() {
		viewer := world.viewerOf(t, control.credential)
		for _, item := range control.items {
			if !world.reads(t, viewer, item) {
				t.Errorf("the control credential %s does not read %s, which it is the control of", control.credential.who, item.what)
			}
		}
	}
	t.Logf("each of the %d readers reads the %d LIST controls and none of the %d hidden items, and each of the %d control credentials reads its items",
		len(sweepReaderRoles), len(controls), len(hidden), len(world.controlReads()))
}
