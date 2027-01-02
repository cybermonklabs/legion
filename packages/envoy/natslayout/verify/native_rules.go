package verify

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// The rules that judge natslayout.StepNative alone.
const (
	RuleReviewedLogin        Rule = "reviewed-login"
	RuleReviewedCrossing     Rule = "reviewed-crossing"
	RuleRightWithoutCrossing Rule = "right-without-crossing"
	RuleCrossingWithoutRight Rule = "crossing-without-right"
	RuleExactCrossing        Rule = "exact-crossing"
	RuleCallerShared         Rule = "caller-shared"
	RuleWritesAndAnswers     Rule = "writes-and-answers"
	RuleSessionServerCall    Rule = "session-server-call"
	RuleSessionAnswer        Rule = "session-answer"
	RuleSessionService       Rule = "session-service"
	RuleLiveMailSender       Rule = "live-mail-sender"
	RuleDaemonAnswers        Rule = "daemon-answers"
	RuleAuditReports         Rule = "audit-reports"
)

var readCalls = []string{"INFO", "STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.NAMES", "STREAM.LIST", "CONSUMER.INFO.", "CONSUMER.NAMES.", "CONSUMER.LIST.", "DIRECT.GET."}

func readsAlone(subject string) bool {
	call, ok := strings.CutPrefix(subject, jsAPI)
	return ok && slices.ContainsFunc(readCalls, func(read string) bool {
		return call == read || (strings.HasSuffix(read, ".") && strings.HasPrefix(call, read))
	})
}

func hears(grant natsgrant.Permissions, pattern string) bool {
	return slices.ContainsFunc(grant.Subscribe, func(entry string) bool {
		subject, _, _ := strings.Cut(entry, " ")
		meet, ok := natsgrant.SubjectsMeet(subject, pattern)
		return ok && !slices.ContainsFunc(grant.SubscribeDeny, func(deny string) bool { return subjectUnder(meet, deny) })
	})
}

func reviewedLogin(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, p := range j.l.Placements {
		i := slices.IndexFunc(j.rows.placements, func(w reviewed.Placement) bool {
			return w.Occupant == reviewed.Occupant{Kind: p.Kind, User: p.User}
		})
		switch {
		case i < 0:
			j.refuse(RuleReviewedLogin, p.Account, occupantName(p.Occupant), "no row of reviewed places it, and the layout has it in %s", p.Account)
		case j.rows.placements[i].Account != p.Account:
			j.refuse(RuleReviewedLogin, p.Account, occupantName(p.Occupant), "reviewed places it in %s, and the layout has it in %s", j.rows.placements[i].Account, p.Account)
		}
	}
}

func reviewedCrossing(j *judge) {
	if !j.onNewServers() {
		return
	}
	written, found := reviewed.Native().Crossings, j.crossings()
	for _, c := range found {
		if !slices.Contains(written, c) {
			j.refuse(RuleReviewedCrossing, c.To, c.Subject, "it crosses from %s as %s with %s, and no row of reviewed says so", c.From, c.Local, answersOf(c))
		}
	}
	for _, c := range written {
		if !slices.Contains(found, c) {
			j.refuse(RuleReviewedCrossing, c.To, c.Subject, "reviewed has it cross from %s as %s with %s, and the layout does not", c.From, c.Local, answersOf(c))
		}
	}
}

func (j *judge) crossings() []reviewed.NativeCrossing {
	var crossings []reviewed.NativeCrossing
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			crossings = append(crossings, reviewed.NativeCrossing{From: i.From, To: a.Name, Subject: i.Subject, Local: i.Subject, Answers: j.answers(i)})
		}
		for _, i := range a.StreamImports {
			crossings = append(crossings, reviewed.NativeCrossing{From: i.From, To: a.Name, Subject: i.Subject, Local: i.LocalSubject()})
		}
	}
	return crossings
}

func (j *judge) answers(i natslayout.ServiceImport) string {
	answers := reviewed.AnswersOnce
	if exporter := j.account(i.From); exporter != nil {
		for _, e := range exporter.ServiceExports {
			switch {
			case e.Subject != i.Subject:
			case e.Response.Type == natslayout.ResponseStream:
				answers = reviewed.AnswersMany
			case e.Response.Threshold > 0:
				answers = reviewed.AnswersRead
			}
		}
	}
	return answers
}

func answersOf(c reviewed.NativeCrossing) string {
	if c.Answers == "" {
		return "no answer"
	}
	return "the answers " + c.Answers
}

func (j *judge) reachedStores(grant natsgrant.Permissions) []string {
	var reached []string
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, entry := range grant.Publish {
			tokens := strings.Split(entry, ".")
			if slices.ContainsFunc(streamTokens(tokens), func(p int) bool { return p < len(tokens) && slices.Contains(a.JetStream.Streams, tokens[p]) }) {
				reached = append(reached, entry)
			}
		}
		for _, c := range j.captures(a.Name) {
			for _, entry := range grant.Publish {
				if meet, ok := natsgrant.SubjectsMeet(entry, c.subject); ok && publishes(natsgrant.Permissions{Publish: []string{entry}, PublishDeny: grant.PublishDeny}, c.subject) {
					reached = append(reached, meet)
				}
			}
		}
	}
	return reached
}

func rightWithoutCrossing(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.occupants() {
		a := j.account(o.account)
		if !o.hasGrant || a == nil || a.JetStream != nil {
			continue
		}
		carried := func(subject string) bool {
			return slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return subjectUnder(subject, i.Subject) })
		}
		for _, reached := range j.reachedStores(o.grant) {
			for _, subject := range j.lanesOf(reached, o.grant) {
				if !carried(reached) && slices.ContainsFunc(byLength(subject, a.ServiceImports, o.grant.PublishDeny), func(part string) bool {
					return publishes(o.grant, part) && !carried(part)
				}) {
					j.refuse(RuleRightWithoutCrossing, a.Name, subject, "%s may send it, and nothing carries it to the store", occupantName(o.Occupant))
				}
			}
		}
	}
}

func byLength(subject string, imports []natslayout.ServiceImport, denies []string) []string {
	prefix, open := strings.CutSuffix(subject, ".>")
	if !open {
		return []string{subject}
	}
	edges := slices.Clone(denies)
	for _, i := range imports {
		edges = append(edges, i.Subject)
	}
	longest := 0
	for _, edge := range edges {
		if subjectUnder(edge, subject) {
			fixed := strings.TrimSuffix(edge, ".>")
			longest = max(longest, strings.Count(fixed, ".")-strings.Count(prefix, "."))
		}
	}
	var parts []string
	for range longest {
		prefix += ".*"
		parts = append(parts, prefix)
	}
	return append(parts, prefix+".>")
}

func (j *judge) lanesOf(subject string, grant natsgrant.Permissions) []string {
	lanes := slices.Clone(j.rows.lanes)
	for _, f := range j.rows.families {
		lanes = append(lanes, f.Pattern)
	}
	slices.Sort(lanes)
	lanes = slices.Compact(slices.DeleteFunc(lanes, func(lane string) bool { return !subjectUnder(lane, subject) }))
	if len(lanes) == 0 {
		return []string{subject}
	}
	return slices.DeleteFunc(lanes, func(lane string) bool { return !publishes(grant, lane) })
}

func crossingWithoutRight(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, a := range j.l.Accounts {
		placed := j.placed(a.Name)
		if slices.ContainsFunc(placed, func(o occupant) bool { return !o.hasGrant }) {
			continue
		}
		for _, i := range a.ServiceImports {
			if i.Subject != jsAPI+"INFO" && !slices.ContainsFunc(placed, func(o occupant) bool { return publishes(o.grant, i.Subject) }) {
				j.refuse(RuleCrossingWithoutRight, a.Name, i.Subject, "it crosses from %s, and no login of %s may send it", i.From, a.Name)
			}
		}
		for _, x := range j.arrivals {
			if x.Stream != nil && x.Account == a.Name && !slices.ContainsFunc(placed, func(o occupant) bool { return hears(o.grant, x.Subject) }) {
				j.refuse(RuleCrossingWithoutRight, a.Name, x.Subject, "it crosses from %s, and no login of %s may hear it", x.From, a.Name)
			}
		}
	}
}

func literal(subject string) bool {
	return !slices.ContainsFunc(strings.Split(subject, "."), func(t string) bool { return t == "*" || t == ">" })
}

func exactCrossing(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			if !literal(i.Subject) || readsAlone(i.Subject) {
				continue
			}
			for _, o := range j.placed(a.Name) {
				if o.hasGrant && !publishes(o.grant, i.Subject) {
					j.refuse(RuleExactCrossing, a.Name, i.Subject, "%s may not send it, and could have an answer of the server delivered to it, since it crosses from %s by its exact name", occupantName(o.Occupant), i.From)
				}
			}
		}
	}
}

func callerShared(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, a := range j.l.Accounts {
		for _, i := range a.ServiceImports {
			switch call := strings.HasPrefix(i.Subject, jsAPI); {
			case call && !i.Share:
				j.refuse(RuleCallerShared, a.Name, i.Subject, "the server's report of this call would name %s and not the login that made it", a.Name)
			case !call && i.Share:
				j.refuse(RuleCallerShared, a.Name, i.Subject, "%s would get the name and the address of each sender, with each message that it stores", i.From)
			}
		}
	}
}

func (j *judge) heardByAnother(o natslayout.Occupant, subject string) bool {
	return slices.ContainsFunc(j.occupants(), func(other occupant) bool {
		return other.Occupant != o && slices.ContainsFunc(other.grant.Subscribe, func(heard string) bool {
			return natsgrant.SubjectsOverlap(strings.Fields(heard)[0], subject)
		})
	})
}

// The listener beside Dispatch writes to the log and answers Dispatch. It drops a request that names another
// address than one of these, so Dispatch alone, which may ask it, cannot have an answer stored.
const answersToDispatch = natsgrant.ReplyRoot + ".dispatch.*.endpoints.>"

func (j *judge) askedByDispatchAlone(grant natsgrant.Permissions) bool {
	return !slices.ContainsFunc(j.occupants(), func(asker occupant) bool {
		return asker.Kind != natsgrant.KindDispatch && slices.ContainsFunc(grant.Subscribe, func(heard string) bool {
			question, queue, _ := strings.Cut(heard, " ")
			return queue == bus.DispatchEndpointsQueue && publishes(asker.grant, question)
		})
	})
}

func writesAndAnswers(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.occupants() {
		if !o.hasGrant || j.jetStream(o.account) {
			continue
		}
		var written []string
		for _, x := range j.arrivals {
			if x.Service != nil && x.From == o.account && j.jetStream(x.Account) && !readsAlone(x.Subject) && publishes(o.grant, x.Subject) {
				written = append(written, x.Subject)
			}
		}
		if len(written) == 0 || o.Kind == natslayout.KindSession && j.askedByWritersAlone(written) {
			continue
		}
		for _, entry := range o.grant.Publish {
			if slices.Contains(o.grant.Subscribe, entry) && !j.heardByAnother(o.Occupant, entry) {
				continue
			}
			if o.Kind == natsgrant.KindDispatchListener && subjectUnder(entry, answersToDispatch) && j.askedByDispatchAlone(o.grant) {
				continue
			}
			if first, _, _ := strings.Cut(entry, "."); strings.HasPrefix(first, "_INBOX") || first == "*" || first == ">" {
				j.refuse(RuleWritesAndAnswers, o.account, entry, "%s answers there and also sends %s to a store, so who asks it could aim the answer at the store", occupantName(o.Occupant), written[0])
			}
		}
	}
}

func (j *judge) askedByWritersAlone(written []string) bool {
	var questions []string
	for _, x := range j.arrivals {
		asked := x.Subject
		if x.Stream != nil {
			asked = x.Stream.Subject
		}
		if x.Account == natslayout.SessionAccount && !asksNothing(asked) {
			questions = append(questions, asked)
		}
	}
	return !slices.ContainsFunc(j.occupants(), func(asker occupant) bool {
		asks := slices.ContainsFunc(questions, func(question string) bool { return publishes(asker.grant, question) })
		return asks && slices.ContainsFunc(written, func(subject string) bool { return !publishesAll(asker.grant, subject) })
	})
}

func asksNothing(subject string) bool {
	return subject == natslayout.LiveSubjects || slices.ContainsFunc(sessionServices, func(service sessionServiceRow) bool {
		return subject == service.answers
	})
}

func sessionServerCall(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, account := range readServiceCallers {
		j.serverCallFrom(account)
	}
}

func (j *judge) serverCallFrom(account string) {
	for _, o := range j.placed(account) {
		for _, entry := range o.grant.Publish {
			allowed := natsgrant.Permissions{Publish: []string{entry}, PublishDeny: o.grant.PublishDeny}
			if publishes(allowed, "$JS.>") || publishes(allowed, "$SYS.>") {
				j.refuse(RuleSessionServerCall, o.account, entry, "%s may ask the server itself, whose answer could leave %s by the streams of its calls", occupantName(o.Occupant), o.account)
			}
		}
	}
	a := j.account(account)
	if a == nil {
		return
	}
	if a.JetStream != nil {
		j.refuse(RuleSessionServerCall, a.Name, strings.Join(a.JetStream.Streams, ", "), "%s has stores, and the server answers a call from there on them", a.Name)
	}
	for _, i := range a.ServiceImports {
		if i.From == j.holder(bus.Stream) && slices.Contains(natslayout.StoredSends(account), i.Subject) {
			continue
		}
		j.refuse(RuleSessionServerCall, a.Name, i.Subject, "%s takes no such service, this one is from %s", a.Name, i.From)
	}
}

var readServiceCallers = []string{natslayout.SessionAccount, natslayout.ProgramsAccount}

type sessionServiceRow struct {
	login          natslayout.Occupant
	callers        []string
	calls, answers string
}

var sessionServices = []sessionServiceRow{
	{natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}, readServiceCallers, bus.CatchupSessionSubjects, natslayout.ReadServiceAnswers},
	{roleService, []string{natslayout.SessionAccount}, native.RoleServicePrefix + "*.session.>", native.SessionInboxPrefix + "*.*." + native.RoleReplyToken + ".>"},
}

// SharedByCallers says whether the subjects subject and other, which one account takes from the accounts
// from and otherFrom, are one call, or one answer, that both accounts share at one service. The server
// keeps the callers of a call apart. So no message of such a pair arrives twice.
func SharedByCallers(subject, other, from, otherFrom string) bool {
	return subject == other && from != otherFrom && slices.ContainsFunc(sessionServices, func(service sessionServiceRow) bool {
		return (subject == service.calls || subject == service.answers) && slices.Contains(service.callers, from) && slices.Contains(service.callers, otherFrom)
	})
}

func sessionService(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if !o.hasGrant {
			continue
		}
		for _, service := range sessionServices {
			if publishes(o.grant, service.calls) {
				j.refuse(RuleSessionService, o.account, service.calls, "%s may send a session's call, which only a session does", occupantName(o.Occupant))
			}
			if o.Occupant == service.login {
				continue
			}
			if hears(o.grant, service.calls) {
				j.refuse(RuleSessionService, o.account, service.calls, "%s hears a session's call, which only %s answers", occupantName(o.Occupant), occupantName(service.login))
			}
			if publishes(o.grant, service.answers) {
				j.refuse(RuleSessionService, o.account, service.answers, "%s may answer a session in the place of %s", occupantName(o.Occupant), occupantName(service.login))
			}
		}
	}
}

func sessionAnswer(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, service := range sessionServices {
		answer := service.answers
		for _, x := range j.arrivals {
			switch {
			case x.Stream != nil && (natsgrant.SubjectsOverlap(x.Subject, answer) || natsgrant.SubjectsOverlap(x.Stream.Subject, answer)):
				j.refuse(RuleSessionAnswer, x.Account, x.Subject, "the stream from %s carries %s, and with it an answer of the server that somebody aims at a session", x.From, answer)
			case x.Service == nil || !natsgrant.SubjectsOverlap(x.Subject, answer):
			case !slices.Contains(service.callers, x.Account) || x.From != natslayout.ClientsAccount || x.Subject != answer:
				j.refuse(RuleSessionAnswer, x.From, x.Subject, "only %s offers %s, whole, and only to %s", strings.Join(service.callers, " and "), answer, natslayout.ClientsAccount)
			}
		}
	}
}

func liveMailSender(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if o.hasGrant && o.Occupant != roleService && publishes(o.grant, native.SessionLivePrefix+">") {
			j.refuse(RuleLiveMailSender, o.account, occupantName(o.Occupant), "it may send a session's live mail, which only %s does", occupantName(roleService))
		}
	}
}

func daemonAnswers(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.placed(natslayout.ClientsAccount) {
		if o.hasGrant && hears(o.grant, native.DaemonInboxPrefix+">") {
			j.refuse(RuleDaemonAnswers, o.account, occupantName(o.Occupant), "it hears the answers of daemons under %s", native.DaemonInboxPrefix)
		}
	}
}

func auditReports(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, a := range j.l.Accounts {
		if a.JetStream == nil {
			continue
		}
		name := natsgrant.AuditAccountSubject(natslayout.AccountWord(a.Name))
		if !slices.ContainsFunc(j.arrivals, func(x arrival) bool {
			return x.Stream != nil && x.From == a.Name && x.Account == natslayout.ClientsAccount && x.Stream.Subject == natsgrant.AuditSubject && x.Subject == name
		}) {
			j.refuse(RuleAuditReports, a.Name, name, "%s does not pass on the server's reports on its stores to %s under this name", a.Name, natslayout.ClientsAccount)
		}
	}
	for _, o := range j.occupants() {
		if !o.hasGrant {
			continue
		}
		for _, subject := range []string{natsgrant.AuditSubject, natsgrant.AuditAccountSubjects} {
			if o.Kind != natsgrant.KindAuditRead && hears(o.grant, subject) {
				j.refuse(RuleAuditReports, o.account, subject, "%s hears the server's reports, which hold the calls of others", occupantName(o.Occupant))
			}
			if publishes(o.grant, subject) {
				j.refuse(RuleAuditReports, o.account, subject, "%s may send what its reader takes for a report of the server", occupantName(o.Occupant))
			}
		}
	}
}

func catchupSessionImportAtNative(j *judge) {
	reached := func(subjects ...string) bool {
		return slices.ContainsFunc(subjects, func(subject string) bool {
			return slices.ContainsFunc(sessionServices, func(service sessionServiceRow) bool { return natsgrant.SubjectsOverlap(subject, service.calls) })
		})
	}
	calledFrom := func(account, subject string) bool {
		return slices.ContainsFunc(sessionServices, func(service sessionServiceRow) bool {
			return service.calls == subject && slices.Contains(service.callers, account)
		})
	}
	for _, x := range j.arrivals {
		switch {
		case x.Service != nil && reached(x.Subject):
			j.refuse(RuleCatchupSessionImport, x.From, x.Subject, "such a call crosses as a stream from the account of its caller to %s alone, so its reply address stays the caller's own", natslayout.ClientsAccount)
		case x.Stream == nil || !reached(x.Stream.Subject, x.Subject):
		case !calledFrom(x.From, x.Subject) || x.Account != natslayout.ClientsAccount || x.Subject != x.Stream.Subject:
			j.refuse(RuleCatchupSessionImport, x.Account, x.Subject, "it comes from %s and carries a call of a session or a program, which crosses whole and under its own name from the account of its caller to %s alone", x.From, natslayout.ClientsAccount)
		}
	}
}

var roleService = natslayout.Occupant{Kind: natsgrant.KindRoleService, User: natscred.RoleServiceUser}
