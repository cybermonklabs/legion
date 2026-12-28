// Package verify is the account layout's derived verification: it reads a step's declaration, the
// grants of its occupants and the subjects its streams capture, and returns each refusal, naming
// the rule that refuses it. It decides no runtime authority; infra/core's render runs it before it
// writes a step's accounts, and the layout's tests run it on the declaration.
package verify

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/stores"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/reviewed"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Rule is the rule a refusal names.
type Rule string

// The rules. Each refusal names one.
const (
	RuleUserInGlobal           Rule = "user-in-global"
	RuleNotificationsAccount   Rule = "notifications-account"
	RuleStaticUserAccount      Rule = "static-user-account"
	RuleSystemAccount          Rule = "system-account"
	RulePlacementAccount       Rule = "placement-account"
	RuleStoreOccupant          Rule = "store-occupant"
	RuleStorePlaced            Rule = "store-placed"
	RuleOperatorImport         Rule = "operator-import"
	RuleClosedCrossing         Rule = "closed-crossing"
	RuleLegionLane             Rule = "legion-lane"
	RuleClassification         Rule = "classification"
	RuleRouteExclusion         Rule = "route-exclusion"
	RuleProtectedStreamImport  Rule = "protected-stream-import"
	RuleImportMapping          Rule = "import-mapping"
	RuleJSAPIInfo              Rule = "jsapi-info"
	RuleReaderAccount          Rule = "reader-account"
	RuleClickHouseAccount      Rule = "clickhouse-account"
	RuleDeleteImport           Rule = "delete-import"
	RuleBookingImport          Rule = "booking-import"
	RuleWakeCrossing           Rule = "wake-crossing"
	RuleFamilyCoverage         Rule = "family-coverage"
	RuleCaptureResidual        Rule = "capture-residual"
	RuleContainmentAccount     Rule = "containment-account"
	RuleFiveTokenCreate        Rule = "five-token-create"
	RuleDeliveryPrefix         Rule = "delivery-prefix"
	RuleJetStreamAccountImport Rule = "jetstream-account-import"
	RuleStreamConfigCut        Rule = "stream-config-cut"
	RuleFreeNameDeny           Rule = "free-name-deny"
	RuleContextSourceCrossing  Rule = "context-source-crossing"
	RuleDoubleDelivery         Rule = "double-delivery"
	RuleDisjointPair           Rule = "disjoint-pair"
	RuleJSAPIAlias             Rule = "jsapi-alias"
	RuleFlowControlExport      Rule = "flow-control-export"
	RuleCatchupSessionImport   Rule = "catchup-session-import"
	RuleCatchupLiveExport      Rule = "catchup-live-export"
	RuleFanoutCrossing         Rule = "fanout-crossing"
	RuleReaderReset            Rule = "reader-reset"
	RuleClosedListCaptured     Rule = "closed-list-captured"
	RuleClosedListCrossed      Rule = "closed-list-crossed"
	RuleExportDestination      Rule = "export-destination"
	RuleControlDirectGet       Rule = "control-direct-get"
)

// Refusal is one fault of a step: the rule it breaks, the account it is in, the subject or
// occupant it names, and what is wrong. A refusal of what a consumer or stream creator reaches also
// names the creator (an occupant, or an account whose clients create through an import), the stream
// it creates consumers on or configures, and the subject its delivery reaches (a capture of the
// account, or the overlapping stream import another exporter makes into the same account), each ""
// where the rule judges none.
type Refusal struct {
	Rule                     Rule
	Account, Subject, Detail string
	Creator, Stream, Capture string
}

// Error adds the creator, stream and capture a refusal names, so two refusals that differ only
// there print apart.
func (r Refusal) Error() string {
	text := fmt.Sprintf("%s: %s: %s: %s", r.Rule, r.Account, r.Subject, r.Detail)
	var named []string
	for _, field := range []struct{ name, value string }{{"creator", r.Creator}, {"stream", r.Stream}, {"capture", r.Capture}} {
		if field.value != "" {
			named = append(named, field.name+" "+field.value)
		}
	}
	if len(named) > 0 {
		text += " (" + strings.Join(named, ", ") + ")"
	}
	return text
}

// Grants are the grants of a step's occupants.
type Grants map[natslayout.Occupant]natsgrant.Permissions

// Input is what Check judges: the step's layout, the grants of its occupants, the writer sets each
// planned cut leaves (judged at the containment step in place of Grants for each occupant they
// name), the subjects each stream captures by its name, the context source's consumer names, each
// account's consumers by their names, and the kind, as natsgrant names it, of each static user
// whose grant a kind's builder makes, by the user's name, where a rule reads that kind.
type Input struct {
	Layout           natslayout.Layout
	Grants           Grants
	CutWriters       Grants
	Captures         map[string][]string
	ConsumerNames    []string
	AccountConsumers map[string][]string
	StaticKinds      map[string]string

	rows *reviewedRows
}

// reviewedRows are the reviewed rows the rules judge by, read once for an Input, so that a test
// judges a mutated row without changing reviewed's.
type reviewedRows struct {
	families        []reviewed.Family
	closed, lanes   []string
	routeExclusions []string
	residual        []reviewed.ResidualException
	placements      []reviewed.Placement
}

func readReviewed(step natslayout.Step) *reviewedRows {
	return &reviewedRows{
		families:        reviewed.Families(),
		closed:          reviewed.ClosedCrossings(),
		lanes:           reviewed.LegionLanes(),
		routeExclusions: reviewed.RouteExclusions(),
		residual:        reviewed.ResidualExceptions(),
		placements:      reviewed.Placements(string(step)),
	}
}

// CutWriters are the grants each occupant reviewed names holds as the planned cuts leave it at
// step, nil for a step reviewed names none at.
func CutWriters(step natslayout.Step) Grants {
	written := reviewed.CutWriters(string(step))
	if written == nil {
		return nil
	}
	grants := make(Grants, len(written))
	for o, grant := range written {
		grants[natslayout.Occupant{Kind: o.Kind, User: o.User}] = grant
	}
	return grants
}

// InputFor is l's input with grants: the captures of the notification stream (its carried
// subjects), each bucket (its keys), each topology stream (its subjects), the intake receiver's
// delivery stream (its subjects) and object store (its chunks and metadata) and the control store
// (controlCaptures) that l places, and of no other stream l places, the hold barrier, the
// mailboxes and catch-up's requests among them; each account's consumers that topology and the
// intake stores declare on the streams l places there; and the writer sets each planned cut leaves
// at l's step. It names no consumer of the context source, those come from the tests, and no
// static user's kind, which the render sets.
func InputFor(l natslayout.Layout, grants Grants) Input {
	declared := map[string]topology.Store{}
	for _, s := range topology.Declared() {
		declared[s.Name()] = s
	}
	intake := intakeCaptures()
	intakeConsumers := map[string][]string{}
	for _, s := range stores.Declared(stores.Copies) {
		if s.Stream != nil {
			for _, consumer := range s.Consumers {
				intakeConsumers[s.Stream.Name] = append(intakeConsumers[s.Stream.Name], consumer.Durable)
			}
		}
	}
	in := Input{
		Layout:           l,
		Grants:           Grants{},
		CutWriters:       CutWriters(l.Step),
		Captures:         map[string][]string{},
		AccountConsumers: map[string][]string{},
		rows:             readReviewed(l.Step),
	}
	for o, grant := range grants {
		in.Grants[o] = grant
	}
	for _, a := range l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, stream := range a.JetStream.Streams {
			switch store, ok := declared[stream]; {
			case stream == bus.Stream:
				in.Captures[stream] = bus.StreamCarriedSubjects()
			case strings.HasPrefix(stream, kvStream):
				in.Captures[stream] = []string{kvKeys + strings.TrimPrefix(stream, kvStream) + ".>"}
			case ok && store.Stream != nil:
				in.Captures[stream] = slices.Clone(store.Config().Subjects)
			case intake[stream] != nil:
				in.Captures[stream] = slices.Clone(intake[stream])
			case stream == topology.ControlStream:
				in.Captures[stream] = controlCaptures()
			}
			if consumers := intakeConsumers[stream]; len(consumers) > 0 {
				in.AccountConsumers[a.Name] = append(in.AccountConsumers[a.Name], consumers...)
			}
			if store, ok := declared[stream]; ok {
				for _, consumer := range store.Consumers {
					in.AccountConsumers[a.Name] = append(in.AccountConsumers[a.Name], consumer.Config.Durable)
				}
			}
		}
	}
	return in
}

// controlCaptures are the subjects the control store captures (topology.ControlSubjects).
func controlCaptures() []string {
	return slices.Clone(topology.ControlSubjects)
}

// intakeCaptures are the subjects each of the intake receiver's stores captures, by its stream, as
// internal/intake/stores declares them: the delivery stream's subjects, and the body store's chunks
// and metadata.
func intakeCaptures() map[string][]string {
	captures := map[string][]string{}
	for _, s := range stores.Declared(stores.Copies) {
		switch {
		case s.Stream != nil:
			captures[s.Stream.Name] = slices.Clone(s.Stream.Subjects)
		case s.Object != nil:
			captures[objStream+s.Object.Bucket] = []string{objSubjects + s.Object.Bucket + ".C.>", objSubjects + s.Object.Bucket + ".M.>"}
		}
	}
	return captures
}

const (
	jsAPI       = "$JS.API." // the JetStream API
	jsAck       = "$JS.ACK." // a consumer's acknowledgements
	kvKeys      = "$KV."     // a bucket's keys, $KV.<bucket>.<key>
	kvStream    = "KV_"      // a bucket's stream, KV_<bucket>
	objStream   = "OBJ_"     // an object store's stream, OBJ_<bucket>
	objSubjects = "$O."      // an object store's chunks and metadata, $O.<bucket>.C.> and $O.<bucket>.M.>
)

// Check is every refusal of in, each naming its rule, in the order of the rules; none for a step
// that passes.
func Check(in Input) []Refusal {
	if in.rows == nil {
		in.rows = readReviewed(in.Layout.Step)
	}
	j := newJudge(in)
	for _, rule := range rules {
		rule(j)
	}
	return j.refusals
}

// judge is one Check's state: its input, the walk of what arrives in each account, and the
// refusals found so far.
type judge struct {
	in           Input
	l            natslayout.Layout
	rows         *reviewedRows
	arrivals     []arrival
	refusals     []Refusal
	allOccupants []occupant
	captured     map[string][]reviewed.Family
}

func newJudge(in Input) *judge {
	j := &judge{in: in, l: in.Layout, rows: in.rows, captured: map[string][]reviewed.Family{}}
	j.arrivals = j.incoming()
	return j
}

func (j *judge) refuse(rule Rule, account, subject, format string, args ...any) {
	j.add(Refusal{Rule: rule, Account: account, Subject: subject, Detail: fmt.Sprintf(format, args...)})
}

// refuseReach is refuse for a creator that creates on stream, or configures it, and reaches capture.
func (j *judge) refuseReach(rule Rule, account, subject, creator, stream, capture, format string, args ...any) {
	j.add(Refusal{Rule: rule, Account: account, Subject: subject, Detail: fmt.Sprintf(format, args...), Creator: creator, Stream: stream, Capture: capture})
}

func (j *judge) add(r Refusal) {
	if !slices.Contains(j.refusals, r) {
		j.refusals = append(j.refusals, r)
	}
}

// arrival is one subject that can arrive in Account from From's clients: a service import of From
// of Account's service (Service), on its exported subject, or a stream import of Account from From
// on its importing-side pattern, after its mapping or prefix (Stream).
type arrival struct {
	Account, From, Subject string
	Service                *natslayout.ServiceImport
	Stream                 *natslayout.StreamImport
}

// incoming is every arrival of the layout, the one walk every crossing rule reads. A stream import
// whose mapping the server would refuse is refused under RuleImportMapping and arrives nowhere.
func (j *judge) incoming() []arrival {
	var arrivals []arrival
	for ai := range j.l.Accounts {
		a := &j.l.Accounts[ai]
		for si := range a.ServiceImports {
			i := &a.ServiceImports[si]
			arrivals = append(arrivals, arrival{Account: i.From, From: a.Name, Subject: i.Subject, Service: i})
		}
		for si := range a.StreamImports {
			i := &a.StreamImports[si]
			local, err := EffectiveImportSubject(*i)
			if err != nil {
				j.refuse(RuleImportMapping, a.Name, i.LocalSubject(), "the stream import of %s from %s: %v", i.Subject, i.From, err)
				continue
			}
			arrivals = append(arrivals, arrival{Account: a.Name, From: i.From, Subject: local, Stream: i})
		}
	}
	return arrivals
}

// wildcardFunction is a destination token of the server's wildcard mapping function,
// {{wildcard(N)}}, which addMappedStreamImportWithClaim reads as a placeholder like $N.
var wildcardFunction = regexp.MustCompile(`^{{\s*[wW]ildcard\s*\((.*)\)\s*}}$`)

// EffectiveImportSubject is the pattern on which i's messages arrive in the importing account, as
// nats-server v2.15.4 forms it (accounts.go, addStreamImportWithClaim and
// addMappedStreamImportWithClaim): the subject itself for a same-name import; a prefix, which must
// be literal, a dot and the subject for a prefixed one; and for a mapping, the destination with its
// * tokens numbered as the server's transformTokenize numbers them, validated by the server's
// strict constructor, NewSubjectTransformStrict, and then with each $N and {{wildcard(N)}} token
// read as *, as its transformUntokenize reads them. A mapping the strict constructor refuses (a
// placeholder past the source's wildcards, a source wildcard the destination leaves out, a mapping
// function other than wildcard, a terminal > on one side alone) is refused here, before any
// subject is judged by it.
func EffectiveImportSubject(i natslayout.StreamImport) (string, error) {
	if prefix := i.Local.Prefix(); prefix != "" {
		if strings.ContainsAny(prefix, "*> \t") {
			return "", fmt.Errorf("the prefix %q is no literal subject", prefix)
		}
		return i.LocalSubject(), nil
	}
	to := i.Local.Mapping()
	if to == "" || to == i.Subject {
		return i.Subject, nil
	}
	numbered := transformTokenize(to)
	if _, err := server.NewSubjectTransformStrict(i.Subject, numbered); err != nil {
		return "", fmt.Errorf("the mapping of %s onto %s: %w", i.Subject, to, err)
	}
	return transformUntokenize(numbered), nil
}

// transformTokenize numbers each * token of subject, $1 first, as the server's own does.
func transformTokenize(subject string) string {
	tokens := strings.Split(subject, ".")
	n := 0
	for k, token := range tokens {
		if token == "*" {
			n++
			tokens[k] = fmt.Sprintf("$%d", n)
		}
	}
	return strings.Join(tokens, ".")
}

// transformUntokenize reads each placeholder token of subject, $N or {{wildcard(N)}}, as *, as the
// server's own does.
func transformUntokenize(subject string) string {
	tokens := strings.Split(subject, ".")
	for k, token := range tokens {
		dollar := len(token) > 1 && token[0] == '$' && token[1] >= '1' && token[1] <= '9'
		if m := wildcardFunction.FindStringSubmatch(token); dollar || (m != nil && strings.TrimSpace(m[1]) != "") {
			tokens[k] = "*"
		}
	}
	return strings.Join(tokens, ".")
}

// occupantName names o in a refusal: its kind and its user.
func occupantName(o natslayout.Occupant) string { return o.Kind + "/" + o.User }

// placeOf is the account l places o in: its own placement, else the placement of every user of its
// kind, else the callout account.
func placeOf(l natslayout.Layout, o natslayout.Occupant) string {
	for _, want := range []natslayout.Occupant{o, {Kind: o.Kind}} {
		if i := slices.IndexFunc(l.Placements, func(p natslayout.Placement) bool { return p.Occupant == want }); i >= 0 {
			return l.Placements[i].Account
		}
	}
	return l.CalloutAccount
}

// judged are the grants the rules read: Grants, with each occupant CutWriters names holding its
// cut writer set in place of its grant at the containment step.
func (j *judge) judged() Grants {
	g := Grants{}
	for o, p := range j.in.Grants {
		g[o] = p
	}
	if j.l.Step == natslayout.StepContainment {
		for o, p := range j.in.CutWriters {
			g[o] = p
		}
	}
	return g
}

// occupant is a placed identity, with the account it sits in and its judged grant.
type occupant struct {
	natslayout.Occupant
	account  string
	grant    natsgrant.Permissions
	hasGrant bool
}

// occupants are every occupant the layout places and every one the judged grants name, in that
// order, each once.
func (j *judge) occupants() []occupant {
	if j.allOccupants != nil {
		return j.allOccupants
	}
	judged := j.judged()
	var out []occupant
	seen := map[natslayout.Occupant]bool{}
	add := func(o natslayout.Occupant) {
		if seen[o] {
			return
		}
		seen[o] = true
		grant, ok := judged[o]
		out = append(out, occupant{Occupant: o, account: placeOf(j.l, o), grant: grant, hasGrant: ok})
	}
	for _, p := range j.l.Placements {
		add(p.Occupant)
	}
	keys := make([]natslayout.Occupant, 0, len(judged))
	for o := range judged {
		keys = append(keys, o)
	}
	slices.SortFunc(keys, func(a, b natslayout.Occupant) int { return strings.Compare(occupantName(a), occupantName(b)) })
	for _, o := range keys {
		add(o)
	}
	j.allOccupants = out
	return out
}

// identities are the reviewed writer identities o stands for: Dispatch's user runs both Dispatch's
// listener and its outbox; an operator user of a store account is the held operator, admitted only
// in the held phase; every other kind is the identity of its own name, so the role service's
// fixture kinds name their reviewed identities.
func identities(o natslayout.Occupant) []string {
	switch {
	case o.Kind == natsgrant.KindDispatch:
		return []string{reviewed.IdentityDispatchListener, reviewed.IdentityDispatchOutbox}
	case heldOperator(o):
		return []string{reviewed.IdentityHeldOperator}
	case o.Kind == natsgrant.KindOperator:
		return nil
	}
	return []string{o.Kind}
}

// heldOperator reports whether o is an operator user of a store account, which the auth service
// admits only while the hold row is held.
func heldOperator(o natslayout.Occupant) bool {
	return o.Kind == natsgrant.KindOperator && strings.HasPrefix(o.User, natscred.OperatorUserPrefix)
}

// namedWriter reports whether o is one of f's writers.
func namedWriter(o natslayout.Occupant, f reviewed.Family) bool {
	return slices.ContainsFunc(identities(o), func(id string) bool { return slices.Contains(f.Writers, id) })
}

// account is the account l declares under name, nil for none.
func (j *judge) account(name string) *natslayout.Account {
	if i := slices.IndexFunc(j.l.Accounts, func(a natslayout.Account) bool { return a.Name == name }); i >= 0 {
		return &j.l.Accounts[i]
	}
	return nil
}

// holder is the account that holds stream, "" for none.
func (j *judge) holder(stream string) string {
	for _, a := range j.l.Accounts {
		if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
			return a.Name
		}
	}
	return ""
}

// jetStream reports whether account holds JetStream.
func (j *judge) jetStream(account string) bool {
	a := j.account(account)
	return a != nil && a.JetStream != nil
}

// captures are the subjects the streams account holds capture, with the stream of each.
func (j *judge) captures(account string) []capture {
	a := j.account(account)
	if a == nil || a.JetStream == nil {
		return nil
	}
	var out []capture
	for _, stream := range a.JetStream.Streams {
		for _, subject := range j.in.Captures[stream] {
			out = append(out, capture{stream: stream, subject: subject})
		}
	}
	return out
}

type capture struct{ stream, subject string }

// placed are the occupants account holds.
func (j *judge) placed(account string) []occupant {
	var out []occupant
	for _, o := range j.occupants() {
		if o.account == account {
			out = append(out, o)
		}
	}
	return out
}

// readerAccounts are each declared reader account with its store account.
func (j *judge) readerAccounts() map[string]string {
	readers := map[string]string{}
	for _, a := range j.l.Accounts {
		if a.JetStream != nil && j.account(natslayout.ReaderAccount(a.Name)) != nil {
			readers[natslayout.ReaderAccount(a.Name)] = a.Name
		}
	}
	return readers
}

// firstHoldAPI reports whether i, a service import of account, is the first hold's import of the
// whole JetStream API into CLIENTS from the account that holds the notification stream: every
// client's JetStream call today, which the first hold keeps until the containment cut moves each
// store's calls into its own account.
func (j *judge) firstHoldAPI(account string, i natslayout.ServiceImport) bool {
	return j.l.Step == natslayout.StepFirstHold && account == natslayout.ClientsAccount &&
		i.Subject == jsAPI+">" && i.Alias == "" && i.From == j.holder(bus.Stream)
}

// subjectUnder reports whether every subject pattern matches, filter matches too: the server's
// filter containment.
func subjectUnder(pattern, filter string) bool { return server.SubjectMatchesFilter(pattern, filter) }

// literal reports whether subject holds no wildcard token.
func literal(subject string) bool {
	return !slices.ContainsFunc(strings.Split(subject, "."), func(t string) bool { return t == "*" || t == ">" })
}

// publishes reports whether grant allows some subject of pattern that its deny does not refuse:
// an allow entry overlaps pattern and no deny entry holds their meeting.
func publishes(grant natsgrant.Permissions, pattern string) bool {
	for _, allow := range grant.Publish {
		meet, ok := natsgrant.SubjectsMeet(allow, pattern)
		if ok && !slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return subjectUnder(meet, deny) }) {
			return true
		}
	}
	return false
}
