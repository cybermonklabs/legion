package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheAuditReaderSubscribesTheAuditSubjectsAloneAndMayAskForItsAccountsUsageAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$JS.API.INFO", "_INBOX_envoy._audit_read.>"},
		Subscribe: []string{"$JS.EVENT.ADVISORY.API", "envoy.audit.*"},
	}, natsgrant.AuditRead())
	_, open := natsgrant.OpenDirection(natsgrant.AuditRead())
	require.False(t, open, "the server reads an empty allow list as every subject")
}

func TestEachAuditDrillMaySendTheOneDeleteAndReadItsOwnInboxAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$JS.API.STREAM.DELETE.audit/drill", "_INBOX_envoy._audit_drill.>"},
		Subscribe: []string{"_INBOX_envoy._audit_drill.>"},
	}, natsgrant.AuditDrill())
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$JS.API.STREAM.DELETE.audit/drill", "_INBOX_envoy._audit_drill_control.>"},
		Subscribe: []string{"_INBOX_envoy._audit_drill_control.>"},
	}, natsgrant.AuditDrillControl())
}

func TestTheAuthServicesAnswerKeepsEachAuditDrillsOneDeleteAndNoOtherStreamCall(t *testing.T) {
	t.Parallel()
	const drillDelete = "$JS.API.STREAM.DELETE.audit/drill"
	mayPublish := func(grant natsgrant.Permissions, subject string) bool {
		return admits(grant.Publish, subject) && !admits(grant.PublishDeny, subject)
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"AuditDrill()": natsgrant.AuditDrill(), "AuditDrillControl()": natsgrant.AuditDrillControl(),
	} {
		answered := natsgrant.ForCallout(grant)
		require.True(t, mayPublish(answered, drillDelete), "%s may not send its delete: %+v", name, answered)
		for _, call := range []string{"CREATE", "UPDATE", "DELETE", "RESTORE"} {
			require.False(t, mayPublish(answered, "$JS.API.STREAM."+call+".ENVOY_NOTIFICATIONS"), "%s may %s a stream", name, call)
		}
		require.Equal(t, []string{drillDelete}, streamWriters(answered), "%s holds another stream create, update, delete or restore", name)
	}
	wide := natsgrant.ForCallout(natsgrant.Permissions{Publish: []string{"$JS.API.>"}})
	require.False(t, mayPublish(wide, drillDelete), "a grant that names no drill's delete may send it: %+v", wide)
}

func TestNoOtherGrantMaySubscribeTheAuditSubject(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("ses_a", []string{"example-machine"}, []string{"EXAMPLE"}, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	for _, subject := range []string{natsgrant.AuditSubject, natsgrant.AuditAccountSubject("store")} {
		require.True(t, admits(grants["AuditRead()"].Subscribe, subject), "Grants lists no AuditRead()")
		for name, grant := range grants {
			require.Equal(t, name == "AuditRead()", admits(grant.Subscribe, subject), "%s and %s: the audit events carry other clients' requests", name, subject)
		}
	}
}

func TestNoGrantMaySendAnAuditEvent(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("ses_a", []string{"example-machine"}, []string{"EXAMPLE"}, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	for _, subject := range []string{natsgrant.AuditSubject, natsgrant.AuditAccountSubject("store")} {
		for name, grant := range grants {
			require.False(t, admits(grant.Publish, subject) && !admits(grant.PublishDeny, subject), "%s may send %s, which a reader takes for the server's own event", name, subject)
		}
		require.True(t, admits(wildcardAllow().Publish, subject), "control: a right on every subject")
	}
}
