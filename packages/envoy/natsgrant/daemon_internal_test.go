package natsgrant

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An internal test, since no exported call reaches this row: WithinProjects refuses an empty
// account first, and DaemonOfProject's publish list (Daemon().Publish) holds no _INBOX.>.
//
// The held publish list built with no account, as DaemonOfProject builds it, refuses an _INBOX.>
// entry, naming it, rather than write _INBOX..>, the reply prefix of no account. The control is the
// same list held for an account, which takes that account's reply prefix in its place.
func TestTheHeldPublishListRefusesAnInboxWithNoAccount(t *testing.T) {
	t.Parallel()
	grant := Permissions{Publish: []string{"_INBOX.>"}}
	held, err := newHeldScope([]string{"ACME"}, "")
	require.NoError(t, err)
	publish, err := held.publish(grant)
	require.ErrorContains(t, err, `"_INBOX.>"`)
	require.ErrorContains(t, err, "no account")
	require.Nil(t, publish)

	const account = "system:serviceaccount:legion-acme:legion-daemon"
	held, err = newHeldScope([]string{"ACME"}, account)
	require.NoError(t, err)
	publish, err = held.publish(grant)
	require.NoError(t, err)
	require.Equal(t, []string{InboxPrefix(account) + ".>", consumerDelete + "legion-go-ACME-dispatch-server"}, publish)
}
