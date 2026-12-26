package capabilitycensus

import (
	"cmp"
	_ "embed"
	"slices"
	"strings"
)

// Census is where the rule stops, each stop with its reason: a stop is a function, a refusal or a
// (route, function) pair the census does not count, because no step can meet it or no read can
// judge it. A stop holds only what its reason was written for: a site stop the refusals it counts,
// and a walk, a route or a writer stop the lines Held pins for it, so a refusal or a caller added
// beneath one cannot pass unseen.
type Census struct {
	Walk                 map[string]WalkStop
	Sites                map[string]map[string]SiteStop
	OneRow               map[string]map[string]OneRowStop
	Built                map[string]map[string]string
	SameRead             map[string]map[string]SameReadStop
	Routes               map[string]map[string]RouteStop
	AtCalls              map[SiteKey][]string
	AtCallReasons        map[string]string
	Callbacks            map[string]Callback
	Undeleted            map[string][]string
	UnreadDeletes        map[string]UnreadDelete
	Held                 string
	Origins              map[string]string
	StatusAnswerers      map[string]string
	StatusReaders        map[string]StatusReader
	NoStatus             map[string]string
	ServeHTTP            map[SiteKey]string
	RowIndependent       map[string]string
	WriterReads          map[string]WriterRead
	BindingStops         map[BindingKey]BindingStop
	JudgeStepCalls       map[string]string
	LayerVerdicts        map[string]string
	ResultOnly           map[string]string
	ThirdParty           map[string]ThirdPartyRead
	CollectionBoundaries map[string]CollectionBoundary
	DocsReads            map[string]string
	OutboundReads        map[string]string
	AtCut                map[string]string
	ValueMethods         map[string]string
	ResolutionCalls      map[string]string
	Calls                map[SiteKey]Call
	Seams                map[string]string
	BatchCallbacks       map[string]string
	DepsFields           map[string]string
	MainHashes           map[string]string
	DepsReads            map[string]map[string]string
	Implementers         map[string][]string
	Packages             map[string]string
	RequestScoped        map[string]string
	RequestStrips        map[string]string
	UnsharedWork         map[string]CarryEntry
	Unfollowed           map[string]CarryEntry
	Renderings           map[string]CarryEntry
	Admission            Admission
	Resolution           []ResolutionWrite
	Triggers             map[string]Trigger
	BuiltReads           map[SiteKey]BuiltRead
	ParamSent            map[string]ParamSent
	Views                map[string][]string
	ReadFunctions        []string
	CheckLayers          []string
	Mappings             []Mapping
	NotFoundReads        map[string]string
	CarryHelpers         map[string]CarryEntry
	Translations         map[SiteKey]Translation
	Joins                map[SiteKey]CarryEntry
	Results              map[SiteKey]ResultCarry
	Contexts             map[string]CarryEntry
	Rewrites             map[SiteKey]CarryEntry
}

// Translation is an entry of Census.Translations. Reason says why the judge carries the site's
// answer as it does. Later, where the reason leaves the error the site drops to a later call that
// the entry's function's caller makes, names that call's function: in each function on a judge's
// walk, each call of the entry's function that carries is followed, as the next call, by a call
// of Later with the same arguments, in the block that holds it or one that holds that block and
// outside any branch, with no write of an operand between, whose result the function carries,
// at once or held to a check further on (carry_entries.go). Where a write sends between its two
// calls a statement that writes a table a statement of Later reads, or makes a call or sends a
// statement the census cannot read, the next call instead answers Later at call time
// (laterAtCall). Code pins the hash of the entry's function's code (declarationHash; a literal's
// own code, checker.literalCode), so an edit of the code the reason reads fails the entry until it
// is read again. Holds, for an entry that names a Later, pins by name the code of each other
// function the reason reads: each function that makes a call of the entry's function and then a
// call of Later, on a judge's walk or on a route's write walk, each function a judge's next call
// runs that answers Later at call time, which must answer it wherever the write makes the call of
// Later, and each module function such a function of the write hands, between the two, a value
// that can share memory with Later's operands, at any depth (writeHolds).
// Handed holds, by its hand-off, each call of a function it names that a writer makes between the
// entry's call and the call of Later (HandOff): where every value the call hands the function is
// one the hand-off admits, the call can neither write into what Later reads nor store it where a
// function beneath could, so writeHolds does not follow it and nothing beneath it needs a pin.
// A value it admits is ctx (or a value noHold admits), a value whose type holds no reference, a
// value a builder of the hold makes, or a receiver Later is not handed; anything else is a fault
// that names the value.
// A reason whose function goes on to answer the error itself names no Later: that answer is the
// function's own code, which Code holds.
type Translation struct {
	Reason, Later, Code string
	Holds               map[string]string
	Handed              map[string]HandOff
}

// HandOff is an entry of Translation.Handed. Reason says why the held function's call needs no
// more than what it is handed, and Builders pins by name the code of each function whose result
// the hold admits. A builder's result counts only while it is the builder's: the writer defines a
// local once from a call of the builder and uses it, before the hand-off, in no way but a test
// against nil; and every reference the builder returns is made inside it: nil, a composite
// literal or its address, new of a value that holds no reference, a make whose elements hold no
// reference, or a local of its own into which only such values are stored and which it hands to
// no call. An input's pointer, slice or map, or a call result of any other form, is a fault. A
// receiver counts where the later call is not handed the same variable, nor an operand whose type
// can hold a value of the receiver's type.
type HandOff struct {
	Reason   string
	Builders map[string]string
}

// ResultCarry is an entry of Census.Results: Reason, how the judge carries the part of the call's
// result that can hold a refusal, and Code, the hash of the entry's function's code, which it
// pins as a Translation does.
type ResultCarry struct {
	Reason, Code string
}

// CarryEntry is an entry of Census.CarryHelpers, Joins, Contexts, Rewrites or UnsharedWork:
// Reason, why the entry holds, and Code, the hash of the code of the entry's function that the
// reason reads, which it pins as a Translation does: a helper's own function or literal, the
// function that holds a site, and the function whose work UnsharedWork names.
type CarryEntry struct {
	Reason, Code string
}

// WriterRead is an entry of Census.WriterReads: Reason, why the entry holds; Code, the hash of
// the code of the entry's function, which it pins as a CarryEntry does; and Beneath, the hash of
// the code of each function beneath it that its reason rests on, by the census's name for each:
// each function that the entry's function runs, as Census.WriterReads reads a run, and that
// reads rows, by the declared function that holds it where it is a function literal. That run
// goes past no error writer, no other entry and no call of a method of a type that
// program.DatabaseReceivers names, which is the read itself. The census reports such a function
// that Beneath does not pin, or pins with a hash its code no longer has, and a pin of any other
// function, so an edit of a function beneath the entry fails the entry as an edit of its own
// code does.
type WriterRead struct {
	Reason, Code string
	Beneath      map[string]string
}

// BindingKey keys Census.BindingStops: a route, the judge of one of its bindings (a judge the
// route's declared judge returns from a branch that its write tests the same way, bindings.go)
// and Leaves, a function another branch of the write calls that builds a transition.
type BindingKey struct {
	Route, Judge, Leaves string
}

// BindingStop is an entry of Census.BindingStops. On the write walk of its binding the census
// leaves out each function that Leaves stores in a func field of a Transition, a struct type of
// package api that the write hands its executors, the functions that take a Transition and call
// its func fields. Reason says why the binding's branch runs none of them. The census holds the
// claim as far as its facts reach (bindingStopFaults), so that the stop does not rest on its
// reason:
//   - each call of an executor on the binding's walk hands it a Transition built in place, a
//     variable of the caller's own that holds one the caller builds (a literal, or a literal a
//     function it calls returns), or the calling executor's own parameter;
//   - no function on the walk writes a func field of a Transition other than such a variable;
//   - every read of a func field is of such a variable or of an executor's own parameter;
//   - nothing it leaves out is stored in the binding's own Transition, and the binding's walk
//     does not reach Leaves;
//   - another binding of the route reaches each function it leaves out, so its rules are judged
//     there.
//
// Code pins by name the code the claim rests on: the binding's branch of the handler, each
// function that builds the binding's Transition or the one Leaves hands, and each executor on
// the walk.
type BindingStop struct {
	Transition, Reason string
	Code               map[string]string
}

// Mapping is a named mapping (Census.Mappings): In, the function whose branch maps, by the
// census's name for it; Err, the error it maps, "<path>.<name>" of the type or the variable;
// Constraint, the constraint a unique violation's test names, empty for any other mapping; Code,
// the code it answers, by its /api/v2 name; and the reason: what makes the error, and why the
// capability check's answer holds where the write meets it.
type Mapping struct {
	In, Err, Constraint, Code, Reason string
}

// BuiltRead is a statement whose SQL is built at run time that the walk of the capability route's
// writes passes (Census.BuiltReads): Code, the hash of the code that builds its text, and the
// reason. It holds only while the walk cannot read the text, the code still hashes to Code, no
// string literal of that code reads as a write, a lock or a transaction's begin or end, and each
// text the code builds, each part built at run time standing as one token, passes as a statement
// the walk reads does.
//
// Where the text takes a leaf no hash holds, the entry names each such leaf in Leaves, as the
// census words it, and the reason says why the text is a read whatever the leaf holds: the census
// reads the text the leaf stands in as one token, and the code behind it, its string literals one
// by one, for a write, a lock or a transaction's begin or end alone, so what that code calls rests
// on the reason, which Code pins. Code also holds each function of Functions and the functions
// and declarations its returned text uses transitively, which build the text behind those leaves.
// The entry holds only while no non-test file of the program calls, or takes as a value, any
// function of Uncalled. Functions and Uncalled name functions as program.TextName does.
type BuiltRead struct {
	Code, Reason string
	Functions    []string
	Leaves       []string
	Uncalled     []string
}

// ParamSent is how the walk of the capability route's writes passes the statements a function
// sends through a func value it hands on, which no summary keeps a text of (Census.ParamSent):
// Code, the hash of the code of the sending function and of each function and declaration of
// Functions, named as program.TextName does, which build or send those statements; and the
// reason, read from that code. It holds only while that code still hashes to Code, and only for
// the sending function's own such statements.
type ParamSent struct {
	Code, Reason string
	Functions    []string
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
// table and the columns, sorted, its write writes, or no table for a statement that writes none;
// and Takes, sorted, what its text takes beside: each locking clause, lock or notify statement and
// transaction control by its words ("for update", "notify", "commit"), and each call of a function
// of lockingFunctions by its name, with the schema the text names it in ("public.owner_lock"), as
// often as the text takes it. An entry admits a text only where its table, its columns and its
// Takes are all the text's.
type ResolutionWrite struct {
	Site    SiteKey
	Table   string
	Columns []string
	Takes   []string
}

// Trigger is an entry of Census.Triggers: Reason, what the trigger, the rule or the child table
// does where a write of the entry's table runs it, read against its SQL, and why a caller's
// resolution may do that; Code, the hash of what the reason reads: the statements that make it,
// a trigger's or a rule's enabled mode, and that of a trigger's copy on each partition of its
// table, where an alter left it in another than a create gives, each definition of a trigger's
// function the migrations leave, and the table and columns of each entry of Census.Resolution of
// each table it runs on, so a change to any fails the entry until it is read again.
type Trigger struct {
	Reason, Code string
}

// WalkStop is a walk stop, why the census counts nothing in or beneath its function, and what
// its reason claims of the refusals beneath it (Kind).
//
// UnreadWrites, set for a Drops stop whose reason names what it writes, pins by name the code of
// each function whose item beneath the stop is "<function> writes unread" (Census.Held), a write
// whose relation the census cannot read, as where a part of its text is built at run time: the
// reason's word for what such a write writes rests on that code alone. Each pin is the hash of
// the function's code and of the code that builds each statement its QueryRows build at run time
// (builtCode.siteCode), or a literal's own code (checker.literalCode). A stop that sets it pins
// each such function and no other, so an edit of one fails the stop until its reason is read
// again against the code.
type WalkStop struct {
	Reason       string
	Kind         Kind
	UnreadWrites map[string]string
}

// Kind is what the reason of a walk or a route stop claims of the refusals beneath it. Each walk
// stop and each route stop has one.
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
// is read again; a stop keyed by a function literal pins the literal's own code there
// (checker.literalCode), since a literal's name is its place, which an edit can move another
// literal to. Insert names the table such a statement inserts into, whose triggers and rules the
// reason leans on (OneRowInsertTables), and Upsert marks one whose INSERT updates the row it
// conflicts on (ON CONFLICT DO UPDATE), where the table's update triggers and rules can drop the
// row too (OneRowUpsertTables).
type SiteStop struct {
	Count        int
	Reason       string
	Code, Insert string
	Upsert       bool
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
// differ, shows that the earlier one's condition implies the later one's. A foreign-key stop's
// earlier read reads the row that references this one, and ForeignKeys are the foreign keys that
// keep this row while that one stands, which the key flows along from that read to this one;
// package schemaclaims holds the migrated schema to them (ForeignKeys). Code pins, for a stop
// keyed by a function literal and for no other, the literal's own code (checker.literalCode), as a
// site stop's does.
type SameReadStop struct {
	Earlier     map[string]string
	ForeignKeys []ForeignKey
	Reason      string
	Code        string
}

// ForeignKey is a foreign key a stop rests on: Constraint, its name, from Column,
// "<table>.<column>", to Key, "<table>.<column>", validated, with NO ACTION or RESTRICT on delete
// and checked at once, not deferred. Nullable is set where the column may be null and the code
// reads the key only on its non-null branch.
type ForeignKey struct {
	Constraint, Column, Key string
	Nullable                bool
}

// RouteStop is a stop of the census at a (route, entry) or (route, rule) pair, whose Kind says what
// its reason claims, and whose UnreadWrites pins what a walk stop's does. Facts are the facts of the
// code and of the schema its reason leans on. It names no function literal, whose code no pin of it
// holds (literalStops).
type RouteStop struct {
	Reason       string
	Kind         Kind
	Facts        Facts
	UnreadWrites map[string]string
}

// Callback is an entry of Census.Callbacks: Arg, the index of the callback among the outside call's
// arguments, Param, the index of the callback's func parameter the outside function supplies, Runs,
// the functions of the module a call of that parameter runs, and Reason. Code pins, by each function
// literal Runs names, the literal's code (checker.literalCode), since a literal's name is its place,
// which an edit can move another literal to.
type Callback struct {
	Arg, Param int
	Runs       []string
	Reason     string
	Code       map[string]string
}

// Admission is the entry under which the walk of routeLayers that answers a covered route whose
// declaration names no controller rule does not enter routeLayers' installers. An installer is a
// function routeLayers' walk enters that calls a setter whose parameter a key of
// Census.RequestScoped stores. A route names the rule where its OAuthAlternative, or the
// Alternative of one of its Authorities, is package api's constant controllerRule; a route whose
// declaration the census cannot read so counts as naming it: a value that is no constant, an
// authority list that is no literal the census can follow, or a package-level variable it follows
// that a function assigns. Every route counts as naming it where package api declares no constant
// controllerRule, or one that holds its type's zero value, which a declaration names by leaving
// the field out (admittingRoutes). Reason says why an installer installs nothing for a route that
// names no controller rule. Code pins, by the census's name, the hash of the code of each function
// that reason reads (program.TextFunc.Code): the gates that decide the admission, the functions
// that copy a route's alternatives from its declaration, each installer, and each declared
// function whose code calls an installer on routeLayers' walk. The walk leaves out only the
// installers Code pins. A pin whose code now hashes otherwise, a pin of a function the program
// does not hold, an installer, or a function that calls one on routeLayers' walk, that Code does
// not pin, and a controllerRule of its type's zero value, are faults.
type Admission struct {
	Reason string
	Code   map[string]string
}

// Stops is the census of the server's routes.
var Stops = Census{
	Walk:                 walkStops,
	Sites:                siteStops,
	OneRow:               oneRowStops,
	Built:                builtStops,
	SameRead:             sameReadStops,
	Routes:               routeStops,
	AtCalls:              atCalls,
	AtCallReasons:        atCallReasons,
	Callbacks:            callbacks,
	Undeleted:            undeletedTables,
	UnreadDeletes:        unreadDeletes,
	Held:                 stopsHeld,
	Origins:              unreadOrigins,
	RowIndependent:       rowIndependent,
	WriterReads:          writerReads,
	BindingStops:         bindingStops,
	JudgeStepCalls:       judgeStepCalls,
	LayerVerdicts:        layerVerdicts,
	StatusAnswerers:      statusAnswerers,
	StatusReaders:        statusReaders,
	NoStatus:             noStatus,
	ServeHTTP:            serveHTTP,
	ResultOnly:           resultOnly,
	ThirdParty:           thirdParty,
	CollectionBoundaries: collectionBoundaries,
	Calls:                depsCalls,
	Resolution:           resolutionWrites,
	Triggers:             resolutionTriggers,
	OutboundReads:        outboundReads,
	AtCut:                atCut,
	ValueMethods:         valueMethods,
	ResolutionCalls:      resolutionCalls,
	BuiltReads:           builtReads,
	ParamSent:            paramSent,
	Views:                viewCalls,
	ReadFunctions:        readOnlyFunctions,
	CheckLayers: []string{
		"api.server.drainBeforeAnswer", "api.server.varyOnDisplayTreesLayer", "api.server.refuseLimitedToken", "api.server.asOfGate",
		"api.server.readV2QueryLayer", "api.server.refuseUnstorableParametersLayer", "api.server.resolveIDPrefixes", "api.server.withinSeenTarget",
		"api.server.refuseChangedLoginLayer", "api.server.writeNeedsASignedInPerson", "api.server.withinSessionScope",
		"api.server.holdToSight",
		"api.server.withinProjectScope", "api.server.gateDelegatedWriteLayer", "api.server.withinGoingRunLayer", "api.server.readV2BodyLayer",
		"api.server.gateCredentialCreationStates", "api.server.gateApproveOnlyStates", "api.server.gateV2Authorities",
		"api.server.readV2UploadLayer", "api.server.withinSeenDocument", "api.server.reportsContextEndLayer",
	},
	Seams:          testSeams,
	BatchCallbacks: batchCallbacks,
	RequestScoped:  requestScoped,
	RequestStrips:  requestStrips,
	UnsharedWork:   unsharedWork,
	Unfollowed:     unfollowedCalls,
	Renderings:     renderings,
	Admission:      admission,
	NotFoundReads:  notFoundReads,
	Mappings:       mappings,
	CarryHelpers:   carryHelpers,
	Translations:   carryTranslations,
	Results:        carryResults,
	Rewrites:       carryRewrites,
	Contexts:       carryContexts,
	DepsFields:     depsFields,
	MainHashes:     mainHashes,
	DepsReads:      depsReads,
	Implementers:   implementers,
	Packages:       censusPackages,
}

//go:embed stops_held.txt
var stopsHeld string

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

// ForeignKeys are the foreign keys the same-read stops and the route stops of Stops rest on
// (SameReadStop.ForeignKeys, Facts.ForeignKeys), each once, sorted, which package schemaclaims
// holds the migrated schema to.
func ForeignKeys() []ForeignKey {
	var keys []ForeignKey
	add := func(named []ForeignKey) {
		for _, key := range named {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	for _, statements := range Stops.SameRead {
		for _, stop := range statements {
			add(stop.ForeignKeys)
		}
	}
	for _, stops := range Stops.Routes {
		for _, stop := range stops {
			add(stop.Facts.ForeignKeys)
		}
	}
	slices.SortFunc(keys, func(x, y ForeignKey) int {
		return cmp.Or(strings.Compare(x.Column, y.Column), strings.Compare(x.Key, y.Key))
	})
	return keys
}

func (census Census) means(name, path string) bool {
	pkg, _, _ := strings.Cut(name, ".")
	held, named := census.Packages[pkg]
	return !named || held == path
}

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
