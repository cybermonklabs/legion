package verify

import (
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

var rules = []func(*judge){
	staticUserAccount,
	systemAccount,
	placementAccount,
	storeOccupant,
	storePlaced,
	exportDestination,
	oneStore,
	patternCrossing,
	exactCrossing,
	serviceAlias,
	streamCrossing,
	rightWithoutCrossing,
	serviceRelay,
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
	wakeCrossing,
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
	catchupSessionPublish,
	answerWritesStore,
	liveCrossing,
	sessionServerCall,
	fanoutCrossing,
	readerReset,
	closedListCaptured,
	closedListCrossed,
}

var (
	holdCensus            = natslayout.Occupant{Kind: natsgrant.KindOperator, User: natscred.HoldCensusUser}
	fanoutStream          = kvStream + native.FanoutBucket
	contextStream         = kvStream + native.ContextRecordsBucket
	contextKeys           = kvKeys + native.ContextRecordsBucket + ".>"
	readinessGet          = jsAPI + "DIRECT.GET." + fanoutStream + "." + kvKeys + native.FanoutBucket + "." + bus.FanoutReadinessKey
	streamLevelGet        = jsAPI + "DIRECT.GET." + fanoutStream
	checkpointGet         = streamLevelGet + "." + kvKeys + native.FanoutBucket + "." + bus.FanoutCheckpointKeyPrefix + "*"
	mailboxMsgDelete      = jsAPI + "STREAM.MSG.DELETE." + native.MailboxStream
	notificationMsgDelete = jsAPI + "STREAM.MSG.DELETE." + bus.Stream
	controlGets           = []string{jsAPI + "DIRECT.GET." + topology.ControlStream, jsAPI + "DIRECT.GET." + topology.ControlStream + ".>"}
)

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

func (j *judge) capturedFamilies(account string) []reviewed.Family {
	if families, known := j.captured[account]; known {
		return families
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

func staticUserAccount(j *judge) {
	for _, o := range j.occupants() {
		if o.Kind != natslayout.KindStatic {
			continue
		}
		for _, account := range []string{o.account, j.l.CalloutAccount} {
			if account != natslayout.GlobalAccount {
				j.refuse(RuleStaticUserAccount, account, occupantName(o.Occupant), "a static user sits only in %s, where the hub's authorization block puts each", natslayout.GlobalAccount)
			}
		}
	}
}

func (j *judge) open(account string) bool { return account == j.l.CalloutAccount }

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
		if j.jetStream(o.account) && !j.open(o.account) && (o.Kind != natsgrant.KindOperator || o.User != natslayout.OperatorUser(o.account)) {
			j.refuse(RuleStoreOccupant, o.account, occupantName(o.Occupant), "a store account holds only its operator user %s", natslayout.OperatorUser(o.account))
		}
	}
}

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

func serviceRelay(j *judge) {
	flow := jsFlow + ">"
	for _, a := range j.l.Accounts {
		for _, e := range a.ServiceExports {
			for _, i := range a.ServiceImports {
				if meet, ok := natsgrant.SubjectsMeet(e.Subject, i.LocalSubject()); ok && !(subjectUnder(meet, flow) && subjectUnder(i.Subject, flow)) {
					j.refuse(RuleServiceRelay, a.Name, e.Subject, "its export to %s also takes its own import of %s from %s, which the server would relay", strings.Join(e.To, ", "), i.Subject, i.From)
				}
			}
		}
	}
}

func (j *judge) contextService(account string, i natslayout.ServiceImport) bool {
	if account != j.holder(bus.Stream) || i.From != j.holder(contextStream) {
		return false
	}
	return slices.ContainsFunc(j.l.ContextSourceServices, func(s natslayout.ContextService) bool {
		return s.Subject == i.Subject && s.Local == i.LocalSubject()
	})
}

func operatorImport(j *judge) {
	api := jsAPI + ">"
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, i := range a.ServiceImports {
			if natsgrant.SubjectsOverlap(i.LocalSubject(), api) || (natsgrant.SubjectsOverlap(i.Subject, api) && !j.contextService(a.Name, i)) {
				j.refuse(RuleOperatorImport, a.Name, i.Subject, "a store account imports a JetStream API call from %s: its own JetStream answers that call too, and one account's operations reach another's store", i.From)
			}
		}
		for _, i := range a.StreamImports {
			if natsgrant.SubjectsOverlap(i.Subject, api) {
				j.refuse(RuleOperatorImport, a.Name, i.Subject, "a store account imports a JetStream API stream from %s", i.From)
			}
		}
	}
}

func closedCrossing(j *judge) {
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
		if !o.hasGrant || j.open(o.account) {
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

func readerAccount(j *judge) {
	for _, o := range j.occupants() {
		if (o.Kind == natsgrant.KindJSRead || o.Kind == natsgrant.KindStepDown) && j.jetStream(o.account) && !j.open(o.account) {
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
		if o.Kind != natsgrant.KindClickHouse || j.open(o.account) {
			continue
		}
		for _, other := range j.placed(o.account) {
			if other.Occupant != o.Occupant {
				j.refuse(RuleClickHouseAccount, o.account, occupantName(o.Occupant), "ClickHouse's reader shares its account with %s, whose replies it would read", occupantName(other.Occupant))
			}
		}
	}
}

func deleteImport(j *judge) {
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if a.Name == natslayout.FanoutAccount || a.Name == natslayout.RoleAccount {
				if i.Subject == notificationMsgDelete {
					j.refuse(RuleDeleteImport, a.Name, i.Subject, "no account takes %s", notificationMsgDelete)
				}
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

func bookingImport(j *judge) {
	for _, a := range j.l.Accounts {
		if a.Name != natslayout.RoleAccount && a.Name != natslayout.FanoutAccount {
			continue
		}
		for _, i := range a.ServiceImports {
			if a.Name == natslayout.RoleAccount && (natsgrant.SubjectsOverlap(i.Subject, checkpointGet) || subjectUnder(streamLevelGet, i.Subject)) {
				j.refuse(RuleBookingImport, a.Name, i.Subject, "it reaches the direct get of a checkpoint key of %s", native.FanoutBucket)
			}
			if subjectUnder(notificationMsgDelete, i.Subject) {
				j.refuse(RuleBookingImport, a.Name, i.Subject, "it reaches %s", notificationMsgDelete)
			}
		}
	}
}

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

func (j *judge) dispatch(o natslayout.Occupant) bool {
	return o.Kind == natsgrant.KindDispatch || (o.Kind == natslayout.KindStatic && j.in.StaticKinds[o.User] == natsgrant.KindDispatch)
}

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
		if natsgrant.SubjectsOverlap(x.Subject, bus.LegionWakeTopic) && !(sameName && x.From == natslayout.ClientsAccount && x.Subject == natslayout.SharedWakeCrossing) {
			j.refuse(RuleWakeCrossing, x.Account, x.Subject, "the crossing from %s reaches the shared wake %s", x.From, bus.LegionWakeTopic)
		}
	}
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
				if !o.hasGrant || j.open(o.account) {
					continue
				}
				for _, allow := range o.grant.Publish {
					if meet, ok := natsgrant.SubjectsMeet(allow, part); ok && !slices.ContainsFunc(o.grant.PublishDeny, func(d string) bool { return subjectUnder(meet, d) }) {
						j.residual(a.Name, part, meet, &o)
					}
				}
				if slices.ContainsFunc(o.grant.Publish, func(allow string) bool {
					return natsgrant.SubjectsOverlap(allow, jsAPI+">") || natsgrant.SubjectsOverlap(allow, jsAck+">")
				}) {
					j.residual(a.Name, part, part, &o)
				}
			}
			for _, x := range j.arrivals {
				if x.Account == a.Name {
					if meet, ok := natsgrant.SubjectsMeet(x.Subject, part); ok {
						j.residual(a.Name, part, meet, nil)
					}
				}
			}
		}
	}
}

func (j *judge) residual(account, capture, route string, o *occupant) {
	if _, ok := covered(j.rows.families, route); ok {
		return
	}
	if o != nil && j.excepted(o.Occupant) {
		return
	}
	writer := "a crossing"
	if o != nil {
		writer = occupantName(o.Occupant)
	}
	j.refuse(RuleCaptureResidual, account, route, "%s writes it under %s, where no family row covers it", writer, capture)
}

func (j *judge) excepted(o natslayout.Occupant) bool {
	return slices.ContainsFunc(j.rows.residual, func(e reviewed.ResidualException) bool {
		phase := e.Phase == "" || (e.Phase == string(natsgrant.OperatorPhaseHeld) && heldOperator(o))
		return phase && slices.Contains(identities(o), e.Identity)
	})
}

func createsOn(grant natsgrant.Permissions, stream string) bool {
	return slices.ContainsFunc([]string{
		jsAPI + "CONSUMER.CREATE." + stream,
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DURABLE.CREATE." + stream + ".>",
	}, func(create string) bool { return publishes(grant, create) })
}

func publishesAll(grant natsgrant.Permissions, pattern string) bool {
	return slices.ContainsFunc(grant.Publish, func(allow string) bool { return subjectUnder(pattern, allow) }) &&
		!slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return natsgrant.SubjectsOverlap(pattern, deny) })
}

func containmentAccount(j *judge) {
	for _, a := range j.l.Accounts {
		if a.JetStream == nil || j.open(a.Name) {
			continue
		}
		for _, s := range a.JetStream.Streams {
			for _, c := range j.creators(a.Name, s) {
				j.otherCaptures(a, s, c)
			}
		}
	}
}

type creator struct {
	name  string
	grant natsgrant.Permissions
}

func (j *judge) creators(account, s string) []creator {
	var out []creator
	for _, b := range j.l.Accounts {
		if b.Name == account {
			continue
		}
		var imported natsgrant.Permissions
		for _, i := range b.ServiceImports {
			if i.From == account {
				imported.Publish = append(imported.Publish, i.Subject)
			}
		}
		if createsOn(imported, s) {
			out = append(out, creator{b.Name, imported})
		}
	}
	for _, o := range j.placed(account) {
		if o.hasGrant && createsOn(o.grant, s) {
			out = append(out, creator{occupantName(o.Occupant), o.grant})
		}
	}
	return out
}

func (j *judge) otherCaptures(a natslayout.Account, s string, c creator) {
	for _, t := range a.JetStream.Streams {
		if t == s {
			continue
		}
		for _, p := range j.in.Captures[t] {
			if !publishesAll(c.grant, p) {
				j.refuseReach(RuleContainmentAccount, a.Name, p, c.name, s, p, "%s creates consumers on %s and does not write %s, which %s captures beside it", c.name, s, p, t)
			}
		}
	}
}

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

func apiStream(subject string) string {
	tokens := strings.Split(subject, ".")
	if p := streamTokens(tokens); len(p) == 1 && p[0] < len(tokens) {
		return tokens[p[0]]
	}
	return ""
}

func fiveTokenCreate(j *judge) {
	for _, o := range j.occupants() {
		for _, allow := range o.grant.Publish {
			allowed := natsgrant.Permissions{Publish: []string{allow}, PublishDeny: o.grant.PublishDeny}
			if publishes(allowed, jsAPI+"CONSUMER.CREATE.*") || publishes(allowed, jsAPI+"CONSUMER.DURABLE.CREATE.>") {
				j.refuseReach(RuleFiveTokenCreate, o.account, allow, occupantName(o.Occupant), apiStream(allow), "", "%s: a create that names no consumer in its subject", occupantName(o.Occupant))
			}
		}
	}
}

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
				if x.From != y.From && natsgrant.SubjectsOverlap(x.Subject, y.Subject) && !sharedDelivery(x, y) {
					j.reachFrom(RuleDeliveryPrefix, x.Account, x.Subject, x.From, y.Subject, "it comes from %s and overlaps %s from %s", x.From, y.Subject, y.From)
				}
			}
		}
	}
}

func sharedDelivery(x, y arrival) bool {
	if x.Account == natslayout.SessionAccount {
		return x.Subject == y.Subject && slices.Contains([]string{bus.DeliverSubject("*"), contracts.AgentStreamControlSubject("*")}, x.Subject)
	}
	replies, deliveries := bus.SessionReplies("*"), nats.InboxPrefix+natslayout.AccountWord(natslayout.GlobalAccount)+".>"
	pair := func(a, b arrival) bool {
		return a.From == natslayout.SessionAccount && a.Subject == replies && b.From == natslayout.GlobalAccount && b.Subject == deliveries
	}
	return pair(x, y) || pair(y, x)
}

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

func streamConfigCut(j *judge) {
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
	forbidden := []string{
		jsAPI + "CONSUMER.CREATE." + topology.CIEventsStream,
		jsAPI + "CONSUMER.CREATE." + topology.CIEventsStream + ".>",
		jsAPI + "CONSUMER.DURABLE.CREATE." + topology.CIEventsStream + ".>",
	}
	for _, s := range append(streams, topology.CIEventsStream) {
		forbidden = append(forbidden, jsAPI+"STREAM.CREATE."+s, jsAPI+"STREAM.UPDATE."+s)
	}
	for _, a := range j.l.Accounts {
		if j.makesStores(a.Name) {
			continue
		}
		for _, i := range a.ServiceImports {
			if slices.ContainsFunc(forbidden, func(f string) bool { return natsgrant.SubjectsOverlap(i.Subject, f) }) {
				j.refuse(RuleStreamConfigCut, a.Name, i.Subject, "it imports from %s a create or an update of the notification stream, of the CI events stream or its consumers, or of a bucket, which no account does after the cut", i.From)
			}
		}
	}
	for _, o := range j.occupants() {
		for _, allow := range j.in.CutWriters[o.Occupant].Publish {
			for _, f := range forbidden {
				if natsgrant.SubjectsOverlap(allow, f) {
					j.refuseReach(RuleStreamConfigCut, o.account, allow, occupantName(o.Occupant), apiStream(f), "", "%s: the stream-configuration cut takes it from every writer set", occupantName(o.Occupant))
				}
			}
		}
	}
}

func (j *judge) makesStores(account string) bool {
	placed := j.placed(account)
	return len(placed) > 0 && !slices.ContainsFunc(placed, func(o occupant) bool { return o.Kind != natsgrant.KindTopology })
}

func freeNameDeny(j *judge) {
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
		for _, name := range to {
			if name != notifications && CrossesContextSource(rows, account, name, subject) {
				j.refuse(RuleContextSourceCrossing, account, subject, "a row of the context-source crossing is exported to %s, not %s", name, notifications)
			}
		}
	})
}

// CrossesContextSource reports whether from's export of subject to the account to carries a request
// or a message of rows, the subjects of the context-source crossing. An export under a row's own
// name counts, and so does one that overlaps a row, except a flow-control row, which every stream's
// flow-control export overlaps and the rule flow-control-export judges. A store account's export of
// any consumer's info to its own reader account, which reads every consumer, never counts.
func CrossesContextSource(rows []string, from, to, subject string) bool {
	if to == natslayout.ReaderAccount(from) && subject == jsAPI+"CONSUMER.INFO.*.*" {
		return false
	}
	return slices.ContainsFunc(rows, func(row string) bool {
		return row == subject || (!natsgrant.OverlapsFlowControlForm(row) && natsgrant.SubjectsOverlap(row, subject))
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

func jsapiAlias(j *judge) {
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

func aliasNames(tokens []string) []string {
	if k := slices.Index(tokens, "API"); k >= 0 {
		return tokens[k+1:]
	}
	return nil
}

func flowControlExport(j *judge) {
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

func catchupSessionImport(j *judge) {
	reached := func(subjects ...string) bool {
		return slices.ContainsFunc(subjects, func(subject string) bool {
			return slices.ContainsFunc(natslayout.SessionCallSubjects(), func(call string) bool { return natsgrant.SubjectsOverlap(subject, call) })
		})
	}
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if reached(i.Subject, i.LocalSubject()) {
				j.refuse(RuleCatchupSessionImport, a.Name, i.Subject, "a session's call crosses as a stream from %s to %s alone, so its reply address stays the session's own", natslayout.SessionAccount, natslayout.ClientsAccount)
			}
		}
	}
	for _, x := range j.arrivals {
		if x.Stream == nil || !reached(x.Stream.Subject, x.Subject) {
			continue
		}
		if x.From != natslayout.SessionAccount || x.Account != natslayout.ClientsAccount || x.Subject != x.Stream.Subject || !slices.Contains(natslayout.SessionCallSubjects(), x.Subject) {
			j.refuse(RuleCatchupSessionImport, x.Account, x.Subject, "it comes from %s and carries a session's call, which crosses whole and under its own name from %s to %s alone", x.From, natslayout.SessionAccount, natslayout.ClientsAccount)
		}
	}
}

func catchupSessionPublish(j *judge) {
	for _, o := range slices.Concat(j.placed(natslayout.ClientsAccount), j.placed(natslayout.GlobalAccount)) {
		if o.hasGrant && o.Kind != natslayout.KindSession && slices.ContainsFunc(natslayout.SessionCallSubjects(), func(call string) bool { return publishes(o.grant, call) }) {
			j.refuse(RuleCatchupSessionPublish, o.account, occupantName(o.Occupant), "it publishes a session's call beside the login that answers those")
		}
	}
}

func answerWritesStore(j *judge) {
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if !o.hasGrant || !slices.ContainsFunc(natslayout.SessionCallSubjects(), func(call string) bool { return subscribes(o.grant, call) }) {
			continue
		}
		for _, x := range j.arrivals {
			if x.Service != nil && x.From == o.account && j.jetStream(x.Account) && publishes(o.grant, x.Service.LocalSubject()) {
				j.refuse(RuleAnswerWritesStore, o.account, x.Subject, "%s answers the sessions, so a session could aim an answer at this call on a store of %s", occupantName(o.Occupant), x.Account)
			}
		}
	}
}

func liveCrossing(j *judge) {
	live := native.SessionLivePrefix + ">"
	offered := map[string]bool{}
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if i.From != natslayout.SessionAccount && !natsgrant.SubjectsOverlap(i.Subject, live) && !natsgrant.SubjectsOverlap(i.LocalSubject(), live) {
				continue
			}
			if i.From != natslayout.SessionAccount || a.Name != natslayout.ClientsAccount || i.Alias != "" || !slices.Contains(j.rows.sessionServices, i.Subject) {
				j.refuse(RuleLiveCrossing, a.Name, i.Subject, "it takes this from %s: the reviewed services of %s are all that crosses so, to %s alone and by their own names", i.From, natslayout.SessionAccount, natslayout.ClientsAccount)
				continue
			}
			offered[i.Subject] = true
		}
	}
	for _, subject := range j.rows.sessionServices {
		if !offered[subject] {
			j.refuse(RuleLiveCrossing, natslayout.ClientsAccount, subject, "the step leaves out this service of %s", natslayout.SessionAccount)
		}
	}
	for _, x := range j.arrivals {
		if x.Stream == nil || (x.From == natslayout.MailboxesAccount && x.Account == natslayout.SessionAccount && x.Subject == natslayout.LiveSubjects) {
			continue
		}
		for _, subject := range append([]string{live}, j.rows.sessionServices...) {
			if natsgrant.SubjectsOverlap(x.Stream.Subject, subject) || natsgrant.SubjectsOverlap(x.Subject, subject) {
				j.refuse(RuleLiveCrossing, x.Account, x.Subject, "it comes from %s as a stream, which would carry an answer of the server to a session on another server: only the copies of %s cross so, to %s", x.From, natslayout.MailboxesAccount, natslayout.SessionAccount)
				break
			}
		}
	}
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if o.hasGrant && publishes(o.grant, live) {
			j.refuse(RuleLiveCrossing, o.account, occupantName(o.Occupant), "it publishes a session's live subject, which only the role service's own login pushes to the sessions")
		}
		if o.hasGrant && subscribes(o.grant, live) {
			j.refuse(RuleLiveCrossing, o.account, occupantName(o.Occupant), "it hears a session's live subject")
		}
	}
}

func sessionServerCall(j *judge) {
	for _, o := range j.placed(natslayout.SessionAccount) {
		for _, allow := range o.grant.Publish {
			allowed := natsgrant.Permissions{Publish: []string{allow}, PublishDeny: o.grant.PublishDeny}
			if publishes(allowed, "$JS.>") || publishes(allowed, "$SYS.>") {
				j.refuse(RuleSessionServerCall, o.account, allow, "%s may ask the server itself, whose answer could leave %s by the streams of the sessions' calls", occupantName(o.Occupant), o.account)
			}
		}
	}
	if a := j.account(natslayout.SessionAccount); a != nil {
		for _, i := range a.ServiceImports {
			j.refuse(RuleSessionServerCall, a.Name, i.Subject, "the sessions' account takes no service, this one is from %s", i.From)
		}
	}
}

func crossesFanoutState(subject string, fromHolder bool) bool {
	if natsgrant.SubjectsOverlap(subject, kvKeys+native.FanoutBucket+".>") {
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
			case i.Subject == readinessGet && sameName && i.From == holder && (a.Name == natslayout.RoleAccount || a.Name == natslayout.ClientsAccount):
			case readers[a.Name] == i.From && slices.Contains(reads, i.Subject):
			case a.Name == notificationsReader && readers[a.Name] == i.From && slices.Contains(stepDowns, i.Subject):
			case j.makesStores(a.Name) && sameName && i.From == holder && slices.Contains(natsgrant.Topology().Publish, i.Subject):
			default:
				j.refuse(RuleFanoutCrossing, a.Name, i.Subject, "an import from %s reaches %s", i.From, native.FanoutBucket)
			}
		}
		for _, i := range a.StreamImports {
			if crossesFanoutState(i.Subject, i.From == holder) {
				j.refuse(RuleFanoutCrossing, a.Name, i.Subject, "a stream import from %s reaches %s", i.From, native.FanoutBucket)
			}
		}
	}
}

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
				if a.Name != natslayout.FanoutAccount && natsgrant.SubjectsOverlap(i.Subject, reset) {
					j.refuse(RuleReaderReset, a.Name, i.Subject, "the reset of fan-out's reader %s crosses into %s", r.Durable, a.Name)
				}
				if !j.makesStores(a.Name) && slices.ContainsFunc(creates, func(c string) bool { return natsgrant.SubjectsOverlap(i.Subject, c) }) {
					j.refuse(RuleReaderReset, a.Name, i.Subject, "a create of fan-out's reader %s crosses into %s", r.Durable, a.Name)
				}
			}
		}
	}
}

func closedListCaptured(j *judge) {
	notifications := j.holder(bus.Stream)
	captures := j.captures(notifications)
	for _, family := range slices.Concat(j.rows.closed, j.rows.lanes) {
		if !slices.ContainsFunc(captures, func(c capture) bool { return subjectUnder(family, c.subject) }) {
			j.refuse(RuleClosedListCaptured, notifications, family, "no capture of the account holds this closed-list family")
		}
	}
}

func closedListCrossed(j *judge) {
	notifications := j.holder(bus.Stream)
	for _, family := range slices.Concat(j.rows.closed, j.rows.lanes) {
		if !slices.ContainsFunc(j.arrivals, func(x arrival) bool {
			return x.Account == notifications && x.From == natslayout.ClientsAccount && subjectUnder(family, x.Subject) &&
				(x.Service == nil || subjectUnder(family, x.Service.LocalSubject()))
		}) {
			j.refuse(RuleClosedListCrossed, notifications, family, "no crossing from %s carries this closed-list family", natslayout.ClientsAccount)
		}
	}
}

func storePlaced(j *judge) {
	holders := map[string][]string{}
	for _, a := range j.l.Accounts {
		if a.JetStream != nil {
			for _, stream := range a.JetStream.Streams {
				holders[stream] = append(holders[stream], a.Name)
			}
		}
	}
	for _, stream := range slices.Sorted(maps.Keys(holders)) {
		want, known := j.rows.stores[stream]
		for _, holder := range holders[stream] {
			switch {
			case !known:
				j.refuse(RuleStorePlaced, holder, stream, "reviewed names no such store")
			case holder != want:
				j.refuse(RuleStorePlaced, holder, stream, "reviewed places it in %s", want)
			}
		}
	}
	required := slices.Collect(maps.Keys(j.rows.stores))
	for _, s := range topology.Declared() {
		required = append(required, s.Name())
	}
	required = append(required, slices.Collect(maps.Keys(intakeCaptures()))...)
	slices.Sort(required)
	for _, stream := range slices.Compact(required) {
		if n := len(holders[stream]); n != 1 {
			j.refuse(RuleStorePlaced, strings.Join(holders[stream], ","), stream, "the step places it in %d accounts, not one", n)
		}
	}
}

func namedStore(subject string) string {
	tokens := strings.Split(subject, ".")
	at := func(k int) string {
		if k < len(tokens) {
			return tokens[k]
		}
		return "*"
	}
	switch {
	case strings.HasPrefix(subject, jsAPI):
		if store := apiStream(subject); store != "" {
			return store
		}
		return "*"
	case strings.HasPrefix(subject, "$JS."):
		return at(2)
	case strings.HasPrefix(subject, kvKeys):
		return kvStream + at(1)
	case strings.HasPrefix(subject, objSubjects):
		return objStream + at(1)
	}
	return ""
}

func (j *judge) storesOf(account, subject string) (stores []string, unread bool) {
	a := j.account(account)
	if a == nil || a.JetStream == nil {
		return nil, false
	}
	named := namedStore(subject)
	for _, stream := range a.JetStream.Streams {
		captures := j.in.Captures[stream]
		unread = unread || len(captures) == 0
		wild := strings.HasSuffix(named, "*") || strings.HasSuffix(named, ">")
		if named == stream || wild || slices.ContainsFunc(captures, func(c string) bool { return natsgrant.SubjectsOverlap(subject, c) }) {
			stores = append(stores, stream)
		}
	}
	return stores, unread && named == ""
}

func oneStore(j *judge) {
	readers := j.readerAccounts()
	account := []string{jsAPI + "INFO", jsAPI + "STREAM.NAMES", jsAPI + "STREAM.LIST"}
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if readers[a.Name] == i.From || i.From == natslayout.SessionAccount || slices.Contains(account, i.Subject) || j.contextService(a.Name, i) {
				continue
			}
			stores, unread := j.storesOf(i.From, i.Subject)
			switch {
			case len(stores) > 1:
				j.refuse(RuleOneStore, a.Name, i.Subject, "it reaches %s of %s, not one store alone", strings.Join(stores, ", "), i.From)
			case len(stores) == 0 && !unread && !j.laneOf(i.From, i.Subject):
				j.refuse(RuleOneStore, a.Name, i.Subject, "it reaches no store of %s", i.From)
			}
		}
	}
}

func (j *judge) laneOf(account, subject string) bool {
	f, ok := covered(j.rows.families, subject)
	return ok && f.CaptureAccount[string(j.l.Step)] == account
}

func patternCrossing(j *judge) {
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			from := j.account(i.From)
			if from == nil || from.JetStream == nil || literal(i.Subject) || strings.HasPrefix(i.Subject, "$") || j.laneOf(i.From, i.Subject) {
				continue
			}
			captures := j.captures(i.From)
			stores, unread := j.storesOf(i.From, i.Subject)
			if !(len(stores) == 0 && unread) && !slices.ContainsFunc(captures, func(c capture) bool { return subjectUnder(i.Subject, c.subject) }) {
				j.refuse(RulePatternCrossing, a.Name, i.Subject, "it also holds names that no store of %s takes", i.From)
			}
			for _, f := range j.rows.families {
				if reaches(i.Subject, f) {
					j.refuse(RulePatternCrossing, a.Name, i.Subject, "it reaches names of the protected family %s, which has a crossing of its own or none", f.Pattern)
				}
			}
		}
	}
}

func exactCrossing(j *judge) {
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if !literal(i.LocalSubject()) || strings.HasPrefix(i.LocalSubject(), "$JS.") {
				continue
			}
			f, ok := covered(j.rows.families, i.Subject)
			for _, o := range j.placed(a.Name) {
				if !ok || !namedWriter(o.Occupant, f) || (o.hasGrant && !publishes(o.grant, i.LocalSubject())) {
					j.refuse(RuleExactCrossing, a.Name, i.Subject, "it crosses to %s by its exact name, so an answer that %s aims at it arrives there, and that login is no writer of it", i.From, occupantName(o.Occupant))
				}
			}
		}
	}
}

func serviceAlias(j *judge) {
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if i.Alias != "" && !j.contextService(a.Name, i) {
				j.refuse(RuleServiceAlias, a.Name, i.Subject, "it crosses from %s as %s: each call but the context source's crosses by its own name", i.From, i.Alias)
			}
		}
	}
}

func streamCrossing(j *judge) {
	known := func(c reviewed.StreamCrossing) bool {
		edge := c.To == natslayout.ClientsAccount && strings.HasPrefix(c.Subject, natsgrant.EdgeInboxPrefix("")) && strings.HasSuffix(c.Subject, "."+natslayout.AccountWord(natslayout.GlobalAccount)+".>")
		source := c.From == j.holder(contextStream) && c.To == j.holder(bus.Stream) && slices.ContainsFunc(j.l.ContextSourceStreams, func(s natslayout.ContextStream) bool { return s.Subject == c.Subject })
		return edge && c.From == natslayout.GlobalAccount || source || slices.Contains(j.rows.streams, c)
	}
	var declared []reviewed.StreamCrossing
	for _, a := range j.l.Accounts {
		for _, i := range a.StreamImports {
			c := reviewed.StreamCrossing{From: i.From, To: a.Name, Subject: i.Subject}
			declared = append(declared, c)
			if !known(c) || i.LocalSubject() != i.Subject {
				j.refuse(RuleStreamCrossing, a.Name, i.Subject, "reviewed names no such stream crossing from %s", i.From)
			}
		}
		for _, e := range a.StreamExports {
			for _, to := range e.To {
				if !known(reviewed.StreamCrossing{From: a.Name, To: to, Subject: e.Subject}) {
					j.refuse(RuleStreamCrossing, to, e.Subject, "reviewed names no such stream crossing from %s", a.Name)
				}
			}
		}
	}
	for _, c := range j.rows.streams {
		if !slices.Contains(declared, c) {
			j.refuse(RuleStreamCrossing, c.To, c.Subject, "the step leaves out the reviewed stream crossing from %s", c.From)
		}
	}
}

func rightWithoutCrossing(j *judge) {
	for _, o := range j.occupants() {
		if !o.hasGrant || j.jetStream(o.account) || o.account == natslayout.SystemAccount {
			continue
		}
		a := j.account(o.account)
		if a == nil {
			continue
		}
		for _, allow := range o.grant.Publish {
			store := namedStore(allow)
			if store == "" || j.holder(store) == "" || slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool {
				stores, _ := j.storesOf(i.From, i.Subject)
				return slices.Contains(stores, store)
			}) {
				continue
			}
			j.refuse(RuleRightWithoutCrossing, o.account, allow, "%s has this right to %s, which no crossing of its account reaches", occupantName(o.Occupant), store)
		}
	}
}
