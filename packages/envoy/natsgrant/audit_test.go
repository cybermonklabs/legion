package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheAuditReaderSubscribesTheAuditSubjectAloneAndPublishesOnlyToItsOwnInbox(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy._audit_read.>"},
		Subscribe: []string{"$JS.EVENT.ADVISORY.API"},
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

func TestNoOtherGrantMaySubscribeTheAuditSubject(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("ses_a", []string{"example-machine"}, []string{"EXAMPLE"}, tableDaemonAccount, tableGeneration)
	require.NoError(t, err)
	require.True(t, admits(grants["AuditRead()"].Subscribe, natsgrant.AuditSubject), "Grants lists no AuditRead()")
	delete(grants, "AuditRead()")
	for name, grant := range grants {
		require.False(t, admits(grant.Subscribe, natsgrant.AuditSubject), "%s may subscribe the audit events, which carry other clients' requests", name)
	}
}
