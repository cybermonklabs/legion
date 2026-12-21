package capabilitycensus

import (
	_ "embed"
	"maps"
	"slices"
)

// Census is where the rule stops, each stop with its reason: a stop is a function, a refusal or a
// (route, function) pair the census does not count, because no step can meet it or no read can
// judge it. A stop holds only what its reason was written for: a site stop the refusals it counts,
// and a walk, a route or a writer stop the lines Held pins for it, so a refusal or a caller added
// beneath one cannot pass unseen.
type Census struct {
	// Walk are the functions of the server the walk does not enter, by name ("api.server.asOfGate").
	Walk map[string]WalkStop
	// Sites are the refusals the census does not count, by the function that makes them and their
	// code; an access predicate's not-found is keyed by the predicate's name, and a function that
	// resolves a path value by "" for each code it makes. A stop holds only as many refusals of its
	// code as it counts, each one whose code the function's own body names: a refusal whose code a
	// parameter brings is counted as any other.
	Sites map[string]map[string]SiteStop
	// Literals are the site stops at the refusals of a code that one function literal makes, named
	// by the function that declares it and the code, since a literal's name holds its line.
	Literals []LiteralStop
	// OneRow are the reads of one row whose statement answers exactly one row though no shape the
	// summary reads admits it (program's oneRowStatement): by the function whose body runs the
	// statement's QueryRow, whether its own Scan reads the row or a function it hands the row to
	// does, and the hash of the statement (program.Function.RowStatements, which the summary
	// prints as "notfound <hash>"). Such a read's not-found is the database's own error, which
	// makes no refusal. Only a SELECT and an INSERT ... RETURNING of one VALUES row with no ON
	// CONFLICT can take one. A stop whose hash none of its function's statements has, as after an
	// edit of the statement, that pins a statement of another form, or that names another table
	// than its INSERT inserts into, is a fault at the function.
	OneRow map[string]map[string]OneRowStop
	// Built are the reads of one row whose statement a function's QueryRow builds at run time and
	// which answers exactly one row: by that function and the hash of the code that builds the
	// statement (builtCode.closure), each with why the built statement answers one row. Such a
	// read's not-found is the database's own error. A stop that cannot pin its statement, since its
	// text takes a value no hash of code holds, or whose hash the code no longer has, is a fault at
	// the function.
	Built map[string]map[string]string
	// SameRead are the reads of one row whose row an earlier read reads first and refuses where it
	// is missing: by the function whose body runs the later read's QueryRow and the hash of its
	// statement, whatever statement it is (an UPDATE ... RETURNING among them), or of the code
	// that builds it at run time, each naming the earlier reads, one of which each route's judge
	// reaches. Such a read's not-found is the database's own error. A stop is a fault at the
	// function where a statement it pins is no longer its function's, where it pins a statement
	// built at run time and an earlier read is neither the same function nor one whose statement
	// the same code builds, and where a route's walk runs the later read and its judge reaches
	// none of the earlier ones.
	SameRead map[string]map[string]SameReadStop
	// Routes are the (route, function) pairs the census does not count on that route, by the route
	// ("<METHOD> <pattern>") and the function.
	Routes map[string]map[string]RouteStop
	// Held pins what each walk, route, writer and at-call stop holds, one line per item:
	// "<stop>\t<item>\t<count>", where the stop is "walk <name>", "route <METHOD pattern> <name>",
	// "writer <name>" or "atcall <rule>" (a rule a judge names with ruleAtCallOf, which counts as
	// reached). The item is "<function> <code>", the refusals of that code the function makes in
	// or beneath the stop, a status it writes (sink.go) among them; "caller <function>", the calls
	// of the stopped function a function makes: anywhere in the program for a walk stop, in the
	// route's walk for a route stop, and none for a writer, which is called wherever a refusal is
	// written, or for an at-call rule; "<function> tests <form> <sentinel or type>", the tests of
	// an error a function makes against a package-level error or a type an error writer maps to a
	// refusal (errors.Is, errors.As, ==, !=, a type switch's case, a type assertion), for each walk
	// or route stop that a route's walk or routeLayers' reaches from the function, where what it
	// tests maps to a code a refusal the stop holds carries, or the stop holds a refusal whose code
	// the census cannot read; or, for a Drops stop alone, "<function> leaves <how> <type>
	// <target>", each panic and each channel send of a value that can hold an error in the stopped
	// function's own body (leaves). An origin pin is "unread <kind>\t<holder> <origin>\t<stops>":
	// each origin the census reads as an unread code that a function of a site stop of that code
	// (Sites[f][""]) hands a writer, by the function whose own body holds it, pinned once under its
	// kind (Origins) with the number of such site stops it reaches. A read-first line is
	// "readfirst <route>\t<checks>\t1": the read checks the READ-FIRST rule finds first on a route of
	// rowsHiddenByHandler ("<function> <check>", " or " between two), and on api.server.answerHeldKey.
	Held string
	// Origins are the kinds of the unread origins the origin pins hold (originKind), each with why
	// an origin of the kind carries no error a writer maps, or the refusal the judge reaches for
	// it: one reason for every pin of the kind. A kind the census holds that names no reason, and a
	// reason of a kind it holds none of, are faults. A table with no Origins pins no origin.
	Origins map[string]string
	// StatusAnswerers are the functions whose int result is the status of the code they are given:
	// a status a WritesStatus site writes off one is the refusal of that code, its first argument
	// of apicode.Code, at the status of its first int argument where the code's status is the
	// call's (sink.go). Each is named by the census's name for it, with its reason.
	StatusAnswerers map[string]string
	// StatusReaders are the functions outside the module that take the ResponseWriter and write a
	// status the census reads: by its argument, or the statuses it writes itself; by the
	// function's package path and its name there ("net/http.Error").
	StatusReaders map[string]StatusReader
	// NoStatus are the functions outside the module that take the ResponseWriter, or are methods
	// of net/http.ResponseController, and write no status, each with its reason.
	NoStatus map[string]string
	// ServeHTTP are the calls of a handler's ServeHTTP outside the module, through http.Handler or
	// on a type of another module, that write no status the census must read, by site, each with
	// its reason; any other is a status the census cannot read.
	ServeHTTP map[SiteKey]string
	// RowIndependent are the functions a route of rowsHiddenByHandler may call before its read
	// check (readFirst), by the census's name for each, with why it depends on no stored row: it
	// reads the request's shape, or the caller's class and scopes; one handed the
	// http.ResponseWriter answers only a refusal. A field ("<package>.<type>.<field>") is a flag
	// that a condition reads, and "<function> under <flag>" admits the function only in a branch
	// whose condition holds the flag as a conjunct.
	RowIndependent map[string]string
	// ResultOnly are the calls of the standard library that compute only their result, which the
	// walk of the capability route's writes passes (writes.go): a package by its path ("strings"),
	// a function by its package's path and its name ("fmt.Sprintf"), a type by its package's path
	// and its name ("time.Time"), whose value methods, or an interface's methods, or a call
	// through a value of a func type, it passes, a method by its type's name and its own
	// ("sync.Mutex.Lock"), a function with its constant first argument
	// ("runtime.GOMAXPROCS(0)"), and any of these in one function alone ("<function> <call>",
	// the function that makes the call as the census names it), each with its reason.
	ResultOnly map[string]string
	// ThirdParty are the functions and methods of another module than the standard library that
	// compute only their result, which the walk passes: each by its exact name, as ResultOnly
	// names a function or a method, never a package or a type, with the module and the version
	// of it the entry was read against, which go.mod must require (or replace it with), and its
	// reason.
	ThirdParty map[string]ThirdPartyRead
	// DocsReads are the methods of docs.Service the walk of the capability route's writes passes,
	// by the census's name ("docs.Service.ReadDocument"), each with why it writes nothing; it
	// reports a call of any other.
	DocsReads map[string]string
	// OutboundReads are the outbound calls the walk of the capability route's writes passes, each
	// with why it changes nothing where it goes: one outside the module by its name as ResultOnly
	// names a method ("net/http.Client.Head"), one of the module's clients by the census's name.
	OutboundReads map[string]string
	// ResolutionCalls are the functions of the module the caller resolution calls that the walk
	// passes and does not enter only where the walk from the capability route's handler reaches
	// the call, never a judge, each by the census's name with its reason.
	ResolutionCalls map[string]string
	// Calls are the calls of a method or a func value of a field of package api's Deps the walk
	// of the capability route's writes passes, by site (the form the method's or the field's
	// name, the ordinal among the function's Deps calls of that form), each with its reason.
	Calls map[SiteKey]Call
	// Resolution is the caller resolution's list of writes: each statement site the walk from the
	// capability route's handler admits, but no judge reaches, with the table and the columns
	// its write writes, or no table for a statement that writes none.
	Resolution []ResolutionWrite
	// BuiltReads are the statements the walk of the capability route's writes meets whose SQL is
	// built at run time, by site (the statement method's name, the ordinal among the function's
	// statements of that name), each with the hash of the code that builds its text, as a
	// built-statement stop pins it, and why every text it builds only reads.
	BuiltReads map[SiteKey]BuiltRead
	// CheckLayers are the rows of routeLayerTable that wrap the capability route's request, each
	// by its wrap function's census name ("api.server.drainBeforeAnswer"), which a test of package
	// api holds to the rows whose applies holds for the mounted route. The walk of the
	// capability route's writes admits the types these rows' wrappers convert, and no other row's.
	CheckLayers []string
}

// BuiltRead is a statement whose SQL is built at run time that the walk of the capability route's
// writes passes (Census.BuiltReads): Code, the hash of the code that builds its text, and the
// reason. It holds only while the walk cannot read the text, the code still hashes to Code, and
// no string literal of that code reads as a write, a lock or a transaction's begin or end.
//
// Where the text takes a leaf no hash holds, the entry names each such leaf in Leaves, as the
// census words it, and the reason says why the text is a read whatever the leaf holds; Code then
// also holds the code of each function of Functions, which builds the text behind those leaves,
// and the entry holds only while no non-test file of the program calls, or takes as a value, any
// function of Uncalled. Functions and Uncalled name functions as program.TextName does.
type BuiltRead struct {
	Code, Reason string
	Functions    []string
	Leaves       []string
	Uncalled     []string
}

// ThirdPartyRead is a function or a method of another module that computes only its result
// (Census.ThirdParty): the module, the version of it the reason was read against, and the reason;
// or one that calls back into the module, whose Followed are the implementations of the module
// main hands it, by the census's name, and whose FollowedInterfaces are the interfaces of its own
// module ("<path>.<name>") through which it calls whatever the module registers with it: the
// walk enters, at its call, each Followed and each method of each type of the module that
// implements a FollowedInterfaces interface.
type ThirdPartyRead struct {
	Module, Version, Reason string
	Followed                []string
	FollowedInterfaces      []string
}

// StatusReader is how a function outside the module that takes the ResponseWriter reads the
// status it writes: its argument at Argument (-1 for none), and each status of Statuses, which it
// writes itself.
type StatusReader struct {
	Argument int
	Statuses []int
	Reason   string
}

// SiteKey names one site of a function: the function by the census's name for it, the form (for a
// ServeHTTP call, "ServeHTTP"), and the site's ordinal among that function's sites of that form,
// counted from 1.
type SiteKey struct {
	Function, Form string
	Ordinal        int
}

// Call is how the walk of the capability route's writes passes a call of a Deps field: as a read,
// or followed into Followed, the implementations main wires in, by the census's name for each,
// which must each be in package api's closure for the entry to hold.
type Call struct {
	Read     bool
	Followed []string
	Reason   string
}

// ResolutionWrite is one statement site of the caller resolution's list (Census.Resolution): the
// table and the columns, sorted, its write writes, or no table for a statement that writes none.
type ResolutionWrite struct {
	Site    SiteKey
	Table   string
	Columns []string
}

// WalkStop is a walk stop, why the census counts nothing in or beneath its function, and what
// its reason claims of the refusals beneath it (Kind).
type WalkStop struct {
	Reason string
	Kind   Kind
}

// Kind is what the reason of a walk or a route stop claims of the refusals beneath it. Each walk
// stop and each route stop but one that ends the step at an at-call has one.
type Kind int

const (
	// Drops is a stop whose reason is that a refusal beneath it never reaches the call's answer,
	// since a function logs it, records it or drops it and answers on. It holds only while its
	// function's signature can carry no error out (drops), and pins what Census.Held pins for it.
	Drops Kind = iota + 1
	// Holds is a stop whose reason is that no input of a step and no row a write of this server
	// stores can make the refusals Census.Held pins for it refuse.
	Holds
)

// SiteStop is a site stop: how many refusals of its code its function makes, and why the census
// counts none of them. Code, where set, pins the hash of the function's code and of the code that
// builds each statement its QueryRows build at run time (builtCode.siteCode), for a stop whose
// reason leans on how those statements are built, so an edit of that code fails the stop until it
// is read again; Insert names the table such a statement inserts into, whose triggers and rules
// the reason leans on (OneRowInsertTables), and Upsert marks one whose INSERT updates the row it
// conflicts on (ON CONFLICT DO UPDATE), where the table's update triggers and rules can drop the
// row too (OneRowUpsertTables).
type SiteStop struct {
	Count        int
	Reason       string
	Code, Insert string
	Upsert       bool
}

// LiteralStop is a site stop at the Count refusals of Code that one function literal In declares
// makes.
type LiteralStop struct {
	In, Code string
	Count    int
	Reason   string
}

// OneRowStop is a one-row stop: why its statement answers one row, and, for an INSERT, the table
// the statement inserts into (Insert), whose triggers and rules the reason leans on
// (OneRowInsertTables).
type OneRowStop struct {
	Reason, Insert string
}

// SameReadStop is a same-read stop: Earlier, each earlier read by its function, with the hash of
// the statement the stop matches the later read's by (its constant's, or the built-statement
// hash of one built at run time), or "" where it matches by the read function itself; and why an
// earlier read finding the row means the later one finds it, which, where the statements
// differ, shows that the earlier one's condition implies the later one's.
type SameReadStop struct {
	Earlier map[string]string
	Reason  string
}

// RouteStop is a stop of the census at a (route, entry) or (route, rule) pair. AtCall names the
// rule the route's judge names at-call that the step ends at, for a general route stop, which
// takes no kind; it is empty for any other route stop, whose Kind says what its reason claims, as
// a walk stop's does.
type RouteStop struct {
	Reason, AtCall string
	Kind           Kind
}

// Stops is the census of the server's routes.
var Stops = Census{
	Walk:            walkStops,
	Sites:           siteStops,
	Literals:        literalStops,
	OneRow:          oneRowStops,
	Built:           builtStops,
	SameRead:        sameReadStops,
	Routes:          routeStops,
	Held:            stopsHeld,
	Origins:         unreadOrigins,
	RowIndependent:  rowIndependent,
	StatusAnswerers: statusAnswerers,
	StatusReaders:   statusReaders,
	NoStatus:        noStatus,
	ServeHTTP:       serveHTTP,
	ResultOnly:      resultOnly,
	ThirdParty:      thirdParty,
	Calls:           depsCalls,
	Resolution:      resolutionWrites,
	OutboundReads:   outboundReads,
	ResolutionCalls: resolutionCalls,
	BuiltReads:      builtReads,
	CheckLayers: []string{
		"api.server.drainBeforeAnswer", "api.server.varyOnDisplayTreesLayer", "api.server.refuseLimitedToken", "api.server.asOfGate",
		"api.server.readV2QueryLayer", "api.server.refuseUnstorableParametersLayer", "api.server.resolveIDPrefixes",
		"api.server.refuseChangedLoginLayer", "api.server.writeNeedsASignedInPerson", "api.server.withinSessionScope",
		"api.server.withinProjectScope", "api.server.gateDelegatedWriteLayer", "api.server.withinGoingRunLayer", "api.server.readV2BodyLayer",
		"api.server.gateCredentialCreationStates", "api.server.gateApproveOnlyStates", "api.server.gateV2Authorities",
		"api.server.readV2UploadLayer", "api.server.withinSeenDocument", "api.server.reportsContextEndLayer",
	},
}

// resolutionWrites are the caller resolution's writes (Census.Resolution), as the trace test of
// package api lists them (callerResolutionWrites, capability_check_test.go): a token's use, a
// broker caller's spent proof, a signed-in person's own row, and the end of a lapsed sign-in,
// whose transaction (PgPeopleStore.EndSubject) locks the person's row, advances its sessions'
// generation and forgets its confirmation.
var resolutionWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs",
		Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Record", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"email"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.ConfirmSubject", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.End", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "QueryRow", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 2}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Commit", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Rollback", Ordinal: 1}},
}

// outboundReads are the outbound calls the walk of the capability route's writes passes, each with
// why it changes nothing where it goes (Census.OutboundReads).
var outboundReads = map[string]string{
	"ciphertoken.Verifier.introspect": "it reads Dispatch's own projected account token (Options.Account, ciphertoken.AccountToken, a file read; " +
		"cmd/dispatch/startup_auth.go) and POSTs the presented token to the secrets broker's introspection endpoint (introspect.go), which answers " +
		"the token's state and changes nothing",
	"oidc.Keys.read": "it GETs the issuer's JSON Web Key Set at the Keys' jwksURI with its HTTPClient, a plain &http.Client{} (NewKeysAt, keys.go; " +
		"no caller replaces it), and parses the set it answers into the keys Key selects from, changing nothing",
}

// resolutionCalls are the caller resolution's own calls the walk passes on the walk from the
// capability route's handler alone (Census.ResolutionCalls).
var resolutionCalls = map[string]string{
	"oidc.CodeFlow.Refresh": "the browser sign-in's renewal: identity.Membership.refresh redeems the person's refresh token at the identity " +
		"provider for new tokens (codeflow.go), which the resolution of every request's caller may do and no judge does",
}

// builtReads are the statements the walk of the capability route's writes reaches whose SQL is
// built at run time, each with why every text it builds only reads (Census.BuiltReads).
var builtReads = map[SiteKey]BuiltRead{
	{Function: "refs.readItemState", Form: "QueryRow", Ordinal: 1}: {Code: "983d0723d617b1be",
		Reason: "it reads the item's state row: a select over the item's table and its block state table (itemStateStatement), whose names the fields of " +
			"itemTables give, which ItemKind.tables sets from constants alone (item_blocks.go)"},
	{Function: "refs.storedItemBlocks", Form: "Query", Ordinal: 1}: {Code: "fe0fa0969e11de31",
		Reason: "it reads every block the item held: a select over the item's blocks table (storedItemBlocksStatement), named by itemTables.blocks and " +
			"itemTables.item, constants of ItemKind.tables (item_blocks.go)"},
	{Function: "refs.heldItemBlockLinks", Form: "Query", Ordinal: 1}: {Code: "a9dee6cf4945b353",
		Reason: "it reads the mentions the item's blocks hold: a select over its refs table (heldItemBlockLinksQuery), named by itemTables.refs and " +
			"itemTables.item, constants of ItemKind.tables, and for an ask a select of ask_block_refs and refs (item_blocks.go)"},
	{Function: "api.server.loadIssueWithProgress", Form: "QueryRow", Ordinal: 1}: {Code: "1a15b7ace4793543",
		Reason: "it reads one issue with its progress: the select issueRowSelect writes over the issue, its advances, components, repository and " +
			"priority terms (issue_queries.go). asof.sqlList quotes each event type of a package-level slice of constants as a string literal, and " +
			"documentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text is a select whatever those two leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "events.OpenedEventIDs", Form: "Query", Ordinal: 1}: {Code: "24d7946552e859bb",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "events.QueueOpenedEventIDs", Form: "Queue", Ordinal: 1}: {Code: "09a596e2130056b4",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 2}: {Code: "d53fae590d401863",
		Reason: "at a cut, it reads the open approval requests of the documents: the select openApprovalAsksAtCutFor writes (reviews.go), or " +
			"gateOpenAsksAtCutStatement (approval_gate.go). asof.sqlList quotes the event types of a slice of constants, and documentRolePredicate " +
			"adds a dot to its alias, a constant each caller hands it, so the text is a select whatever those leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 3}: {Code: "cb0ea995c199de8e",
		Reason: "it reads the open approval requests of the documents: the select openApprovalAsksFor writes (reviews.go), or " +
			"gateOpenAsksStatement (approval_gate.go). documentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text " +
			"is a select whatever that leaf holds",
		Leaves: []string{documentRoleAliasLeaf}},
	{Function: "api.queryAskReads", Form: "Query", Ordinal: 1}: {Code: "67ef707fe5bb8faf",
		Reason: "it reads the asks of an issue or a document: the select of askReadColumns from askReadFrom (ask_rows.go) each listIssueAsksQuery " +
			"and listArtifactAsksQuery variable holds (asks.go). asks.answerKindsList quotes each answer kind AnswerKinds names, a list of constants, " +
			"so the text is a select whatever that leaf holds",
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/asks.answerKindsList"}},
	{Function: "refs.QueueBacklinkCounts", Form: "Queue", Ordinal: 1}: {Code: "bebbd8f123b1ebe9",
		Reason: "it counts the edges into each address: a select of to_id, count(*) over the union of the arms backlinkTargetArms builds " +
			"(backlinkCountSQL), each a select backlinkArm.sql or backlinkTarget.readOnce writes, whose code the entry pins (backlink_counts.go). " +
			"A test's rewrite, which WithCountStatement alone puts in a context, may replace the statement, and no non-test file calls it",
		Functions: []string{dispatchPath + "/refs.backlinkArm.sql", dispatchPath + "/refs.backlinkTarget.readOnce"},
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.backlinkCountSQL",
			"the call rewrite in " + dispatchPath + "/refs.backlinkCountStatement"},
		Uncalled: []string{dispatchPath + "/refs.WithCountStatement"}},
}

// The leaves builtReads' entries name, as the census words them, and the reason the two reads of
// an ask's opening events share.
const (
	dispatchPath          = "github.com/sjawhar/envoy/internal/dispatch"
	sqlListLeaf           = "strings.Join of a slice that is no literal in " + dispatchPath + "/asof.sqlList"
	documentRoleAliasLeaf = "the parameter alias, which the body assigns in " + dispatchPath + "/api.documentRolePredicate"
	cutLiteralLeaf        = "the call c.t.Format in " + dispatchPath + "/asof.Cut.String"
	openedEventIDsRead    = "it reads the lowest event id of each ask's opening events at the cut: a select over asof.AskEventsAtCut (identity.go). " +
		"Cut.Literal formats a time as a quoted timestamp (asof.go), and asof.sqlList quotes the event types of a slice of constants, so the " +
		"text is a select whatever the cut"
)

// parentStatusRuleRead is why a judge's read of ParentStatusRule writes nothing.
const parentStatusRuleRead = "ParentStatusRule is a struct of package api whose On answers its field on (parent_status_rule.go), " +
	"which main sets at boot from DISPATCH_PARENT_STATUS_RULE (cmd/dispatch/startup_application.go), and runs nothing"

// depsCalls are the calls of a Deps field the walk of the capability route's writes passes, each
// a read or followed into the implementations main wires in (Census.Calls).
var depsCalls = map[SiteKey]Call{
	{Function: "api.server.optionalActor", Form: "Login", Ordinal: 1}: {
		Followed: []string{"identity.CookieIdentity.Login", "identity.HeaderIdentity.Login", "identity.IAPIdentity.Login", "identity.NoBrowserIdentity.Login"},
		Reason: "main wires the identity requestIdentityFor builds (cmd/dispatch/signin.go), one of identity's CookieIdentity, HeaderIdentity, " +
			"IAPIdentity and NoBrowserIdentity, each a value whose Login the walk judges",
	},
	{Function: "api.server.brokerTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"ciphertoken.Verifier.Verify"},
		Reason:   "BrokerTokens is a *ciphertoken.Verifier, a struct, which main wires in (cmd/dispatch/startup_services.go), so the call runs its Verify",
	},
	{Function: "api.server.brokerTokenActor", Form: "RetryAfter", Ordinal: 1}: {
		Read:   true,
		Reason: "ciphertoken.Verifier.RetryAfter answers the interval of its address limit (ratelimit.Keyed.Every), read under an in-process lock",
	},
	{Function: "api.server.serviceTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"oidc.VerifierSet.Verify"},
		Reason: "main wires the *oidc.VerifierSet serviceTokenVerifier builds (cmd/dispatch/startup_auth.go), or none, so the call runs " +
			"oidc.VerifierSet.Verify",
	},
	{Function: "api.server.judgeApprovalRequest", Form: "refuseSpecForm", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.refuseSpecForm"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeAskAnswer", Form: "approvalDocuments", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.approvalDocuments"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeIssueWrite", Form: "On", Ordinal: 1}:        {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueWrite", Form: "On", Ordinal: 2}:        {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueStatusChange", Form: "On", Ordinal: 1}: {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueCreateWrite", Form: "On", Ordinal: 1}:  {Read: true, Reason: parentStatusRuleRead},
}

// resultOnly are the calls outside the module the walk of the capability route's writes passes,
// each computing only its result (Census.ResultOnly).
var resultOnly = map[string]string{
	"strings":                    "its functions compute their result from their arguments",
	"strconv":                    "its functions compute their result from their arguments",
	"errors":                     "its functions compute their result from their arguments; errors.As writes only through its pointer argument",
	"slices":                     "its functions compute their result from their arguments, and sort or modify only the slice they are given",
	"maps":                       "its functions compute their result from their arguments, and modify only the map they are given",
	"sort":                       "it orders the slice it is given and writes nothing else",
	"encoding/json":              "it encodes and decodes values and writes nothing outside them",
	"fmt.Sprint":                 "it formats its arguments into its result",
	"fmt.Sprintf":                "it formats its arguments into its result",
	"fmt.Sprintln":               "it formats its arguments into its result",
	"fmt.Errorf":                 "it formats its arguments into a new error",
	"time.Time":                  "its value methods compute their result from the time",
	"time.Duration":              "its value methods compute their result from the duration",
	"context.Background":         "it answers the empty context",
	"context.TODO":               "it answers the empty context",
	"context.WithValue":          "it derives a new context from the one it is given and writes nothing",
	"context.WithCancel":         "it derives a new context from the one it is given and writes nothing",
	"context.WithCancelCause":    "it derives a new context from the one it is given and writes nothing",
	"context.WithoutCancel":      "it derives a new context from the one it is given and writes nothing",
	"context.WithTimeout":        "it derives a new context from the one it is given and writes nothing",
	"context.WithDeadline":       "it derives a new context from the one it is given and writes nothing",
	"context.WithTimeoutCause":   "it derives a new context from the one it is given and writes nothing",
	"context.WithDeadlineCause":  "it derives a new context from the one it is given and writes nothing",
	"context.Cause":              "it answers the cause of the context's end",
	"context.Context":            "its methods answer the context's deadline, end, error and values",
	"context.CancelFunc":         "it ends the context it was made with, which only the work under that context reads",
	"context.CancelCauseFunc":    "it ends the context it was made with, which only the work under that context reads",
	"bytes":                      "its functions compute their result from their arguments, and a Buffer's and a Reader's methods change only the value the caller holds",
	"unicode":                    "its functions compute their result from their arguments",
	"unicode/utf8":               "its functions compute their result from their arguments",
	"unicode/utf16":              "its functions compute their result from their arguments",
	"math":                       "its functions compute their result from their arguments",
	"cmp":                        "its functions compute their result from their arguments",
	"html":                       "its functions compute their result from their arguments",
	"mime":                       "its functions compute their result from their arguments",
	"encoding/hex":               "it encodes its arguments into its result or the slice it is given",
	"encoding/base64":            "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/binary":            "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/json/jsontext":     "it reads JSON tokens from the reader it is given and writes nothing outside the decoder",
	"encoding/json/v2":           "it encodes and decodes values and writes nothing outside them",
	"crypto/sha256":              "its functions hash their arguments into their result",
	"crypto/subtle":              "its functions compare their arguments",
	"hash/maphash":               "a Hash hashes what it is written into its own state, which the caller holds",
	"container/list":             "a List's methods change only the list the caller holds",
	"net/netip":                  "it parses and computes addresses from its arguments",
	"net/url":                    "it parses, escapes and builds URLs and query values from its arguments, and a Values' methods change only the map the caller holds",
	"regexp":                     "it compiles and matches expressions against its arguments",
	"net.SplitHostPort":          "it splits its argument",
	"net/http.DetectContentType": "it reads the content type its argument's bytes show",
	"syscall.Errno.Error":        "it renders the error number",
	"time.Now":                   "it reads the clock",
	"time.Since":                 "it reads the clock",
	"time.Parse":                 "it parses its argument",
	"time.Unix":                  "it builds a time from its arguments",
	"time.UnixMilli":             "it builds a time from its argument",
	"runtime.Callers":            "it reads the calling goroutine's stack into the slice it is given",
	"runtime.CallersFrames":      "it reads the frames of the program counters it is given",
	"runtime.Frames.Next":        "it reads the next frame of the program counters it holds",
	"runtime/debug.Stack":        "it reads the calling goroutine's stack",
	"sync.Mutex.Lock":            syncLockReason,
	"sync.Mutex.Unlock":          syncLockReason,
	"sync.RWMutex.Lock":          syncLockReason,
	"sync.RWMutex.Unlock":        syncLockReason,
	"sync.RWMutex.RLock":         syncLockReason,
	"sync.RWMutex.RUnlock":       syncLockReason,
	"log/slog": "a log line, no state the API serves: cmd/dispatch installs slog.New(slog.NewTextHandler(os.Stderr, nil)) as the default (startup_preflight.go), " +
		"and the other loggers it builds write to standard error or to the command's own output, a stream and no store",
	"reflect.DeepEqual":              reflectReason,
	"reflect.New":                    reflectReason,
	"reflect.PointerTo":              reflectReason,
	"reflect.TypeFor":                reflectReason,
	"reflect.TypeOf":                 reflectReason,
	"reflect.ValueOf":                reflectReason,
	"reflect.Zero":                   reflectReason,
	"reflect.StructField.IsExported": reflectReason,
	"reflect.StructTag.Get":          reflectReason,
	"reflect.Type.Elem":              reflectReason,
	"reflect.Type.Field":             reflectReason,
	"reflect.Type.Fields":            reflectReason,
	"reflect.Type.Implements":        reflectReason,
	"reflect.Type.Kind":              reflectReason,
	"reflect.Type.NumField":          reflectReason,
	"reflect.Type.String":            reflectReason,
	"reflect.Value.Elem":             reflectReason,
	"reflect.Value.Equal":            reflectReason,
	"reflect.Value.Field":            reflectReason,
	"reflect.Value.Index":            reflectReason,
	"reflect.Value.Interface":        reflectReason,
	"reflect.Value.IsNil":            reflectReason,
	"reflect.Value.IsValid":          reflectReason,
	"reflect.Value.Kind":             reflectReason,
	"reflect.Value.Len":              reflectReason,
	"reflect.Value.MapIndex":         reflectReason,
	"reflect.Value.MapKeys":          reflectReason,
	"reflect.Value.NumField":         reflectReason,
	"reflect.Value.Type":             reflectReason,

	// In-process state.
	"sync.Map.Load":                     inProcessReason,
	"sync.Map.LoadOrStore":              inProcessReason,
	"sync.Once.Do":                      inProcessReason + ": it runs the function it is handed once, which the walk follows",
	"sync.Pool.Get":                     inProcessReason,
	"sync.WaitGroup.Add":                inProcessReason,
	"sync.WaitGroup.Done":               inProcessReason,
	"sync.WaitGroup.Go":                 inProcessReason + ": it runs the function it is handed, which the walk follows",
	"sync.WaitGroup.Wait":               inProcessReason,
	"sync/atomic.Bool.CompareAndSwap":   inProcessReason,
	"sync/atomic.Bool.Load":             inProcessReason,
	"sync/atomic.Int64.Add":             inProcessReason,
	"sync/atomic.Int64.Load":            inProcessReason,
	"sync/atomic.Int64.Store":           inProcessReason,
	"sync/atomic.Pointer.Load":          inProcessReason,
	"sync/atomic.Pointer.Store":         inProcessReason,
	"sync/atomic.Uint64.Add":            inProcessReason,
	"sync/atomic.Uint64.CompareAndSwap": inProcessReason,
	"sync/atomic.Uint64.Load":           inProcessReason,
	"time.NewTicker":                    inProcessReason,
	"time.NewTimer":                     inProcessReason,
	"time.Ticker.Stop":                  inProcessReason,
	"time.Timer.Stop":                   inProcessReason,
	"crypto/hmac.New":                   "it builds a keyed hash in memory",
	"crypto/hmac.Equal":                 "it compares two MACs in constant time",
	"crypto/cipher.AEAD.Open":           "it decrypts and authenticates its argument into its result",
	"crypto/cipher.AEAD.Seal":           "it encrypts and authenticates its argument into its result",
	"hash.Hash.Sum":                     "it appends the hash's digest to its argument",
	"math/bits.OnesCount64":             "it counts its argument's set bits",
	"net/http.ParseTime":                "it parses an HTTP date",
	"time.Until":                        "it answers the time from the process's clock to its argument",
	"io.LimitReader":                    "it wraps a reader, reading nothing until its result is read",
	"io.TeeReader":                      "it wraps a reader and the writer it copies into, reading nothing until its result is read",
	"io.ReadAll":                        "it reads the reader it is handed to its end into its result",
	"os.Getenv":                         "it reads the process's environment",
	"os.ReadFile":                       "it reads a file",
	"runtime.GOMAXPROCS(0)":             "with 0 it reads the process's thread limit and sets nothing",
	"context.AfterFunc": "an in-process registration: it runs the function it is handed, which the walk follows, once its context ends, " +
		"and holds no state outside the process",
	"api.parentStatusConflict.Error fmt.Fprintf": "it formats into the strings.Builder the method builds its words in (parent_status_rule.go)",
	"specform.Message fmt.Fprintf":               "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"specform.ChangesReason fmt.Fprintf":         "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"auth.mac io.Writer.Write":                   "it writes into the HMAC the function builds (hmac.New, session.go), which hashes and stores nothing",
	"api.boundaryMask.Write io.Writer.Write": "it writes into the digest bodyDigest wraps it around (request_keys.go), a hash of the keyed body, " +
		"which stores nothing",
	"api.acquireGzip compress/gzip.Writer.Reset":            "it points a pooled compressor at the response it compresses, the route's own answer",
	"api.compressingWriter.pass compress/gzip.Writer.Write": "it compresses the route's own answer into the response",
	"api.drainingWriter.begin io.CopyN":                     "it drains the request's own body into io.Discard (body_drain.go)",
	"api.server.readFor net/http.NewResponseController":     "it reaches the request's own connection, to bound how long its body is read",
	"api.server.readFor net/http.ResponseController.SetReadDeadline": "it bounds how long the request's own connection is read, " +
		"a deadline of this process's socket",
	"api.spillWriter.Write os.File.Write": "it writes the keyed request's body to the temporary file readKeyedBody creates for that request " +
		"alone (os.CreateTemp, request_keys.go), which the request's keyedBody.close closes and removes",
}

// syncLockReason is why the walk passes a lock of package sync.
const syncLockReason = "an in-process lock, no state outside the process"

// inProcessReason is why the walk passes the in-process state of packages sync, sync/atomic and
// time.
const inProcessReason = "in-process state, no state outside the process"

// reflectReason is why the walk passes a method or function of package reflect it names: each calls
// no function of its value, so Value.Call, Value.CallSlice and every route to a Method value stay
// reported.
const reflectReason = "it reads or builds a type or a value and calls no function of it"

// thirdParty are the functions and methods of another module the walk of the capability route's
// writes passes (Census.ThirdParty), each read against the version go.mod requires.
var thirdParty = withThirdPartyLists(map[string]ThirdPartyRead{
	"github.com/google/uuid.Parse":       {Module: uuidModule, Version: uuidVersion, Reason: "it parses its argument"},
	"github.com/google/uuid.UUID.String": {Module: uuidModule, Version: uuidVersion, Reason: "it renders the id"},
	"github.com/google/uuid.NewString":   {Module: uuidModule, Version: uuidVersion, Reason: "it reads crypto/rand into a new id and writes nothing"},
	"golang.org/x/text/cases.Lower":      {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Upper":      {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Caser.String": {Module: textModule, Version: textVersion,
		Reason: "it maps its argument into its result, changing only the caser the caller holds"},
	"golang.org/x/text/cases.Fold":               {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/unicode/norm.Form.String": {Module: textModule, Version: textVersion, Reason: "it maps its argument into its normal form"},
	"github.com/coreos/go-oidc/v3/oidc.IDToken.Claims": {Module: oidcModule, Version: oidcVersion,
		Reason: "it decodes the claims the token holds into its argument"},
	"authelia.com/provider/oauth2.ErrorToRFC6749Error": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it answers its argument as an RFC 6749 error, or a new one wrapping it"},
	"authelia.com/provider/oauth2/handler/rfc9449.ParseProof": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it parses the proof and checks its header, key and signature, and stores nothing"},
	"golang.org/x/oauth2.Token.Extra": {Module: oauth2Module, Version: oauth2Version, Reason: "it reads a field of the token's raw response"},
	"authelia.com/provider/oauth2/handler/rfc9449.DefaultStrategy.ValidateResourceAccess": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it checks the DPoP proof against the token and asks the strategy's configuration and storage, which the verifier hands it " +
			"(ciphertoken.Options.Replay, cmd/dispatch/startup_auth.go; brokertoken.go: proofConfig, withoutNonces), whether the proof is spent",
		Followed: []string{
			"ciphertoken.proofConfig.GetDPoPAllowedJWSAlgorithms", "ciphertoken.proofConfig.GetDPoPClockSkew", "ciphertoken.proofConfig.GetDPoPProofLifespan",
			"ciphertoken.proofConfig.GetDPoPNonceLifespan", "ciphertoken.withoutNonces.CreateDPoPNonce", "ciphertoken.withoutNonces.IsDPoPNonceValid",
			"dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed",
		}},
	"github.com/coreos/go-oidc/v3/oidc.IDTokenVerifier.Verify": {Module: oidcModule, Version: oidcVersion,
		Reason: "it checks the token's claims and hands its signature to the key set the module gives it (oidc.keySet, keyset.go; " +
			"gooidc.NewVerifier in verifier.go and iap.go)",
		Followed: []string{"oidc.keySet.VerifySignature"}},
	"github.com/go-jose/go-jose/v4.ParseSignedCompact": {Module: joseModule, Version: joseVersion,
		Reason: "it splits and decodes the compact serialization of a JWS it is handed into the JSONWebSignature it answers (jws.go), storing nothing"},
	"github.com/go-jose/go-jose/v4.JSONWebSignature.Verify": {Module: joseModule, Version: joseVersion,
		Reason: "it checks the signature against the key it is handed and answers the payload (signing.go); the key oidc.keySet hands it is a " +
			"crypto.PublicKey that oidc.Keys selects from a parsed set (selectKey, keys.go), no module type that could call back into the module"},
	"golang.org/x/sync/singleflight.Group.Do": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
	"golang.org/x/sync/singleflight.Group.DoChan": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
})

// The modules ThirdParty's entries name, at the versions go.mod requires.
const (
	uuidModule      = "github.com/google/uuid"
	uuidVersion     = "v1.6.0"
	textModule      = "golang.org/x/text"
	textVersion     = "v0.45.0"
	goldmarkModule  = "github.com/yuin/goldmark"
	goldmarkVersion = "v1.8.6"
	oidcModule      = "github.com/coreos/go-oidc/v3"
	oidcVersion     = "v3.21.0"
	autheliaModule  = "authelia.com/provider/oauth2"
	autheliaVersion = "v0.3.3"
	oauth2Module    = "golang.org/x/oauth2"
	oauth2Version   = "v0.38.0"
	syncModule      = "golang.org/x/sync"
	syncVersion     = "v0.25.0"
	ygoModule       = "github.com/reearth/ygo"
	ygoVersion      = "v1.55.1-legion.26"
	joseModule      = "github.com/go-jose/go-jose/v4"
	joseVersion     = "v4.1.6"
)

// goldmarkChanges are goldmark's methods and functions, by their package within the module, that
// change only the tree, the parser context or the reader the caller built, or visit a tree with
// the walker it is handed, which the walk follows.
var goldmarkChanges = []string{
	"ast.BaseNode.RemoveChild", "ast.BaseNode.SetAttribute", "ast.BaseNode.SetPos", "ast.NewRawTextSegment", "ast.Node.InsertAfter",
	"ast.Node.InsertBefore", "ast.Node.RemoveChild", "ast.Node.ReplaceChild", "ast.Node.SetAttribute", "ast.Walk", "parser.Context.Get",
	"parser.Context.Set", "parser.NewContext", "parser.WithContext", "text.NewReader",
}

// ygoReads are ygo's methods and functions, by their package within the module, that encode or
// decode a buffer the caller holds, or read an awareness's states under its own in-process lock.
var ygoReads = []string{
	"awareness.Awareness.EncodeUpdate", "awareness.Awareness.GetStates", "encoding.Decoder.ReadVarString", "encoding.Decoder.ReadVarUint",
	"encoding.Decoder.Remaining", "encoding.EncodeBytes", "encoding.Encoder.WriteRaw", "encoding.Encoder.WriteVarString",
	"encoding.Encoder.WriteVarUint", "encoding.NewDecoder",
}

// goldmarkParse is goldmark's parse and the parser it hands out: the parse runs every block and
// inline parser and every transformer registered with it, which the module registers
// (pmdoc/display.go, parse.go, table.go and its extensions), so the walk enters each method of
// each type of the module that implements one of those interfaces.
var goldmarkParse = map[string]ThirdPartyRead{
	goldmarkModule + ".Markdown.Parser": {Module: goldmarkModule, Version: goldmarkVersion, Reason: "it answers the parser the Markdown was built with"},
	goldmarkModule + "/parser.Parser.Parse": {Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it parses the reader into a tree with the parsers and transformers registered with it",
		FollowedInterfaces: []string{
			goldmarkModule + "/parser.BlockParser", goldmarkModule + "/parser.InlineParser", goldmarkModule + "/parser.ASTTransformer",
			goldmarkModule + "/parser.ParagraphTransformer",
		}},
}

// goldmarkReads are goldmark's methods and functions, by their package within the module, that
// read its tree, a segment of its source or a byte without changing anything.
var goldmarkReads = []string{
	"ast.Node.Kind", "ast.Node.Type", "ast.Node.Parent", "ast.Node.FirstChild", "ast.Node.LastChild", "ast.Node.NextSibling",
	"ast.Node.PreviousSibling", "ast.Node.ChildCount", "ast.Node.HasChildren", "ast.Node.Lines", "ast.Node.Pos", "ast.Node.Attribute",
	"ast.Node.HasBlankPreviousLines", "ast.BaseNode.Attribute", "ast.BaseNode.AttributeString", "ast.BaseNode.ChildCount",
	"ast.BaseNode.FirstChild", "ast.BaseNode.LastChild", "ast.BaseNode.NextSibling", "ast.BaseNode.Parent", "ast.BaseNode.Pos",
	"ast.BaseNode.PreviousSibling", "ast.BaseBlock.Lines", "ast.Text.HardLineBreak", "ast.Text.SoftLineBreak", "ast.Text.IsRaw",
	"ast.Text.Value", "ast.AutoLink.Label", "ast.FencedCodeBlock.Language", "ast.HTMLBlock.HasClosure", "ast.List.IsOrdered",
	"ast.NodeKind.String", "extension/ast.Alignment.String", "text.Segment.IsEmpty", "text.Segment.Value", "text.Segment.WithStart",
	"text.Segment.WithStop", "text.Segments.At", "text.Segments.Len", "util.FindClosure", "util.FindEmailIndex", "util.FindURLIndex",
	"util.IsBlank", "util.IsPunct", "util.IsPunctRune", "util.IsSpace", "util.IsSpaceRune", "util.ToRune",
}

// withThirdPartyLists is reads with an entry for each of goldmarkReads, goldmarkChanges and
// ygoReads, and each of goldmarkParse.
func withThirdPartyLists(reads map[string]ThirdPartyRead) map[string]ThirdPartyRead {
	for _, name := range goldmarkReads {
		reads[goldmarkModule+"/"+name] = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
			Reason: "it reads goldmark's tree, a segment of its source or a byte, and changes nothing"}
	}
	for _, name := range goldmarkChanges {
		reads[goldmarkModule+"/"+name] = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
			Reason: "it changes only the tree, the parser context or the reader the caller built, or visits a tree with the walker it is handed"}
	}
	for _, name := range ygoReads {
		reads[ygoModule+"/"+name] = ThirdPartyRead{Module: ygoModule, Version: ygoVersion,
			Reason: "it encodes or decodes a buffer the caller holds, or reads an awareness's states under its in-process lock"}
	}
	maps.Copy(reads, goldmarkParse)
	return reads
}

// statusAnswerers are the server's functions whose int result is a code's status.
var statusAnswerers = map[string]string{
	"api.refusalPair": "it answers the status the request's API version gives the code it is given (renderCode), so the code is the refusal",
	"api.renderCode": "it answers the status the version gives the code it is given, or the call's status for a code whose status is the call's, " +
		"and 500 INTERNAL for a code the version does not answer, which is no refusal",
}

// statusReaders are net/http's functions that write a status the census reads.
var statusReaders = map[string]StatusReader{
	"net/http.Error":    {Argument: 2, Reason: "it writes its code argument as the status"},
	"net/http.Redirect": {Argument: 3, Reason: "it writes its code argument as the status"},
	"net/http.NotFound": {Argument: -1, Statuses: []int{404}, Reason: "it writes 404"},
	"net/http.ServeContent": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFile": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFileFS": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
}

// noStatus are the functions outside the module that take the ResponseWriter and write no status.
var noStatus = map[string]string{
	"net/http.MaxBytesReader": "it bounds the body's reads: a read past the bound returns *http.MaxBytesError to its caller, and it writes no status",
	"net/http.NewResponseController": "it builds the controller over the ResponseWriter and writes nothing; each method is judged at its own call, " +
		"and a Hijack call is a status site of its own",
	"net/http.ResponseController.Flush":            "it sends what the writer holds, with 200 where no status was written yet, which is no refusal",
	"net/http.ResponseController.SetReadDeadline":  "it sets the connection's read deadline and writes nothing",
	"net/http.ResponseController.SetWriteDeadline": "it sets the connection's write deadline and writes nothing",
	"net/http.ResponseController.EnableFullDuplex": "it lets the handler read the body while it writes, and writes nothing",
}

// serveHTTP are the calls of a handler outside the module that write no status the census must
// read.
var serveHTTP = map[SiteKey]string{}

// stopsHeld is what each stop of Stops holds (Census.Held). CAPABILITY_CENSUS_HELD_OUT=<path>
// makes the census write the lines it finds there, to be read against each stop's reason before
// they replace these.
//
//go:embed stops_held.txt
var stopsHeld string

// walkStops are the functions of the server the walk does not enter, but the writers.
var walkStops = map[string]WalkStop{
	"api.checkGoingArguments":       {Kind: Holds, Reason: "the tool schema judges the call's shape, which the capability route refuses 400 INVALID_BODY before any step"},
	"api.server.keyedWrites":        {Kind: Holds, Reason: "the keyed layer judges the request's Idempotency-Key, which no step sends"},
	"api.server.refuseChangedLogin": {Kind: Holds, Reason: "it judges the request's Dispatch-Login header, which no step sends"},
	"api.server.withinGoingRun":     {Kind: Holds, Reason: "a step is judged as the call made for no going run"},
	"api.server.asOfGate":           {Kind: Holds, Reason: "it answers an as_of query, which the going call never sends"},
	"api.server.optionalActor":      {Kind: Holds, Reason: "the caller's own resolution, which runs for the capability request itself"},
	"api.server.queueIssueComment": {Kind: Holds, Reason: "the comment a write of this process leaves on an issue, at a visibility the code fixes: on a route a step can be " +
		"planned for it is the system actor's comment of a status change, whose graph writes are over a node and words the server builds, which policy.actor reaches " +
		"only as a code span cut to 64 runes; the outage route's join puts its body's kind, subject and last_error into the words (outageJoinComment), but no step " +
		"can be planned for POST /api/v2/projects/{key}/legion-outages, which no going tool writes and no CLI binding names, and POST /api/v2/issues hands " +
		"createIssueFrom no outage"},
	"api.server.checkBlockAttributes": {Kind: Holds, Reason: "the live attributes of the check a result names, which it reads with no refusal of its own, reached only by " +
		"the results route's resolution before its transaction (resolveCheck) and in its redo with nothing held (recordResultWithFreshWords), so no live write of " +
		"its own is open on the document and the closed-issue refusal of a write's fork read (joinRead, readFork, allowInjectOf) is never met. The judge and the call " +
		"resolve the check alike before the read (resolveCheckRows, which leaves out a check the caller may not see); past it the judge ends the step " +
		"at-call at refuseCheckProvedByCI, which judges the attributes this read answers, and the redo runs past that at-call; between them refuseUncoveredCheck " +
		"asks the credential what resolveCheckRows asked (access.CredentialCovers), so it refuses only a check whose project turned private between the two reads, " +
		"which no read can judge. So the document's refusals (DOC_SCHEMA, DOCUMENT_UNLOADABLE) are met only on a step the judge ends at that at-call; its parse of " +
		"the rendering counts no element (readBackBudget), so REQUEST_TOO_LARGE never fires, and the tree reader refuses a stored attribute value first as a schema " +
		"refusal, so INVALID_MARKDOWN never fires"},
	"api.server.missingDocumentAnswer":   {Kind: Holds, Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.seenBy":                         {Kind: Holds, Reason: "a viewer filter: its access predicate (access.CredentialCovers) leaves out of an answer's body what the caller may not read, and answers no not-found"},
	"docs.LoggedError":                   {Kind: Holds, Reason: "it renders an error for the operator's log line, and refuses nothing"},
	"api.server.readThroughPullRequests": {Kind: Drops, Reason: "it stores what GitHub says about a commit's pull requests after the result's own transaction committed; a failure is only logged"},
	"api.searchHitSnippet": {Kind: Drops, Reason: "a search hit's snippet and its tree, which scanSearchRows reads into an answer's body, as the related-item check of a " +
		"write's advice does after its commit: pmdoc.SearchSnippet answers its cut and no error, and a trace of the hit's source that fails or that the parse " +
		"refuses is logged and the hit answered with its snippet's plain tree and no ordinals, so it refuses nothing"},
	"api.storedMarkdown":     {Kind: Drops, Reason: "the near-copy gate's reading of a spec as the store would hold it: markdown the parse or the render refuses is handed back as it came, so it refuses nothing"},
	"api.readDocumentBlocks": {Kind: Drops, Reason: "the advice's count of a document's blocks: markdown the parse refuses leaves the count out of the advice, so it refuses nothing"},
	"api.server.anchorBlock": {Kind: Drops, Reason: "the anchor's block position in a comment's or an ask's answer: a document it cannot read leaves the answer without " +
		"the position, naming the read's code in anchor_block_error, and it answers no error, only whether its read failed once the request had ended, which each " +
		"caller answers as that end (ctx.Err()), so it refuses nothing"},
	"api.decodeV2Body":       {Kind: Holds, Reason: "the decoder judges the request's shape, and judgeStep decodes the step's body through it"},
	"api.builtDisplayTree":   {Kind: Drops, Reason: "it answers a text's display tree and drops any refusal of pmdoc.DisplayJSONOf's parse, so no refusal beneath it reaches an answer"},
	"api.judgedDisplayExact": {Kind: Drops, Reason: "it answers whether the parse takes a text whole and drops any refusal of pmdoc.DisplayExact's parse, so no refusal beneath it reaches an answer"},
	"api.server.storeDisplayTreesIn": {Kind: Drops, Reason: "it hands the store of the display trees of the texts a committed write stored to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.server.storeEventDisplayTrees": {Kind: Drops, Reason: "it hands the store of the display trees of the texts the published events carry to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.displayTreeReader.storeOf": {Kind: Drops, Reason: "it hands the store of the display trees a read built for itself to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.drainingWriter.begin": {Kind: Holds, Reason: "the drain's answer to a body past the route's limit (BodyLimit), that limit's 413, which it writes in place of whatever " +
		"answer the handler began, whatever error that answer was made of: judgeStep holds a step's JSON body to the same limit (decodeV2Body), " +
		"and an upload's step comes in a capability request held to a JSON body's limit, below an upload's"},
}

// siteStops are the refusals of the server the census does not count, by the function that makes
// them and their code (an access predicate's not-found by the predicate's name), each with how
// many of them the function makes: the reason holds for those alone, so a function that makes
// another number of them is reported, a refusal of the same code added beside them included.
var siteStops = map[string]map[string]SiteStop{
	"api.lockPatchOwnersAndParent": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.planStatusChange":  {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.answerContendedClaim": {
		"":                {Count: 1, Reason: unreadOriginsReason},
		"CLAIM_CONTENDED": {Count: 1, Reason: "a bounded retry whose claim holder another writer moved at every attempt, which no read can judge"},
	},
	"api.server.recordResultWithFreshWords": {"CHECK_CONTENDED": {Count: 1, Reason: "a bounded retry whose check another writer reworded at every attempt, which no read can judge"}},
	"api.server.writeComment":               {"ROUTE_CHANGED": {Count: 1, Reason: "a bounded retry whose delivery route another writer moved at every attempt (resolveThenLock), which no read can judge"}, "": {Count: 19, Reason: unreadOriginsReason}},
	"api.server.deliverMessageResuming":     {"MESSAGE_TARGET_CHANGED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt (resolveThenLock), which no read can judge"}},
	"api.server.writeIssue":                 {"RANK_CONTENDED": {Count: 1, Reason: "a bounded retry whose board placement another writer moved at every attempt, which no read can judge"}},
	"api.writeReasoningNodes": {
		"NODE_GONE": {Count: 1, Reason: "the store's write finds the document a lens stands on removed while the write waited for the issue's owner lock (graphstore.NoDocumentRowError), another writer's change, which no read can judge"},
	},
	"api.server.syncProjectSources": {
		"SOURCE_NOT_FOUND": {Count: 1, Reason: "the import's own listing of the project's sources, which the sync reaches only after projectSourcesRefusal read them: only another writer's removal of every source in between makes it refuse, which no read can judge"},
	},
	"api.writeExternalLinks": {
		"EXTERNAL_LINK_TAKEN": {Count: 1, Reason: "the unique index's own branch, the answer to a race after refuseTakenExternalLinks read the links' owners in the write's read phase"},
	},
	"api.server.createProjectFrom": {
		"":               {Count: 1, Reason: unreadOriginsReason},
		"PROJECT_EXISTS": {Count: 2, Reason: "each unique index's own branch, the answer to a race after heldProjectKeyRefusal read both rows the indexes guard in the write's transaction"},
	},
	"api.markStatusChangeFinished":   {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.resumedStatusChange": {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.readIssueCreate": {
		"access.CredentialCovers": {Count: 1, Reason: "the read of the body-named project, a target readStepTargets judges, which answers at-call TARGET_NOT_READABLE where it is missing or unreadable"},
	},
	"api.server.createIssueFrom": {
		"":                      {Count: 20, Reason: unreadOriginsReason},
		"ROLE_HOLDER_FORBIDDEN": {Count: 1, Reason: "the refusal of an outage create (outage set) whose caller is not the project's proven daemon: only the outage route sets one, and POST /api/v2/issues passes none, so no step meets it"},
	},
	"api.FindNodeUnderIssue": {
		"NOT_FOUND": {Count: 2, Reason: "the read of a lens's on or triggered_by, a body-named row readStepTargets judges as a target, which answers an address that decodes to no node, a missing node and one the caller may not see alike"},
	},
	"api.writeDesignGates": {
		"NOT_FOUND": {Count: 1, Code: "e4f8de11279c3f13", Insert: "design_gate_publications", Upsert: true, Reason: "both forms of the statement its QueryRow builds INSERT one " +
			"VALUES tuple into design_gate_publications ON CONFLICT (issue) DO UPDATE with no WHERE, RETURNING, which returns the inserted row or the one " +
			"it updated: a VALUES tuple answers one row whatever a request gives, and no tuple at all is a syntax error, not pgx.ErrNoRows; the WITH's " +
			"inserts into design_gates and design_gate_changes add no row to its RETURNING, and design_gate_publications has no trigger, rule or row " +
			"security that drops the row"},
	},
	// The resolution of a path's targets, which judgeStep answers through the same cores: their
	// not-found answer and the caller's read rule alone. Each other refusal they make or reach
	// counts as a rule of each route whose handler reaches them.
	"api.server.resolvePathValue":     {"": {Count: 1, Reason: targetReason}},
	"api.server.requireIssueV2":       {"ISSUE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskV2":         {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.askV2ByID":            {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentV2":     {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageV2":     {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadMessageV2": {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadCommentV2": {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadAskV2":     {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadResultV2":  {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireResultV2":      {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.readRetractedResult":         {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.loadArtifactRowByIDWith":     {"ARTIFACT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.loadProject":          {"PROJECT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.callerReads":          {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.server.readsDocumentProjectOf": {
		"api.viewerReads": {Count: 1, Reason: targetReason},
		"": {Count: 1, Reason: "the error the request's one read of its caller's projects kept (requestViewer's lazyViewer.err): access.Resolve's for the " +
			"request's caller (viewerOf), access.ErrUnresolvedActor or the database's own error of its read of one row (a built-statement stop), none of " +
			"which writeHandlerError maps, so it answers 500 INTERNAL"},
	},
	"api.v2Decoder.readJSONBytes": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated text answer's body that is no JSON text: " +
		"a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps), which judgeStep reads without a content type"}},
	"api.readDelegatedV1Body": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated /api/v1 text answer's body that is no JSON text, " +
		"and no step is a /api/v1 route's: the census covers the going catalogue's /api/v2 bindings and the non-GET /api/v2 rows with a CLI binding alone " +
		"(checker.rows), and a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps)"}},
	"api.writeRecipientWriter.writeJSON": {"": {Count: 1, Reason: answerEncodingReason}},
	"api.server.writeUnrecordedImport": {"": {Count: 1, Reason: "the end of an architecture import its request's cancel cut short, context.Canceled " +
		"itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its client where the client left " +
		"(accesslog.ClosedByClient)"}},
	// The functions that hand a writer errors of origins the census cannot read, each origin held
	// by its pin and its kind's reason.
	"api.server.answerIssueWrite":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.answerMessageDelivery":            {"": {Count: 15, Reason: unreadOriginsReason}},
	"api.server.applyEdits":                       {"": {Count: 11, Reason: unreadOriginsReason}},
	"api.server.changeAskFollowerV2":              {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.changeIssueStatusFrom":            {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.claimCycle":                       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.commentActionAs":                  {"": {Count: 21, Reason: unreadOriginsReason}},
	"api.server.createDeployV2":                   {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.deleteCommentAs":                  {"": {Count: 11, Reason: unreadOriginsReason}},
	"api.server.deleteMessageAs":                  {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.documentOwnerForHandler":          {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.editCommentAs":                    {"": {Count: 10, Reason: unreadOriginsReason}},
	"api.server.editMessageAs":                    {"": {Count: 6, Reason: unreadOriginsReason}},
	"api.server.handAskOn":                        {"": {Count: 6, Reason: unreadOriginsReason}},
	"api.server.invokeLensFrom":                   {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.lockedCommentForCorrection":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.lockedMessageForCorrection":       {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.openArtifactWrite":                {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.openAsk":                          {"": {Count: 14, Reason: unreadOriginsReason}},
	"api.server.postIssueMessage":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.putAskStateV2":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.putCommentStateV2":                {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.putUploadedFile":                  {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.readResultRequest":                {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.recordAnswer":                     {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordDecline":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordHandoffInput":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordPlanReview":                 {"": {Count: 4, Reason: unreadOriginsReason}},
	"api.server.recordResolution":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.removeArtifact":                   {"": {Count: 10, Reason: unreadOriginsReason}},
	"api.server.reopenCommentAs":                  {"": {Count: 7, Reason: unreadOriginsReason}},
	"api.server.requestApproval":                  {"": {Count: 13, Reason: unreadOriginsReason}},
	"api.server.requireArtifactV2":                {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.requireCallerReads":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.respondWithExistingExternalIssue": {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.restoreArtifact":                  {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.retractCheckResultAs":             {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.rewordAsk":                        {"": {Count: 7, Reason: unreadOriginsReason}},
	"api.server.sendAgentMessage":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.storeArtifact":                    {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.syncArchitectureV2":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.writeAskFollower":                 {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.statusChangeRun.answer":                  {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.writtenAskV2.writeUnchanged":             {"": {Count: 1, Reason: unreadOriginsReason}},
}

// unreadOriginsReason is why a site stop of a code the census cannot read counts none of its
// refusals: each is an unread origin the function hands a writer, which its origin pin holds
// under its kind, whose reason Census.Origins gives.
const unreadOriginsReason = "each of these refusals is an origin the census cannot read that the function hands a writer, held by its origin pin " +
	"(Census.Held's unread lines) under its kind, whose reason Census.Origins gives: why an origin of the kind carries no error a writer maps, or the " +
	"refusal the judge reaches for it"

// targetReason is why the census does not count the not-found answer of a path target, and the
// caller's read rule of one.
const targetReason = "the resolution of a path target, which judgeStep reads through the same core and answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"

// unreadOrigins are the kinds of the unread origins the site stops of a code the census cannot
// read hold (Census.Origins), each with why an origin of the kind carries no mapped error.
var unreadOrigins = map[string]string{
	"call encoding/json.Marshal": "json.Marshal's own errors (an unsupported type or value, a RawMessage that is no JSON) and, wrapped in a " +
		"MarshalerError, what a MarshalJSON method of the value's types returns: the module's return encoding/json's errors, errors.New and fmt.Errorf " +
		"texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so writeHandlerError maps none of them",
	"var context.Canceled": "context.Canceled itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its " +
		"client where the client left (accesslog.ClosedByClient)",
	"field api.lazyViewer.err": "the error the request's one read of its caller's projects kept (requestViewer): access.Resolve's for the request's " +
		"caller (viewerOf), access.ErrUnresolvedActor or the database's own error of its read of one row (a built-statement stop), none of which " +
		"writeHandlerError maps",
	"call encoding/json/jsontext.Decoder.ReadToken": jsontextReason,
	"call encoding/json/jsontext.Decoder.SkipValue": jsontextReason,
}

// jsontextReason is why the error of a read of graphstore's attribute decoder carries no mapped
// error.
const jsontextReason = "the error of a jsontext.Decoder graphstore reads attributes with, which reads a byte slice alone (refuseNullAttributes " +
	"decodes a bytes.Buffer of the attributes, and walkAttributeNulls reads the decoder its callers, refuseNullAttributes and itself, hand it): " +
	"jsontext's own syntactic errors and io.ErrUnexpectedEOF, since a bytes.Buffer answers no error but io.EOF and the decoder runs no code of " +
	"the module, none of which writeHandlerError maps"

// rowIndependent are the functions a route of rowsHiddenByHandler may call before its read check
// (Census.RowIndependent).
var rowIndependent = map[string]string{
	"api.requireUUIDPath":             "it refuses a path id that is no UUID, the request's shape",
	"api.parseAskID":                  "it parses the path's ask id, the request's shape",
	"api.decodeJSON":                  "it decodes the request's body, the request's shape",
	"api.server.decodeOptionalJSON":   "it decodes the request's body where it has one, the request's shape",
	"api.v2Body":                      "it answers the body the body layer decoded for the route, the request's shape",
	"api.v2BodyArm":                   "it answers the arm of the body the body layer decoded for the route, the request's shape",
	"pmdoc.LineFeeds":                 "it rewrites a text of the request's body with line feeds alone, the request's shape",
	"api.retractionReasonRefusal":     "it refuses a retraction reason by its text, the request's shape",
	"api.messageBody":                 "it refuses a blank or an over-bound message body by its text, the request's shape",
	"api.rewordInputRefusal":          "it refuses an ask edit that names no field, the request's shape",
	"api.personPodRequest":            "it reads whether the request's credential is a person's pod's token, the caller's class",
	"api.personPodDecisionRefusal":    "it refuses a person's pod's token a person's own decision, the caller's class",
	"api.server.callerHoldsScope":     "it reads whether the request's credential holds a scope, the caller's scopes",
	"api.allowedLogin":                "reads only people for the login the body names (signedIn: select exists(select 1 from people where email = $1)), no row of the ask or its project",
	"api.validateAskQuestion":         "it refuses a blank ask question by the body's text, the request's shape",
	"api.validateAskOptions":          "it refuses too many, blank or repeated option labels by the body's text, the request's shape",
	"api.normalizeAskUrgency":         "it refuses an urgency the body names that is none of low, med, high and blocking, the request's shape",
	"api.server.actSessionFromBody":   "it refuses a body's actor session that differs from the session the credential acts for (actSessionOf), the caller's class",
	"api.askedOfRefusal":              "it refuses an empty asked_of by the body's text, the request's shape",
	"api.askEventBodyRefusal":         "it refuses a text of the body over the event body's bound by its length, the request's shape",
	"api.answerPreconditions":         "it parses the body's expected_edited_at and expected_answer_at, the request's shape",
	"api.approveOnlyRequest":          "it reads whether the request's credential is approve-only, the caller's class",
	"api.answerPartiesOf":             "it reads the parties the answer's text names against the configured origins (text.ExtractAt), the request's shape",
	"api.answerTransition":            "it builds the transition's closures, which run inside the transition after its check, and runs nothing itself",
	"api.resolutionInputRefusal":      "it refuses a resolution kind or reason by the body's text, the request's shape",
	"api.editCommentRefusal":          "it refuses an empty or over-bound comment body, or blocks with no base_revision, by the body's text, the request's shape",
	"api.server.callerProject":        "it reads the one project the request's credential names (brokerCredentialActor), the caller's scopes",
	"api.server.requireAuthenticated": "it refuses a request with no credential, the caller's class",
	"api.server.requireActor":         "it resolves the writer from the request's credential and its body's actor, the caller's class",
	"api.server.correctionActor":      "it resolves the writer of a correction from the request's credential and its body's actor, the caller's class",
	"api.server.actingPerson":         "it resolves the person the request's credential acts for, the caller's class",
	"api.server.writeHandlerError":    "it writes the error its caller hands it: a refusal that depends on the row needs a read of the row, which the rule reports",
	"api.writeError":                  "it writes the code and the text its caller hands it, constants at every call before a read check",
	"api.errorf":                      "it builds an apiError of the code and the text its caller hands it",
	"api.server.refuseKeyed":          "it writes the refusal its caller hands it, through the route's keyed refuse or as an authentication error",
	"api.server.writeKeyInFlight":     "it refuses 409 KEY_IN_FLIGHT a request whose key a first request still holds, read off the key's own record",
	"api.heldRequestKey.answeredBeforeReadCheck": "the keyed layer's flag on a kept answer, true only where the answer was made before the route's read " +
		"check passed: a refusal by the request's shape or its caller's class and scopes, which read no row; the flag is read off the key's row, " +
		"not the route's",
	"api.server.replayAnswer under api.heldRequestKey.answeredBeforeReadCheck": "under the flag the kept answer is a refusal, whose stored success " +
		"is none, so replayAnswer reads no row (answerEndedByDelete answers at once) and writes the kept refusal again as it was",
}

// answerEncodingReason is why the error of json.Marshal of a 2xx answer's body carries no refusal.
const answerEncodingReason = "the error of json.Marshal of a 2xx answer's body: encoding/json's own (an unsupported type or value, a RawMessage that is " +
	"no JSON) and, wrapped in a MarshalerError, what a MarshalJSON method of the body's types returns; the module's return encoding/json's errors, " +
	"errors.New and fmt.Errorf texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so " +
	"writeHandlerError maps none of them and answers 500 INTERNAL"

// keyedReason is why the census does not count the keyed layer's refusals.
const keyedReason = "the keyed layer's refusal of a request whose Idempotency-Key another request holds, which no step sends"

// oneRowStops are the reads whose statement answers exactly one row though no shape the summary
// reads admits it (Census.OneRow), by the function whose body runs the statement's QueryRow and
// the statement's hash, each with why its statement answers one row and, for an INSERT, its table.
var oneRowStops = map[string]map[string]OneRowStop{
	"api.askWaitingOnPerson": {"f85f01576f0ad2bb": {Reason: "it selects from one row of its parameters (select $1, $2, $3) with only left joins, so it answers that row; " +
		"a person no join finds reads as null, which fails the Scan with its own error"}},
	"api.insertCheckResultRetraction": {"999103cd175770c2": {Reason: oneValuesRow, Insert: "check_result_retractions"}},
	"api.replyThreadTarget": {"26caf98a43569420": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"api.server.createProjectFrom": {"33ef5d429938fe3a": {Reason: oneValuesRow, Insert: "projects"}},
	"api.server.writeNearCopyCheck": {"b598827efaad2a54": {Reason: "it reads, in the insert's transaction, the row whose id the insert just before it conflicted on: " +
		"that insert returns no row only where a row of the id exists and its update's WHERE refused, and no statement deletes a near_copy_checks row"}},
	"api.threadRootDelivery": {"f7325e21a1fb6fd1": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"asks.PlanFollowAuthor": {"64547c5c638ba776": {Reason: "it selects from (select 1) with only a left join, so it answers that one row"}},
	"graphstore.CommentScopeOf": {"8adbf49fe3e78e9f": {Reason: "it selects from (select 1) with only a left join, beside scalar subselects, " +
		"so it answers that one row, a missing comment or artifact reading as null"}},
}

// oneValuesRow is why an INSERT ... RETURNING of one VALUES row with no ON CONFLICT answers one
// row: it inserts that row and returns it, or fails with its own error.
const oneValuesRow = "an INSERT ... RETURNING of one VALUES row with no ON CONFLICT inserts the row and returns it, or fails with its own error; " +
	"no trigger or rule of its table drops a row"

// builtStops are the reads whose statement a function's QueryRow builds at run time and which
// answer one row (Census.Built), by that function and the hash of the code that builds the
// statement, each with why the built statement answers one row.
var builtStops = map[string]map[string]string{
	"access.Resolve": {"21b391333e76a685": "its WITH reads one viewer row from a select with no FROM, and its select over viewer, left-joined to " +
		"projects, groups by viewer's columns alone, so it answers one row"},
	"api.heldV2": {"a38dcffda094ed3f": "each statement its callers hand it is select exists (…) with no FROM, which answers one row"},
	"api.server.openAsk": {"38f492652cc68172": "its select has no FROM: gen_random_uuid(), now() and refs.IssueSpec's scalar subselect, " +
		"so it answers one row"},
	"docs.rewriteApprovalAsk": {"befd19a9351c705b": "its select has no FROM: clock_timestamp() and refs.IssueSpec's scalar subselect, so it answers one row"},
	"events.ThreadLogins":     {"8eddf5fdcba7d22a": "its select list is coalesce(array_agg(…), '{}') with no GROUP BY, an aggregate, which answers one row"},
	"refs.IssueAncestors":     {"8263502b9f7c66dd": "its select has no FROM, only IssueAncestorsTerm's scalar subselect of the ancestors, so it answers one row"},
}

// sameReadStops are the reads of one row whose row an earlier read the route's judge reaches
// reads first and refuses where missing (Census.SameRead), by the later read's function and
// statement hash, each naming the earlier read. Each names a read the declared judge makes
// itself: judgeStep's readStepTargets refuses a missing target first, but the census holds a stop
// to the reads of the route's own judge.
var sameReadStops = map[string]map[string]SameReadStop{
	"api.server.loadAskAnchorArtifact": {"044113bb8165712b": {Earlier: map[string]string{"api.server.readAnchorArtifact": ""},
		Reason: "the judge's anchorDocument reads the anchor's artifact row first (readAnchorArtifact) and refuses a missing one, and this read selects " +
			"that row by the id the earlier read answered (where id = $1), which finds it"}},
	"api.server.ownerAddress": {"cca53657b73aa617": {Earlier: map[string]string{"api.loadArtifactRowByID": ""},
		Reason: "on the routes that run it the owner is the path's document, which documentOwnerFromRequest reads first by the same id " +
			"(loadArtifactRowByID) and refuses where missing, and this read selects that row by that id (where id = $1), which finds it"}},
	"api.messageThreadRoot":  {"87d596a0fee6f2b7": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.directThreadLogins": {"d9100d663cac250c": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.planMessageNode":    {"d3dbaf304b21a3d1": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.loadStoredSuggestion": {"bf55e690fdfac662": {Earlier: map[string]string{"api.server.correctedComment": "", "api.server.loadComment": ""},
		Reason: "it reads again, by its id, the path's comment, which the judge's correctedComment (loadComment) found, as readStepTargets did before it; " +
			"the statement filters on nothing beyond the id, no write of this server deletes a comment (a delete marks it), and no foreign key cascades " +
			"into comments"}},
	"api.server.putResultStateV2": {"cedaadfa992e08de": {Earlier: map[string]string{"api.readRetractedResult": ""},
		Reason: "it reads back, by its id, the result the judge's readRetractedResult found, as readStepTargets did before it; only a concurrent removal " +
			"of the check's Verification artifact (artifact_removal.go), cascading through check_results.check_artifact_id (on delete cascade), deletes the " +
			"row between the retraction's commit and this read, a race the check, which reads on one snapshot, cannot see; issue_key and check_issue_key " +
			"cascade from issues, which no write deletes"}},
	"api.server.loadAskOwnerForTransition": {"ccb1ce75e2f90b97": {Earlier: map[string]string{"api.server.loadAsk": ""},
		Reason: "it reads, by its id, the path's ask, which the judge's loadAsk found, as readStepTargets did before it; the statement filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks"}},
	"api.server.commentEventPayload": {"cca53657b73aa617": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "the judge's ownerStatus reads the comment's artifact row first, by the same id, and refuses a missing one; the comment's artifact_id " +
			"references artifacts(id) with no delete action (0009_project_artifacts.up.sql:44), so the row this read selects by that id exists"}},
	"docs.documentOwner": {"9e7c166a6e8f4236": {Earlier: map[string]string{"api.server.readAskForTransition": ""},
		Reason: "the judge's readAskForTransition joins the ask's block document (ba) first, by the same id, and refuses a missing one; the block's " +
			"artifact references artifacts(id) with no delete action (0018_ask_blocks.up.sql:2), so the row this read selects by that id exists"}},
	"api.server.createIssueFrom": {"78ffd62071f8492a": {Earlier: map[string]string{"api.server.judgeIssueCreateWrite": "dc933c1caf5eae2c"},
		Reason: "it updates, by its key, the body's project, whose row the judge's read of next_number (judgeIssueCreateWrite, the same key) found, as " +
			"readStepTargets did before it, and which the write read under the project's owner lock in its own transaction; the statement filters on " +
			"nothing beyond the key, no write of this server deletes a project, and no foreign key cascades into projects"}},
	"boardrank.NewIssueRank": {"39e70f21209b5607": {Earlier: map[string]string{"api.readCreateParent": "49adfcdbbf8ad389"},
		Reason: "its anchor selects the parent by its key and its project (p.key = $1 and p.project_key = $2), and createIssueFrom hands it a parent " +
			"only where readCreateParent, which the judge runs first by the same key, read that parent in the project the issue is made in; nothing " +
			"moves an issue between projects and no write of this server deletes an issue, so the anchor answers one row and the select over it one"}},
	"api.server.handAskOn": {
		"9c01c73345f24868": {Earlier: askTransitionReads, Reason: "it reads, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; its joins are left joins (askedOfPersonJoins), so it filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks"},
		"d8561793121a9697": {Earlier: askTransitionReads, Reason: "it updates, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; the statement filters on nothing beyond the id, no BEFORE UPDATE trigger " +
			"of asks fires on asked_of, asked_of_by or asked_of_at, no write of this server deletes an ask, and no foreign key cascades into asks"},
	},
	"api.server.lockCommentOwner": {"bb06c12f8e23b4bf": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the comment's issue, which the judge's ownerStatus (issueStatusRead, whose condition is the same key) " +
			"found, as readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters on nothing " +
			"beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; on POST /api/v2/artifacts/{id}/comments " +
			"the owner is a project document (documentOwnerOf), so route.checked stays false and the read does not run"}},
	"api.server.storeArtifact": {"4d6c9c0a17348244": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the path's issue, which judgeUpload's ownerStatus (issueStatusRead, the same key) found, as " +
			"closedOwnerRefusal and readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters " +
			"on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; a project's or a " +
			"conversation's upload has no issue, so the read does not run there"}},
	"api.server.writeIssueAttempt": {
		"4d6c9c0a17348244": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": "", "api.readIssueWriteRows": ""},
			Reason: "it reads, by its key, the issue the write writes: the path's issue, which the judge's issueProject and loadIssue found, or a " +
				"child a status change unlinks, which the judge's readIssueWriteRows read with the plan; each of those statements selects by the key " +
				"with at most an inner join to the project, so its condition implies this one's; the statement filters on nothing beyond the key, no " +
				"write of this server deletes an issue, and no foreign key cascades into issues, so a child the call's plan reads that the check did " +
				"not still stands"},
		"0647534c53611f19": {Earlier: map[string]string{"api.readStatusChange": "", "api.server.loadIssue": ""},
			Reason: "it reads, by its key, the issue the status change names, the path's issue, which the judge's readStatusChange and loadIssue " +
				"found; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"},
		"56c56d61aa4fee7c": {Earlier: map[string]string{"api.issueProject": ""},
			Reason: "it reads, by the issue's project_key, the issue's project, the row the judge's issueProject join (p.key = i.project_key) read " +
				"first by the same key; issues.project_key is not null and references projects(key) with no delete action (0001_init.up.sql:10), " +
				"nothing moves an issue between projects, and no write of this server deletes a project, so the row this read selects by that key exists"},
	},
}

// askTransitionReads are the earlier reads of an ask's hand-on judge (judgeAskHandOn): the ask
// row, read twice as the write reads it.
var askTransitionReads = map[string]string{"api.server.loadAsk": "", "api.server.readAskForTransition": ""}

// messageEarlierReads are the earlier reads of a message thread's judges: the reply parent on a
// create, the path's message on a reply, a patch and a delete, and the follow-up's answer.
var messageEarlierReads = map[string]string{"api.loadMessageReplyParent": "", "api.server.deliveredMessage": "", "api.server.loadMessage": ""}

// messageThreadReason is why a walk up a message's thread finds its root.
const messageThreadReason = "it walks up in_reply_to from a message an earlier read of the check found (the post's in_reply_to, the path's message or the " +
	"answer a follow-up goes under); messages_in_reply_to_fkey holds every message the walk reaches, in_reply_to is set once at insert and names an older " +
	"row, and no write of this server deletes a message, so the walk finds a root wherever its first message stands"

// OneRowInsertTables are the tables of the INSERT statements whose stops claim they answer one
// row, sorted: the one-row stops' and the site stops' that name a table (OneRowStop.Insert,
// SiteStop.Insert). Those reasons hold only while no trigger or rule of these tables can drop the
// inserted row.
func OneRowInsertTables() []string {
	return Stops.insertTables(false)
}

// OneRowUpsertTables are the tables of OneRowInsertTables whose stopped INSERT updates the row it
// conflicts on (SiteStop.Upsert), sorted: on a conflict the table's BEFORE UPDATE triggers and
// its UPDATE rules run, and one of them can drop the row the statement returns.
func OneRowUpsertTables() []string {
	return Stops.insertTables(true)
}

// insertTables is each table a one-row or a site stop of census names (OneRowStop.Insert,
// SiteStop.Insert), sorted, or only those of a site stop whose INSERT updates the row it conflicts
// on, where upserts is set.
func (census Census) insertTables(upserts bool) []string {
	var tables []string
	for _, statements := range census.OneRow {
		for _, stop := range statements {
			if !upserts {
				tables = append(tables, stop.Insert)
			}
		}
	}
	for _, codes := range census.Sites {
		for _, stop := range codes {
			if !upserts || stop.Upsert {
				tables = append(tables, stop.Insert)
			}
		}
	}
	slices.Sort(tables)
	return slices.DeleteFunc(slices.Compact(tables), func(table string) bool { return table == "" })
}

// literalStops are site stops at the refusals of one function literal, named by the function that
// declares it and the code it makes, since a literal's name holds its line, each with how many of
// them the literal makes, held to that count as a site stop is.
var literalStops = []LiteralStop{
	{"api.queueDeletedPostSettlement", "DELETE_CONTENDED", 1, "the settle's Query callback refuses a send another writer moved while the delete was written, which no read can judge"},
	{"api.server.commentActionAs", "ALREADY_ACTIONED", 1, "the update's Exec callback answers a race over its affected-row count; the inline check of a decided suggestion before it is the stored-row rule"},
	{"api.queueRequestKeyRecovery", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.queueStatusChangeStep", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.server.refuseUploadToAClosedIssue", "ISSUE_NOT_FOUND", 1, "the upload gate's not-found of its issue is the target's answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
	{"api.server.gateApproveOnlyAskAnswer", "", 1, unreadOriginsReason},
	{"api.server.gateDelegatedWrite", "", 4, unreadOriginsReason},
	{"api.server.readV2Body", "", 1, unreadOriginsReason},
	{"api.server.readV2Upload", "", 1, unreadOriginsReason},
	{"api.server.refuseUploadToAClosedIssue", "", 1, unreadOriginsReason},
	{"api.server.resolveIDPrefixes", "", 2, unreadOriginsReason},
	{"api.server.withinProjectScope", "", 1, unreadOriginsReason},
	{"api.server.withinSeenDocument", "", 1, unreadOriginsReason},
}

// routeStops are the (route, entry) and (route, rule) pairs the census does not count on that
// route, each with its reason; a general route stop names the at-call its step ends at, which the
// route's judge must name.
var routeStops = map[string]map[string]RouteStop{
	"PATCH /api/v2/issues/{key}":   issuePatchStops,
	"PATCH /api/v2/asks/{id}":      withStops(runOnlyWrites, documentGraphWrites, askRewordStops),
	"PATCH /api/v2/comments/{id}":  withStops(runOnlyWrites, documentGraphWrites, commentEditStops),
	"DELETE /api/v2/comments/{id}": withStops(runOnlyWrites, documentGraphWrites, commentDeleteStops),
	"PATCH /api/v2/messages/{id}":  withStops(runOnlyWrites, messageCorrectionStops),
	"DELETE /api/v2/messages/{id}": withStops(runOnlyWrites, messageCorrectionStops, messageDeleteStops),
	"POST /api/v2/issues/{key}/comments": withStops(commentNodeWrites, anchorWrites, commentCreateStops, map[string]RouteStop{
		"api.server.ownerAddress": {Kind: Holds, Reason: "the owner of this route's comment is the path's issue (issueOwner), whose ArtifactID is nil, so " +
			"ownerAddress answers the issue's key before its read of a document's address, which runs only for a document's comment"},
	}),
	"POST /api/v2/issues":                  issueCreateStops,
	"POST /api/v2/artifacts/{id}/comments": withStops(commentNodeWrites, anchorWrites, commentCreateStops),
	"POST /api/v2/issues/{key}/asks":       withStops(anchorWrites, askCreateStops),
	"POST /api/v2/artifacts/{id}/asks":     withStops(anchorWrites, askCreateStops),
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":    {Kind: Holds, Reason: askTransitionReason},
		"asks.Settled.Queue":        {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolution":   {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolutionAt": {Kind: Holds, Reason: askTransitionReason},
		"docs.Ledger.Commit":        {Kind: Holds, Reason: askTransitionCommitReason},
		"docs.Ledger.CommitReading": {Kind: Holds, Reason: askTransitionCommitReason},
		"specform.ExtractDocument": {Kind: Holds, Reason: "the form of The Spec an approval request's answer judges each document it names by (approvalDocuments, which the judge calls): " +
			specFormParseReason},
	},
	"PUT /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: askFollowReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: askFollowReason},
	},
	"DELETE /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: "only a follow reaches it (writeAskFollower's follow branch); an unfollow never does"},
		"graphstore.QueueCaused": {Kind: Holds, Reason: "the retraction an unfollow states on the ask's node, over nodes the server builds from the path's ask and session"},
	},
	"POST /api/v2/issues/{key}/results": {
		"api.server.refuseUnknownCommit":         afterProvedByCI,
		"api.issuesOpenForResult":                afterProvedByCI,
		"api.indexedCheckBlock":                  afterProvedByCI,
		"api.server.recordResultUnderOwnerLocks": afterProvedByCI,
		"api.server.refuseResultScreenshots":     afterProvedByCI,
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		"api.server.importArchitectureSource": {Kind: Drops, Reason: architectureImportReason},
		"api.server.importProjectSources":     {Kind: Drops, Reason: architectureImportReason},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"docs.Service.NamedVersion":    {Reason: "the edit's named version, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Service.SnapshotVersion": {Reason: "the edit's snapshot, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Ledger.Commit":           {Reason: "the commit of the edit's document writes, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"graphstore.QueueCaused":       {Reason: "the version's block index under its event, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Service.AcquireConditionalEdit": {Kind: Holds, Reason: "the bound of the conditional edits that wait on one document, which only the edits waiting at the call decide, " +
			"as a lock not taken in time: no read can judge it"},
	},
	"POST /api/v2/artifacts/{id}/approval-requests": approvalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event"},
	},
	"DELETE /api/v2/artifacts/{id}": {
		"graphstore.Write":       {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueNodes":  {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: removalNodesReason},
		"graphstore.WriteState":  {Kind: Holds, Reason: removalNodesReason},
	},
	"PUT /api/v2/comments/{id}/state": {
		"docs.Service.NamedVersion": {Reason: "the accepted suggestion's named version, which the write reaches only after AcceptSuggestion, named at-call", AtCall: "docs.Service.AcceptSuggestion"},
		"docs.Service.SuggestionKind": {Kind: Holds, Reason: suggestionKindRead + ": a resolve, an accept and a reject read it, and a reopen's margin record (projectThreadMark), " +
			"each of an anchored thread, which the judge ends at an at-call of that document (ProjectMark, AcceptSuggestion, RejectSuggestion); " + suggestionKindAtCall},
		"graphstore.QueueCaused": {Reason: "the accepted version's block index (commitArtifactVersionEvent), which the write reaches only after AcceptSuggestion, named at-call; " +
			"and " + answerFactsReason, AtCall: "docs.Service.AcceptSuggestion"},
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit refuses only the document writes it applies: on this route an accept's, a reject's and the margin record's, " +
			"which the judge names at-call (AcceptSuggestion, RejectSuggestion, ProjectMark); a state of a thread anchored nowhere commits no document write"},
	},
	"POST /api/v2/issues/{key}/messages":         messageCreateStops,
	"POST /api/v2/agents/{session_id}/messages":  messageCreateStops,
	"POST /api/v2/messages/{id}/replies":         messageReplyStops,
	"POST /api/v2/issues/{key}/artifacts":        uploadStops,
	"POST /api/v2/projects/{key}/artifacts":      uploadStops,
	"POST /api/v2/agents/{session_id}/artifacts": uploadStops,
}

// approvalRequestStops are the entries and rules POST /api/v2/artifacts/{id}/approval-requests
// reaches that no input of a step and no row a write of this server stores can make refuse, or
// whose refusal is no answer of the call.
var approvalRequestStops = map[string]RouteStop{
	"api.server.approvalIssueCoverage": {Kind: Drops, Reason: "the coverage the answer carries, which approvalCoverage reads before the request's transaction: " +
		"a read of it that fails is logged there and answers read false, and the request is recorded all the same, so no refusal beneath it is the call's answer"},
	"specform.ExtractDocument": {Kind: Holds, Reason: "the form of The Spec's parse of the stored version texts the request names, which the judge reaches through refuseSpecForm: " +
		specFormParseReason},
	"graphstore.QueueNodes":     {Kind: Holds, Reason: approvalNodesReason},
	"graphstore.QueueCaused":    {Kind: Holds, Reason: approvalNodesReason},
	"asks.PlannedFollow.Queue":  {Kind: Holds, Reason: approvalNodesReason},
	"docs.Ledger.Commit":        {Kind: Holds, Reason: approvalLedgerReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: approvalLedgerReason},
}

const (
	approvalNodesReason  = "the request's node, its facts and its requester's follow (openApprovalAsk, renewApprovalAsk), over nodes and words the server builds"
	approvalLedgerReason = "the ledger refuses only the document writes it applies, and an approval request queues none: " +
		"the request is on no block and has no anchor"
	removalNodesReason = "the removal's writes of the document's node, gone, of the first node the store did not hold, and of the stale lenses on it, " +
		"gone, over nodes the server builds from the row it removes and the person who removes it"
)

// withStops is the union of each route stop map of stops, a later map's stop in place of an
// earlier one's of the same function.
func withStops(stops ...map[string]RouteStop) map[string]RouteStop {
	union := map[string]RouteStop{}
	for _, each := range stops {
		maps.Copy(union, each)
	}
	return union
}

// commentCreateStops are the entries of a comment's create that no input of a step and no row a
// write of this server stores can make refuse: the follow a session's reply in an ask's thread
// writes, the ledger's commit of the document writes the judge names at-call, and the suggestion
// kind the write reads past its anchor's at-call or before its reply root's.
var commentCreateStops = map[string]RouteStop{
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds"},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit refuses only the document writes it applies: on this route an anchor's mark and the margin records, which the judge " +
		"names at-call (MarkQuote, VerifyMark, ProjectMark); a comment no anchor ties to a document, replying to no anchored root, commits no document write"},
	"docs.Service.SuggestionKind": {Kind: Holds, Reason: suggestionKindRead + ": the new comment's, past its anchor's MarkQuote or VerifyMark (resolveAnchor), and the " +
		"anchored root's a reply joins, before its margin record; the judge names an at-call of that document on every such anchor and root (MarkQuote, VerifyMark, " +
		"suggestionMarkRefusal, ProjectMark); " + suggestionKindAtCall},
}

// commentEditStops are the entries and rules of PATCH /api/v2/comments/{id} that no input of a
// step and no row a write of this server stores can make refuse: the If-Match an edit of the body
// alone is held to, the ledger's commit of the margin record the judge names at-call, and the
// suggestion kind that record reads.
var commentEditStops = map[string]RouteStop{
	"api.commentBodyPrecondition": {Kind: Holds, Reason: ifMatchReason},
	"api.readCommentBody":         {Kind: Holds, Reason: ifMatchReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: ifMatchReason + "; every PATCH commits through docs.Ledger.Commit, CommitReading with no read, whose refusals are " +
		"those of the document writes it applies: on this route the margin record, which the judge names at-call (ProjectMark) for an anchored thread; an edit of a " +
		"thread anchored nowhere commits no document write"},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit refuses only the document writes it applies: on this route the margin record, which the judge names at-call " +
		"(ProjectMark) for an anchored thread; an edit of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {Kind: Holds, Reason: suggestionKindRead + ": the margin record an edit projects reads it (projectThreadMark), owner-verified " +
		"(WithCommentMarks), so its closed-issue refusal never runs, and only where the edited comment or the root it replies to is anchored, which the judge names " +
		"at-call (threadMarkAtCall, ProjectMark); " + suggestionKindAtCall},
}

// commentDeleteStops are the entries of DELETE /api/v2/comments/{id} that no input of a step and
// no row a write of this server stores can make refuse, or that the delete reaches only past the
// reject of a pending suggestion, which its judge names at-call.
var commentDeleteStops = map[string]RouteStop{
	"docs.Service.SettleVersion": {Reason: "the version a delete writes once its reject took a pending insert's words out, which it reaches only after " +
		"RejectDeletedCommentSuggestion, named at-call", AtCall: "docs.Service.RejectDeletedCommentSuggestion"},
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit refuses only the document writes it applies: on this route the reject of a pending suggestion and the margin " +
		"record, which the judge names at-call (RejectDeletedCommentSuggestion, ProjectMark); a delete of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {Kind: Holds, Reason: suggestionKindRead + ": the margin record a delete projects reads it (projectThreadMark), owner-verified " +
		"(WithCommentMarks), so its closed-issue refusal never runs, and only for the anchored root of a deleted reply, the delete having cleared the deleted comment's " +
		"own suggestion first; the judge names that record at-call (threadMarkAtCall, ProjectMark); " + suggestionKindAtCall},
	"graphstore.QueueCaused": {Kind: Holds, Reason: runOnlyReason + "; the block index of the version the delete settles once its reject took a pending insert's words " +
		"out (commitArtifactVersionEvent), which it writes only past docs.Service.RejectDeletedCommentSuggestion, named at-call; and " + answerFactsReason},
}

const (
	ifMatchReason = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"
	// suggestionKindRead and suggestionKindAtCall open and close the reason of the stop at
	// docs.Service.SuggestionKind on each comment route, whose own words name where it reads it.
	suggestionKindRead = "the kind of an anchored suggestion's mark, which commentProjectionKind reads from the live document for an anchored suggestion alone, " +
		"a mark the document does not hold answering found false, no refusal"
	suggestionKindAtCall = "so its refusals, the live read's own and a malformed kind's DOC_SCHEMA, are met only on a step the judge ends at an at-call of that document"
)

// architectureImportReason is why the census does not count an architecture source's import on
// the sync route: its refusals never reach the call's answer.
const architectureImportReason = "the import of the project's sources (architecture.Importer.Sync, SyncProject), which answers how each ended (architectureImport) " +
	"and no error: a failure the import records on the source's row (last_error) the route answers 200 with the row; one it could not record is logged " +
	"(logUnrecordedImport) and answered 500, a failed write and no refusal; and a source it found gone the handler refuses itself, through sourceHeldRefusal, " +
	"which the judge reaches (namedArchitectureSources), or with syncProjectSources' own 404"

// anchorWrites are the live-document entries an anchored comment or ask reaches past the one the
// judge names at-call for its anchor (resolveAnchor): a quote's mark (docs.Service.MarkQuote) or a
// mark it names (docs.Service.VerifyMark), and the join and the snapshot that follow either.
var anchorWrites = map[string]RouteStop{
	"docs.Service.JoinWrite": {Reason: "the join of a mark's write to the document, which the write reaches only after docs.Service.VerifyMark, named at-call on an anchor that names a mark",
		AtCall: "docs.Service.VerifyMark"},
	"docs.Service.SnapshotVersion": {Reason: "the anchor's snapshot, which the write reaches only after docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it",
		AtCall: "docs.Service.MarkQuote"},
}

// runOnlyWrites are the run-only graph writes graphstore.PlanChangedForRun plans, directly or
// through planCommentChangedForRun and planMessageChangedForRun: the zero write for a call made
// for no going run, as the withinGoingRun stop assumes.
var runOnlyWrites = map[string]RouteStop{
	"graphstore.PlanChangedForRun": {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueNodes":        {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueCaused":       {Kind: Holds, Reason: runOnlyReason},
}

const runOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

// documentGraphWrites are the graph writes beneath the document work of the PATCH routes of issues,
// asks and comments and of DELETE /api/v2/comments/{id}, beside their run-only write
// (runOnlyWrites): the nodes a document's version and its asks' answers write, and the facts an
// ask's answer states on its node.
var documentGraphWrites = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: runOnlyReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: runOnlyReason + "; and " + answerFactsReason},
}

const (
	documentNodesReason = "the nodes a document's version and its asks' answers write (refs.BlockIndexing.Queue, docs.queueRemovals, asks.Settled.Queue): " +
		"blocks, live or gone, and the persons who wrote, answered or removed them, live, each at visibility project and of a type, a supertag node only a " +
		"migration or an operator writes and no route states gone, with no value but a decision's (uncertainty, uncertainty_reason, replaced), none a state or a visibility"
	answerFactsReason = "the facts the answer state of an ask states on its node (asks.Settled.Queue, docs.answerApprovalAsk and the ask transitions, " +
		"through asks.PlanSettle): answer values, none a state or a visibility, and answered_by and decided_by, which no pointer rule holds, so no check has a tuple to refuse"
)

// issuePatchStops are the run-only graph writes of PATCH /api/v2/issues/{key} and those beneath
// its document work (runOnlyWrites, documentGraphWrites), and the entries and rules of its close,
// its reopen, the marked status write and the outage route's end it shares a core with that no
// input of a step and no row a write of this server stores can make refuse, or whose refusal is no
// answer of the call.
var issuePatchStops = withStops(runOnlyWrites, documentGraphWrites, map[string]RouteStop{
	"api.server.settleIssueBeforeClose": {Kind: Drops, Reason: "the settlement a close runs before its transaction, which answers nothing: a settlement still short is " +
		"logged and the close goes on, and a read of the issue's status that fails settles nothing first, so no refusal beneath it is the call's answer"},
	"docs.WriteAskResolution": {Kind: Holds, Reason: askTransitionReason},
	"docs.WriteRestoredAsks":  {Kind: Holds, Reason: askTransitionReason},
	"asks.Settled.Queue":      {Kind: Holds, Reason: askTransitionReason},
	"docs.Service.FollowClosedIssueVersions": {Kind: Holds, Reason: "a reopen's follow of the versions a settlement wrote while the issue was closed (recordRestoredAsksTx), " +
		"which moves each open approval request and carries an approval as a version's own write does: graph writes over nodes and words the server builds from stored versions"},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit refuses only the document writes it applies: on this route the close's and the reopen's ask-state writes, " +
		"which the judge names at-call (docs.Service.WriteIssueAskStates), and the reopen's follow of stored versions; a write that queues none commits no document"},
	"api.SpecForm.approvedSpecTexts": {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.specFormMarkdown":           {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.specFormRestoreReason": {Kind: Drops, Reason: "a reopen's judgment of each withdrawn approval request it restores by the form of The Spec (openRestoredRequests): " +
		"it answers the words of the form's refusal and whether there is one, never the refusal, and a breach leaves the request resolved with those words as its " +
		"reason while the reopen goes on to answer 200"},
	"specform.ExtractDocument": {Kind: Holds, Reason: "the parse of the stored version texts a reopen's judgment of each withdrawn approval request reads " +
		"(specFormJudge.read): " + specFormParseReason},
	"api.writeIDTaken": {Kind: Holds, Reason: "the unique index of event_write_ids, which only a marked status write (POST /api/v2/issues/{key}/status-writes) gives a write id: " +
		"a PATCH carries none, so the index never refuses it"},
	"api.outageEndWrite.prepare": {Kind: Holds, Reason: "the outage route's end, whose effect and recovery point the issue write checks only where the end sets them (issueWriteCall.outageEnd): " +
		"a PATCH sets none, so no step reaches it"},
})

// reopenSpecFormReadsReason is why the census does not count the reads of the versions a reopen
// judges each withdrawn approval request it restores by (openRestoredRequests).
const reopenSpecFormReadsReason = "the reads of the versions a reopen's judgment of each withdrawn approval request it restores names, whose errors the reopen " +
	"returns: they refuse only a version a request names that no row holds, stored state no write of this server produces"

// specFormParseReason is why the census does not count the parse of The Spec's stored texts
// (specform.ExtractDocument) on a route that judges them by the form of The Spec.
const specFormParseReason = "its one error is the UnreadableError of a stored text the parser refuses (specform.UnreadableError), which each of its callers keeps as " +
	"a finding or an unread document of the judgment and never returns (specFormJudge.read, SpecForm.approvedSpecTexts, definitionJoins), so no refusal of the " +
	"parse is an answer"

// issueCreateStops are the entries and rules of POST /api/v2/issues that no input of a step and no
// row a write of this server stores can make refuse: the nodes the server builds for the issue and
// its spec, the spec's document work, which a create with no spec runs over an empty document and
// a create with one reaches only past SeedText, which the judge names at-call, the existence
// read of the issue its advances name, which the create inserted before, and the outage route's
// join, which only the hooks of an outage create reach.
var issueCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes": {Kind: Holds, Reason: issueCreateNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: issueCreateNodesReason + "; and the spec's block index, which holds no block for a create with no spec, " +
		"and which a create with one reaches only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Ledger.Commit":                   {Kind: Holds, Reason: "it commits the spec's version, an empty document for a create with no spec, which it cannot refuse; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Service.IndexDocumentReferences": {Kind: Holds, Reason: "it indexes the spec's references, none for a create with no spec; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"api.requireIssueForAdvances":          {Kind: Holds, Reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
	"api.server.outageJoin":                {Kind: Holds, Reason: "the outage route's join, which a create reaches only through the hooks of an outage create (outageCreate.Retry): POST /api/v2/issues passes none, so no step reaches it"},
}

const issueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

// commentNodeWrites are the graph writes of a comment: its author node, its own node, whose
// visibility the going tool sets no input for (dispatch_comment and dispatch_suggest declare no
// visibility, though the comment body takes one), and those beneath its anchor's document work.
var commentNodeWrites = map[string]RouteStop{
	"graphstore.QueueAuthored": {Kind: Holds, Reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes": {Kind: Holds, Reason: "the comment's own node (queueCommentRow), whose visibility the going tool sets no input for; and " +
		documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the comment's own node (queueCommentCreated), whose visibility the going tool sets no input for; the anchor's " +
		"snapshot's block index (commitArtifactVersionEvent), which the write reaches only past the anchor's docs.Service.MarkQuote or docs.Service.VerifyMark " +
		"(resolveAnchor), on an anchor the judge names at-call (MarkQuote, VerifyMark, suggestionMarkRefusal); and " + answerFactsReason},
	"graphstore.CheckVisibilityAdmitted": {Kind: Holds, Reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

// messageCreateStops are the entries and rules of a message's create that no input of a step and
// no row a write of this server stores can make refuse: the message's own node, and the send of a
// targeted message's first attempt once the message's transaction has committed.
var messageCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueReached": {Kind: Holds, Reason: "the node of the session the send of a targeted message's first attempt reached, " +
		"which the send's settle writes once the message's transaction has committed"},
	"api.server.recordPendingMessageDelivery": {Kind: Holds, Reason: "the claim of the send of a targeted message's first attempt once the " +
		"message's transaction has committed, bound to attempt 1 (deliverMessageResuming): only an unbound Retry meets its 409 POST_DELETED; " +
		"a keyed repeat's send (sendHeldMessageOn) carries no reply thread, so the claim re-reads the stored message's parent (loadMessageReplyThread), " +
		"whose 400 MESSAGE_INPUT refuses only a parent the message's own insert validated, and no write of this server deletes a message or changes its " +
		"issue_key, target or in_reply_to"},
}

// messageReplyStops are the entries and rules of a delivery reply that no input of a step and no
// row a write of this server stores can make refuse: the reply's own node, the node of the session
// the answered attempt reached, and the answer to a definition's side question.
var messageReplyStops = map[string]RouteStop{
	"graphstore.QueueNodes":           {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused":          {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueSessionRecorded": {Kind: Holds, Reason: answeredDeliveryReason},
	"graphstore.QueueWrite":           {Kind: Holds, Reason: answeredDeliveryReason},
	"api.server.answerDefinitionFrame": {Kind: Holds, Reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

// messageCorrectionStops are the rules of an edit and a delete of a message that only stored state
// no write of this server produces can make refuse: the read of the thread its event names.
var messageCorrectionStops = map[string]RouteStop{
	"api.loadMessageReplyParent": {Kind: Holds, Reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

// messageDeleteStops are the entries of a message's delete that no input of a step can make
// refuse: the index of the body the delete clears.
var messageDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete indexes the body it clears, an empty text, which no plan of an index refuses"},
}

const (
	messageNodeReason = "the message's own node, which the server builds from the id it takes, the issue or the " +
		"thread's parties it reads and the writer it resolves: no message body declares a visibility"
	answeredDeliveryReason = "the node of the session an answered attempt reached and its delivered_to tuple, which the " +
		"server builds from the attempt's own row (queueAnsweredDelivery)"
)

const askTransitionReason = "a graph write of the ask transition (QueueCaused over the held facts, the asks' node writes), over a node and words the server builds"

// askCreateStops are the entries of an ask create that no input of a step and no row a write of
// this server stores can make refuse: the ask's node and the asker's follow, which the server
// builds, the graph writes beneath its anchor's document work, and the ledger's commit, which
// writes a document only for an anchored ask.
var askCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes": {Kind: Holds, Reason: askCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: askCreateNodesReason + "; the anchor's snapshot's block index (commitArtifactVersionEvent), which the write reaches " +
		"only past docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it; and " + answerFactsReason},
	"asks.PlannedFollow.Queue":  {Kind: Holds, Reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds"},
	"docs.Ledger.Commit":        {Kind: Holds, Reason: askCreateCommitReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: askCreateCommitReason},
}

// askRewordStops are the ledger's commits of PATCH /api/v2/asks/{id}, which write a document only
// for a block ask's reword.
var askRewordStops = map[string]RouteStop{
	"docs.Ledger.Commit":        {Kind: Holds, Reason: askRewordCommitReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: askRewordCommitReason},
}

const (
	askCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	askCreateCommitReason     = "the ledger commits a document only for an anchored ask, its snapshot, which the write reaches only past docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it; an unanchored ask commits none"
	askRewordCommitReason     = "the ledger commits a document only for a block ask's reword, its block's text, which the write reaches only past docs.Service.SetAskBlockText, named at-call on a block ask; any other reword and a hand-on commit none"
	askTransitionCommitReason = "the ledger commits the documents a transition writes: a block ask's block, whose write (docs.Service.KeepAskBlockInStep) the judge " +
		"names at-call on a block ask (blockStateAtCall), its copies, and an approval's reviews; the ledger's own refusals are those over a stored document " +
		"no write of this server produces"
	askFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

// afterProvedByCI is a rule of the results route its handler runs only after refuseCheckProvedByCI,
// which the judge names at-call on every result.
var afterProvedByCI = RouteStop{
	Reason: "the handler runs it only after refuseCheckProvedByCI, which the judge names at-call on every result",
	AtCall: "api.refuseCheckProvedByCI",
}

// uploadStops are the entries and rules of an upload (storeArtifact) that no input of a step can
// make refuse, on each of its three routes: the new artifact's node, which the server builds; the
// answer's read of the row, which reads no text and no blocks; and a document's work past
// docs.WriteDocumentText, which the judge names at-call on every upload that sends text or
// replaces a document, the move and the carry of its approval among it.
var uploadStops = map[string]RouteStop{
	"docs.QueueNewArtifact": {Kind: Holds, Reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the new artifact's node the server builds (docs.QueueNewArtifact), and the block index of the text the upload writes: " +
		"none for a file or an empty document, and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: "it commits the document writes the upload queued: none for a file, an empty document's seed, which it cannot refuse, " +
		"and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Service.Blocks":            {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptText":          {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptTexts":         {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextWithAsks":      {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextsWithAsks":     {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.VersionAskedText":  {Kind: Holds, Reason: uploadAnswerReason},
	"docs.MoveApprovalAsk":           afterUploadText,
	"docs.CarryUploadedApproval":     afterUploadText,
	"api.SpecForm.approvedSpecTexts": afterUploadText,
	"api.specFormMarkdown":           afterUploadText,
	"api.specFormResult.refusal":     afterUploadText,
	"specform.ExtractDocument":       afterUploadText,
}

const uploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"

// afterUploadText is an entry or a rule of a replaced document's upload that the write reaches
// only after docs.WriteDocumentText, which the judge names at-call on every upload that replaces a
// document, or before it, where the check sends no content, the rule of an upload with none
// (blankUploadRefusal).
var afterUploadText = RouteStop{
	Reason: "a replaced document's work, which the write reaches only after docs.WriteDocumentText, named at-call on every replacement whose content the check sends " +
		"(and on one whose content it does not send, blankUploadRefusal before it)",
	AtCall: "docs.WriteDocumentText",
}
