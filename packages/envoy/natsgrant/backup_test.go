package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestBackupReadsTheCopiedStoresAndNothingElse(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.INFO.ENVOY_MAILBOXES",
			"$JS.API.CONSUMER.LIST.ENVOY_MAILBOXES",
			"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
			"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS",
			"$JS.API.CONSUMER.LIST.ENVOY_CI_EVENTS",
			"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_0",
			"$JS.API.CONSUMER.LIST.ENVOY_ROLE_MAILBOXES_0",
			"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_0",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_1",
			"$JS.API.CONSUMER.LIST.ENVOY_ROLE_MAILBOXES_1",
			"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_1",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_2",
			"$JS.API.CONSUMER.LIST.ENVOY_ROLE_MAILBOXES_2",
			"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_2",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3",
			"$JS.API.CONSUMER.LIST.ENVOY_ROLE_MAILBOXES_3",
			"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_3",
			"$JS.API.STREAM.INFO.KV_envoy_roles",
			"$JS.API.CONSUMER.LIST.KV_envoy_roles",
			"$JS.API.STREAM.MSG.GET.KV_envoy_roles",
			"$JS.API.STREAM.INFO.KV_envoy_interests",
			"$JS.API.CONSUMER.LIST.KV_envoy_interests",
			"$JS.API.STREAM.MSG.GET.KV_envoy_interests",
			"$JS.API.STREAM.INFO.KV_envoy_sessions",
			"$JS.API.CONSUMER.LIST.KV_envoy_sessions",
			"$JS.API.STREAM.MSG.GET.KV_envoy_sessions",
			"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
			"$JS.API.CONSUMER.LIST.KV_envoy_known_sessions",
			"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions",
			"$JS.API.STREAM.INFO.KV_envoy_ci_state",
			"$JS.API.CONSUMER.LIST.KV_envoy_ci_state",
			"$JS.API.STREAM.MSG.GET.KV_envoy_ci_state",
			"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
			"$JS.API.CONSUMER.LIST.KV_envoy_webhook_redelivery",
			"$JS.API.STREAM.MSG.GET.KV_envoy_webhook_redelivery",
			"$JS.API.STREAM.INFO.KV_envoy_ci_evidence",
			"$JS.API.CONSUMER.LIST.KV_envoy_ci_evidence",
			"$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence",
			"$JS.API.STREAM.INFO.KV_envoy_transfers",
			"$JS.API.CONSUMER.LIST.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_transfers",
			"$JS.API.STREAM.INFO.KV_envoy_fanout",
			"$JS.API.CONSUMER.LIST.KV_envoy_fanout",
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
			"$JS.API.STREAM.INFO.KV_envoy_session_records",
			"$JS.API.CONSUMER.LIST.KV_envoy_session_records",
			"$JS.API.STREAM.MSG.GET.KV_envoy_session_records",
			"$JS.API.STREAM.INFO.KV_envoy_role_succession",
			"$JS.API.CONSUMER.LIST.KV_envoy_role_succession",
			"$JS.API.STREAM.MSG.GET.KV_envoy_role_succession",
		},
		Subscribe: []string{"_INBOX_envoy._backup.>"},
	}, natsgrant.Backup())
}
