package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Each store of the role service is made with exactly these settings. The server takes back neither a ban on
// deletes nor per-message TTLs, so a wrong one from the first create would stay. Only the outcomes ban deletes.
func TestTheRowsOfTheRoleServicesStores(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	bucket := func(kept, limit int64, age time.Duration, denyDelete bool) nats.StreamConfig {
		return nats.StreamConfig{
			MaxMsgsPerSubject: kept, MaxBytes: limit, MaxAge: age, DenyDelete: denyDelete,
			MaxMsgs: -1, MaxMsgSize: -1, MaxConsumers: -1, AllowDirect: true,
		}
	}
	want := map[string]nats.StreamConfig{
		"KV_envoy_role_leases":      bucket(3, 2_060*mib, 0, false),
		"KV_envoy_role_succession":  bucket(3, 824*mib, 0, false),
		"KV_envoy_role_outcomes":    bucket(1, 2_801*mib, 72*time.Hour, true),
		"KV_envoy_role_groups":      bucket(3, 64*mib, 0, false),
		"KV_envoy_role_groups_copy": bucket(3, 64*mib, 0, false),
	}
	for name, config := range want {
		config.Subjects = []string{"$KV." + name[len("KV_"):] + ".>"}
		want[name] = config
	}
	for _, number := range []string{"0", "1", "2", "3"} {
		want["ENVOY_ROLE_MAILBOXES_"+number] = nats.StreamConfig{
			Subjects:          []string{"notifications.envoy.mailbox.role." + number + ".>"},
			MaxMsgsPerSubject: 1, DiscardNewPerSubject: true, MaxBytes: 4_957 * mib, AllowDirect: true,
			Metadata: map[string]string{"envoy_role_mail_number": number, "envoy_role_mail_count": "4"},
		}
	}
	require.Len(t, want, len(natsgrant.RoleServiceStores()))
	for _, name := range natsgrant.RoleServiceStores() {
		store, config := rowNamed(t, name), want[name]
		config.Name, config.Discard, config.Storage, config.Replicas = name, nats.DiscardNew, nats.FileStorage, 3
		config.Duplicates = 2 * time.Minute
		require.Equal(t, config, store.Config(), name)
		require.Equal(t, len(config.Metadata) > 0, store.CarriesStreamID(), name)
	}
}
