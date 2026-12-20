package testnats

import (
	"slices"
	"testing"
)

// subjectWithin answers as nats-server's subset match does (server.SubjectMatchesFilter in
// v2.15.4): a literal within an equal literal or a wildcard over it, a * within * or >, a > within
// > alone, and nothing past or short of the filter's tokens.
func TestSubjectWithinIsTheServersSubsetMatch(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		subject, filter string
		within          bool
	}{
		{"a.b", "a.b", true},
		{"a.b", "a.*", true},
		{"a.b", "a.>", true},
		{"a.b.c", "a.>", true},
		{"a.*", "a.*", true},
		{"a.*", "a.>", true},
		{"a.>", "a.>", true},
		{">", ">", true},
		{"a", "a.>", false},
		{"a.*", "a.b", false},
		{"a.>", "a.*", false},
		{"a.>", "a.b", false},
		{"a.b.c", "a.*", false},
		{"a.b", "a.b.c", false},
		{"a.c", "a.b", false},
		{"notifications.ci.>", "notifications.ci.octo-org.>", false},
		{"notifications.ci.octo-org.octo-repo.check_run", "notifications.>", true},
	} {
		if got := subjectWithin(test.subject, test.filter); got != test.within {
			t.Fatalf("subjectWithin(%q, %q) = %v, want %v", test.subject, test.filter, got, test.within)
		}
	}
}

// StreamConfigurations counts an entry that could be a stream's create, update or restore: a
// wildcard over the JetStream API or over the call's token, and each call by name. It does not
// count a stream's info, purge or snapshot, a consumer's create, a notification topic, or an
// entry a deny entry covers whole.
func TestStreamConfigurationsCountsEachEntryThatMayConfigureAStream(t *testing.T) {
	t.Parallel()
	counted := []string{
		"$JS.API.>",
		"$JS.API.STREAM.*.KV_example",
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.UPDATE.KV_example",
		"$JS.API.STREAM.RESTORE.KV_example",
	}
	publish := append(slices.Clone(counted),
		"$JS.API.STREAM.INFO.KV_example",
		"$JS.API.STREAM.PURGE.KV_example",
		"$JS.API.STREAM.SNAPSHOT.KV_example",
		"$JS.API.CONSUMER.CREATE.KV_example.>",
		"notifications.>",
		"$JS.API.STREAM.UPDATE.KV_denied",
	)
	if got := StreamConfigurations(publish, []string{"$JS.API.STREAM.UPDATE.KV_denied"}); !slices.Equal(got, counted) {
		t.Fatalf("StreamConfigurations = %q, want %q", got, counted)
	}
}

// LaneSubscriptions counts a subscribe entry, read before its queue group, that could match a
// subject of the lane its deny leaves open: notifications.> counts with no deny and beside a deny
// of one repository's lane subjects alone, and does not beside a deny of the whole lane; an entry
// outside the lane does not count.
func TestLaneSubscriptionsCountsEachEntryTheDenyLeavesOnTheLane(t *testing.T) {
	t.Parallel()
	const lane = "notifications.ci.>"
	for _, test := range []struct {
		subscribe, deny, want []string
	}{
		{subscribe: []string{"notifications.> group", "_INBOX.>"}, want: []string{"notifications.> group"}},
		{subscribe: []string{"notifications.>"}, deny: []string{"notifications.ci.octo-org.>"}, want: []string{"notifications.>"}},
		{subscribe: []string{"notifications.>"}, deny: []string{"notifications.ci.>"}},
		{subscribe: []string{"notifications.ci.octo-org.octo-repo.check_run"}, deny: []string{"notifications.>"}},
	} {
		if got := LaneSubscriptions(test.subscribe, test.deny, lane); !slices.Equal(got, test.want) {
			t.Fatalf("LaneSubscriptions(%q, %q) = %q, want %q", test.subscribe, test.deny, got, test.want)
		}
	}
}
