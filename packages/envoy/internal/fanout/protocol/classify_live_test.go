//go:build natslive

// Classification by subject alone: one row for each family a source can arrive on, fan-out's own
// records never routed, and the kept session family the only sender notice.

package protocol_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Every family that names a source, a mailbox record or a native control record, from the three
// lists that hold them (native.Families, contracts.SubjectProjectFamilies and
// bus.StreamCarriedSubjects), lies under exactly one row of the core's classification, so a family
// one of them gains fails here until it has a row.
func TestEverySubjectFamilyHasAClassificationRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rows := protocol.Families()
		if len(rows) == 0 {
			t.Fatal("the classification has no row")
		}
		lists := map[string][]string{
			"native.Families":                  native.Families(),
			"contracts.SubjectProjectFamilies": contracts.SubjectProjectFamilies(),
			"bus.StreamCarriedSubjects":        bus.StreamCarriedSubjects(),
		}
		for list, families := range lists {
			for _, family := range families {
				var under []string
				for _, row := range rows {
					if bus.SubjectContains(row, family) {
						under = append(under, row)
					}
				}
				if len(under) != 1 {
					t.Errorf("%s's family %s lies under %d classification rows %q, want exactly one", list, family, len(under), under)
				}
			}
		}
	})
}

// Each row decides its family's subjects: the class, and the session, context, project or key a
// subject names, from the subject alone.
func TestEachClassificationRowDecidesItsSubjects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sid := "ses_a"
		ctx := ctxID(1)
		mustSubject := func(subject string, err error) string {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			return subject
		}
		cases := []struct {
			subject string
			want    protocol.Classification
		}{
			{mustSubject(native.ContextSubject(sid, ctx)), protocol.Classification{Class: protocol.ClassContextRecord, Session: sid, Context: ctx}},
			{native.ContextSyncSubject, protocol.Classification{Class: protocol.ClassServiceRecord}},
			{mustSubject(native.RepositoryAuthoritySubject("Acme", "a.b")), protocol.Classification{Class: protocol.ClassAuthorityChange, Key: "acme.a_b"}},
			{native.AuthorityPassSubject, protocol.Classification{Class: protocol.ClassAuthorityPass}},
			{native.AuthorityIndexSubject, protocol.Classification{Class: protocol.ClassOwnRecord}},
			{native.AgentInputCutSubject, protocol.Classification{Class: protocol.ClassCutBarrier}},
			{mustSubject(native.SessionMailboxSubject(sid, ctx)), protocol.Classification{Class: protocol.ClassOwnRecord}},
			{native.MailboxFenceSubject(3), protocol.Classification{Class: protocol.ClassOwnRecord}},
			{native.CopyFenceSubject(3), protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"$KV." + topology.FanoutStateBucket + ".checkpoint.3", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"$KV." + topology.FanoutLivenessBucket + ".3", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"notifications.legion.wake", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"notifications.legion.infra.wake", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"private.INFRA.notifications.legion.infra.wake", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{mustSubject(native.RoleMailboxSubject("INFRA", "reviewer")), protocol.Classification{Class: protocol.ClassServiceRecord}},
			{mustSubject(native.DeadLetterSubject(sid, ctx)), protocol.Classification{Class: protocol.ClassServiceRecord}},
			{native.CatchupVisibilitySubject, protocol.Classification{Class: protocol.ClassServiceRecord}},
			{native.CatchupWitnessSubject, protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"$KV." + native.TransfersBucket + "." + sid, protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"notifications.envoy.kept.role.INFRA.reviewer", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"notifications.envoy.resume.ses_a", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"notifications.envoy.takeover.reviewer.ses_a.ses_b.1", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"notifications.envoy.exceptions.notifications.agent.INFRA.ses_a", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{contracts.GithubRateSubject(contracts.GithubRateScopeApp, "7", ""), protocol.Classification{Class: protocol.ClassServiceRecord}},
			{bus.DirectSendReceiptPrefix + "origin." + sid + ".msg-1.1", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{native.MarkOwnerPrefix + "owner-a." + sid, protocol.Classification{Class: protocol.ClassMark, Session: sid, Key: "owner-a." + sid}},
			{native.OwnerWakePrefix + "owner-a", protocol.Classification{Class: protocol.ClassOwnRecord}},
			{"notifications.role.INFRA.reviewer", protocol.Classification{Class: protocol.ClassServiceRecord}},
			{"notifications.ci.run.42", protocol.Classification{Class: protocol.ClassCILane}},
			{contracts.AgentSubject("INFRA", sid), protocol.Classification{Class: protocol.ClassDirect, Session: sid, Project: "INFRA"}},
			{contracts.AgentSubject(contracts.NoProject, sid), protocol.Classification{Class: protocol.ClassProjectlessDirect, Session: sid}},
			{"notifications.agent." + sid, protocol.Classification{Class: protocol.ClassUnroutable}},
			{agentInput(t, "infra", sid), protocol.Classification{Class: protocol.ClassAgentInput, Session: sid, Project: "INFRA"}},
			{"notifications.legion.infra.input.v1." + sid, protocol.Classification{Class: protocol.ClassAgentInputMalformed, Reason: native.AgentInputMalformedTokenCount}},
			{"notifications.legion.infra.state", protocol.Classification{Class: protocol.ClassTopic, Project: "INFRA"}},
			{"notifications.envoy.kept.session.INFRA." + sid, protocol.Classification{Class: protocol.ClassSenderNotice, Session: sid, Project: "INFRA"}},
			{"notifications.envoy.kept.session.INFRA", protocol.Classification{Class: protocol.ClassUnroutable}},
			{native.BrokerWakePrefix + sid, protocol.Classification{Class: protocol.ClassProjectlessDirect, Session: sid}},
			{native.BrokerWakePrefix + sid + ".extra", protocol.Classification{Class: protocol.ClassUnroutable}},
			{native.NoticePrefix + "INFRA." + sid, protocol.Classification{Class: protocol.ClassDirect, Session: sid, Project: "INFRA"}},
			{native.NoticePrefix + "_." + sid, protocol.Classification{Class: protocol.ClassProjectlessDirect, Session: sid}},
			{native.NoticePrefix + "infra." + sid, protocol.Classification{Class: protocol.ClassUnroutable}},
			{"notifications.github.Acme.A_B.push", protocol.Classification{Class: protocol.ClassGitHub, Key: "acme.a_b"}},
			{"notifications.github._._.merge_state." + sid + ".Acme.A_B.7", protocol.Classification{Class: protocol.ClassMergeState, Session: sid, Key: "acme.a_b"}},
			{"notifications.github._._.merge_state.pr.acme.widget.7", protocol.Classification{Class: protocol.ClassMergeState, Session: "pr", Key: "acme.widget"}},
			{"notifications.github._._.push", protocol.Classification{Class: protocol.ClassUnroutable}},
			{"notifications.github.acme", protocol.Classification{Class: protocol.ClassUnroutable}},
			{"notifications.dispatch.issue.INFRA.INFRA-12.updated", protocol.Classification{Class: protocol.ClassTopic, Project: "INFRA"}},
			{"notifications.dispatch.server.started", protocol.Classification{Class: protocol.ClassTopic}},
			{"notifications.team.deploy-squad", protocol.Classification{Class: protocol.ClassTopic}},
			{"notifications.slack.C123.message", protocol.Classification{Class: protocol.ClassTopic}},
			{"notifications.unheard.of", protocol.Classification{Class: protocol.ClassUnroutable}},
		}
		for _, c := range cases {
			got := protocol.Classify(c.subject)
			got.Family, got.Reason = "", reasonOnly(got, c.want)
			if got != c.want {
				t.Errorf("Classify(%s) = %+v, want %+v", c.subject, got, c.want)
			}
		}
	})
}

// The session a context record, direct mail under a project or under none, a sender notice, the
// broker's wake and the listener's notice name is a session of the native path, whose contexts
// take what fan-out copies: an id of native.NativeSessionIDMaxBytes bytes, past the legacy path's
// bound, is read as the subject's session, and an id a byte longer leaves the subject unroutable.
func TestTheSessionASubjectNamesIsASessionOfTheNativePath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		subjects := func(sid string) []string {
			return []string{
				native.ContextPrefix + sid + "." + ctxID(1),
				contracts.AgentSubject("INFRA", sid),
				contracts.AgentSubject(contracts.NoProject, sid),
				"notifications.envoy.kept.session.INFRA." + sid,
				native.BrokerWakePrefix + sid,
				native.NoticePrefix + "INFRA." + sid,
			}
		}
		widest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
		for _, subject := range subjects(widest) {
			if got := protocol.Classify(subject); got.Class == protocol.ClassUnroutable || got.Session != widest {
				t.Errorf("a subject of %s naming a session of %d bytes is classed %s naming a session of %d bytes, want that session", got.Family, len(widest), got.Class, len(got.Session))
			}
		}
		past := widest + "s"
		for _, subject := range subjects(past) {
			if got := protocol.Classify(subject); got.Class != protocol.ClassUnroutable {
				t.Errorf("a subject of %s naming a session of %d bytes is classed %s, want %s", got.Family, len(past), got.Class, protocol.ClassUnroutable)
			}
		}
	})
}

// reasonOnly keeps a malformed agent input's reason, which the case names, and drops every other.
func reasonOnly(got, want protocol.Classification) string {
	if want.Reason != "" {
		return got.Reason
	}
	return ""
}

// A context that follows every subject a session may name and every subject at all, of a scope that
// sees the project, gets no copy of anything fan-out writes itself: its copies and markers, both
// fences, the authority index, the keys of its state and liveness buckets, and its wakes and
// readiness reports. A topic source beside them is copied, so the context would have taken them.
func TestFanoutsOwnRecordsAreNeverRoutedAsSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		sid, ctx := "ses_a", ctxID(1)
		step(t, p, registration(t, 1, sid, ctx, scope("INFRA"), ">", "notifications.>", "$KV.>", "private.>"))
		own := []string{
			mailbox(t, sid, ctx),
			native.MailboxFenceSubject(0),
			native.CopyFenceSubject(0),
			native.AuthorityIndexSubject,
			"$KV." + topology.FanoutStateBucket + ".owner.0",
			"$KV." + topology.FanoutStateBucket + ".checkpoint.0",
			"$KV." + topology.FanoutStateBucket + ".context." + sid + "." + ctx,
			"$KV." + topology.FanoutStateBucket + ".authority.0.INFRA",
			"$KV." + topology.FanoutLivenessBucket + ".0",
			"notifications.legion.wake",
			"notifications.legion.infra.wake",
			"private.INFRA.notifications.legion.infra.wake",
		}
		seq := uint64(10)
		for _, subject := range own {
			seq++
			result := step(t, p, source(seq, subject, at(int(seq))))
			if result.Class != protocol.ClassOwnRecord {
				t.Errorf("%s is classed %s, want %s", subject, result.Class, protocol.ClassOwnRecord)
			}
			if len(result.Writes) != 0 {
				t.Errorf("fan-out's own %s owes %d writes, want none: %+v", subject, len(result.Writes), result.Writes)
			}
		}
		control := step(t, p, source(seq+1, "notifications.team.deploy-squad", at(int(seq+1))))
		if got := copiedTo(control.Writes, nil); !slices.Equal(got, []string{sid + "/" + ctx}) {
			t.Fatalf("a topic source beside them is copied to %q, want the following context", got)
		}
	})
}

// The dedicated CI lane is never copied, to a follower of it or of every notification.
func TestTheCILaneIsNeverCopied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), "notifications.>", "notifications.ci.>"))
		result := step(t, p, source(2, "notifications.ci.run.INFRA.42", at(2)))
		if result.Class != protocol.ClassCILane || len(result.Writes) != 0 {
			t.Fatalf("a CI lane source is classed %s with %d writes, want %s and none", result.Class, len(result.Writes), protocol.ClassCILane)
		}
	})
}

// A notice's body and publisher headers cannot redirect it from its kept-session subject.
func TestOnlyTheKeptSessionFamilyIsASenderNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		sender := "ses_sender"
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3"}
		step(t, p, registration(t, 1, sender, ctxID(1), scope("INFRA"), "notifications.team.>"))
		step(t, p, registration(t, 2, sender, ctxID(2), scope("LEGION"), "notifications.team.>"))
		step(t, p, registration(t, 3, "ses_other", ctxID(3), scope("INFRA"), "notifications.team.>"))

		notice := source(10, "notifications.envoy.kept.session.INFRA."+sender, at(10))
		notice.Data = fanouttest.SenderNotice(t, "ses_other")
		notice.Header = map[string][]string{native.HeaderOriginSubject: {contracts.AgentSubject("INFRA", "ses_other")}}
		got := step(t, p, notice)
		if got.Unreadable != nil {
			t.Fatalf("a valid sender notice was refused: %v", got.Unreadable)
		}
		if got.Class != protocol.ClassSenderNotice {
			t.Fatalf("the notice is classed %s, want %s", got.Class, protocol.ClassSenderNotice)
		}
		if to := copiedTo(got.Writes, names); !slices.Equal(to, []string{sender + "/c1", sender + "/c2"}) {
			t.Fatalf("the notice is copied to %q, want each context of its sender", to)
		}
		for _, w := range writesOf(got.Writes, protocol.WriteCopy) {
			if w.OriginProject != "INFRA" {
				t.Errorf("the notice's copy to %s has origin project %q, want INFRA", names[w.Context], w.OriginProject)
			}
		}

		noticeHeader := map[string][]string{"Envoy-Notice": {"kept"}, "Nats-Msg-Id": {"envoy-role-notice:1"}}
		noticeBody := notice.Data
		lookAlikes := []protocol.Source{
			{StreamID: streamA, Seq: 11, Subject: contracts.AgentSubject("INFRA", sender), StoredAt: at(11), Header: noticeHeader, Data: noticeBody},
			{StreamID: streamA, Seq: 12, Subject: "notifications.team.kept", StoredAt: at(12), Header: noticeHeader, Data: noticeBody},
			{StreamID: streamA, Seq: 13, Subject: "notifications.envoy.kept.role.INFRA.reviewer", StoredAt: at(13), Header: noticeHeader, Data: noticeBody},
			{StreamID: streamA, Seq: 14, Subject: "notifications.envoy.kept.session.INFRA", StoredAt: at(14), Header: noticeHeader, Data: noticeBody},
			{StreamID: streamA, Seq: 15, Subject: "notifications.envoy.kept.session.INFRA." + sender + ".extra", StoredAt: at(15), Header: noticeHeader, Data: noticeBody},
		}
		for _, src := range lookAlikes {
			result := step(t, p, src)
			if result.Class == protocol.ClassSenderNotice {
				t.Errorf("%s with a notice's header and body is classed a sender notice", src.Subject)
			}
		}
	})
}
