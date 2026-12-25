package protocol

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Class is what a source's subject alone says it is to fan-out.
type Class string

const (
	// ClassContextRecord is a context record, applied at its sequence.
	ClassContextRecord Class = "context_record"
	// ClassAuthorityChange is a repository authority change record, applied at its sequence.
	ClassAuthorityChange Class = "authority_change"
	// ClassAuthorityPass is an authority pass record, applied at its sequence.
	ClassAuthorityPass Class = "authority_pass"
	// ClassCutBarrier is the agent-input cut's barrier, which copies nothing.
	ClassCutBarrier Class = "cut_barrier"
	// ClassOwnRecord is a record fan-out writes itself: a copy or marker, a fence, the authority
	// index, a key of its state bucket or liveness bucket, a wake, a readiness report or a message on
	// an owner lane. It is never routed.
	ClassOwnRecord Class = "own_record"
	// ClassServiceRecord is another service's record that is no session's mail: a role mailbox's
	// copy, a dead letter, a transfer key, the sync record of envoy_context_records, catch-up's
	// visibility and witness records, a role lane, the listener's own lanes and direct-send receipts,
	// and the programs' GitHub API use. It is never routed.
	ClassServiceRecord Class = "service_record"
	// ClassCILane is the dedicated CI lane, never copied.
	ClassCILane Class = "ci_lane"
	// ClassDirect is direct mail of one session under a project, notifications.agent.<project>.<sid>
	// or the listener's notice notifications.envoy.notice.<project>.<sid>: every registered context
	// of the session whose scope sees the project.
	ClassDirect Class = "direct"
	// ClassProjectlessDirect is a project-less direct message, notifications.agent._.<sid>, the
	// listener's notice notifications.envoy.notice._.<sid> or the secrets broker's wake
	// notifications.envoy.brokerwake.<sid>: every registered context of the session whose scope
	// permits project-less mail, with no origin project.
	ClassProjectlessDirect Class = "projectless_direct"
	// ClassAgentInput is the daemon's agent-input family: direct mail of the session it addresses,
	// above the cut, in each context whose scope sees the token's project.
	ClassAgentInput Class = "agent_input"
	// ClassAgentInputMalformed is a subject under the family's prefix that does not parse: copied
	// nowhere.
	ClassAgentInputMalformed Class = "agent_input_malformed"
	// ClassSenderNotice is a role-service sender notice,
	// notifications.envoy.kept.session.<project>.<sid>: direct mail of the session in each of its
	// contexts, whatever the context's scope.
	ClassSenderNotice Class = "sender_notice"
	// ClassGitHub is a repository's event, decided by the repository authority rule.
	ClassGitHub Class = "github"
	// ClassMergeState is the merge-state copy of a pull request that names one session,
	// notifications.github._._.merge_state.<sid>.<owner>.<repo>.<n>: decided by the repository
	// authority rule, under the key its owner and name tokens select and the repository its event
	// names, for each registered context of that session, and never by a follow.
	ClassMergeState Class = "merge_state"
	// ClassTopic is every other notification: each registered context whose scope sees its project
	// and whose accepted topics hold it.
	ClassTopic Class = "topic"
	// ClassMark is an owner's mark of a session, notifications.envoy.mark.owner.<owner>.<sid>: decided
	// at its own position as a WriteMark, which sets its session's mark view pending.
	ClassMark Class = "mark"
	// ClassUnroutable is a subject no row names, or one a row names whose form it does not take:
	// copied nowhere.
	ClassUnroutable Class = "unroutable"
)

// Classification is what Classify reads from a subject.
type Classification struct {
	Class Class
	// Family is the row that named the subject, as the pattern naming all of its family.
	Family string
	// Session is the session a context record, direct mail, agent input, a sender notice or a
	// merge-state copy names.
	Session string
	// Context is the context a context record names.
	Context string
	// Project is the origin project of direct mail, agent input, a sender notice and a topic; empty
	// for a subject of no project.
	Project string
	// Key is a GitHub source's or an authority change record's repository key, <owner>.<repo> in the
	// GitHub producers' lower-case encoding, and a mark's owner and session, <owner>.<sid>, as its
	// subject names them.
	Key string
	// Reason is why an agent-input subject is malformed, or a row did not take a subject's form.
	Reason string
}

// classRow reads the subjects of one family: family is the pattern naming all of it, and read is
// handed the subject and the tokens after the family's literal prefix.
type classRow struct {
	family string
	read   func(subject string, rest []string) Classification
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func classOnly(class Class) func(string, []string) Classification {
	return func(string, []string) Classification { return Classification{Class: class} }
}

func unroutable(reason string) Classification {
	return Classification{Class: ClassUnroutable, Reason: reason}
}

// topicOf is a topic of the project contracts.SubjectProject reads from subject, empty for none.
func topicOf(subject string, _ []string) Classification {
	project, _, ok := contracts.SubjectProject(subject)
	if !ok || project == contracts.NoProject {
		project = ""
	}
	return Classification{Class: ClassTopic, Project: project}
}

// classRows is one row for each family a source, a mailbox record or a native control record can
// arrive on. No two rows overlap, and every family of native.Families,
// contracts.SubjectProjectFamilies and bus.StreamCarriedSubjects lies under exactly one
// (classify_live_test.go). A subject under no row is copied nowhere.
var classRows = []classRow{
	// Fan-out's copies and markers, and the role service's role copies.
	{native.SessionMailboxPrefix + ">", classOnly(ClassOwnRecord)},
	{native.RoleMailboxPrefix + ">", classOnly(ClassServiceRecord)},
	{native.MailboxFencePrefix + ">", classOnly(ClassOwnRecord)},
	// A context's head, and the bucket's sync record, which a reader of envoy_context_records writes
	// to learn that the bucket's source has passed it: it holds no context's state and is never
	// routed.
	{native.ContextPrefix + ">", func(_ string, rest []string) Classification {
		if len(rest) == 1 && rest[0] == native.ContextSyncToken {
			return Classification{Class: ClassServiceRecord}
		}
		if len(rest) != 2 || !native.ValidNativeSessionID(rest[0]) || !native.ValidContextID(rest[1]) {
			return unroutable("a context subject is <sid>.<ctx>")
		}
		return Classification{Class: ClassContextRecord, Session: rest[0], Context: rest[1]}
	}},
	{native.AuthorityRecordPrefix + ">", func(_ string, rest []string) Classification {
		if len(rest) != 2 {
			return unroutable("an authority subject is <owner>.<repo>")
		}
		return Classification{Class: ClassAuthorityChange, Key: rest[0] + "." + rest[1]}
	}},
	{native.AuthorityPassSubject, classOnly(ClassAuthorityPass)},
	// The authority index changes no partition's state: a core applies each key's record and each
	// pass record at its own sequence, and a read that goes back in time reaches the index by the
	// sequence a pass record names, never by its place in the stream.
	{native.AuthorityIndexSubject, classOnly(ClassOwnRecord)},
	{native.CopyFencePrefix + ">", classOnly(ClassOwnRecord)},
	// A partition owner's retirement requests, which catch-up reads and fan-out never copies.
	{native.RetirePrefix + ">", classOnly(ClassOwnRecord)},
	// An owner's marks, of the owner form alone (native.ParseMarkSubject), and the owner lanes, which
	// fan-out answers on: its own record, never a writer's lane.
	{native.MarkOwnerPrefix + ">", func(subject string, _ []string) Classification {
		owner, sid, err := native.ParseMarkSubject(subject)
		if err != nil {
			return unroutable(err.Error())
		}
		return Classification{Class: ClassMark, Session: sid, Key: owner + "." + sid}
	}},
	{native.OwnerWakePrefix + ">", classOnly(ClassOwnRecord)},
	{native.CatchupVisibilitySubject, classOnly(ClassServiceRecord)},
	{native.CatchupWitnessSubject, classOnly(ClassServiceRecord)},
	{native.DeadLetterPrefix + ">", classOnly(ClassServiceRecord)},
	{native.AgentInputCutSubject, classOnly(ClassCutBarrier)},
	// The keys of fan-out's state and liveness buckets, and the move tool's transfer keys, which
	// fan-out never reads.
	{"$KV." + topology.FanoutStateBucket + ".>", classOnly(ClassOwnRecord)},
	{"$KV." + topology.FanoutLivenessBucket + ".>", classOnly(ClassOwnRecord)},
	{"$KV." + native.TransfersBucket + ".>", classOnly(ClassServiceRecord)},
	// The kept lane: the role service's sender notices, by this subject family alone, and the
	// listener's kept role messages and cursors.
	{bus.KeptTopicPrefix + ">", func(_ string, rest []string) Classification {
		if rest[0] != "session" {
			return Classification{Class: ClassServiceRecord}
		}
		if len(rest) != 3 || !projectKey.MatchString(rest[1]) || !native.ValidNativeSessionID(rest[2]) {
			return unroutable("a sender notice is notifications.envoy.kept.session.<project>.<sid>")
		}
		return Classification{Class: ClassSenderNotice, Project: rest[1], Session: rest[2]}
	}},
	// The listener's notice to a session and the secrets broker's wake of one, each direct mail of
	// the session its subject names and never a topic, read by native's parsers.
	{native.NoticePrefix + ">", func(subject string, _ []string) Classification {
		project, sid, ok := native.ParseNoticeSubject(subject)
		switch {
		case !ok:
			return unroutable("a notice is notifications.envoy.notice.<project>.<sid>")
		case project == contracts.NoProject:
			return Classification{Class: ClassProjectlessDirect, Session: sid}
		}
		return Classification{Class: ClassDirect, Session: sid, Project: project}
	}},
	{native.BrokerWakePrefix + ">", func(subject string, _ []string) Classification {
		sid, ok := native.ParseBrokerWakeSubject(subject)
		if !ok {
			return unroutable("the broker's wake is notifications.envoy.brokerwake.<sid>")
		}
		return Classification{Class: ClassProjectlessDirect, Session: sid}
	}},
	{bus.ExceptionTopicPrefix + ">", classOnly(ClassServiceRecord)},
	{bus.SessionResumeSubjectPrefix + ">", classOnly(ClassServiceRecord)},
	{bus.TakeoverSubjectPrefix + ">", classOnly(ClassServiceRecord)},
	// The listener's direct-send receipts (bus.RecordDirectSendOrigin, RecordDirectSendHandling),
	// which only the listener reads back, and each program's GitHub API use (githubrateevents), a
	// reader's lane outside every session consumer's filter (bus.StreamSubjects): no session's mail.
	{bus.DirectSendReceiptPrefix + ">", classOnly(ClassServiceRecord)},
	{contracts.GithubRateTopicPrefix + ">", classOnly(ClassServiceRecord)},
	{"notifications.ci.>", classOnly(ClassCILane)},
	// One session's direct mail, under a project or under none.
	{contracts.AgentTopicPrefix + ">", func(_ string, rest []string) Classification {
		if len(rest) != 2 || !native.ValidNativeSessionID(rest[1]) {
			return unroutable("direct mail is notifications.agent.<project>.<sid>")
		}
		switch {
		case rest[0] == contracts.NoProject:
			return Classification{Class: ClassProjectlessDirect, Session: rest[1]}
		case projectKey.MatchString(rest[0]):
			return Classification{Class: ClassDirect, Session: rest[1], Project: rest[0]}
		}
		return unroutable("direct mail names a project key or the project-less token")
	}},
	// The Legion daemon's lanes: its agent-input family, the wake lanes fan-out and the listener
	// publish, and every other lane a topic.
	{"notifications.legion.>", func(subject string, rest []string) Classification {
		switch parse := native.ParseAgentInputSubject(subject); parse.Class {
		case native.AgentInputInFamily:
			return Classification{Class: ClassAgentInput, Session: parse.Input.Session, Project: parse.Input.Project}
		case native.AgentInputMalformed:
			return Classification{Class: ClassAgentInputMalformed, Reason: parse.Reason}
		}
		if rest[len(rest)-1] == "wake" && len(rest) <= 2 {
			return Classification{Class: ClassOwnRecord}
		}
		return topicOf(subject, rest)
	}},
	// A private project's wake lane, which fan-out publishes.
	{"private.*.notifications.legion.*.wake", classOnly(ClassOwnRecord)},
	// A repository's events, and among them the merge-state copy that names one session, which
	// native's parser tells apart before any follow could match it. A merge-state copy's owner and
	// name tokens after its session select its authority key; the repository it is judged by is its
	// event's own (eventRepository). Owner and name tokens that are both _ name no repository.
	{"notifications.github.>", func(subject string, rest []string) Classification {
		class, owner, repo, sid := ClassGitHub, "", "", ""
		mergeOwner, mergeRepo, _, mergeSid, merge := native.ParseMergeStateSubject(subject)
		switch {
		case merge:
			class, owner, repo, sid = ClassMergeState, mergeOwner, mergeRepo, mergeSid
		case len(rest) < 2 || (rest[0] == "_" && rest[1] == "_"):
			return unroutable("a repository's event names its owner and repository")
		default:
			owner, repo = rest[0], rest[1]
		}
		authority, err := native.RepositoryAuthoritySubject(owner, repo)
		if err != nil {
			return unroutable(err.Error())
		}
		return Classification{Class: class, Session: sid, Key: strings.TrimPrefix(authority, native.AuthorityRecordPrefix)}
	}},
	{bus.DispatchTopicPrefix + ">", topicOf},
	// A role's lane, which the stream does not carry: role mail travels through the role service.
	{contracts.RoleTopicPrefix + ">", classOnly(ClassServiceRecord)},
	{"notifications.slack.>", topicOf},
	{"notifications.ghostwispr.>", topicOf},
	{"notifications.whatsapp.>", topicOf},
	{"notifications.team.>", topicOf},
}

// Families is the family of each classification row, as the pattern naming all of it, in the
// rows' order. Each call returns a fresh slice.
func Families() []string {
	families := make([]string, len(classRows))
	for i, row := range classRows {
		families[i] = row.family
	}
	return families
}

// Classify reads what subject is to fan-out, from the subject alone: the row of the one family it
// lies under, or ClassUnroutable under none.
func Classify(subject string) Classification {
	for _, row := range classRows {
		if !bus.SubjectContains(row.family, subject) {
			continue
		}
		var rest []string
		if prefix, wildcard := strings.CutSuffix(row.family, ">"); wildcard {
			rest = strings.Split(subject[len(prefix):], ".")
		}
		c := row.read(subject, rest)
		c.Family = row.family
		return c
	}
	return unroutable("no row names the subject")
}
