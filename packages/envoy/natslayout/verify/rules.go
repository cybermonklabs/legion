package verify

import (
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// rules are the rules Check runs, in the order their refusals come.
var rules = []func(*judge){
	userInGlobal,
	notificationsAccount,
	staticUserAccount,
	systemAccount,
	placementAccount,
	storeOccupant,
	storePlaced,
	exportDestination,
	operatorImport,
	closedCrossing,
	legionLane,
	classification,
	routeExclusion,
	protectedStreamImport,
	jsapiInfo,
	readerAccount,
	clickHouseAccount,
	deleteImport,
	bookingImport,
	controlDirectGet,
	roleExecuteGrant,
	roleSendGrant,
	wakeCrossing,
	ownerWakeCrossing,
	familyCoverage,
	captureResidual,
	containmentAccount,
	fiveTokenCreate,
	deliveryPrefix,
	jetStreamAccountImport,
	streamConfigCut,
	freeNameDeny,
	contextSourceCrossing,
	doubleDelivery,
	disjointPair,
	jsapiAlias,
	flowControlExport,
	catchupSessionImport,
	catchupLiveExport,
	fanoutCrossing,
	readerReset,
	closedListCaptured,
	closedListCrossed,
}

var (
	holdCensus            = natslayout.Occupant{Kind: natsgrant.KindOperator, User: natscred.HoldCensusUser}
	fanoutStream          = kvStream + topology.FanoutStateBucket
	contextStream         = kvStream + native.ContextRecordsBucket
	contextKeys           = kvKeys + native.ContextRecordsBucket + ".>"
	readinessGet          = jsAPI + "DIRECT.GET." + fanoutStream + "." + kvKeys + topology.FanoutStateBucket + "." + bus.FanoutReadinessKey
	streamLevelGet        = jsAPI + "DIRECT.GET." + fanoutStream
	checkpointGet         = streamLevelGet + "." + kvKeys + topology.FanoutStateBucket + "." + bus.FanoutCheckpointKeyPrefix + "*"
	marksReconciledGet    = streamLevelGet + "." + kvKeys + topology.FanoutStateBucket + "." + native.MarksReconciledKey
	mailboxMsgDelete      = jsAPI + "STREAM.MSG.DELETE." + native.MailboxStream
	notificationMsgDelete = jsAPI + "STREAM.MSG.DELETE." + bus.Stream
	controlGets           = []string{jsAPI + "DIRECT.GET." + topology.ControlStream, jsAPI + "DIRECT.GET." + topology.ControlStream + ".>"}
)

// reaches reports whether some subject of pattern is f's own: pattern overlaps f's pattern outside
// every row f leaves out. Every rule that asks whether a crossing or route reaches a protected
// family asks it, so a crossing that meets a family in one subject refuses.
func reaches(pattern string, f reviewed.Family) bool {
	meet, ok := natsgrant.SubjectsMeet(pattern, f.Pattern)
	return ok && !slices.ContainsFunc(f.Except, func(e string) bool { return subjectUnder(meet, e) })
}

func (j *judge) family(pattern string) (reviewed.Family, bool) {
	i := slices.IndexFunc(j.rows.families, func(f reviewed.Family) bool { return f.Pattern == pattern })
	if i < 0 {
		return reviewed.Family{}, false
	}
	return j.rows.families[i], true
}

func (j *judge) writerAccounts(f reviewed.Family) []string { return f.WriterAccounts[string(j.l.Step)] }

// capturedFamilies are the families a stream of account captures at the step: those the family
// table says the account captures, whose captures the streams' own subject lists may not carry,
// and those a capture of the account overlaps.
func (j *judge) capturedFamilies(account string) []reviewed.Family {
	if out, ok := j.captured[account]; ok {
		return out
	}
	captures := j.captures(account)
	var out []reviewed.Family
	for _, f := range j.rows.families {
		if f.CaptureAccount[string(j.l.Step)] == account || slices.ContainsFunc(captures, func(c capture) bool { return natsgrant.SubjectsOverlap(c.subject, f.Pattern) }) {
			out = append(out, f)
		}
	}
	j.captured[account] = out
	return out
}

// A user in $G reaches no stream once the render declares any account.
func userInGlobal(j *judge) {
	for _, o := range j.occupants() {
		if o.account == natslayout.SourceGlobal {
			j.refuse(RuleUserInGlobal, o.account, occupantName(o.Occupant), "the step places it in %s, which reaches no stream once an account is declared", o.account)
		}
	}
}

func notificationsAccount(j *judge) {
	if h := j.holder(bus.Stream); h != natslayout.JetStreamAccount {
		j.refuse(RuleNotificationsAccount, h, bus.Stream, "the notification stream sits in %q; only %s holds it", h, natslayout.JetStreamAccount)
	}
}

func staticUserAccount(j *judge) {
	for _, o := range j.occupants() {
		if o.Kind == natslayout.KindStatic && o.account != natslayout.ClientsAccount {
			j.refuse(RuleStaticUserAccount, o.account, occupantName(o.Occupant), "a static user sits only in %s", natslayout.ClientsAccount)
		}
	}
}

func systemAccount(j *judge) {
	for _, o := range j.occupants() {
		if o.account == natslayout.SystemAccount && o.Occupant != holdCensus {
			j.refuse(RuleSystemAccount, o.account, occupantName(o.Occupant), "only the hold's census user sits in the system account")
		}
	}
}

func placementAccount(j *judge) {
	for _, o := range j.occupants() {
		if j.account(o.account) == nil && !(o.account == natslayout.SystemAccount && o.Occupant == holdCensus) {
			j.refuse(RulePlacementAccount, o.account, occupantName(o.Occupant), "the step places it in an account it does not declare")
		}
	}
}

func storeOccupant(j *judge) {
	for _, o := range j.occupants() {
		if j.jetStream(o.account) && (o.Kind != natsgrant.KindOperator || o.User != natslayout.OperatorUser(o.account)) {
			j.refuse(RuleStoreOccupant, o.account, occupantName(o.Occupant), "a store account holds only its operator user %s", natslayout.OperatorUser(o.account))
		}
	}
}

// An export that names no account it reaches is read by the server as one to every account.
func exportDestination(j *judge) {
	for _, a := range j.l.Accounts {
		for _, e := range a.ServiceExports {
			if len(e.To) == 0 {
				j.refuse(RuleExportDestination, a.Name, e.Subject, "the service export names no account it reaches, which the server reads as every account")
			}
		}
		for _, e := range a.StreamExports {
			if len(e.To) == 0 {
				j.refuse(RuleExportDestination, a.Name, e.Subject, "the stream export names no account it reaches, which the server reads as every account")
			}
		}
	}
}

// contextService reports whether i, a service import of account, is one of the context source's
// declared services into the account that holds the notification stream, from the account that
// holds the context records, under its declared local subject.
func (j *judge) contextService(account string, i natslayout.ServiceImport) bool {
	if account != j.holder(bus.Stream) || i.From != j.holder(contextStream) {
		return false
	}
	return slices.ContainsFunc(j.l.ContextSourceServices, func(s natslayout.ContextService) bool {
		return s.Subject == i.Subject && s.Local == i.LocalSubject()
	})
}

func operatorImport(j *judge) {
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, i := range a.ServiceImports {
			if j.jetStream(i.From) && natsgrant.SubjectsOverlap(i.Subject, jsAPI+">") && !j.contextService(a.Name, i) {
				j.refuse(RuleOperatorImport, a.Name, i.Subject, "a JetStream API import from %s, another store account: one account's operations reach another's store", i.From)
			}
		}
		for _, i := range a.StreamImports {
			if j.jetStream(i.From) && natsgrant.SubjectsOverlap(i.Subject, jsAPI+">") {
				j.refuse(RuleOperatorImport, a.Name, i.Subject, "a JetStream API stream import from %s, another store account", i.From)
			}
		}
	}
}

// At the first hold, no crossing from CLIENTS into the account that holds the notification stream
// reaches a protected family outside the closed list and the legion lanes.
func closedCrossing(j *judge) {
	if j.l.Step != natslayout.StepFirstHold {
		return
	}
	notifications := j.holder(bus.Stream)
	allowed := slices.Concat(j.rows.closed, j.rows.lanes)
	for _, x := range j.arrivals {
		if x.Account != notifications || x.From != natslayout.ClientsAccount {
			continue
		}
		for _, f := range j.rows.families {
			if reaches(x.Subject, f) && !slices.Contains(allowed, f.Pattern) {
				j.refuse(RuleClosedCrossing, x.Account, x.Subject, "the crossing from %s reaches %s, which the closed list does not hold", x.From, f.Pattern)
			}
		}
	}
}

func legionLane(j *judge) {
	notifications := j.holder(bus.Stream)
	legion := contracts.LegionNoticeTopicPrefix + ">"
	for _, x := range j.arrivals {
		if x.Account != notifications || !natsgrant.SubjectsOverlap(x.Subject, legion) {
			continue
		}
		if !slices.Contains(j.rows.lanes, x.Subject) {
			j.refuse(RuleLegionLane, x.Account, x.Subject, "a crossing from %s under %s that is no legion lane of the closed list", x.From, legion)
		}
		for _, f := range j.rows.families {
			if f.Class == reviewed.ClassNeverJoins && subjectUnder(f.Pattern, legion) && reaches(x.Subject, f) {
				j.refuse(RuleLegionLane, x.Account, x.Subject, "the crossing from %s reaches %s", x.From, f.Pattern)
			}
		}
	}
}

// classification: a protected family crosses only from its writers' accounts, a family with no
// row never; a never-joining family only from an account whose every occupant is its named
// writer; a no-crossing family never. A named writer of a never-joining family sits only in that
// family's writer accounts, and an occupant reviewed places outside CLIENTS never sits there.
func classification(j *judge) {
	for _, x := range j.arrivals {
		for _, c := range j.captures(x.Account) {
			m, ok := natsgrant.SubjectsMeet(x.Subject, c.subject)
			if !ok {
				continue
			}
			if g, ok := governedPart(m); ok {
				if _, ok := covered(j.rows.families, g); !ok {
					j.refuse(RuleClassification, x.Account, g, "the crossing %s from %s reaches %s, which no family row covers, so it never joins", x.Subject, x.From, g)
				}
			}
		}
		for _, f := range j.capturedFamilies(x.Account) {
			if !reaches(x.Subject, f) {
				continue
			}
			switch {
			case f.Class == reviewed.ClassNoCrossing:
				j.refuse(RuleClassification, x.Account, f.Pattern, "the crossing %s from %s carries a family no crossing carries", x.Subject, x.From)
			case !slices.Contains(j.writerAccounts(f), x.From):
				j.refuse(RuleClassification, x.Account, f.Pattern, "the crossing %s comes from %s, where no writer of it sits", x.Subject, x.From)
			case f.Class == reviewed.ClassNeverJoins:
				for _, o := range j.placed(x.From) {
					if !namedWriter(o.Occupant, f) {
						j.refuse(RuleClassification, x.Account, f.Pattern, "the crossing %s comes from %s, which holds %s, no writer of it", x.Subject, x.From, occupantName(o.Occupant))
					}
				}
			}
		}
	}
	for _, o := range j.occupants() {
		if !o.hasGrant {
			continue
		}
		for _, f := range j.rows.families {
			if f.Class == reviewed.ClassNeverJoins && namedWriter(o.Occupant, f) && publishes(o.grant, f.Pattern) && !slices.Contains(j.writerAccounts(f), o.account) {
				j.refuse(RuleClassification, o.account, f.Pattern, "%s writes it from %s, outside its writers' accounts %v", occupantName(o.Occupant), o.account, j.writerAccounts(f))
			}
		}
	}
	for _, o := range j.occupants() {
		if o.account != natslayout.ClientsAccount {
			continue
		}
		for _, want := range []reviewed.Occupant{{Kind: o.Kind, User: o.User}, {Kind: o.Kind}} {
			i := slices.IndexFunc(j.rows.placements, func(p reviewed.Placement) bool { return p.Occupant == want })
			if i >= 0 {
				if account := j.rows.placements[i].Account; account != natslayout.ClientsAccount {
					j.refuse(RuleClassification, o.account, occupantName(o.Occupant), "reviewed places it in %s, apart from %s", account, natslayout.ClientsAccount)
				}
				break
			}
		}
	}
}

// No crossing carries a route-exclusion subject from an account that is not among its writers'
// or holds no named writer of it.
func routeExclusion(j *judge) {
	for _, x := range j.arrivals {
		for _, s := range j.rows.routeExclusions {
			if !natsgrant.SubjectsOverlap(x.Subject, s) {
				continue
			}
			f, ok := covered(j.rows.families, s)
			if ok && slices.Contains(j.writerAccounts(f), x.From) && slices.ContainsFunc(j.placed(x.From), func(o occupant) bool { return namedWriter(o.Occupant, f) }) {
				continue
			}
			j.refuse(RuleRouteExclusion, x.Account, s, "the crossing %s from %s, which holds no named writer of it", x.Subject, x.From)
		}
	}
}

// In every account, no stream import reaches a protected family that a stream of that account
// captures, and none covers a context record's key where the context records sit.
func protectedStreamImport(j *judge) {
	for _, x := range j.arrivals {
		if x.Stream == nil {
			continue
		}
		for _, f := range j.capturedFamilies(x.Account) {
			if reaches(x.Subject, f) {
				j.refuse(RuleProtectedStreamImport, x.Account, x.Subject, "the stream import from %s reaches %s, which a stream of %s captures", x.From, f.Pattern, x.Account)
			}
		}
		if x.Account == j.holder(contextStream) && natsgrant.SubjectsOverlap(x.Subject, contextKeys) {
			j.refuse(RuleProtectedStreamImport, x.Account, x.Subject, "the stream import from %s reaches a context record's key, which the bucket's source copies into the notification stream", x.From)
		}
	}
}

// A JetStream-disabled account that imports any JetStream API subject imports $JS.API.INFO too, so
// the server gives it no $JS.API.> route of its own: a reader account from its store account, every
// other account from the account that holds the notification stream. An import that overlaps the
// API, $JS.> or > among them, imports some of it.
func jsapiInfo(j *judge) {
	readers := j.readerAccounts()
	info := jsAPI + "INFO"
	for _, a := range j.l.Accounts {
		if a.JetStream != nil || !slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return natsgrant.SubjectsOverlap(i.Subject, jsAPI+">") }) {
			continue
		}
		want := j.holder(bus.Stream)
		if store, ok := readers[a.Name]; ok {
			want = store
		}
		covering := 0
		for _, i := range a.ServiceImports {
			if !subjectUnder(info, i.LocalSubject()) {
				continue
			}
			covering++
			if i.From != want {
				j.refuse(RuleJSAPIInfo, a.Name, info, "it takes %s from %s, not %s", info, i.From, want)
			}
		}
		if covering == 0 {
			j.refuse(RuleJSAPIInfo, a.Name, info, "it imports the JetStream API without %s", info)
		}
	}
}

// A reader account holds jsread and stepdown alone, and imports exactly its read patterns from its
// own store account, once each, under their own names; only the reader of the account that holds
// the notification stream also imports the step-down patterns.
func readerAccount(j *judge) {
	for _, o := range j.occupants() {
		if (o.Kind == natsgrant.KindJSRead || o.Kind == natsgrant.KindStepDown) && j.jetStream(o.account) {
			j.refuse(RuleReaderAccount, o.account, occupantName(o.Occupant), "a diagnostic reader sits in a store account")
		}
	}
	reads, stepDowns := natsgrant.JSRead().Publish, natsgrant.StepDown().Publish
	notificationsReader := natslayout.ReaderAccount(j.holder(bus.Stream))
	readers := j.readerAccounts()
	names := make([]string, 0, len(readers))
	for name := range readers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		store, a := readers[name], j.account(name)
		exporters := map[string]string{}
		for _, i := range a.ServiceImports {
			switch {
			case i.Alias != "":
				j.refuse(RuleReaderAccount, name, i.Subject, "a reader imports it under %s: no reader import carries a mapping", i.Alias)
			case slices.Contains(stepDowns, i.Subject) && name != notificationsReader:
				j.refuse(RuleReaderAccount, name, i.Subject, "a step-down pattern in a reader other than %s", notificationsReader)
			case !slices.Contains(reads, i.Subject) && !slices.Contains(stepDowns, i.Subject):
				j.refuse(RuleReaderAccount, name, i.Subject, "a pattern outside the reader's read and step-down patterns")
			}
			if i.From != store {
				j.refuse(RuleReaderAccount, name, i.Subject, "a reader takes it from %s, not its store account %s", i.From, store)
			}
			if from, ok := exporters[i.Subject]; ok && from != i.From {
				j.refuse(RuleReaderAccount, name, i.Subject, "a reader imports it from both %s and %s", from, i.From)
			}
			exporters[i.Subject] = i.From
		}
		for _, i := range a.StreamImports {
			j.refuse(RuleReaderAccount, name, i.Subject, "a reader takes no stream import")
		}
	}
}

func clickHouseAccount(j *judge) {
	for _, o := range j.occupants() {
		if o.Kind != natsgrant.KindClickHouse {
			continue
		}
		for _, other := range j.placed(o.account) {
			if other.Occupant != o.Occupant {
				j.refuse(RuleClickHouseAccount, o.account, occupantName(o.Occupant), "ClickHouse's reader shares its account with %s, whose replies it would read", occupantName(other.Occupant))
			}
		}
	}
}

// The stored-message delete of the mailbox stream crosses into the fan-out and role accounts alone,
// and the notification stream's literal delete into no account; an import into the fan-out or role
// account that covers the notification stream's delete is booking-import's.
func deleteImport(j *judge) {
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if a.Name == natslayout.FanoutAccount || a.Name == natslayout.RoleAccount {
				if i.Subject == notificationMsgDelete {
					j.refuse(RuleDeleteImport, a.Name, i.Subject, "no account takes %s", notificationMsgDelete)
				}
				continue
			}
			if j.firstHoldAPI(a.Name, i) {
				continue
			}
			for _, d := range []string{mailboxMsgDelete, notificationMsgDelete} {
				if natsgrant.SubjectsOverlap(i.Subject, d) {
					j.refuse(RuleDeleteImport, a.Name, i.Subject, "it imports %s, which %s may not take", d, a.Name)
				}
			}
		}
	}
}

// The role and fan-out accounts' imports, judged on the exported subject
// each service import reaches, whatever local subject it arrives under: the role account takes no
// import that meets a checkpoint key's direct get or covers the stream-level direct get, whose
// request body names the key, and neither the role nor the fan-out account takes one that covers
// the notification stream's stored-message delete.
func bookingImport(j *judge) {
	for _, a := range j.l.Accounts {
		if a.Name != natslayout.RoleAccount && a.Name != natslayout.FanoutAccount {
			continue
		}
		for _, i := range a.ServiceImports {
			if a.Name == natslayout.RoleAccount && (natsgrant.SubjectsOverlap(i.Subject, checkpointGet) || subjectUnder(streamLevelGet, i.Subject)) {
				j.refuse(RuleBookingImport, a.Name, i.Subject, "it reaches the direct get of a checkpoint key of %s", topology.FanoutStateBucket)
			}
			if subjectUnder(notificationMsgDelete, i.Subject) {
				j.refuse(RuleBookingImport, a.Name, i.Subject, "it reaches %s", notificationMsgDelete)
			}
		}
	}
}

// controlDirectGet: no identity that reads the control store reaches its direct get, which a store
// with no allow_direct leaves to no responder, so a probe cannot judge it: no publish allow of a
// Dispatch occupant, or of a static user of Dispatch's kind, less the denies that cover it, and,
// from the containment cut, no service import into an account that holds a Dispatch, fan-out or
// catch-up storage occupant, on the exported subject it reaches.
func controlDirectGet(j *judge) {
	reachesGet := func(grant natsgrant.Permissions) bool {
		return slices.ContainsFunc(controlGets, func(get string) bool { return publishes(grant, get) })
	}
	for _, o := range j.occupants() {
		if !o.hasGrant || !j.dispatch(o.Occupant) {
			continue
		}
		for _, allow := range o.grant.Publish {
			if reachesGet(natsgrant.Permissions{Publish: []string{allow}, PublishDeny: o.grant.PublishDeny}) {
				j.refuse(RuleControlDirectGet, o.account, allow, "%s publishes a direct get of %s", occupantName(o.Occupant), topology.ControlStream)
			}
		}
	}
	if j.l.Step == natslayout.StepFirstHold {
		return
	}
	readers := func(o occupant) bool {
		return j.dispatch(o.Occupant) || o.Kind == natsgrant.KindFanout || o.Kind == natsgrant.KindCatchupStore
	}
	for _, a := range j.l.Accounts {
		if !slices.ContainsFunc(j.placed(a.Name), readers) {
			continue
		}
		for _, i := range a.ServiceImports {
			if slices.ContainsFunc(controlGets, func(get string) bool { return natsgrant.SubjectsOverlap(i.Subject, get) }) {
				j.refuse(RuleControlDirectGet, a.Name, i.Subject, "the import from %s reaches a direct get of %s", i.From, topology.ControlStream)
			}
		}
	}
}

// dispatch reports whether o is Dispatch's: of its kind, or a static user whose kind the render
// names as Dispatch's.
func (j *judge) dispatch(o natslayout.Occupant) bool {
	return o.Kind == natsgrant.KindDispatch || (o.Kind == natslayout.KindStatic && j.in.StaticKinds[o.User] == natsgrant.KindDispatch)
}

// A wake crossing into the account that holds the notification stream is one of the wake lanes'
// same-name service imports from its writers' accounts; the shared wake crosses only from CLIENTS
// or ROLE (holding role-storage alone), as its same-name lane.
func wakeCrossing(j *judge) {
	notifications := j.holder(bus.Stream)
	wakes := []string{contracts.LegionWakeSubject("*"), bus.PrivateLegionWakeSubjects()}
	for _, x := range j.arrivals {
		if x.Account != notifications {
			continue
		}
		sameName := x.Service != nil && x.Service.Alias == ""
		for _, wake := range wakes {
			if !natsgrant.SubjectsOverlap(x.Subject, wake) {
				continue
			}
			f, _ := j.family(wake)
			if !sameName || x.Subject != wake || !slices.Contains(j.writerAccounts(f), x.From) {
				j.refuse(RuleWakeCrossing, x.Account, x.Subject, "a wake crossing from %s that is no same-name service import of %s from its writers' accounts", x.From, wake)
			}
		}
		allowedSharedWake := sameName && x.Subject == bus.LegionWakeTopic &&
			(x.From == natslayout.ClientsAccount || (x.From == natslayout.RoleAccount && j.holdsOnly(natslayout.RoleAccount, natsgrant.KindRoleStorage)))
		if natsgrant.SubjectsOverlap(x.Subject, bus.LegionWakeTopic) && !allowedSharedWake {
			j.refuse(RuleWakeCrossing, x.Account, x.Subject, "the crossing from %s reaches the shared wake %s", x.From, bus.LegionWakeTopic)
		}
	}
}

// holdsOnly reports whether account holds an occupant and none of another kind.
func (j *judge) holdsOnly(account, kind string) bool {
	occupants := j.placed(account)
	return len(occupants) > 0 && !slices.ContainsFunc(occupants, func(o occupant) bool { return o.Kind != kind })
}

// ownerWakeCrossing: the owner wakes cross only as their same-name service import from the account
// that holds the notification stream into ROLE and FANOUT, each holding its writer alone. An answer
// a responder aims passes its publish deny and carries any header it chooses, so neither a grant
// nor the owner's reader refuses a forged wake from an account that imports the lane. Imports
// chain across accounts, so every import is judged, whichever account exports it, on the subject
// it reaches and on its local one.
func ownerWakeCrossing(j *judge) {
	notifications := j.holder(bus.Stream)
	lane, crossing := native.OwnerWakePrefix+">", native.OwnerWakePrefix+"*"
	writers := map[string]string{natslayout.RoleAccount: natsgrant.KindRoleStorage, natslayout.FanoutAccount: natsgrant.KindFanout}
	for _, x := range j.arrivals {
		exported, local := x.Subject, x.Subject
		if x.Service != nil {
			local = x.Service.LocalSubject()
		} else {
			exported = x.Stream.Subject
		}
		if !natsgrant.SubjectsOverlap(exported, lane) && !natsgrant.SubjectsOverlap(local, lane) {
			continue
		}
		if x.Service != nil && x.Service.Alias == "" && x.Subject == crossing && x.Account == notifications && j.holdsOnly(x.From, writers[x.From]) {
			continue
		}
		j.refuse(RuleWakeCrossing, x.Account, x.Subject, "a crossing with %s reaches the owner wakes %s other than as their same-name service import into an account that holds their writer alone", x.From, lane)
	}
}

func roleExecuteGrant(j *judge) {
	executeSubject := native.RoleExecuteSubject
	executeQueued := native.RoleExecuteSubject + " " + native.RoleExecuteQueue
	executeReply := natsgrant.RoleStorageInbox + ".>"

	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if natsgrant.SubjectsOverlap(i.Subject, executeSubject) || natsgrant.SubjectsOverlap(i.LocalSubject(), executeSubject) {
				j.refuse(RuleRoleExecuteGrant, a.Name, i.Subject, "the service import from %s overlaps %s; execute crosses only as a core stream import", i.From, executeSubject)
			}
			if natsgrant.SubjectsOverlap(i.Subject, executeReply) || natsgrant.SubjectsOverlap(i.LocalSubject(), executeReply) {
				j.refuse(RuleRoleExecuteGrant, a.Name, i.Subject, "the service import from %s overlaps %s; execute replies cross only as a core stream import", i.From, executeReply)
			}
		}
	}

	for _, x := range j.arrivals {
		if x.Stream == nil {
			continue
		}
		if natsgrant.SubjectsOverlap(x.Stream.Subject, executeSubject) || natsgrant.SubjectsOverlap(x.Subject, executeSubject) {
			exact := x.Account == natslayout.ClientsAccount && x.From == natslayout.RoleAccount &&
				x.Stream.Subject == executeSubject && x.Subject == executeSubject && x.Stream.Local == natslayout.SameName()
			if !exact {
				j.refuse(RuleRoleExecuteGrant, x.Account, x.Subject, "the stream import %s from %s reaches %s outside the exact same-name %s -> %s crossing", x.Stream.Subject, x.From, executeSubject, natslayout.RoleAccount, natslayout.ClientsAccount)
			}
		}
		if natsgrant.SubjectsOverlap(x.Stream.Subject, executeReply) || natsgrant.SubjectsOverlap(x.Subject, executeReply) {
			exactReply := x.Account == natslayout.RoleAccount && x.From == natslayout.ClientsAccount &&
				x.Stream.Subject == executeReply && x.Subject == executeReply && x.Stream.Local == natslayout.SameName()
			firstHoldPush := j.l.Step == natslayout.StepFirstHold && x.Account == natslayout.ClientsAccount && x.From == j.holder(bus.Stream) &&
				x.Stream.Subject == natsgrant.ReplyRoot+".>" && x.Stream.Local == natslayout.SameName()
			if !exactReply && !firstHoldPush {
				j.refuse(RuleRoleExecuteGrant, x.Account, x.Subject, "the stream import %s from %s reaches %s outside the exact same-name %s -> %s crossing", x.Stream.Subject, x.From, executeReply, natslayout.ClientsAccount, natslayout.RoleAccount)
			}
		}
	}

	for _, o := range j.placed(natslayout.ClientsAccount) {
		if !o.hasGrant {
			continue
		}
		canonical := isCanonicalListenerExecutor(o)
		pubAllows := o.grant.Publish
		if len(pubAllows) == 0 {
			pubAllows = []string{">"}
		}
		for _, allow := range pubAllows {
			if meet, ok := natsgrant.SubjectsMeet(allow, executeSubject); ok &&
				!slices.ContainsFunc(o.grant.PublishDeny, func(deny string) bool { return subjectUnder(meet, deny) }) {
				j.refuse(RuleRoleExecuteGrant, o.account, allow, "%s publishes a subject overlapping %s", occupantName(o.Occupant), executeSubject)
			}
			if meet, ok := natsgrant.SubjectsMeet(allow, executeReply); ok &&
				!slices.ContainsFunc(o.grant.PublishDeny, func(deny string) bool { return subjectUnder(meet, deny) }) {
				if !(canonical && allow == executeReply) {
					j.refuse(RuleRoleExecuteGrant, o.account, allow, "%s publishes a subject overlapping %s", occupantName(o.Occupant), executeReply)
				}
			}
		}
		subAllows := o.grant.Subscribe
		if len(subAllows) == 0 {
			subAllows = []string{">"}
		}
		for _, allow := range subAllows {
			allowSubj, allowQueue := splitSubscribeEntry(allow)
			if allowSubj == "" {
				continue
			}
			if meet, ok := natsgrant.SubjectsMeet(allowSubj, executeSubject); ok &&
				!denyCoversSubscribe(o.grant.SubscribeDeny, meet, allowQueue) {
				if !(canonical && allow == executeQueued) {
					j.refuse(RuleRoleExecuteGrant, o.account, allow, "%s subscribes a subject overlapping %s", occupantName(o.Occupant), executeSubject)
				}
			}
			if meet, ok := natsgrant.SubjectsMeet(allowSubj, executeReply); ok &&
				!denyCoversSubscribe(o.grant.SubscribeDeny, meet, allowQueue) {
				j.refuse(RuleRoleExecuteGrant, o.account, allow, "%s subscribes a subject overlapping %s", occupantName(o.Occupant), executeReply)
			}
		}
	}
}

func isCanonicalListenerExecutor(o occupant) bool {
	if o.Kind != natsgrant.KindListener {
		return false
	}
	executeQueued := native.RoleExecuteSubject + " " + native.RoleExecuteQueue
	executeReply := natsgrant.RoleStorageInbox + ".>"
	leaseInfo := jsAPI + "STREAM.INFO." + kvStream + topology.RoleLeaseBucket
	leaseGet := jsAPI + "STREAM.MSG.GET." + kvStream + topology.RoleLeaseBucket
	if !slices.Contains(o.grant.Subscribe, executeQueued) ||
		!slices.Contains(o.grant.Publish, executeReply) ||
		!slices.Contains(o.grant.Publish, leaseInfo) ||
		!slices.Contains(o.grant.Publish, leaseGet) {
		return false
	}
	for _, entry := range o.grant.Publish {
		verb, caller, ok := native.ParseRoleServiceSubject(entry)
		if !ok || verb != native.RoleCompleteVerb || caller.Kind != native.RoleCallerListener {
			continue
		}
		wantCtx, err := native.ListenerContextID(caller.Identity, native.CanonicalScope{Scope: "all"})
		if err != nil || caller.ContextID != wantCtx {
			continue
		}
		wantReply, err := native.RoleServiceReplyPrefix(native.RoleCallerListener, caller.Identity, caller.ContextID)
		if err == nil && slices.Contains(o.grant.Subscribe, wantReply+".>") {
			return true
		}
	}
	return false
}

func ownListenerSend(o occupant) (send, reply string) {
	if !slices.Contains([]string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatch}, o.Kind) {
		return "", ""
	}
	durable := jsAPI + "CONSUMER.INFO." + bus.Stream + "." + consumernames.ListenerDurablePrefix
	for _, allow := range o.grant.Publish {
		id, ok := strings.CutPrefix(allow, durable)
		if !ok {
			continue
		}
		contextID, err := native.ListenerContextID(id, native.CanonicalScope{Scope: native.RoleScopeAll})
		if err != nil {
			continue
		}
		subject, sendErr := native.RoleSendSubject(native.RoleCallerListener, id, contextID)
		prefix, replyErr := native.RoleServiceReplyPrefix(native.RoleCallerListener, id, contextID)
		if sendErr == nil && replyErr == nil {
			return subject, prefix + ".>"
		}
	}
	return "", ""
}

func roleSendGrant(j *judge) {
	sends := native.RoleServicePrefix + native.RoleSendVerb + "." + native.RoleCallerListener + ".>"
	replies := natsgrant.ReplyRoot + "." + native.RoleCallerListener + ".>"
	leases := kvStream + topology.RoleLeaseBucket
	leaseReads := []string{jsAPI + "STREAM.INFO." + leases, jsAPI + "STREAM.MSG.GET." + leases, jsAPI + "DIRECT.GET." + leases, jsAPI + "DIRECT.GET." + leases + ".>"}
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if !o.hasGrant || o.Kind == natslayout.KindStatic {
			continue
		}
		publishes := func(allow, subject string) bool {
			meet, ok := natsgrant.SubjectsMeet(allow, subject)
			return ok && !slices.ContainsFunc(o.grant.PublishDeny, func(deny string) bool { return subjectUnder(meet, deny) })
		}
		ownSend, ownReply := ownListenerSend(o)
		for _, allow := range o.grant.Publish {
			if allow != ownSend && publishes(allow, sends) {
				j.refuse(RuleRoleSendGrant, o.account, allow, "%s publishes a listener's role send that is not its own", occupantName(o.Occupant))
			}
		}
		for _, allow := range o.grant.Subscribe {
			subject, queue := splitSubscribeEntry(allow)
			if meet, ok := natsgrant.SubjectsMeet(subject, replies); ok && allow != ownReply && !denyCoversSubscribe(o.grant.SubscribeDeny, meet, queue) {
				j.refuse(RuleRoleSendGrant, o.account, allow, "%s reads a listener's role replies that are not its own", occupantName(o.Occupant))
			}
		}
		if ownSend == "" || !slices.Contains(o.grant.Publish, ownSend) || isCanonicalListenerExecutor(o) {
			continue
		}
		for _, allow := range o.grant.Publish {
			if slices.ContainsFunc(leaseReads, func(read string) bool { return publishes(allow, read) }) {
				j.refuse(RuleRoleSendGrant, o.account, allow, "%s holds a role send beside a read of the role leases, which only the executor holds", occupantName(o.Occupant))
			}
		}
	}
}

func splitSubscribeEntry(entry string) (subject, queue string) {
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return "", ""
	}
	if len(fields) == 1 {
		return fields[0], ""
	}
	return fields[0], fields[1]
}

func denyCoversSubscribe(denies []string, meet, allowQueue string) bool {
	for _, entry := range denies {
		denySubj, denyQueue := splitSubscribeEntry(entry)
		if denySubj == "" {
			continue
		}
		if denyQueue != "" && (allowQueue == "" || !subjectUnder(allowQueue, denyQueue)) {
			continue
		}
		if subjectUnder(meet, denySubj) {
			return true
		}
	}
	return false
}

func familyCoverage(j *judge) {
	for _, a := range j.l.Accounts {
		for _, c := range j.captures(a.Name) {
			if len(uncovered(j.rows.families, []string{c.subject})) > 0 {
				j.refuse(RuleFamilyCoverage, a.Name, c.subject, "%s captures it, and the family table does not cover it", c.stream)
			}
		}
	}
}

// The residual of a governed wildcard capture, what no row of it covers, has no writer in the
// account that holds the capturing stream: no placed identity's publish, no arrival after its
// mapping, and no answer an identity there aims, beyond the reviewed residual exceptions.
func captureResidual(j *judge) {
	for _, a := range j.l.Accounts {
		for _, c := range j.captures(a.Name) {
			part, ok := governedPart(c.subject)
			if !ok {
				continue
			}
			if _, whole := covered(j.rows.families, part); whole {
				continue
			}
			for _, o := range j.placed(a.Name) {
				if !o.hasGrant {
					continue
				}
				for _, allow := range o.grant.Publish {
					if meet, ok := natsgrant.SubjectsMeet(allow, part); ok && !slices.ContainsFunc(o.grant.PublishDeny, func(d string) bool { return subjectUnder(meet, d) }) {
						j.residual(a.Name, part, meet, &o, "")
					}
				}
				if slices.ContainsFunc(o.grant.Publish, func(allow string) bool {
					return natsgrant.SubjectsOverlap(allow, jsAPI+">") || natsgrant.SubjectsOverlap(allow, jsAck+">")
				}) {
					j.residual(a.Name, part, part, &o, reviewed.RouteReply)
				}
			}
			for _, x := range j.arrivals {
				if x.Account == a.Name {
					if meet, ok := natsgrant.SubjectsMeet(x.Subject, part); ok {
						j.residual(a.Name, part, meet, nil, "")
					}
				}
			}
		}
	}
}

// residual refuses route, a part of capture a writer reaches, where no row covers it and no
// reviewed exception holds for o on that route.
func (j *judge) residual(account, capture, route string, o *occupant, kind string) {
	if _, ok := covered(j.rows.families, route); ok {
		return
	}
	if o != nil && j.excepted(o.Occupant, kind) {
		return
	}
	writer := "a crossing"
	if o != nil {
		writer = occupantName(o.Occupant)
	}
	j.refuse(RuleCaptureResidual, account, route, "%s writes it under %s, where no family row covers it", writer, capture)
}

// cutOrder orders the step and the cuts a residual exception ends at.
var cutOrder = map[string]int{
	string(natslayout.StepFirstHold):   1,
	reviewed.StreamConfigurationCut:    2,
	string(natslayout.StepContainment): 3,
}

// excepted reports whether a reviewed residual exception holds for o on route at the step: its
// identity (a route's own identity for the pre-cut exposures), its phase, its route, and a cut it
// ends at that the step has not reached.
func (j *judge) excepted(o natslayout.Occupant, route string) bool {
	routeIdentity := map[string]string{
		reviewed.IdentityJSAPIRequester:  reviewed.RouteReply,
		reviewed.IdentityStreamCreator:   reviewed.RouteRepublish,
		reviewed.IdentityConsumerCreator: reviewed.RouteDeliver,
	}
	for _, e := range j.rows.residual {
		identity := slices.Contains(identities(o), e.Identity)
		if r, ok := routeIdentity[e.Identity]; ok {
			identity = r == route
		}
		phase := e.Phase == "" || (e.Phase == string(natsgrant.OperatorPhaseHeld) && heldOperator(o))
		ended := e.EndsAt != "" && cutOrder[string(j.l.Step)] >= cutOrder[e.EndsAt]
		if identity && phase && (e.Route == reviewed.RouteAny || e.Route == route) && !ended {
			return true
		}
	}
	return false
}

// createsOn reports whether subject reaches a consumer create on stream.
func createsOn(subject, stream string) bool {
	return slices.ContainsFunc([]string{
		jsAPI + "CONSUMER.CREATE." + stream,
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DURABLE.CREATE." + stream + ".>",
	}, func(create string) bool { return natsgrant.SubjectsOverlap(subject, create) })
}

// containmentAccount: a store account holds several streams only if every consumer
// creator in it writes every subject the other streams capture, since a push consumer's delivery
// can aim at any subject of its stream's account.
func containmentAccount(j *judge) {
	if j.l.Step != natslayout.StepContainment {
		return
	}
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, s := range a.JetStream.Streams {
			for _, c := range j.creators(a.Name, s) {
				j.otherCaptures(a, s, c)
			}
		}
	}
}

// creator is a consumer creator on a stream, named as a refusal names it, with what it writes in
// the stream's account.
type creator struct {
	name   string
	writes func(subject string) bool
}

// creators are the consumer creators on stream s of account: each other account that imports a
// consumer create of s from there, which writes what it imports from there, and each occupant
// placed there whose grant holds one.
func (j *judge) creators(account, s string) []creator {
	var out []creator
	for _, b := range j.l.Accounts {
		if b.Name == account || !slices.ContainsFunc(b.ServiceImports, func(i natslayout.ServiceImport) bool { return i.From == account && createsOn(i.Subject, s) }) {
			continue
		}
		out = append(out, creator{b.Name, func(p string) bool {
			return slices.ContainsFunc(b.ServiceImports, func(i natslayout.ServiceImport) bool { return i.From == account && subjectUnder(p, i.Subject) })
		}})
	}
	for _, o := range j.placed(account) {
		if o.hasGrant && slices.ContainsFunc(o.grant.Publish, func(allow string) bool { return createsOn(allow, s) }) {
			out = append(out, creator{occupantName(o.Occupant), func(p string) bool {
				return slices.ContainsFunc(o.grant.Publish, func(allow string) bool { return subjectUnder(p, allow) })
			}})
		}
	}
	return out
}

// otherCaptures refuses each subject a stream of a other than s captures that c, a consumer
// creator on s, does not write.
func (j *judge) otherCaptures(a natslayout.Account, s string, c creator) {
	for _, t := range a.JetStream.Streams {
		if t == s {
			continue
		}
		for _, p := range j.in.Captures[t] {
			if !c.writes(p) {
				j.refuseReach(RuleContainmentAccount, a.Name, p, c.name, s, p, "%s creates consumers on %s and does not write %s, which %s captures beside it", c.name, s, p, t)
			}
		}
	}
}

// reachFrom refuses subject, a stream import of account from from, once for each consumer creator
// on each stream from holds, whose deliveries there cross by it onto reached, or once naming no
// creator where from holds none, since its clients' publishes cross too.
func (j *judge) reachFrom(rule Rule, account, subject, from, reached, format string, args ...any) {
	named := false
	if f := j.account(from); f != nil && f.JetStream != nil {
		for _, s := range f.JetStream.Streams {
			for _, c := range j.creators(from, s) {
				j.refuseReach(rule, account, subject, c.name, s, reached, format, args...)
				named = true
			}
		}
	}
	if !named {
		j.refuse(rule, account, subject, format, args...)
	}
}

// apiStream is the stream token of a JetStream API subject whose verb is literal, "" for none.
func apiStream(subject string) string {
	tokens := strings.Split(subject, ".")
	if p := streamTokens(tokens); len(p) == 1 && p[0] < len(tokens) {
		return tokens[p[0]]
	}
	return ""
}

// fiveTokenCreate: no grant holds the create subject that names no consumer, nor the
// durable create.
func fiveTokenCreate(j *judge) {
	if j.l.Step != natslayout.StepContainment {
		return
	}
	for _, o := range j.occupants() {
		for _, allow := range o.grant.Publish {
			if natsgrant.SubjectsOverlap(allow, jsAPI+"CONSUMER.CREATE.*") || natsgrant.SubjectsOverlap(allow, jsAPI+"CONSUMER.DURABLE.CREATE.>") {
				j.refuseReach(RuleFiveTokenCreate, o.account, allow, occupantName(o.Occupant), apiStream(allow), "", "%s: a create that names no consumer in its subject", occupantName(o.Occupant))
			}
		}
	}
}

// deliveryPrefix: an account's stream imports from different accounts are disjoint,
// since the server shadows a delivery prefix in every account that exports a matching import.
func deliveryPrefix(j *judge) {
	for a := range j.l.Accounts {
		var streams []arrival
		for _, x := range j.arrivals {
			if x.Stream != nil && x.Account == j.l.Accounts[a].Name {
				streams = append(streams, x)
			}
		}
		for k, x := range streams {
			for _, y := range streams[:k] {
				if x.From != y.From && natsgrant.SubjectsOverlap(x.Subject, y.Subject) {
					j.reachFrom(RuleDeliveryPrefix, x.Account, x.Subject, x.From, y.Subject, "it comes from %s and overlaps %s from %s", x.From, y.Subject, y.From)
				}
			}
		}
	}
}

// jetStreamAccountImport: no subject imported into a store account overlaps a capture
// there, and a store account imports only the JetStream API and the declared context-source
// services as services: an import that lies under the API, since one that only overlaps it, $JS.>
// or >, carries other subjects too.
func jetStreamAccountImport(j *judge) {
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, i := range a.ServiceImports {
			if !subjectUnder(i.Subject, jsAPI+">") && !j.contextService(a.Name, i) {
				j.refuse(RuleJetStreamAccountImport, a.Name, i.Subject, "a store account imports from %s a service that is neither the JetStream API nor the declared context-source crossing", i.From)
			}
		}
		for _, x := range j.arrivals {
			if x.Stream == nil || x.Account != a.Name {
				continue
			}
			for _, c := range j.captures(a.Name) {
				if natsgrant.SubjectsOverlap(x.Subject, c.subject) {
					j.reachFrom(RuleJetStreamAccountImport, a.Name, x.Subject, x.From, c.subject, "it is imported from %s and overlaps %s, which %s captures", x.From, c.subject, c.stream)
				}
			}
		}
	}
}

// streamConfigCut: no writer set the planned cuts leave holds a create or update of
// the notification stream or of a bucket, nor the CI events stream's create or its durables'
// creates.
func streamConfigCut(j *judge) {
	if j.l.Step != natslayout.StepContainment {
		return
	}
	streams := []string{bus.Stream}
	for _, a := range j.l.Accounts {
		if a.JetStream != nil {
			for _, s := range a.JetStream.Streams {
				if strings.HasPrefix(s, kvStream) {
					streams = append(streams, s)
				}
			}
		}
	}
	var forbidden []string
	for _, s := range streams {
		forbidden = append(forbidden, jsAPI+"STREAM.CREATE."+s, jsAPI+"STREAM.UPDATE."+s)
	}
	forbidden = append(forbidden,
		jsAPI+"STREAM.CREATE."+topology.CIEventsStream,
		jsAPI+"CONSUMER.CREATE."+topology.CIEventsStream+".>",
		jsAPI+"CONSUMER.DURABLE.CREATE."+topology.CIEventsStream+".>",
	)
	for _, o := range j.occupants() {
		if _, cut := j.in.CutWriters[o.Occupant]; !cut {
			continue
		}
		for _, allow := range o.grant.Publish {
			for _, f := range forbidden {
				if natsgrant.SubjectsOverlap(allow, f) {
					j.refuseReach(RuleStreamConfigCut, o.account, allow, occupantName(o.Occupant), apiStream(f), "", "%s: the stream-configuration cut takes it from every writer set", occupantName(o.Occupant))
				}
			}
		}
	}
}

// freeNameDeny: every grant that can create a consumer in the notification stream
// under one of the context source's names denies both its create subjects.
func freeNameDeny(j *judge) {
	if j.l.Step != natslayout.StepContainment {
		return
	}
	create := jsAPI + "CONSUMER.CREATE." + bus.Stream + "."
	for _, name := range j.in.ConsumerNames {
		for _, target := range []string{create + name, create + name + ".>"} {
			for _, o := range j.occupants() {
				if o.hasGrant && publishes(o.grant, target) {
					j.refuseReach(RuleFreeNameDeny, o.account, target, occupantName(o.Occupant), bus.Stream, "", "%s can create the context source's consumer %s", occupantName(o.Occupant), name)
				}
			}
		}
	}
}

// contextSourceCrossing: each row of the context-source crossing is exported to the account that
// holds the notification stream alone.
func contextSourceCrossing(j *judge) {
	var rows []string
	for _, s := range j.l.ContextSourceServices {
		rows = append(rows, s.Subject)
	}
	for _, s := range j.l.ContextSourceStreams {
		rows = append(rows, s.Subject)
	}
	notifications := j.holder(bus.Stream)
	j.exports(func(account, subject string, to []string) {
		if !slices.Contains(rows, subject) {
			return
		}
		for _, name := range to {
			if name != notifications {
				j.refuse(RuleContextSourceCrossing, account, subject, "a row of the context-source crossing is exported to %s, not %s", name, notifications)
			}
		}
	})
}

func (j *judge) exports(each func(account, subject string, to []string)) {
	for _, a := range j.l.Accounts {
		for _, e := range a.ServiceExports {
			each(a.Name, e.Subject, e.To)
		}
		for _, e := range a.StreamExports {
			each(a.Name, e.Subject, e.To)
		}
	}
}

// doubleDelivery: no subject an account's clients or server can publish reaches two of its
// service imports, the server's own $JS.API.> import of a store account counted, less the direct
// gets and pull next requests it drops, unless the two are a listed pair.
func doubleDelivery(j *judge) {
	for _, a := range j.l.Accounts {
		for k, x := range a.ServiceImports {
			for _, y := range a.ServiceImports[:k] {
				if natsgrant.SubjectsOverlap(x.LocalSubject(), y.LocalSubject()) && !j.listed(a.Name, x.LocalSubject(), y.LocalSubject()) {
					j.refuse(RuleDoubleDelivery, a.Name, x.LocalSubject(), "a subject reaches both it and %s", y.LocalSubject())
				}
			}
			if a.JetStream == nil {
				continue
			}
			if m, ok := natsgrant.SubjectsMeet(x.LocalSubject(), jsAPI+">"); ok && !subjectUnder(m, jsAPI+"DIRECT.GET.>") && !subjectUnder(m, jsAPI+"CONSUMER.MSG.NEXT.>") {
				j.refuse(RuleDoubleDelivery, a.Name, x.LocalSubject(), "the server's own $JS.API.> import of a store account also takes %s", m)
			}
		}
	}
}

func (j *judge) listed(account, x, y string) bool {
	return slices.ContainsFunc(j.l.Disjoint, func(d natslayout.DisjointPair) bool {
		return d.Account == account && ((d.First == x && d.Second == y) || (d.First == y && d.Second == x))
	})
}

// disjointPair: the one listing is the context source's flow-control pair in the account
// that holds the notification stream; its forms share no subject, each lies under exactly one of
// its imports, its deny covers every subject both imports match, and no client grant of the
// account allows such a subject.
func disjointPair(j *judge) {
	notifications, context := j.holder(bus.Stream), j.holder(contextStream)
	pairImport := func(local string) bool {
		a := j.account(notifications)
		return a != nil && slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool {
			return i.From == context && i.LocalSubject() == local && natsgrant.OverlapsFlowControlForm(local)
		})
	}
	for _, d := range j.l.Disjoint {
		if d.Account != notifications || d.First == d.Second || !pairImport(d.First) || !pairImport(d.Second) {
			j.refuse(RuleDisjointPair, d.Account, d.Second, "a listing other than the context source's flow-control pair in %s", notifications)
		}
		if natsgrant.SubjectsOverlap(d.FirstForm, d.SecondForm) {
			j.refuse(RuleDisjointPair, d.Account, d.Second, "its forms %s and %s share a subject", d.FirstForm, d.SecondForm)
		}
		for _, form := range []string{d.FirstForm, d.SecondForm} {
			if n := btoi(subjectUnder(form, d.First)) + btoi(subjectUnder(form, d.Second)); n != 1 {
				j.refuse(RuleDisjointPair, d.Account, form, "the form lies under %d of the imports %s and %s, not exactly one", n, d.First, d.Second)
			}
		}
		meet, ok := natsgrant.SubjectsMeet(d.First, d.Second)
		if !ok {
			continue
		}
		if !slices.ContainsFunc(d.ClientDeny, func(deny string) bool { return subjectUnder(meet, deny) }) {
			j.refuse(RuleDisjointPair, d.Account, d.Second, "its deny %v does not cover %s, which both imports match", d.ClientDeny, meet)
		}
		for _, o := range j.placed(d.Account) {
			if o.hasGrant && publishes(o.grant, meet) {
				j.refuse(RuleDisjointPair, d.Account, d.Second, "%s's grant allows a subject of %s, which both imports match", occupantName(o.Occupant), meet)
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// jsapiAlias: a JetStream API request a store account imports from another account, any import
// that overlaps the API but one that lies under the direct gets or the pull next requests, crosses
// under an alias: a literal under $JS.<alias>.API. whose alias token is one subject token and no
// JetStream token, onto one literal subject, covered by no other import of the account and no
// protected family, and naming no stream or consumer of the account.
func jsapiAlias(j *judge) {
	// No domain is reserved: the hub's chart refuses every JetStream domain (infra/core/chart_domain.go).
	reserved := []string{"ACK", "FC", "SNAPSHOT", "EVENT"}
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for k, i := range a.ServiceImports {
			if i.From == a.Name || !natsgrant.SubjectsOverlap(i.Subject, jsAPI+">") ||
				subjectUnder(i.Subject, jsAPI+"DIRECT.GET.>") || subjectUnder(i.Subject, jsAPI+"CONSUMER.MSG.NEXT.>") {
				continue
			}
			alias := i.Alias
			tokens := strings.Split(alias, ".")
			switch {
			case alias == "":
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "a JetStream API request crosses into a store account under its own name, which the account's own JetStream also answers")
			case natsgrant.SubjectsOverlap(alias, jsAPI+">"):
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s overlaps %s", alias, jsAPI+">")
			case len(tokens) < 4 || tokens[0] != "$JS" || tokens[2] != "API":
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s lies under no $JS.<alias>.API. prefix", alias)
			case !server.IsValidPublishSubject(tokens[1]):
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias token %q is no subject token", tokens[1])
			case slices.Contains(reserved, tokens[1]):
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias token %s is a JetStream token", tokens[1])
			}
			if !literal(i.Subject) {
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "it maps onto more than one subject")
			}
			if alias == "" {
				continue
			}
			if !literal(alias) {
				j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s is no literal subject", alias)
			}
			for m, other := range a.ServiceImports {
				if m != k && subjectUnder(alias, other.LocalSubject()) {
					j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s lies under the import %s", alias, other.LocalSubject())
				}
			}
			for _, x := range j.arrivals {
				if x.Stream != nil && x.Account == a.Name && subjectUnder(alias, x.Subject) {
					j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s lies under the stream import %s", alias, x.Subject)
				}
			}
			for _, f := range j.rows.families {
				if subjectUnder(alias, f.Pattern) {
					j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias %s lies in the protected family %s", alias, f.Pattern)
				}
			}
			for _, name := range aliasNames(tokens) {
				if slices.Contains(a.JetStream.Streams, name) {
					j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias names %s, a stream the account holds", name)
				}
				if slices.Contains(j.in.AccountConsumers[a.Name], name) {
					j.refuse(RuleJSAPIAlias, a.Name, i.Subject, "its alias names %s, a consumer the account holds", name)
				}
			}
		}
	}
}

// aliasNames are the tokens an alias carries after its API token, among them any stream or
// consumer name it holds.
func aliasNames(tokens []string) []string {
	if k := slices.Index(tokens, "API"); k >= 0 {
		return tokens[k+1:]
	}
	return nil
}

// flowControlExport: at the containment step, no export of a subject overlapping either
// flow-control form of the context records reaches an account but the one that holds the
// notification stream, whose sourcing consumer alone answers that flow control.
func flowControlExport(j *judge) {
	if j.l.Step != natslayout.StepContainment {
		return
	}
	notifications := j.holder(bus.Stream)
	j.exports(func(account, subject string, to []string) {
		if !natsgrant.OverlapsFlowControlForm(subject) {
			return
		}
		for _, name := range to {
			if name != notifications {
				j.refuse(RuleFlowControlExport, account, subject, "it overlaps a flow-control form of the context records and is exported to %s, not %s", name, notifications)
			}
		}
	})
}

// catchupSessionImport: at the first hold, only CLIENTS imports catch-up's session subjects, and
// only from the Serving account, which holds catch-up's answering identity.
func catchupSessionImport(j *judge) {
	if j.l.Step != natslayout.StepFirstHold {
		return
	}
	for _, a := range j.l.Accounts {
		if a.Name == natslayout.ClientsAccount {
			for _, i := range a.ServiceImports {
				if i.From != natslayout.ServingAccount && natsgrant.SubjectsOverlap(i.LocalSubject(), bus.CatchupSessionSubjects) {
					j.refuse(RuleCatchupSessionImport, a.Name, i.Subject, "%s takes %s from %s, not %s", a.Name, bus.CatchupSessionSubjects, i.From, natslayout.ServingAccount)
				}
			}
			continue
		}
		for _, i := range a.ServiceImports {
			if natsgrant.SubjectsOverlap(i.LocalSubject(), bus.CatchupSessionSubjects) {
				j.refuse(RuleCatchupSessionImport, a.Name, i.Subject, "only %s imports %s", natslayout.ClientsAccount, bus.CatchupSessionSubjects)
			}
		}
		for _, x := range j.arrivals {
			if x.Stream != nil && x.Account == a.Name && natsgrant.SubjectsOverlap(x.Subject, bus.CatchupSessionSubjects) {
				j.refuse(RuleCatchupSessionImport, a.Name, x.Subject, "only %s imports %s", natslayout.ClientsAccount, bus.CatchupSessionSubjects)
			}
		}
	}
}

// catchupLiveExport: only the Serving account exports catch-up's subjects, those under its prefix
// and those of the live-subject patterns the layout was declared with, to the account that holds
// sessions, and the session export keeps its response threshold.
func catchupLiveExport(j *judge) {
	sessions := placeOf(j.l, natslayout.Occupant{Kind: natslayout.KindSession})
	catchup := append([]string{native.CatchupPrefix + ">"}, j.l.CatchupLiveSubjects...)
	for _, a := range j.l.Accounts {
		for _, e := range a.StreamExports {
			if a.Name != natslayout.ServingAccount && slices.Contains(e.To, sessions) && slices.ContainsFunc(catchup, func(p string) bool { return natsgrant.SubjectsOverlap(e.Subject, p) }) {
				j.refuse(RuleCatchupLiveExport, a.Name, e.Subject, "only %s exports catch-up's subjects to %s, which holds sessions", natslayout.ServingAccount, sessions)
			}
		}
		for _, e := range a.ServiceExports {
			if e.Subject == bus.CatchupSessionSubjects && e.Response.Threshold != natslayout.CatchupSessionResponseThreshold {
				j.refuse(RuleCatchupLiveExport, a.Name, e.Subject, "the session export's response threshold is %s, not %s", e.Response.Threshold, natslayout.CatchupSessionResponseThreshold)
			}
		}
	}
}

// crossesFanoutState reports whether subject, imported from the account that holds fan-out's state
// when fromHolder, is a crossing of that bucket: one that meets a write of its keys, or one that
// meets the JetStream API where a request's stream token is its stream or, from its holder, a
// wildcard, the verb's own wildcard included. Each is judged by the server's relation, so $JS.>,
// $JS.*.API.> and > meet the API as $JS.API.> does.
func crossesFanoutState(subject string, fromHolder bool) bool {
	if natsgrant.SubjectsOverlap(subject, kvKeys+topology.FanoutStateBucket+".>") {
		return true
	}
	api, ok := natsgrant.SubjectsMeet(subject, jsAPI+">")
	if !ok {
		return false
	}
	tokens := strings.Split(api, ".")
	for _, p := range streamTokens(tokens) {
		if fromHolder && slices.Contains(tokens[:min(p, len(tokens))], ">") {
			return true
		}
		switch {
		case p >= len(tokens):
		case tokens[p] == fanoutStream:
			return true
		case fromHolder && (tokens[p] == "*" || tokens[p] == ">"):
			return true
		}
	}
	return false
}

// streamTokens are the positions a JetStream API subject's stream token can hold: one for a
// literal verb, and every position any verb puts it at for a wildcard verb.
func streamTokens(tokens []string) []int {
	if len(tokens) < 3 {
		return nil
	}
	wild := func(t string) bool { return t == "*" || t == ">" }
	group, verb := tokens[2], ""
	if len(tokens) > 3 {
		verb = tokens[3]
	}
	switch {
	case wild(group) || wild(verb):
		return []int{4, 5}
	case group == "DIRECT":
		return []int{4}
	case group == "STREAM" || group == "CONSUMER":
		if verb == "MSG" || verb == "LEADER" || verb == "PEER" || verb == "DURABLE" {
			return []int{5}
		}
		return []int{4}
	}
	return nil
}

// fanoutCrossing: fan-out's state crosses only from the account that holds it, as the stream-level
// direct get into the fan-out account, the readiness key's literal get into the role account and,
// at the containment cut, CLIENTS, and the marks-reconciled key's literal get into the role account;
// and as the readers' patterns into each reader account from its store account and, at the first
// hold, the whole JetStream API into CLIENTS; no other import reaches it.
func fanoutCrossing(j *judge) {
	holder := j.holder(fanoutStream)
	readers := j.readerAccounts()
	notificationsReader := natslayout.ReaderAccount(j.holder(bus.Stream))
	reads, stepDowns := natsgrant.JSRead().Publish, natsgrant.StepDown().Publish
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if !crossesFanoutState(i.Subject, i.From == holder) {
				continue
			}
			sameName := i.Alias == ""
			switch {
			case a.Name == natslayout.FanoutAccount && i.Subject == streamLevelGet && sameName && i.From == holder:
			case i.Subject == readinessGet && sameName && i.From == holder && (a.Name == natslayout.RoleAccount || (a.Name == natslayout.ClientsAccount && j.l.Step == natslayout.StepContainment)):
			case readers[a.Name] == i.From && slices.Contains(reads, i.Subject):
			case a.Name == notificationsReader && readers[a.Name] == i.From && slices.Contains(stepDowns, i.Subject):
			case j.firstHoldAPI(a.Name, i):
			case i.Subject == marksReconciledGet && sameName && i.From == holder && a.Name == natslayout.RoleAccount:
			default:
				j.refuse(RuleFanoutCrossing, a.Name, i.Subject, "an import from %s reaches %s", i.From, topology.FanoutStateBucket)
			}
		}
		for _, i := range a.StreamImports {
			if crossesFanoutState(i.Subject, i.From == holder) {
				j.refuse(RuleFanoutCrossing, a.Name, i.Subject, "a stream import from %s reaches %s", i.From, topology.FanoutStateBucket)
			}
		}
	}
}

// readerReset: a fan-out reader's reset crosses into the fan-out account alone, and no account
// imports a create of one.
func readerReset(j *judge) {
	for _, r := range j.l.FanoutReaders {
		reset := jsAPI + "CONSUMER.RESET." + r.Stream + "." + r.Durable
		creates := []string{
			jsAPI + "CONSUMER.CREATE." + r.Stream + "." + r.Durable,
			jsAPI + "CONSUMER.CREATE." + r.Stream + "." + r.Durable + ".>",
			jsAPI + "CONSUMER.DURABLE.CREATE." + r.Stream + "." + r.Durable,
		}
		for _, a := range j.l.Accounts {
			for _, i := range a.ServiceImports {
				if j.firstHoldAPI(a.Name, i) {
					continue
				}
				if a.Name != natslayout.FanoutAccount && natsgrant.SubjectsOverlap(i.Subject, reset) {
					j.refuse(RuleReaderReset, a.Name, i.Subject, "the reset of fan-out's reader %s crosses into %s", r.Durable, a.Name)
				}
				if slices.ContainsFunc(creates, func(c string) bool { return natsgrant.SubjectsOverlap(i.Subject, c) }) {
					j.refuse(RuleReaderReset, a.Name, i.Subject, "a create of fan-out's reader %s crosses into %s", r.Durable, a.Name)
				}
			}
		}
	}
}

// closedListCaptured: every closed-list family and legion lane lies under a capture of the account
// that holds the notification stream.
func closedListCaptured(j *judge) {
	notifications := j.holder(bus.Stream)
	captures := j.captures(notifications)
	for _, family := range slices.Concat(j.rows.closed, j.rows.lanes) {
		if !slices.ContainsFunc(captures, func(c capture) bool { return subjectUnder(family, c.subject) }) {
			j.refuse(RuleClosedListCaptured, notifications, family, "no capture of the account holds this closed-list family")
		}
	}
}

// closedListCrossed: at the first hold, every closed-list family and legion lane crosses from
// CLIENTS into the account that holds the notification stream.
func closedListCrossed(j *judge) {
	if j.l.Step != natslayout.StepFirstHold {
		return
	}
	notifications := j.holder(bus.Stream)
	for _, family := range slices.Concat(j.rows.closed, j.rows.lanes) {
		if !slices.ContainsFunc(j.arrivals, func(x arrival) bool {
			return x.Account == notifications && x.From == natslayout.ClientsAccount && subjectUnder(family, x.Subject)
		}) {
			j.refuse(RuleClosedListCrossed, notifications, family, "no crossing from %s carries this closed-list family", natslayout.ClientsAccount)
		}
	}
}

// storePlaced: each stream the module declares, the notification stream, each store of topology's
// table and the intake receiver's two stores, sits in exactly one account of the step, so no store
// a step leaves out keeps its global-account placement unjudged.
func storePlaced(j *judge) {
	streams := []string{bus.Stream}
	for _, s := range topology.Declared() {
		streams = append(streams, s.Name())
	}
	for stream := range intakeCaptures() {
		streams = append(streams, stream)
	}
	for _, stream := range streams {
		var holders []string
		for _, a := range j.l.Accounts {
			if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
				holders = append(holders, a.Name)
			}
		}
		if len(holders) != 1 {
			j.refuse(RuleStorePlaced, strings.Join(holders, ","), stream, "the step places it in %d accounts, not one", len(holders))
		}
	}
}
