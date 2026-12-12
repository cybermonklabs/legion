//go:build natslive

// Eligibility: the context record in force, applied at its sequence; direct mail by subject; and
// the session contexts each copy names.

package protocol_test

import (
	"slices"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The state table "The rule in force", one row each: which record of a context's subject is in
// force, by the records stored there. A probe on the followed topic after the records shows whether
// the context takes copies, and the registration markers show which registration applied.
func TestTheRuleInForceDecidesEachCase(t *testing.T) {
	const sid, topic = "ses_a", "notifications.team.alpha"
	ctx := ctxID(1)
	record := func(kind protocol.RecordKind, topics ...string) protocol.ContextRecord {
		return protocol.ContextRecord{Kind: kind, Cut: 10, Scope: scope("INFRA"), Topics: topics}
	}
	registered := record(protocol.RecordRegistration, topic)
	registered.Cut = 0
	rows := []struct {
		name    string
		records []protocol.ContextRecord
		// want is the status in force, wantCut its cut, wantCopied whether the probe is copied, and
		// wantMarkers how many registration markers the records owe.
		want        listenerwire.FanoutContextStatus
		wantCut     uint64
		wantTopics  []string
		wantCopied  bool
		wantMarkers int
	}{
		{
			name:    "newest record a registration: in force",
			records: []protocol.ContextRecord{registered},
			want:    listenerwire.FanoutContextStatusRegistered, wantCut: 10, wantTopics: []string{topic}, wantCopied: true, wantMarkers: 1,
		},
		{
			name: "newest an owner retirement naming the record just before it: retired",
			records: []protocol.ContextRecord{
				registered,
				record(protocol.RecordFollow, topic, "notifications.team.beta"),
				{Kind: protocol.RecordOwnerRetirement, NamedSeq: 11},
			},
			want: listenerwire.FanoutContextStatusRetired, wantCut: 10, wantTopics: []string{topic, "notifications.team.beta"}, wantMarkers: 1,
		},
		{
			name: "newest an owner retirement naming an older record: void, the record before it in force",
			records: []protocol.ContextRecord{
				registered,
				record(protocol.RecordFollow, topic, "notifications.team.beta"),
				{Kind: protocol.RecordOwnerRetirement, NamedSeq: 10},
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCut: 10, wantTopics: []string{topic, "notifications.team.beta"}, wantCopied: true, wantMarkers: 1,
		},
		{
			name:    "newest a catch-up retirement: retired",
			records: []protocol.ContextRecord{registered, record(protocol.RecordRetirement, topic)},
			want:    listenerwire.FanoutContextStatusRetired, wantCut: 10, wantTopics: []string{topic}, wantMarkers: 1,
		},
		{
			name:    "a rewrite repeating the record in force: unchanged",
			records: []protocol.ContextRecord{registered, record(protocol.RecordRegistration, topic)},
			want:    listenerwire.FanoutContextStatusRegistered, wantCut: 10, wantTopics: []string{topic}, wantCopied: true, wantMarkers: 1,
		},
		{
			name: "no record: unknown",
			want: protocol.StatusUnknown,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{})
				markers := 0
				for i, rec := range row.records {
					seq := uint64(10 + i)
					result := step(t, p, contextSource(t, seq, sid, ctx, at(int(seq)), rec))
					if result.Unreadable != nil {
						t.Fatalf("record %d is unreadable: %v", seq, result.Unreadable)
					}
					markers += len(writesOf(result.Writes, protocol.WriteMarker))
				}
				got := p.State().Contexts[protocol.ContextKey{Session: sid, Context: ctx}]
				if got.Status != row.want || got.Cut != row.wantCut || !slices.Equal(got.Topics, row.wantTopics) {
					t.Errorf("in force: status %q, cut %d, topics %q; want %q, %d, %q", got.Status, got.Cut, got.Topics, row.want, row.wantCut, row.wantTopics)
				}
				if markers != row.wantMarkers {
					t.Errorf("the records owe %d registration markers, want %d", markers, row.wantMarkers)
				}
				probe := step(t, p, source(100, topic, at(100)))
				if copied := len(writesOf(probe.Writes, protocol.WriteCopy)) == 1; copied != row.wantCopied {
					t.Errorf("the probe on the followed topic is copied: %t, want %t", copied, row.wantCopied)
				}
			})
		})
	}
}

// A follow applies at its own sequence, with no later source to carry it: the state the owner's
// batch stores holds it as soon as the record is decided, and the next source on the topic, however
// long after, is copied.
func TestAQuietFollowAppliesWithNoLaterTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sid, topic = "ses_a", "notifications.team.alpha"
		ctx := ctxID(1)
		p := onePartition(t, protocol.Config{})
		step(t, p, registration(t, 1, sid, ctx, scope("INFRA")))
		step(t, p, contextSource(t, 2, sid, ctx, at(2), protocol.ContextRecord{
			Kind: protocol.RecordFollow, Cut: 1, Scope: scope("INFRA"), Topics: []string{topic},
		}))
		state := p.State()
		if state.Applied != (protocol.Position{StreamID: streamA, Seq: 2}) {
			t.Fatalf("the partition applied %+v, want the follow at 2", state.Applied)
		}
		if got := state.Contexts[protocol.ContextKey{Session: sid, Context: ctx}].Topics; !slices.Equal(got, []string{topic}) {
			t.Fatalf("the state after the quiet follow holds topics %q, want %q", got, topic)
		}
		later := step(t, p, source(9000, topic, at(86400)))
		if got := copiedTo(later.Writes, map[string]string{ctx: "c1"}); !slices.Equal(got, []string{sid + "/c1"}) {
			t.Fatalf("a source on the topic a day later is copied to %q, want the following context", got)
		}
	})
}

// An unfollow stops copies at its sequence and a later follow starts them again at its own, so the
// sources between the two reach no copy, and the copies owed before the unfollow stay owed.
func TestAnUnfollowAndAReFollowLeaveAGapWithNoCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sid, topic = "ses_a", "notifications.team.alpha"
		ctx := ctxID(1)
		p := onePartition(t, protocol.Config{})
		follow := func(seq uint64, kind protocol.RecordKind, topics ...string) protocol.Source {
			return contextSource(t, seq, sid, ctx, at(int(seq)), protocol.ContextRecord{Kind: kind, Cut: 1, Scope: scope("INFRA"), Topics: topics})
		}
		steps := []struct {
			src    protocol.Source
			copied bool
		}{
			{registration(t, 1, sid, ctx, scope("INFRA"), topic), false},
			{source(2, topic, at(2)), true},
			{follow(3, protocol.RecordUnfollow), false},
			{source(4, topic, at(4)), false},
			{source(5, topic, at(5)), false},
			{follow(6, protocol.RecordFollow, topic), false},
			{source(7, topic, at(7)), true},
		}
		for _, s := range steps {
			result := step(t, p, s.src)
			if copied := len(writesOf(result.Writes, protocol.WriteCopy)) > 0; copied != s.copied {
				t.Errorf("source %d (%s) is copied: %t, want %t", s.src.Seq, s.src.Subject, copied, s.copied)
			}
		}
	})
}

// A project-less direct message, notifications.agent._.<sid>, goes from its subject alone to every
// registered context of <sid> whose scope permits project-less mail, whatever its projects and
// follows, with no origin project; it reaches no context of a scope that permits nothing, no
// retired context, no other session's context, and no context of a session of another partition.
func TestAProjectlessDirectMessageReachesEveryContextOfItsSessionAndNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sid, other := sessionsOf(t, 0, 2, 2)
		elsewhere := sessionsOfOtherPartition(t, 0, 2)
		p, err := protocol.New(config(protocol.Config{}, 0, 2), protocol.State{})
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3", ctxID(4): "c4", ctxID(5): "c5", ctxID(6): "c6"}
		step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, sid, ctxID(2), scope("LEGION"), "notifications.team.>"))
		step(t, p, registration(t, 3, sid, ctxID(3), scope()))
		step(t, p, registration(t, 4, sid, ctxID(4), scope("INFRA")))
		step(t, p, contextSource(t, 5, sid, ctxID(4), at(5), protocol.ContextRecord{Kind: protocol.RecordRetirement, Cut: 4, Scope: scope("INFRA")}))
		step(t, p, registration(t, 6, other, ctxID(5), scope("INFRA"), "notifications.agent.>"))
		step(t, p, registration(t, 7, sid, ctxID(6), protocol.Scope{Scope: native.ProjectScopeReadNone, ReadOnly: true, Projects: []string{"INFRA"}}))

		result := step(t, p, source(10, contracts.AgentSubject(contracts.NoProject, sid), at(10)))
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{sid + "/c1", sid + "/c2", sid + "/c3"}) {
			t.Fatalf("the project-less direct message is copied to %q, want c1, c2 and c3 of its session", got)
		}
		for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
			if w.OriginProject != "" || w.OriginSubject != contracts.AgentSubject(contracts.NoProject, sid) {
				t.Errorf("the copy to %s names origin %q of project %q, want the stored subject and no project", names[w.Context], w.OriginSubject, w.OriginProject)
			}
		}
		away := step(t, p, source(11, contracts.AgentSubject(contracts.NoProject, elsewhere), at(11)))
		if len(away.Writes) != 0 {
			t.Fatalf("a project-less direct message of another partition's session owes %+v here, want nothing", away.Writes)
		}
	})
}

// Direct mail of a session under a project, notifications.agent.<project>.<sid>, goes from its
// subject alone to each registered context of <sid> whose scope sees the project, and to no
// follower of the subject in another session.
func TestADirectMessageReachesEachContextOfItsSessionWhoseScopeSeesItsProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3"}
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("LEGION")))
		step(t, p, registration(t, 3, "ses_b", ctxID(3), scope("INFRA"), "notifications.agent.>", "notifications.>"))
		result := step(t, p, source(10, contracts.AgentSubject("INFRA", "ses_a"), at(10)))
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{"ses_a/c1"}) {
			t.Fatalf("direct mail of ses_a under INFRA is copied to %q, want ses_a's INFRA context alone", got)
		}
		if w := writesOf(result.Writes, protocol.WriteCopy)[0]; w.OriginProject != "INFRA" {
			t.Errorf("the copy names origin project %q, want INFRA", w.OriginProject)
		}
	})
}

// Each copy names every context of its session that the same source is copied to, from the state
// at the source's own position, and a marker names none: two contexts that follow the topic before
// the source are named on both copies, a third that follows it only after the source is named on
// neither, and a context of another session is named on its own copy alone.
func TestEachCopyCarriesTheSessionContextsItsSourceIsCopiedToAndNoMarkerDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const topic = "notifications.team.alpha"
		p := onePartition(t, protocol.Config{})
		reg := step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), topic))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("INFRA"), topic))
		step(t, p, registration(t, 3, "ses_a", ctxID(3), scope("INFRA")))
		step(t, p, registration(t, 4, "ses_b", ctxID(4), scope("INFRA"), topic))
		result := step(t, p, source(10, topic, at(10)))
		step(t, p, contextSource(t, 11, "ses_a", ctxID(3), at(11), protocol.ContextRecord{Kind: protocol.RecordFollow, Cut: 3, Scope: scope("INFRA"), Topics: []string{topic}}))

		want := map[string][]string{
			ctxID(1): {ctxID(1), ctxID(2)},
			ctxID(2): {ctxID(1), ctxID(2)},
			ctxID(4): {ctxID(4)},
		}
		copies := writesOf(result.Writes, protocol.WriteCopy)
		if len(copies) != len(want) {
			t.Fatalf("the source owes %d copies, want %d", len(copies), len(want))
		}
		for _, w := range copies {
			if !slices.Equal(w.SessionContexts, want[w.Context]) {
				t.Errorf("the copy to %s/%s names session contexts %q, want %q", w.Session, w.Context, w.SessionContexts, want[w.Context])
			}
		}
		for _, w := range writesOf(reg.Writes, protocol.WriteMarker) {
			if w.SessionContexts != nil {
				t.Errorf("the %s marker names session contexts %q, want none", w.Marker, w.SessionContexts)
			}
			if w.Marker != native.MarkerRegistration || w.Source != (protocol.Position{StreamID: streamA, Seq: 1}) {
				t.Errorf("the registration owes marker %q for %+v, want a registration marker for its own record", w.Marker, w.Source)
			}
		}
	})
}

// Every decision of what a context's scope permits is the contracts' predicate the core is given,
// with the origin project's visibility from the reader it is given: a core missing either is
// refused; a predicate that permits nothing leaves direct mail, a project-less direct message, an
// agent input above the cut and a topic copied nowhere, each asked of it once with the context's
// approve-only flag and the copy's origin project, subject and that project's visibility; and under
// native.ScopePermits a topic of a public, a private and an unread project reaches a context of each
// scope as its rules say.
func TestEveryScopeDecisionIsTheGivenPredicates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if _, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, Visibility: testVisibility{}}, protocol.State{}); err == nil {
			t.Fatal("a core with no scope predicate was made")
		}
		if _, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits}, protocol.State{}); err == nil {
			t.Fatal("a core with no visibility reader was made")
		}
		type asked struct {
			approveOnly      bool
			project, subject string
			visibility       native.ProjectVisibility
		}
		var asks []asked
		denyAll := func(scope string, readOnly, approveOnly bool, projects []string, originProject, originSubject string, visibility native.ProjectVisibility) bool {
			asks = append(asks, asked{approveOnly, originProject, originSubject, visibility})
			return false
		}
		p := onePartition(t, protocol.Config{AgentInputAfter: &protocol.Position{StreamID: streamA, Seq: 1}, ScopePermits: denyAll})
		approving := scope("INFRA")
		approving.ApproveOnly = true
		step(t, p, registration(t, 1, "ses_a", ctxID(1), approving, "notifications.team.>"))
		sources := []asked{
			{true, "INFRA", contracts.AgentSubject("INFRA", "ses_a"), native.ProjectVisibilityPrivate},
			{true, "", contracts.AgentSubject(contracts.NoProject, "ses_a"), native.ProjectVisibilityUnknown},
			{true, "INFRA", agentInput(t, "infra", "ses_a"), native.ProjectVisibilityPrivate},
			{true, "", "notifications.team.alpha", native.ProjectVisibilityUnknown},
		}
		for i, s := range sources {
			asks = nil
			result := step(t, p, source(uint64(10+i), s.subject, at(10+i)))
			if copies := writesOf(result.Writes, protocol.WriteCopy); len(copies) != 0 {
				t.Errorf("%s is copied under a predicate that permits nothing", s.subject)
			}
			if !slices.Equal(asks, []asked{s}) {
				t.Errorf("%s asked the predicate %v, want once %v", s.subject, asks, s)
			}
		}

		settled := onePartition(t, protocol.Config{})
		scopes := []protocol.Scope{
			{Scope: native.ProjectScopePublic},
			{Scope: native.ProjectScopePerson, Projects: []string{privateProject}},
			{Scope: native.ProjectScopeNamed},
			{Scope: native.ProjectScopeReadPerson, ReadOnly: true, Projects: []string{publicProject, privateProject}},
		}
		for i, sc := range scopes {
			step(t, settled, registration(t, uint64(i+1), "ses_a", ctxID(i+1), sc, "notifications.dispatch.>", "notifications.team.>"))
		}
		names := map[string]string{ctxID(1): "public", ctxID(2): "person", ctxID(3): "named", ctxID(4): "read-person"}
		issue := func(project string) string {
			return "notifications.dispatch.issue." + project + "." + project + "-1.updated"
		}
		cases := []struct {
			subject string
			want    []string
		}{
			{issue(publicProject), []string{"ses_a/public"}},
			{issue(privateProject), []string{"ses_a/person"}},
			{issue(unreadProject), nil},
			{"notifications.team.alpha", []string{"ses_a/public", "ses_a/person", "ses_a/named"}},
		}
		for i, c := range cases {
			result := step(t, settled, source(uint64(10+i), c.subject, at(10+i)))
			if got := copiedTo(result.Writes, names); !slices.Equal(got, c.want) {
				t.Errorf("%s is copied to %q, want %q", c.subject, got, c.want)
			}
		}
	})
}

// sessionsOf is n session ids of partition among partitions.
func sessionsOf(t *testing.T, partition, partitions uint32, n int) (string, string) {
	t.Helper()
	var out []string
	for i := 0; len(out) < n; i++ {
		sid := "ses_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if native.FanoutPartition(sid, partitions) == partition {
			out = append(out, sid)
		}
	}
	return out[0], out[1]
}

// sessionsOfOtherPartition is a session id of a partition other than partition.
func sessionsOfOtherPartition(t *testing.T, partition, partitions uint32) string {
	t.Helper()
	for i := 0; ; i++ {
		sid := "ses_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if native.FanoutPartition(sid, partitions) != partition {
			return sid
		}
	}
}
