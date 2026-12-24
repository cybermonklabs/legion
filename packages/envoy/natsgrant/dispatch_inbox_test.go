package natsgrant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Every answer Dispatch's outbox waits for arrives under DispatchOutboxInbox, and orbit.go's fast
// publisher takes whatever arrives under its batch's inbox as the stream's answer. So for each
// machine id of the table, no grant holds an allow entry, in either direction, that reaches a
// subject under that machine's outbox inbox, but that machine's Dispatch subscribe, which admits
// each subscription the outbox's connection makes there: a request mux's (prefix.nuid.*), a plain
// inbox (prefix.nuid) and a fast batch's (prefix.nuid.>). A dotted machine id is one token of the
// prefix, as the listener spells it. The controls are entries that reach the prefix, which are
// named, entries that do not, among them the session reply row of Dispatch's prefix, and a
// Dispatch grant of another machine id, which admits none of those subscriptions.
func TestOnlyDispatchsGrantReachesItsOutboxInbox(t *testing.T) {
	require.Equal(t, natsgrant.ReplyRoot+".dispatch.host%2Eexample.outbox", natsgrant.DispatchOutboxInbox("host.example"))
	machines := []string{"example-host-a", "example-dispatch", "example-hub"}
	for name, grant := range grantTable(t) {
		for _, machine := range machines {
			t.Run(name+"/"+machine, func(t *testing.T) {
				require.NoError(t, outboxInboxProblem(t, name, grant, machine, name == "Dispatch("+machine+")"))
			})
		}
	}
	t.Run("Dispatch(host.example)", func(t *testing.T) {
		require.NoError(t, outboxInboxProblem(t, "Dispatch(host.example)", natsgrant.Dispatch("host.example"), "host.example", true))
	})

	for _, row := range []struct {
		entry   string
		reaches bool
	}{
		{">", true},
		{natsgrant.ReplyRoot + ".>", true},
		{natsgrant.ReplyRoot + ".dispatch.*.>", true},
		{natsgrant.ReplyRoot + ".dispatch.m.>", true},
		{natsgrant.DispatchOutboxInbox("m") + ".*", true},
		{"_INBOX.>", false},
		{"_INBOX.*.ses_a.>", false},
		{natsgrant.MeasureInbox + ".>", false},
		{natsgrant.ReplyRoot + ".dispatch.n.>", false},
		{natsgrant.ReplyRoot + ".dispatch.*.session.ses_a.>", false},
	} {
		t.Run("control/"+row.entry, func(t *testing.T) {
			for _, direction := range []string{"publish", "subscribe"} {
				grant := natsgrant.Permissions{Publish: []string{"notifications.x"}, Subscribe: []string{"notifications.x"}}
				if direction == "publish" {
					grant.Publish = []string{row.entry}
				} else {
					grant.Subscribe = []string{row.entry}
				}
				err := outboxInboxProblem(t, row.entry, grant, "m", false)
				if row.reaches {
					require.ErrorContains(t, err, fmt.Sprintf("%s allow entry %q reaches %s", direction, row.entry, natsgrant.DispatchOutboxInbox("m")))
				} else {
					require.NoError(t, err)
				}
			}
		})
	}

	t.Run("control: another machine's Dispatch grant", func(t *testing.T) {
		require.ErrorContains(t, outboxInboxProblem(t, "Dispatch(n)", natsgrant.Dispatch("n"), "m", true), "does not admit")
	})
}

func outboxInboxProblem(t *testing.T, name string, grant natsgrant.Permissions, machine string, dispatch bool) error {
	t.Helper()
	inbox := natsgrant.DispatchOutboxInbox(machine)
	for _, direction := range []struct {
		name  string
		allow []string
	}{
		{"publish", grant.Publish},
		{"subscribe", grant.Subscribe},
	} {
		for _, entry := range direction.allow {
			subject := strings.Fields(entry)[0]
			if dispatch && direction.name == "subscribe" && strings.HasPrefix(subject, natsgrant.ReplyRoot+".dispatch.") {
				continue
			}
			if natsserver.SubjectsCollide(subject, inbox+".>") {
				return fmt.Errorf("%s: %s allow entry %q reaches %s", name, direction.name, entry, inbox)
			}
		}
	}
	if !dispatch {
		return nil
	}
	plain := natsgrant.Permissions{Subscribe: slices.Clone(grant.Subscribe), SubscribeDeny: grant.SubscribeDeny}
	for i, entry := range plain.Subscribe {
		plain.Subscribe[i] = strings.Fields(entry)[0]
	}
	for _, subscription := range []string{inbox + ".Fq3kZ.*", inbox + ".Fq3kZ", inbox + ".Fq3kZ.>"} {
		if !subscribes(t, plain, subscription) {
			return fmt.Errorf("%s: subscribe does not admit %q", name, subscription)
		}
	}
	return nil
}
