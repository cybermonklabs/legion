package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
)

func overlapTopics() []string {
	topics := []string{"notifications.dispatch.issue.K-0.>", contracts.RoleTopicPrefix + "legion-controller"}
	for i := range 400 {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.K-0.t%04d-%s", i, strings.Repeat("x", 270)))
	}
	for i := range 50 {
		topics = append(topics, fmt.Sprintf("notifications.team.uncovered-%04d.%s", i, strings.Repeat("y", 270)))
	}
	return topics
}

func requireMatchesEvery(t *testing.T, what string, view, registered []string) {
	t.Helper()
	for _, topic := range registered {
		if !slices.ContainsFunc(view, func(pattern string) bool { return bus.SubjectContains(pattern, topic) }) {
			t.Fatalf("%s holds %d topics, and none of them matches %s, one of the %d registered", what, len(view), topic, len(registered))
		}
	}
	for _, topic := range view {
		if !slices.Contains(registered, topic) {
			t.Fatalf("%s holds %s, which the session never registered", what, topic)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEarlierBuildReadsAChunkedRecordAsTheSameSession(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	registered := overlapTopics()
	if _, err := reg.Upsert(Interest{SessionID: "ses_overlap", MachineID: "m1", Dir: "/overlap"}, registered); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	head, err := rawInterests(t, conn).Get("ses_overlap")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest", head.Value())
	}
	var earlier Interest
	if err := json.Unmarshal(head.Value(), &earlier); err != nil {
		t.Fatalf("an earlier build's decode of the manifest: %v, want the session", err)
	}
	if earlier.SessionID != "ses_overlap" || earlier.MachineID != "m1" || earlier.Dir != "/overlap" || earlier.UpdatedAt == 0 {
		t.Fatalf("an earlier build reads the manifest as %+v, want ses_overlap on m1 in /overlap with its update time", earlier)
	}
	requireMatchesEvery(t, "an earlier build's view", earlier.Topics, registered)
	if !slices.Contains(earlier.Topics, contracts.RoleTopicPrefix+"legion-controller") {
		t.Fatalf("an earlier build's view holds no role lane: %v", earlier.Topics)
	}
	t.Logf("an earlier build reads %d topics of the %d registered, in a manifest of %d bytes", len(earlier.Topics), len(registered), len(head.Value()))

	row, _, err := reg.RefreshAt(t.Context(), "ses_overlap")
	if err != nil {
		t.Fatalf("this build's read of the manifest: %v", err)
	}
	requireTopics(t, "this build's read", row, sortedTopics(registered))
}

func TestCoveringTopicsDropsOnlyWhatAnotherTopicCovers(t *testing.T) {
	t.Parallel()
	lane := contracts.RoleTopicPrefix + "legion-controller"
	got := CoveringTopics([]string{
		"notifications.team.a.>", "notifications.team.a.b", "notifications.team.a.b.c",
		"notifications.team.x.*", "notifications.team.x.y", "notifications.team.x.y.z",
		"notifications.team.>", lane, "notifications.team.a.b",
	})
	if want := []string{lane, "notifications.team.>"}; !slices.Equal(got, want) {
		t.Fatalf("CoveringTopics answered %v, want %v", got, want)
	}
	got = CoveringTopics([]string{"notifications.team.x.*", "notifications.team.x.y", "notifications.team.x.y.z"})
	if want := []string{"notifications.team.x.*", "notifications.team.x.y.z"}; !slices.Equal(got, want) {
		t.Fatalf("CoveringTopics answered %v, want %v: `*` covers one token, not two", got, want)
	}
	canonical, legacy := "notifications.dispatch.issue.INFRA.INFRA-1", "notifications.dispatch.issue.INFRA-1"
	if got := CoveringTopics([]string{canonical, legacy}); !slices.Equal(got, []string{legacy}) {
		t.Fatalf("CoveringTopics of a topic in both its forms answered %v, want the first, %s", got, legacy)
	}
	wildcard := "notifications.dispatch.issue.INFRA.>"
	if got := CoveringTopics([]string{wildcard, canonical}); !slices.Equal(got, []string{wildcard, canonical}) {
		t.Fatalf("CoveringTopics answered %v, want both %s and %s: the wildcard misses the topic's old form", got, wildcard, canonical)
	}
}

func TestCoveringTopicsDropsEachTopicAWildcardFormCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		why          string
		topics, want []string
	}{
		{
			why:    "the wildcard sorts after the topics it covers",
			topics: []string{"notifications.team.f.0001", "notifications.team.f.>", "notifications.team.f.0002-x"},
			want:   []string{"notifications.team.f.>"},
		},
		{
			why:    "a wildcard ahead of literal tokens covers each topic that differs from it only at the wildcard",
			topics: []string{"notifications.team.g.x.y", "notifications.team.*.x.y", "notifications.team.f.x.z", "notifications.team.f.x.y"},
			want:   []string{"notifications.team.*.x.y", "notifications.team.f.x.z"},
		},
		{
			why:    "the old form of a session's agent subject covers the subject under a project through its new form, whose project is a wildcard",
			topics: []string{contracts.AgentSubject("INFRA", "ses_view"), contracts.LegacyAgentSubject("ses_view")},
			want:   []string{contracts.LegacyAgentSubject("ses_view")},
		},
	} {
		if got := CoveringTopics(row.topics); !slices.Equal(got, row.want) {
			t.Errorf("CoveringTopics(%v) answered %v, want %v: %s", row.topics, got, row.want, row.why)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAChunkedRecordViewFallsBackToTheReductionThenRefuses(t *testing.T) {
	t.Parallel()
	lane := contracts.RoleTopicPrefix + "legion-controller"
	var topics []string
	for i := range 200 {
		topics = append(topics, fmt.Sprintf("notifications.team.f.%04d.*", i), fmt.Sprintf("notifications.team.f.*.%04d", i))
	}
	topics = append(topics, lane)
	encode := func(topics []string) ([]byte, error) {
		return json.Marshal(Interest{SessionID: "ses_view", Topics: topics})
	}
	covering, _ := encode(CoveringTopics(topics))
	view, err := ChunkedRecordView(len(covering), topics, encode)
	if err != nil || !slices.Equal(view, covering) {
		t.Fatalf("a view with room for the covering topics answered %.80q (%v), want them", view, err)
	}
	view, err = ChunkedRecordView(len(covering)-1, topics, encode)
	var seen Interest
	if err != nil || json.Unmarshal(view, &seen) != nil || !slices.Contains(seen.Topics, lane) || len(seen.Topics) >= len(topics) {
		t.Fatalf("a view with no room for the covering topics answered %.80q (%v), want the reduction beside the role lane", view, err)
	}
	for _, topic := range topics {
		if !slices.ContainsFunc(seen.Topics, func(pattern string) bool { return bus.SubjectContains(pattern, topic) }) {
			t.Fatalf("the reduced view %v matches no topic of %s", seen.Topics, topic)
		}
	}
	if _, err := ChunkedRecordView(10, topics, encode); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a view with room for nothing answered %v, want bus.ErrTooLarge", err)
	}
}

func TestARecordWithNoViewThatFitsIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	var uncovered []string
	for i := range 400 {
		uncovered = append(uncovered, fmt.Sprintf("notifications.team.u%04d.%s", i, strings.Repeat("z", 270)))
	}
	_, err := reg.Upsert(Interest{SessionID: "ses_no_view", MachineID: "m1"}, uncovered)
	if !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a record of %d topics no wildcard covers answered %v, want bus.ErrTooLarge", len(uncovered), err)
	}
	t.Logf("the refusal: %v", err)
	for key, op := range kvchunktest.LiveKeys(t, kv) {
		if op == natsgo.KeyValuePut {
			t.Fatalf("the refused write left %s in the bucket", key)
		}
	}
	if _, err := reg.Upsert(Interest{SessionID: "ses_no_view", MachineID: "m1"}, append([]string{"notifications.team.>"}, uncovered...)); err != nil {
		t.Fatalf("the same topics under a covering wildcard answered %v, want them stored", err)
	}
}

func carriedFilter(topics []string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
		return !bus.StreamCaptures(topic) || bus.CheckFilterSubject(topic) != nil
	})
}

func TestAWildcardTheConsumerFilterLeavesOutCoversNothing(t *testing.T) {
	t.Parallel()
	under := []string{"notifications.team.deploy", "notifications.team.build.x"}
	for _, wildcard := range []string{"*.team.>", "notifications.team.>.x"} {
		got := CoveringTopics(append([]string{wildcard}, under...))
		for _, topic := range under {
			if !slices.Contains(got, topic) {
				t.Fatalf("CoveringTopics with %s answered %v: it dropped %s, which no topic the consumer filter carries covers", wildcard, got, topic)
			}
		}
		if filter := carriedFilter(got); !slices.Contains(filter, "notifications.team.deploy") {
			t.Fatalf("an earlier build filters the consumer of a view %v on %v, without notifications.team.deploy", got, filter)
		}
	}
	if got := CoveringTopics(append([]string{"notifications.team.>"}, under...)); !slices.Equal(got, []string{"notifications.team.>"}) {
		t.Fatalf("CoveringTopics with a carried wildcard answered %v, want it alone", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReductionFallbackReducesOnlyWhatTheConsumerFilterCarries(t *testing.T) {
	t.Parallel()
	lane := contracts.RoleTopicPrefix + "legion-controller"
	var topics []string
	for i := range 150 {
		topics = append(topics, fmt.Sprintf("notifications.team.f.%04d.*", i), fmt.Sprintf("notifications.team.f.*.%04d", i))
	}
	uncarried := []string{"*.t0000-x", "y.*"}
	topics = append(append(topics, uncarried...), lane)
	encode := func(topics []string) ([]byte, error) {
		return json.Marshal(Interest{SessionID: "ses_view", Topics: topics})
	}
	covering, _ := encode(CoveringTopics(topics))
	view, err := ChunkedRecordView(len(covering)-1, topics, encode)
	var seen Interest
	if err != nil || json.Unmarshal(view, &seen) != nil {
		t.Fatalf("a view with no room for the covering topics answered %.80q (%v), want the reduction", view, err)
	}
	t.Logf("the reduced view: %v", seen.Topics)
	for _, topic := range seen.Topics {
		if topic == ">" || topic == "*.>" || (topic != lane && !slices.Contains(uncarried, topic) && !strings.HasPrefix(topic, "notifications.team.")) {
			t.Fatalf("the reduced view %v holds %s, wider than the families the registration names", seen.Topics, topic)
		}
	}
	for _, topic := range append(uncarried, lane) {
		if !slices.Contains(seen.Topics, topic) {
			t.Fatalf("the reduced view %v lacks %s, a topic the consumer filter does not carry, which it keeps as it is", seen.Topics, topic)
		}
	}
}

func TestCoveringTopicsKeepsGlobalAndProjectRoleLanes(t *testing.T) {
	t.Parallel()
	lanes := []string{contracts.RoleTopicPrefix + "legion-controller", contracts.RoleTopicPrefix + "INFRA.legion-controller"}
	view := CoveringTopics(append([]string{"notifications.team.>"}, lanes...))
	for _, lane := range lanes {
		if !slices.Contains(view, lane) {
			t.Fatalf("CoveringTopics answered %v, without the role lane %s", view, lane)
		}
	}
}

func TestCoveringTopicsTakesLongDotHeavyTopics(t *testing.T) {
	t.Parallel()
	// Each long topic is 4 MiB of one-letter tokens, too long for a consumer filter: a walk that
	// hashed each of its prefixes whole would hash about 4·10^12 bytes for each one that nothing
	// covers, minutes past this test's deadline. The wildcard's head is about as long as a carried
	// form's subject can be.
	head := "notifications.team.x." + strings.Repeat("a.", 2000)
	long := strings.Repeat("a.", 1<<21) + "b"
	covered := head + long
	topics := []string{head + ">", covered}
	for _, family := range []string{"u", "v", "w"} {
		topics = append(topics, "notifications.team."+family+"."+long)
	}
	// These file more than eight heads: a map of eight keys or fewer finds a long key without
	// hashing it, which would hide the cost of the walk.
	for i := range 64 {
		topics = append(topics, fmt.Sprintf("notifications.team.k%02d.>", i))
	}
	// These are filed under notifications.team., a head of every long topic, so each long topic is
	// compared with each of them: a comparison that split the long topic again each time would
	// split it a thousand times.
	for i := range 1000 {
		topics = append(topics, fmt.Sprintf("notifications.team.*.q%04d", i))
	}
	want := slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return topic == covered })))
	if got := CoveringTopics(topics); !slices.Equal(got, want) {
		t.Fatalf("CoveringTopics kept %d topics, want %d: all but the long topic under %.40q…, which its wildcard covers", len(got), len(want), head)
	}
}
