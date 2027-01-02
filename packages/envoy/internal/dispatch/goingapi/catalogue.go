// Package goingapi holds the catalogue of Dispatch API operations the command bar may call, and
// what each route's own declaration says about the change it makes. Package api builds the
// catalogue from the route table it mounts, so a route is in the catalogue because it exists.
package goingapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Declared is what one route file says about itself to the command bar. Its zero value offers the
// route, makes every write of it wait for the person, and gives it no Undo. Own names the person's
// own act the route makes, which waits for them whatever Auto says. Records names the body members
// that name a record, each with the read that lists the records it may name, as its method and
// pattern ("GET /issues/{key}/comments"), and names a path value the same way where the list before
// it in the path is not that read; the read may carry a query, each value in braces a path value of
// the write ("GET /lenses?on=dispatch://{key}"). Prefix is the text the write puts before the record it
// names there ("target": "session:"); Fills names the body members that the bar fills for every
// write of the route though its schema does not require them, so the bar asks the person for one it
// cannot find, while a call may still leave them out;
// Choices names the body members whose schema lists no values, each with the values a write of the
// route gives it; People names the body members that name a person, where
// the schema's format does not say so. Label, on a read that lists records, names the member of each
// record that the bar shows a person choosing among them, a member of a member by both names joined
// with a dot ("kind.id"), and Content names the members of each record that are its own words (an
// ask's question, a comment's body and its suggestion), which every change of the record compares,
// where a label that Content does not name is a name, which only a removal of the record compares;
// Of is the pattern of the path that names
// one of those records ("/artifacts/{id}"), whose last placeholder a record fills from its member of
// that name, or else from its id or its key, and Noun what such a record is called in a person's
// words ("document"). The bar reads such a list as the person to find the record a write's path
// names. After, on such a read, is its query key that starts a page above a value of the member
// that Of's last placeholder names, in byte order, where its sort is that member ("after" with
// sort=session_id): the bar then finds one record by it and reads the list in that order. Row, on a write, is what the write does in a person's words, with the record its path names
// left for the row to name after it ("Comment on"); Heading, on a write, is instead the whole head of
// its row, with each value it names as that value's name in braces ("Message to {target} on {key}"),
// so the row names those values there and not again after it; Count, on a write, is the verb and the
// noun by which a plan's title counts its rows ("Send message", for "Send 2 messages"); Words names,
// in a person's words, what a member
// or a path value of the write holds ("body": "comment") where its name is not that word; Example,
// on a write, is words a person might type to ask for it ("comment that it shipped on Monday"); Lead,
// on a write, is the first words by which the bar offers it to the decision model where its row's
// words would mislead ("Give your own verdict on a document"); Same,
// on a write, names another write of the catalogue, as its method and pattern, that makes the change
// this one makes as a person asks for it ("PATCH /issues/{key}"), so the bar offers that one alone,
// and this one where the catalogue holds no such write; Beyond, beside Same, names the body members
// that only this write carries ("include_children"), so the bar offers it too, for a change that
// asks for one of them; Edits says the write changes a document's text by a batch the bar
// builds from a person's words; Evented says each change the write makes appends an event, so
// a write that answers 2xx and names no event in its write_recipients changed nothing; Outside says
// the write acts outside the database before its transaction commits, as a stop sent to an agent
// does, so its row reads as possibly made from just before that act (core.GoingWriteStands); Copied
// names the body members a write takes from the record its path names; Leaves, on a write with no
// Undo, says what an Undo of the run leaves behind of it, so its row says so before the person
// approves it; Unfilled names the members that the bar leaves out of every write it builds,
// each with why a person's words give it none ("request_id": "it names the request an agent's
// attempt answered"); Picks names the body members that every write of the route sends with the
// value given, which the person never chooses ("role": "acceptance"); New names the path value
// that the bar fills with a new random (version 4) uuid, for a write that makes a record under an
// id its caller chooses; Once says that the write sets each member only where its record holds
// none, so that a value the record holds stays whatever the write sends; Now names each body
// member that takes the moment the bar reads the request where the write sends the member it maps
// to, and the bar asks where the person's words give the first another value ("ended_at":
// "result"); Together names each set of body members of which the write takes all or none; and
// Pull says which body member takes the head of the pull request the write names (PullHead).
type Declared struct {
	LeftOut       string
	Own           Own
	Auto          bool
	Kept          Kept
	Undo          Undo
	Since         Since
	QueryDefaults map[string]string
	Arms          []Arm
	Records       map[string]string
	Prefix        map[string]string
	Fills         []string
	Choices       map[string]Choice
	People        []string
	Label         string
	Content       []string
	Of            string
	After         string
	Noun          string
	Row           string
	Heading       string
	Count         string
	Words         map[string]string
	Example       string
	Lead          string
	Same          string
	Beyond        []string
	Edits         Edits
	Evented       bool
	Outside       bool
	Copied        Copied
	Leaves        Leaves
	Unfilled      map[string]string
	Picks         map[string]any
	New           string
	Once          bool
	Now           map[string]string
	Together      [][]string
	Pull          PullHead
}

// PullHead is how a write takes the commit at the head of a pull request its body names, as
// Dispatch knows it. Commit is the body member that takes the commit, Repo and Number the body
// members that name the pull request, and Read the read, by its method and pattern, that lists the
// pull requests of the record the write's path names, each item with its repo, number and
// head_sha. When gives the body values under which the write must send a commit: there the bar
// fills the head where the person's words give no commit, and asks for one where Dispatch knows
// no head. The row names the pull request by its repository and number, with the short commit,
// and says whether that commit is the head; it changes, and waits again, once the head moves.
type PullHead struct {
	Commit string
	Repo   string
	Number string
	Read   string
	When   map[string]any
}

// Takes says whether the write declares one.
func (h PullHead) Takes() bool { return h.Commit != "" }

// Names says whether body names a pull request.
func (h PullHead) Names(body map[string]any) bool {
	return body[h.Repo] != nil && body[h.Number] != nil
}

// Needs says whether body, which names a pull request, must send a commit of it.
func (h PullHead) Needs(body map[string]any) bool {
	for member, value := range h.When {
		if !sameJSON(body[member], value) {
			return false
		}
	}
	return h.Names(body)
}

// Named is the pull request body names, as its repository and number ("acme/widgets#70").
func (h PullHead) Named(body map[string]any) string {
	return fmt.Sprintf("%v#%v", body[h.Repo], body[h.Number])
}

// Of is the head of the pull request body names among items, the items of Read's answer, and
// whether one of them is that pull request.
func (h PullHead) Of(items []map[string]any, body map[string]any) (string, bool) {
	for _, item := range items {
		if strings.EqualFold(fmt.Sprint(item["repo"]), fmt.Sprint(body[h.Repo])) && fmt.Sprint(item["number"]) == fmt.Sprint(body[h.Number]) {
			head, _ := item["head_sha"].(string)
			return head, true
		}
	}
	return "", false
}

// Fold gives values, the values of a write whose body names a pull request and sends a commit of
// it, with the commit's words naming the pull request and the short commit, and whether it is
// head, which Dispatch holds as the pull request's head where it is not empty, and without the
// values that name the pull request apart.
func (h PullHead) Fold(values []Value, body map[string]any, head string) []Value {
	sent, _ := body[h.Commit].(string)
	if sent == "" || !h.Names(body) {
		return values
	}
	named := h.Named(body)
	words := fmt.Sprintf("%s at %s, not at its head %s", named, shortCommit(sent), shortCommit(head))
	switch {
	case head == "":
		words = fmt.Sprintf("%s at %s; Dispatch knows no head of it", named, shortCommit(sent))
	case strings.EqualFold(sent, head):
		words = fmt.Sprintf("%s at its head %s", named, shortCommit(sent))
	}
	folded := make([]Value, 0, len(values))
	for _, value := range values {
		switch {
		case value.In == "body" && (value.Name == h.Repo || value.Name == h.Number):
			continue
		case value.In == "body" && value.Name == h.Commit:
			value.Shown = words
		}
		folded = append(folded, value)
	}
	return folded
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// Leaves is what an Undo of the run leaves behind of a write that has no Undo: LeavesNothing says
// nothing of it, LeavesMade that it makes a record of its own, such as a new document, which stays
// where it is, and LeavesSent that what it sends, such as a message, is sent.
type Leaves string

// The values of Leaves.
const (
	LeavesNothing Leaves = ""
	LeavesMade    Leaves = "stays"
	LeavesSent    Leaves = "sent"
)

// Copied is how a write fills body members from the record its path names, which the bar reads as
// the person once it has chosen the path. Read is the method and pattern of that read
// ("GET /asks/{id}"). Members maps a body member to the member of the record whose value it takes,
// a dotted path for a nested one ("answer.at"); the write sends null where the record holds none.
// Options names the body member that holds the person's choice among the record's own options, and
// Labels the dotted path of the labels of those options in the record ("options.label"): the bar
// asks which of them the person's words choose, and the write sends the one chosen as a list of
// one. Rest names the body member that holds the person's words beyond the option they choose, or
// all of their words where they choose none. A member the write's body does not hold is not filled.
type Copied struct {
	Read    string
	Members map[string]string
	Options string
	Labels  string
	Rest    string
}

// Made says whether the declaration states such a read at all.
func (c Copied) Made() bool { return c.Read != "" }

// Choice is the values one body member takes where its schema lists none. Values holds each with
// the words a row shows for it ("steer": "now"), and Default the value a write carries where the
// person's words choose none.
type Choice struct {
	Values  map[string]string
	Default string
}

// Edits is how a write changes a document's text by a batch the bar builds: EditOps names quote-,
// heading- and place-anchored ops in the member ops, and EditBlocks top-level blocks replaced by id
// in the member edits, at the version read in the member version.
type Edits string

const (
	EditOps    Edits = "ops"
	EditBlocks Edits = "blocks"
)

// Arm is one operation of a route whose body member On picks what the route does. Value is the
// value of that member, and the arm states for itself what the whole route states where it has
// none of its own; Row where it has its own words.
type Arm struct {
	Value   string
	LeftOut string
	Own     Own
	Auto    bool
	Undo    Undo
	Since   Since
	Needs   []string
	Row     string
	Example string
}

// Own is an act that only the person makes: a write that is one never runs on the bar's own
// judgment, in any mode.
type Own string

const (
	OwnReview    Own = "review"
	OwnApproval  Own = "approval"
	OwnAnswer    Own = "answer"
	OwnAccess    Own = "access"
	OwnBroadcast Own = "broadcast"
)

var ownWords = map[Own]string{
	OwnReview:    "a review",
	OwnApproval:  "an approval",
	OwnAnswer:    "an answer to an ask",
	OwnAccess:    "a change of who may see or do what",
	OwnBroadcast: "a broadcast",
}

// Kept is a change to an issue whose route keeps, in the transaction that makes it, the issue's
// values before and after it. The bar shows those values on the row, asks the person again when
// the issue moved since the row was shown, and its Undo writes back each value that still holds
// what the row wrote, keeping what anyone changed after it.
type Kept string

const (
	KeptFields Kept = "field"
	KeptClaim  Kept = "claim"
	KeptMade   Kept = "create_plain"
)

// KeptMadeProject is the body member of a KeptMade route that names the project its new issue is
// made in. The row shows that project as its item.
const KeptMadeProject = "project"

// TrialMember is the body or query member by which a write only tries its change and writes
// nothing. The bar never fills it: a person who approves such a row would get nothing written.
const TrialMember = "dry_run"

// Undo is the call that takes a change of this route back. Earlier names the body members whose
// value, as the row read it before the change, the call writes back. Answer names the member of
// the route's answer that holds the whole body of the call, for a route that answers how to put
// its own change back; such an Undo states no Body and no Earlier. Compare names the members of a
// record the row made, as the record's own read answers them, that must still hold what the row's
// answer held of them: the Undo takes away only a record nobody wrote in since. Held names, by a
// body member, the Undo of a row whose body holds that member, in place of this one: a comment that
// holds a suggestion is taken back by rejecting the suggestion, and the comment stays.
type Undo struct {
	Method  string
	Pattern string
	Body    map[string]any
	Earlier []string
	Answer  string
	Compare []string
	Held    map[string]Undo
}

// Made says whether the declaration states an Undo at all.
func (u Undo) Made() bool { return u.Method != "" }

// Of is the Undo of a row whose body is body: the one Held names for the first member, in name
// order, that body holds with a value other than null, or else this one.
func (u Undo) Of(body map[string]any) Undo {
	for _, member := range slices.Sorted(maps.Keys(u.Held)) {
		if value, held := body[member]; held && value != nil {
			return u.Held[member]
		}
	}
	return u
}

// Calls is this Undo and each Undo Held names, in member name order: every call an Undo of the
// route may send.
func (u Undo) Calls() []Undo {
	calls := []Undo{u}
	for _, member := range slices.Sorted(maps.Keys(u.Held)) {
		calls = append(calls, u.Held[member])
	}
	return calls
}

// Since is how the bar sees that the record a row names moved between the row being shown and the
// person approving it. Read is the method and pattern of the read whose answer the row holds, and
// Members are the members of that answer which must still hold what the row showed, a dotted path
// for a nested one ("approval.review_version"). Match says the route takes If-Match: the ETag that
// read answered, and refuses 409 PRECONDITION_FAILED once the record moved past it; the bar sends
// the ETag of the read it checked, so a change made between its check and the write, or between the
// check and the write of its Undo, is not written over. Sends maps a body member to the member of
// Members whose value the write sends in it: the value the row showed and its person approved. The
// bar never asks the model for such a body member and refuses a plan that gives one.
type Since struct {
	Read    string
	Members []string
	Match   bool
	Sends   map[string]string
}

// Kept says whether the declaration states such a read at all.
func (s Since) Kept() bool { return s.Read != "" }

// Parameter is one query key an operation takes, with the schema the served OpenAPI document
// gives it.
type Parameter struct {
	Name        string
	Description string
	Required    bool
	Schema      json.RawMessage
}

// Operation is one thing the command bar may do: a whole route, or one arm of a route whose body
// member picks what it does. Picks are the body members the arm, or the route's declaration, fixes,
// which the person never chooses, each held as a JSON decoding of it holds it (a number as a
// json.Number). Computes says the route computes its answer and stores nothing, so that a call of
// it is a read whatever its method. Body is the JSON Schema of the request body, which may name a
// definition of the catalogue, and Answer that of a read's answer. Keyed says the route keeps its
// answer under an Idempotency-Key, so a request repeated under the key it was first sent with
// replays that answer rather than writing again; a route that chooses per request whether it keys
// counts as unkeyed. Records, Prefix, Fills, Choices, People, Label, Content, Of, Noun, Row, Heading,
// Count, Words, Example, Lead, Same, Beyond, Edits, Evented, Outside, Copied, Leaves, Unfilled, New,
// Once, Now, Together and Pull are as the route declares them, Records naming each read, Copied and
// Pull their read and Same a write by the name of its operation in the catalogue, and Of a served
// pattern; Needs holds the arm's, and Arm names the body member whose value picks the arm.
type Operation struct {
	Name          string
	Method        string
	Pattern       string
	Description   string
	Group         string
	Query         []Parameter
	QueryDefaults map[string]string
	Body          json.RawMessage
	BodyRequired  bool
	Answer        json.RawMessage
	Keyed         bool
	Picks         map[string]any
	Computes      bool
	Needs         []string
	Own           Own
	Auto          bool
	Kept          Kept
	Undo          Undo
	Since         Since
	Records       map[string]string
	Prefix        map[string]string
	Fills         []string
	Choices       map[string]Choice
	People        []string
	Label         string
	Content       []string
	Of            string
	After         string
	Noun          string
	Row           string
	Heading       string
	Count         string
	Words         map[string]string
	Example       string
	Lead          string
	Same          string
	Beyond        []string
	Edits         Edits
	Evented       bool
	Outside       bool
	Copied        Copied
	Leaves        Leaves
	Unfilled      map[string]string
	New           string
	Once          bool
	Now           map[string]string
	Together      [][]string
	Pull          PullHead
	Arm           string
}

// Waits is why a write of the operation waits for the person when the run is in Auto-review, or ""
// when the route's declaration lets the bar's own judgment approve it. A route that says nothing
// waits, and a route that makes the person's own act waits whatever it says.
func (o Operation) Waits() string {
	switch {
	case !o.Writes():
		return ""
	case o.Own != "":
		return ownWords[o.Own] + " is the person's own act"
	case !o.Auto:
		return "its route does not say that it may run in Auto-review"
	}
	return ""
}

// Writes says whether carrying the operation out changes a record, so that it becomes a row the
// person approves rather than a read the bar may run at once.
func (o Operation) Writes() bool { return o.Method != http.MethodGet && !o.Computes }

// Makes says whether the write makes the record its path names, under the new id the bar fills in
// as the last value of that path (New), so that no record stands at its path before it.
func (o Operation) Makes() bool { return o.New != "" }

// LeftOut is one route, or one arm of one route, the catalogue does not offer, and why.
type LeftOut struct {
	Name   string
	Reason string
}

// Catalogue is every operation the command bar may propose, the schema definitions their bodies
// name, and the routes left out with the reason each states.
type Catalogue struct {
	operations  []Operation
	definitions map[string]json.RawMessage
	left        []LeftOut
	index       map[string]int
}

// New orders the operations by name and holds them in one catalogue. It refuses two operations of
// one name, an operation whose method or pattern is empty, a member of Records that names no
// read of the catalogue or sends it a query key it does not take or a path value the write has
// not, a Copied whose read is no read of the catalogue that the write's own path names, a
// Since that sends a body member the value of a member it does not read, a New that is not the
// last value of the path of a write, and a Once on a write whose row reads its record by a kept
// change or a Since read. It holds each operation's Picks as a JSON decoding of them holds them,
// so a body the bar builds from them checks against the route's schema as the stored call does.
func New(operations []Operation, left []LeftOut, definitions map[string]json.RawMessage) (Catalogue, error) {
	held := make([]Operation, len(operations))
	copy(held, operations)
	slices.SortFunc(held, func(a, b Operation) int { return strings.Compare(a.Name, b.Name) })
	index := make(map[string]int, len(held))
	for at, operation := range held {
		fixed, err := jsonValues(operation.Picks)
		if err != nil {
			return Catalogue{}, fmt.Errorf("%s picks body values that are no JSON: %w", operation.Name, err)
		}
		held[at].Picks = fixed
		if held[at].Pull.When, err = jsonValues(operation.Pull.When); err != nil {
			return Catalogue{}, fmt.Errorf("%s takes the head of a pull request under values that are no JSON: %w", operation.Name, err)
		}
		switch {
		case operation.Method == "" || operation.Pattern == "":
			return Catalogue{}, fmt.Errorf("the catalogue holds an operation with no method or pattern: %q", operation.Name)
		case operation.Name == "":
			return Catalogue{}, fmt.Errorf("the catalogue holds an unnamed operation: %s %s", operation.Method, operation.Pattern)
		case operation.Own != "" && ownWords[operation.Own] == "":
			return Catalogue{}, fmt.Errorf("%s names %q, which is no act of the person's own", operation.Name, operation.Own)
		case operation.Own != "" && operation.Auto:
			return Catalogue{}, fmt.Errorf("%s says it may run in Auto-review, and it is %s, which waits for the person",
				operation.Name, ownWords[operation.Own])
		case operation.Auto && operation.Writes() && operation.Kept == "":
			return Catalogue{}, fmt.Errorf("%s says it may run in Auto-review, and its route keeps no issue change "+
				"that the bar checks again inside the write, so no agent session told of it could stop it", operation.Name)
		case operation.Kept != "" && !slices.Contains([]Kept{KeptFields, KeptClaim, KeptMade}, operation.Kept):
			return Catalogue{}, fmt.Errorf("%s names %q, which is no kept issue change", operation.Name, operation.Kept)
		case operation.Since.Match && !operation.Since.Kept():
			return Catalogue{}, fmt.Errorf("%s takes If-Match and names no Since read whose ETag it takes", operation.Name)
		case operation.Kept != "" && (operation.Undo.Made() || operation.Since.Kept()):
			return Catalogue{}, fmt.Errorf("%s keeps its own issue change and also names an Undo or a Since read", operation.Name)
		case operation.Undo.Answer != "" && (len(operation.Undo.Body) != 0 || len(operation.Undo.Earlier) != 0):
			return Catalogue{}, fmt.Errorf("%s takes its Undo's body from its answer and also states body members", operation.Name)
		case len(operation.Undo.Held) != 0 && !operation.Undo.Made():
			return Catalogue{}, fmt.Errorf("%s names an Undo for a body that holds a member, and no Undo of its own", operation.Name)
		case slices.ContainsFunc(operation.Undo.Calls()[1:], func(held Undo) bool {
			return !held.Made() || len(held.Held) != 0 || held.Answer != "" && (len(held.Body) != 0 || len(held.Earlier) != 0)
		}):
			return Catalogue{}, fmt.Errorf("%s names an Undo for a body that holds a member that states no call, names Undos of its own, "+
				"or takes its body from its answer and also states body members", operation.Name)
		case (operation.Of != "" || operation.Noun != "") && (operation.Writes() || operation.Noun == "" || !strings.HasSuffix(operation.Of, "}")):
			return Catalogue{}, fmt.Errorf("%s names the records it lists by %q and %q: a read that lists records names both a path that ends in a placeholder and a noun", operation.Name, operation.Of, operation.Noun)
		case len(operation.Content) != 0 && operation.Of == "":
			return Catalogue{}, fmt.Errorf("%s names the own words of the records it lists, and no path that names one of them (Of)", operation.Name)
		case operation.Computes && (operation.Of != "" || operation.Noun != ""),
			operation.Since.Kept() && !strings.HasPrefix(operation.Since.Read, http.MethodGet+" "):
			return Catalogue{}, fmt.Errorf("%s computes an answer and lists records by it, or names a Since read that is no GET: a record the bar reads again is read by a GET", operation.Name)
		case operation.After != "" && (operation.Of == "" || !slices.ContainsFunc(operation.Query, func(parameter Parameter) bool { return parameter.Name == operation.After }) ||
			!slices.ContainsFunc(operation.Query, func(parameter Parameter) bool { return parameter.Name == "sort" })):
			return Catalogue{}, fmt.Errorf("%s pages above a record by %q, and it lists no records by Of or takes no such query key beside sort", operation.Name, operation.After)
		case operation.Edits != "" && (!operation.Writes() || !slices.Contains([]Edits{EditOps, EditBlocks}, operation.Edits)):
			return Catalogue{}, fmt.Errorf("%s says it edits a document's text by %q, which is no batch of a write the bar builds", operation.Name, operation.Edits)
		case slices.ContainsFunc(slices.Collect(maps.Keys(operation.Prefix)), func(member string) bool { return operation.Records[member] == "" }):
			return Catalogue{}, fmt.Errorf("%s puts a prefix before a member that no read of Records names: %v", operation.Name, operation.Prefix)
		case slices.ContainsFunc(slices.Collect(maps.Values(operation.Choices)), func(choice Choice) bool {
			return choice.Values[choice.Default] == "" || slices.Contains(slices.Collect(maps.Values(choice.Values)), "")
		}):
			return Catalogue{}, fmt.Errorf("%s gives a member a default that is not one of its values, or values with no words: %v", operation.Name, operation.Choices)
		case len(operation.Beyond) != 0 && operation.Same == "":
			return Catalogue{}, fmt.Errorf("%s names the members %v that only it carries, and no write that makes its other changes", operation.Name, operation.Beyond)
		case !operation.Copied.Made() && (len(operation.Copied.Members) != 0 || operation.Copied.Options != "" || operation.Copied.Rest != ""),
			(operation.Copied.Options == "") != (operation.Copied.Labels == ""):
			return Catalogue{}, fmt.Errorf("%s copies members from a record with no read of it, or names options without their labels: %+v", operation.Name, operation.Copied)
		case slices.Contains(slices.Collect(maps.Values(operation.Unfilled)), ""):
			return Catalogue{}, fmt.Errorf("%s leaves members out of the writes the bar builds and gives no reason for one: %v", operation.Name, operation.Unfilled)
		case slices.ContainsFunc(slices.Collect(maps.Values(operation.Since.Sends)), func(member string) bool {
			return !slices.Contains(operation.Since.Members, member)
		}):
			return Catalogue{}, fmt.Errorf("%s sends a body member the value of a member its Since read does not hold: %v", operation.Name, operation.Since.Sends)
		case operation.New != "" && (!operation.Writes() || !strings.HasSuffix(operation.Pattern, "/{"+operation.New+"}")):
			return Catalogue{}, fmt.Errorf("%s fills %q with a new id, and that is not the last value of the path of a write", operation.Name, operation.New)
		case operation.Once && (operation.Kept != "" || operation.Since.Kept()):
			return Catalogue{}, fmt.Errorf("%s keeps each value its record holds, and its row reads the record by a kept change or a Since read, "+
				"which the bar does not compare with what the write sends", operation.Name)
		case operation.Pull.Takes() && (!operation.Writes() || operation.Since.Kept() || operation.Pull.Repo == "" || operation.Pull.Number == ""):
			return Catalogue{}, fmt.Errorf("%s takes the head of a pull request, and it is no write, reads its record by a Since read, "+
				"or names no members that name the pull request: %+v", operation.Name, operation.Pull)
		}
		if taken, clash := index[operation.Name]; clash {
			return Catalogue{}, fmt.Errorf("two operations are named %q: %s %s and %s %s", operation.Name,
				held[taken].Method, held[taken].Pattern, operation.Method, operation.Pattern)
		}
		index[operation.Name] = at
	}
	for _, operation := range held {
		if at, named := index[operation.Same]; operation.Same != "" && named && !held[at].Writes() {
			return Catalogue{}, fmt.Errorf("%s says %s makes its change, and that is a read", operation.Name, operation.Same)
		}
		for _, member := range slices.Sorted(maps.Keys(operation.Records)) {
			read, sent := RecordRead(operation.Records[member])
			at, named := index[read]
			if !named || held[at].Method != http.MethodGet {
				return Catalogue{}, fmt.Errorf("%s says its %s names a record that %s lists, and the catalogue holds no such read",
					operation.Name, member, read)
			}
			for _, key := range slices.Sorted(maps.Keys(sent)) {
				takes := slices.ContainsFunc(held[at].Query, func(parameter Parameter) bool { return parameter.Name == key })
				unheld := slices.ContainsFunc(braced(sent[key]), func(name string) bool {
					return !slices.Contains(placeholders(operation.Pattern), name)
				})
				if !takes || unheld {
					return Catalogue{}, fmt.Errorf("%s sends %s the query %s=%v, and that read takes no such key or the write names no such path value",
						operation.Name, read, key, sent[key])
				}
			}
		}
		if read := operation.Pull.Read; operation.Pull.Takes() {
			at, named := index[read]
			if !named || held[at].Method != http.MethodGet || slices.ContainsFunc(placeholders(held[at].Pattern), func(name string) bool {
				return !slices.Contains(placeholders(operation.Pattern), name)
			}) {
				return Catalogue{}, fmt.Errorf("%s takes the head of a pull request from %q, and the catalogue holds no such read of a list its path names",
					operation.Name, read)
			}
		}
		if read := operation.Copied.Read; read != "" {
			at, named := index[read]
			if !named || held[at].Method != http.MethodGet || slices.ContainsFunc(placeholders(held[at].Pattern), func(name string) bool {
				return !slices.Contains(placeholders(operation.Pattern), name)
			}) {
				return Catalogue{}, fmt.Errorf("%s copies members from the record %s reads, and the catalogue holds no such read of a record its path names",
					operation.Name, read)
			}
		}
	}
	kept := make([]LeftOut, len(left))
	copy(kept, left)
	slices.SortFunc(kept, func(a, b LeftOut) int { return strings.Compare(a.Name, b.Name) })
	return Catalogue{operations: held, definitions: definitions, left: kept, index: index}, nil
}

func placeholders(pattern string) []string {
	var names []string
	for _, segment := range strings.Split(pattern, "/") {
		if name, held := strings.CutPrefix(segment, "{"); held {
			names = append(names, strings.TrimSuffix(name, "}"))
		}
	}
	return names
}

// Operations is every operation the catalogue offers, ordered by name.
func (c Catalogue) Operations() []Operation { return c.operations }

// LeftOut is every route or arm the catalogue does not offer, with the reason its declaration
// states, ordered by name.
func (c Catalogue) LeftOut() []LeftOut { return c.left }

// Definitions are the schemas the operations' bodies name, keyed as the body's references name
// them.
func (c Catalogue) Definitions() map[string]json.RawMessage { return c.definitions }

// Mounts is the method and pattern of every route the catalogue's operations call, the routes
// their declared Undo calls name included. A server mounts these, and only these, for the command
// bar to call as the person.
func (c Catalogue) Mounts() map[[2]string]bool {
	mounts := make(map[[2]string]bool, len(c.operations))
	for _, operation := range c.operations {
		mounts[[2]string{operation.Method, operation.Pattern}] = true
		for _, undo := range operation.Undo.Calls() {
			if undo.Made() {
				mounts[[2]string{undo.Method, undo.Pattern}] = true
			}
		}
	}
	return mounts
}

// PageOf is how many rows one page of list asks for: most, or less where its limit parameter
// declares a smaller maximum.
func PageOf(list Operation, most int) int {
	for _, parameter := range list.Query {
		var schema map[string]any
		if parameter.Name != "limit" || json.Unmarshal(parameter.Schema, &schema) != nil {
			continue
		}
		if largest, held := wholeNumber(schema["maximum"]); held && largest >= 1 && int(largest) < most {
			return int(largest)
		}
	}
	return most
}

// RecordRead splits what Records names for a member into the name of the read that lists its
// records and the query that read is sent with, each value in braces a path value of the write.
func RecordRead(named string) (string, url.Values) {
	name, query, asks := strings.Cut(named, "?")
	if !asks {
		return name, nil
	}
	sent, err := url.ParseQuery(query)
	if err != nil {
		return name, nil
	}
	return name, sent
}

// FillQuery is the query sent with each value in braces replaced by the path value of that name,
// and false where a path value it names is not yet known.
func FillQuery(sent url.Values, path map[string]string) (url.Values, bool) {
	if len(sent) == 0 {
		return nil, true
	}
	filled := url.Values{}
	for key, values := range sent {
		for _, value := range values {
			for _, name := range braced([]string{value}) {
				if path[name] == "" {
					return nil, false
				}
				value = strings.ReplaceAll(value, "{"+name+"}", path[name])
			}
			filled.Add(key, value)
		}
	}
	return filled, true
}

func braced(values []string) []string {
	var names []string
	for _, value := range values {
		for {
			_, rest, opens := strings.Cut(value, "{")
			name, after, closes := strings.Cut(rest, "}")
			if !opens || !closes {
				break
			}
			names = append(names, name)
			value = after
		}
	}
	return names
}

// Named is the operation that name holds, and whether the catalogue holds one at all.
func (c Catalogue) Named(name string) (Operation, bool) {
	at, held := c.index[name]
	if !held {
		return Operation{}, false
	}
	return c.operations[at], true
}

// Groups are the resource groups the catalogue's operations fall in, ordered by name.
func (c Catalogue) Groups() []string {
	var groups []string
	for _, operation := range c.operations {
		if !slices.Contains(groups, operation.Group) {
			groups = append(groups, operation.Group)
		}
	}
	slices.Sort(groups)
	return groups
}

// InGroup is every operation of one resource group, ordered by name.
func (c Catalogue) InGroup(group string) []Operation {
	var kept []Operation
	for _, operation := range c.operations {
		if operation.Group == group {
			kept = append(kept, operation)
		}
	}
	return kept
}

// Match is the operation a call of that method and path names, with the values its path
// placeholders hold. A write whose route has arms is matched on the body member the arms pick, so
// a body that names no arm, or one the catalogue does not offer, matches nothing.
func (c Catalogue) Match(method, path string, body map[string]any) (Operation, map[string]string, bool) {
	taken := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for _, operation := range c.operations {
		if !strings.EqualFold(operation.Method, method) {
			continue
		}
		values, fits := pathValues(operation.Pattern, taken)
		if !fits || !picks(operation, body) {
			continue
		}
		return operation, values, true
	}
	return Operation{}, nil, false
}

// EditedDocument is the document that a call of method and path writes a batch of blocks into: the
// id in the path of an operation that edits blocks (EditBlocks). It is false for a call of any other
// operation.
func (c Catalogue) EditedDocument(method, path string) (string, bool) {
	operation, values, matched := c.Match(method, path, nil)
	if !matched || operation.Edits != EditBlocks || values["id"] == "" {
		return "", false
	}
	return values["id"], true
}

func picks(operation Operation, body map[string]any) bool {
	for member, value := range operation.Picks {
		if held, named := body[member]; !named || !sameJSON(held, value) {
			return false
		}
	}
	return true
}

func jsonValues(values map[string]any) (map[string]any, error) {
	if len(values) == 0 {
		return values, nil
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded map[string]any
	err = decoder.Decode(&decoded)
	return decoded, err
}

func pathValues(pattern string, taken []string) (map[string]string, bool) {
	wanted := strings.Split(pattern, "/")
	if len(wanted) != len(taken) {
		return nil, false
	}
	values := map[string]string{}
	for at, segment := range wanted {
		name, placeholder := strings.CutPrefix(segment, "{")
		if !placeholder {
			if segment != taken[at] {
				return nil, false
			}
			continue
		}
		name = strings.TrimSuffix(name, "}")
		if taken[at] == "" {
			return nil, false
		}
		values[name] = taken[at]
	}
	return values, true
}

// Path is the pattern with each placeholder replaced by the value of that name, and an error
// naming the first placeholder the values do not hold.
func Path(pattern string, values map[string]string) (string, error) {
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		name, placeholder := strings.CutPrefix(segment, "{")
		if !placeholder {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[name]
		if value == "" {
			return "", fmt.Errorf("%s takes a value for {%s}", pattern, name)
		}
		segments[at] = value
	}
	return strings.Join(segments, "/"), nil
}
