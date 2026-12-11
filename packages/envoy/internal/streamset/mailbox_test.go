package streamset_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/streamset"
)

// mailboxRow is a test-only ENVOY_MAILBOXES declaration: the build declares no such row, and its
// byte limit is no sizing value.
func mailboxRow() streamset.Stream {
	return streamset.Stream{Name: streamset.MailboxStream, AllowAtomicPublish: true, Config: nats.StreamConfig{
		Name: streamset.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.session.>"},
		Storage: nats.FileStorage, Retention: nats.LimitsPolicy, Discard: nats.DiscardNew, MaxBytes: 1 << 20,
		Replicas: 1, AllowMsgTTL: true,
		RePublish: &nats.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: "envoy.live.session.>"},
	}}
}

// mailboxInfo is row's stream as a server reads it back, with change applied.
func mailboxInfo(row streamset.Stream, change func(*streamset.Info)) streamset.Info {
	config := row.Config
	republish := *config.RePublish
	config.RePublish = &republish
	info := streamset.Info{StreamInfo: nats.StreamInfo{Config: config}, AllowAtomicPublish: row.AllowAtomicPublish}
	if change != nil {
		change(&info)
	}
	return info
}

// Only the declared ENVOY_MAILBOXES republish of exactly notifications.envoy.mailbox.session.> to
// envoy.live.session.> is admitted. ServerWrites still names it, every other republish and every
// other unsafe setting is refused, a TTL needs its declaration, and with no declaration (the
// build's own set) the server's configuration admits nothing.
func TestTheMailboxRepublishIsAdmittedOnlyExactlyAndDeclared(t *testing.T) {
	t.Parallel()
	row := mailboxRow()
	exact := mailboxInfo(row, nil)
	require.True(t, streamset.AdmitsMailboxRepublish(row, exact))
	require.NoError(t, streamset.MailboxSettings(row, exact))
	require.Contains(t, streamset.ServerWrites(exact), streamset.ServerWrite{
		Setting: streamset.SettingRePublish, Value: "notifications.envoy.mailbox.session.> -> envoy.live.session.>", Off: "none",
	}, "the admitted republish stopped being a server write")

	require.False(t, streamset.AdmitsMailboxRepublish(streamset.Stream{}, exact), "a server's configuration admitted itself")
	require.ErrorContains(t, streamset.MailboxSettings(streamset.Stream{}, exact), "no mailbox declaration")

	for name, change := range map[string]func(*streamset.Info){
		"broader source":      func(i *streamset.Info) { i.Config.RePublish.Source = "notifications.envoy.mailbox.>" },
		"broader destination": func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.>" },
		"alternate prefix":    func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.other.session.>" },
		"placeholder":         func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.session.$1" },
		"function":            func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.session.{{wildcard(1)}}" },
		"headers only":        func(i *streamset.Info) { i.Config.RePublish.HeadersOnly = true },
		"sources":             func(i *streamset.Info) { i.Config.Sources = []*nats.StreamSource{{Name: "OTHER"}} },
		"mirror":              func(i *streamset.Info) { i.Config.Mirror = &nats.StreamSource{Name: "OTHER"} },
		"subject transform": func(i *streamset.Info) {
			i.Config.SubjectTransform = &nats.SubjectTransformConfig{Source: ">", Destination: "mapped.>"}
		},
		"schedules":  func(i *streamset.Info) { i.AllowMsgSchedules = true },
		"marker TTL": func(i *streamset.Info) { i.Config.SubjectDeleteMarkerTTL = time.Second },
		"sealed":     func(i *streamset.Info) { i.Config.Sealed = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			info := mailboxInfo(row, change)
			require.False(t, streamset.AdmitsMailboxRepublish(row, info))
			require.Error(t, streamset.MailboxSettings(row, info))
		})
	}

	undeclaredTTL := row
	undeclaredTTL.Config.AllowMsgTTL = false
	require.ErrorContains(t, streamset.MailboxSettings(undeclaredTTL, exact), "allow_msg_ttl")
	broader := row
	broader.Config.RePublish = &nats.RePublish{Source: ">", Destination: "envoy.live.session.>"}
	require.False(t, streamset.AdmitsMailboxRepublish(broader, exact), "a broader declaration admitted the exact reading")
	other := row
	other.Name, other.Config.Name = "OTHER", "OTHER"
	otherInfo := mailboxInfo(other, nil)
	require.False(t, streamset.AdmitsMailboxRepublish(row, otherInfo), "a mailbox declaration admitted another stream's reading")
	require.False(t, streamset.AdmitsMailboxRepublish(other, otherInfo), "another stream gained the mailbox exception")
	require.Contains(t, streamset.Drift(other, otherInfo), streamset.Difference{
		Setting: streamset.SettingRePublish, Want: "none", Got: `"notifications.envoy.mailbox.session.> -> envoy.live.session.>"`,
	}, "another stream's republish stopped being drift")
	require.NoError(t, streamset.MailboxSettings(streamset.Stream{}, streamset.Info{StreamInfo: nats.StreamInfo{Config: nats.StreamConfig{Name: "OTHER"}}}),
		"another stream gained a mailbox refusal")
}

// The admitted destination language must be disjoint from every protected subject, every declared
// row's subjects and every listed stream's subjects, the mailbox's own included. A declaration
// equal to the listed mailbox proves nothing; a build with no mailbox anywhere checks nothing.
func TestTheMailboxDestinationMustBeDisjointFromEverySubject(t *testing.T) {
	t.Parallel()
	row := mailboxRow()
	declared := []streamset.Stream{row}
	listed := []streamset.Info{mailboxInfo(row, nil), {StreamInfo: nats.StreamInfo{Config: nats.StreamConfig{Name: "OTHER", Subjects: []string{"other.>"}}}}}
	require.NoError(t, streamset.MailboxDisjoint(declared, listed, []string{"$KV.>", "notifications.agent.>"}))
	require.NoError(t, streamset.MailboxDisjoint(nil, listed[1:], []string{"envoy.>"}), "a build with no mailbox refused")
	require.NoError(t, streamset.MailboxDisjoint(declared, nil, nil), "the declared mailbox before its create")

	inside := "envoy.live.session.*.deep.>"
	require.ErrorContains(t, streamset.MailboxDisjoint(declared, listed, []string{inside}), "protected")
	other := []streamset.Stream{row, {Name: "DECLARED", Config: nats.StreamConfig{Name: "DECLARED", Subjects: []string{"envoy.live.>"}}}}
	require.ErrorContains(t, streamset.MailboxDisjoint(other, listed, nil), "DECLARED's declared")
	collides := append(listed[:1:1], streamset.Info{StreamInfo: nats.StreamInfo{Config: nats.StreamConfig{Name: "OTHER", Subjects: []string{inside}}}})
	require.ErrorContains(t, streamset.MailboxDisjoint(declared, collides, nil), "OTHER's listed")
	self := []streamset.Info{mailboxInfo(row, func(i *streamset.Info) { i.Config.Subjects = append(i.Config.Subjects, inside) })}
	require.ErrorContains(t, streamset.MailboxDisjoint(declared, self, nil), streamset.MailboxStream+"'s listed")
	require.ErrorContains(t, streamset.MailboxDisjoint(nil, listed, nil), "no mailbox declaration", "a listed mailbox the build does not declare")
}

// Drift keeps the declared mailbox's exact republish and TTL, raises a missing allow_atomic, and
// stops on a missing or other republish rather than reading it as the build's configuration.
func TestDriftKeepsTheMailboxsDeclaredRepublishAndTTL(t *testing.T) {
	t.Parallel()
	row := mailboxRow()
	require.Empty(t, streamset.Drift(row, mailboxInfo(row, nil)))
	missing := streamset.Drift(row, mailboxInfo(row, func(i *streamset.Info) { i.Config.RePublish = nil }))
	require.Len(t, missing, 1)
	require.Equal(t, streamset.SettingRePublish, missing[0].Setting)
	require.False(t, missing[0].Raise || missing[0].Lowering || missing[0].Immutable, "a missing republish was not a stop")
	broader := streamset.Drift(row, mailboxInfo(row, func(i *streamset.Info) { i.Config.RePublish.Destination = "envoy.live.>" }))
	require.Len(t, broader, 1)
	require.Equal(t, streamset.SettingRePublish, broader[0].Setting)
	require.False(t, broader[0].Raise)
	atomic := streamset.Drift(row, mailboxInfo(row, func(i *streamset.Info) { i.AllowAtomicPublish = false }))
	require.Equal(t, []streamset.Difference{{Setting: "allow_atomic", Want: "true", Got: "false", Raise: true}}, atomic)
	require.Empty(t, streamset.Lowerings(row, mailboxInfo(row, func(i *streamset.Info) { i.AllowAtomicPublish = false })))
	noTTL := row
	noTTL.Config.AllowMsgTTL = false
	ttl := streamset.Drift(noTTL, mailboxInfo(row, nil))
	require.Contains(t, ttl, streamset.Difference{Setting: "allow_msg_ttl", Want: "false", Got: "true", Immutable: true})
}
