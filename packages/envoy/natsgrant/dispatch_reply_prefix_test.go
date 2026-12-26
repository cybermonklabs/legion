package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// orbit.go's fast publisher takes whatever arrives under its batch's inbox as the stream's answer,
// so the outbox token of Dispatch's reply prefix must be reachable by no grant but that machine's
// Dispatch subscribe. For each machine id of the table, the allow entries of each grant that reach
// <prefix>.outbox.> are exactly that one entry for that machine's Dispatch grant and none for any
// other, and that Dispatch grant admits each plain subscription a connection makes there: a request
// mux's (prefix.nuid.*), a plain inbox (prefix.nuid) and a fast batch's (prefix.nuid.>). A dotted
// machine id is one token of the prefix. The controls are entries that reach the outbox token and
// entries that do not, among them a session reply family under Dispatch's prefix, and a Dispatch
// grant of another machine id and one whose row carries a queue group, which admit none of those
// subscriptions.
func TestOnlyDispatchsGrantReachesItsOutboxInbox(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.ReplyRoot+".dispatch.host%2Eexample", natsgrant.DispatchReplyPrefix("host.example"))
	machines := []string{"example-host-a", "example-dispatch", "example-hub", "host.example"}
	grants := grantTable(t)
	grants["Dispatch(host.example)"] = natsgrant.Dispatch("host.example")
	for name, grant := range grants {
		for _, machine := range machines {
			t.Run(name+"/"+machine, func(t *testing.T) {
				t.Parallel()
				outbox := natsgrant.DispatchReplyPrefix(machine) + ".outbox"
				want := map[string][]string{}
				if name == "Dispatch("+machine+")" {
					want["subscribe"] = []string{natsgrant.DispatchReplyPrefix(machine) + ".>"}
					for _, subscription := range plainInboxSubscriptions(outbox) {
						require.True(t, admitsPlain(grant, subscription), "%s does not admit %q", name, subscription)
					}
				}
				require.Equal(t, want, reachingEntries(grant, outbox+".>"))
			})
		}
	}

	outbox := natsgrant.DispatchReplyPrefix("m") + ".outbox"
	for _, row := range []struct {
		entry   string
		reaches bool
	}{
		{">", true},
		{natsgrant.ReplyRoot + ".>", true},
		{natsgrant.ReplyRoot + ".dispatch.*.>", true},
		{natsgrant.DispatchReplyPrefix("m") + ".>", true},
		{outbox + ".*", true},
		{"_INBOX.>", false},
		{"_INBOX.*.ses_a.>", false},
		{natsgrant.MeasureInbox + ".>", false},
		{natsgrant.DispatchReplyPrefix("n") + ".>", false},
		{natsgrant.ReplyRoot + ".dispatch.*.session.ses_a.>", false},
	} {
		t.Run("control/"+row.entry, func(t *testing.T) {
			t.Parallel()
			for _, direction := range []string{"publish", "subscribe"} {
				grant := natsgrant.Permissions{Publish: []string{"notifications.x"}, Subscribe: []string{"notifications.x"}}
				if direction == "publish" {
					grant.Publish = []string{row.entry}
				} else {
					grant.Subscribe = []string{row.entry}
				}
				want := map[string][]string{}
				if row.reaches {
					want[direction] = []string{row.entry}
				}
				require.Equal(t, want, reachingEntries(grant, outbox+".>"), "%s entry %q", direction, row.entry)
			}
		})
	}

	t.Run("control: a grant that admits none of the outbox's subscriptions", func(t *testing.T) {
		t.Parallel()
		queued := natsgrant.Dispatch("m")
		queued.Subscribe = slices.Clone(queued.Subscribe)
		for i, entry := range queued.Subscribe {
			if entry == natsgrant.DispatchReplyPrefix("m")+".>" {
				queued.Subscribe[i] = entry + " dispatch-outbox"
			}
		}
		for name, grant := range map[string]natsgrant.Permissions{"Dispatch(n)": natsgrant.Dispatch("n"), "a queue group on the row": queued} {
			for _, subscription := range plainInboxSubscriptions(outbox) {
				require.False(t, admitsPlain(grant, subscription), "%s admits %q", name, subscription)
			}
		}
	})
}

func plainInboxSubscriptions(inbox string) []string {
	return []string{inbox + ".Fq3kZ.*", inbox + ".Fq3kZ", inbox + ".Fq3kZ.>"}
}

// reachingEntries is each allow entry of grant, by direction, whose subject overlaps the subject
// family family.
func reachingEntries(grant natsgrant.Permissions, family string) map[string][]string {
	reach := map[string][]string{}
	for direction, allow := range map[string][]string{"publish": grant.Publish, "subscribe": grant.Subscribe} {
		for _, entry := range allow {
			if fields := strings.Fields(entry); len(fields) > 0 && natsserver.SubjectsCollide(fields[0], family) {
				reach[direction] = append(reach[direction], entry)
			}
		}
	}
	return reach
}

// admitsPlain reports whether grant lets a connection make a subscription of subject with no queue
// group: nats-server admits one only through an allow entry that carries no queue group and covers
// it, and refuses it on a deny entry with no queue group that overlaps it.
func admitsPlain(grant natsgrant.Permissions, subject string) bool {
	plain := func(entry string, matches func(string, string) bool) bool {
		fields := strings.Fields(entry)
		return len(fields) == 1 && matches(subject, fields[0])
	}
	if slices.ContainsFunc(grant.SubscribeDeny, func(entry string) bool { return plain(entry, natsserver.SubjectsCollide) }) {
		return false
	}
	return slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return plain(entry, natsserver.SubjectMatchesFilter) })
}
