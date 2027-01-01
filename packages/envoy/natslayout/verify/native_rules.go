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
	RuleSessionHearing       Rule = "session-hearing"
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
		for _, subject := range j.reachedStores(o.grant) {
			if !slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return subjectUnder(subject, i.Subject) }) {
				j.refuse(RuleRightWithoutCrossing, a.Name, subject, "%s may send it, and nothing carries it to the store", occupantName(o.Occupant))
			}
		}
	}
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

const serversServiceReplies = "_R_"

func writesAndAnswers(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.occupants() {
		if !o.hasGrant {
			continue
		}
		reached := j.reachedStores(o.grant)
		for _, x := range j.arrivals {
			if x.Service != nil && x.From == o.account && j.jetStream(x.Account) && publishes(o.grant, x.Subject) {
				reached = append(reached, x.Subject)
			}
		}
		written := slices.IndexFunc(reached, func(subject string) bool { return !readsAlone(subject) })
		if written < 0 {
			continue
		}
		for _, entry := range o.grant.Publish {
			if first, _, _ := strings.Cut(entry, "."); strings.HasPrefix(first, "_INBOX") || slices.Contains([]string{serversServiceReplies, "*", ">"}, first) {
				j.refuse(RuleWritesAndAnswers, o.account, entry, "%s answers there and also sends %s to a store, so who asks it could aim the answer at the store", occupantName(o.Occupant), reached[written])
			}
		}
	}
}

func sessionServerCall(j *judge) {
	if !j.onNewServers() {
		return
	}
	for _, o := range j.placed(natslayout.SessionAccount) {
		for _, entry := range o.grant.Publish {
			allowed := natsgrant.Permissions{Publish: []string{entry}, PublishDeny: o.grant.PublishDeny}
			if publishes(allowed, "$JS.>") || publishes(allowed, "$SYS.>") {
				j.refuse(RuleSessionServerCall, o.account, entry, "%s may ask the server itself, whose answer could leave %s by the streams of the sessions' calls", occupantName(o.Occupant), o.account)
			}
		}
	}
	a := j.account(natslayout.SessionAccount)
	if a == nil {
		return
	}
	if a.JetStream != nil {
		j.refuse(RuleSessionServerCall, a.Name, strings.Join(a.JetStream.Streams, ", "), "the sessions' account has stores, and the server answers a session's call on them")
	}
	for _, i := range a.ServiceImports {
		j.refuse(RuleSessionServerCall, a.Name, i.Subject, "the sessions' account takes no service, this one is from %s", i.From)
	}
}

var sessionServices = []struct {
	login          natslayout.Occupant
	calls, answers string
}{
	{natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}, bus.CatchupSessionSubjects, native.SessionInboxPrefix + "*.*." + native.CatchupReplyToken + ".>"},
	{roleService, native.RoleServicePrefix + "*.session.>", native.SessionInboxPrefix + "*.*." + native.RoleReplyToken + ".>"},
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

func sessionHearing(j *judge) {
	if !j.onNewServers() {
		return
	}
	a := j.account(natslayout.SessionAccount)
	if a == nil {
		return
	}
	var heard []string
	for _, e := range a.ServiceExports {
		heard = append(heard, e.Subject)
	}
	for _, i := range a.StreamImports {
		heard = append(heard, i.LocalSubject())
	}
	for _, o := range j.placed(a.Name) {
		own := ""
		for _, entry := range o.grant.Subscribe {
			subject, _, _ := strings.Cut(entry, " ")
			for _, pattern := range heard {
				meet, ok := natsgrant.SubjectsMeet(subject, pattern)
				at := slices.Index(strings.Split(pattern, "."), "*")
				if !ok || at < 0 {
					continue
				}
				switch session := strings.Split(meet, ".")[at]; {
				case own == "" && session != "*":
					own = session
				case session != own:
					j.refuse(RuleSessionHearing, a.Name, entry, "%s hears %s of more than one session", occupantName(o.Occupant), pattern)
				}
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
			case x.Account != natslayout.SessionAccount || x.From != natslayout.ClientsAccount || x.Subject != answer:
				j.refuse(RuleSessionAnswer, x.From, x.Subject, "only %s offers %s, whole, and only to %s", natslayout.SessionAccount, answer, natslayout.ClientsAccount)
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
		if o.hasGrant && !j.dispatch(o.Occupant) && hears(o.grant, native.DaemonInboxPrefix+">") {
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
	var calls []string
	for _, service := range sessionServices {
		calls = append(calls, service.calls)
	}
	reached := func(subjects ...string) bool {
		return slices.ContainsFunc(subjects, func(subject string) bool {
			return slices.ContainsFunc(calls, func(call string) bool { return natsgrant.SubjectsOverlap(subject, call) })
		})
	}
	for _, x := range j.arrivals {
		switch {
		case x.Service != nil && reached(x.Subject):
			j.refuse(RuleCatchupSessionImport, x.From, x.Subject, "a session's call crosses as a stream from %s to %s alone, so its reply address stays the session's own", natslayout.SessionAccount, natslayout.ClientsAccount)
		case x.Stream == nil || !reached(x.Stream.Subject, x.Subject):
		case x.From != natslayout.SessionAccount || x.Account != natslayout.ClientsAccount || x.Subject != x.Stream.Subject || !slices.Contains(calls, x.Subject):
			j.refuse(RuleCatchupSessionImport, x.Account, x.Subject, "it comes from %s and carries a session's call, which crosses whole and under its own name from %s to %s alone", x.From, natslayout.SessionAccount, natslayout.ClientsAccount)
		}
	}
}

var roleService = natslayout.Occupant{Kind: natsgrant.KindRoleService, User: natscred.RoleServiceUser}
