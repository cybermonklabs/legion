package natscred_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/natscred"
)

func TestRoleKeepersProbeAndReconnectWithTheirOwnSelector(t *testing.T) {
	const account = "system:serviceaccount:example-ns:role-service"
	for _, row := range []struct {
		kind, inbox string
		make        func(natscred.TokenReader) (nats.Option, natscred.Keeper)
	}{
		{"role-service-rpc", "_INBOX_envoy.role-rpc.service", natscred.RoleRPC},
		{"role-service-storage", "_INBOX_envoy.role-storage.service", natscred.RoleStorage},
	} {
		t.Run(row.kind, func(t *testing.T) {
			seen := &presented{}
			rig := startRig(t, row.kind+"/-/*="+account, natscallout.Deps{ServiceToken: seen.serviceToken})
			file := filepath.Join(t.TempDir(), "token")
			fake := clocktest.New(time.Now())
			option, keeper := natscred.RoleOn(natscred.ServiceFile(file, "ROLE_TOKEN_FILE"), fake, row.make)
			first := platformToken(account, fake.Now().Add(30*time.Minute))
			rig.renewedOnce(t, seen, keptService{
				who: row.kind, name: row.kind, inbox: row.inbox, probe: row.kind + " probe",
				user: row.kind + "/" + account, option: option, keeper: keeper, fake: fake,
				file: file, first: first, later: platformToken(account, fake.Now().Add(50*time.Minute)),
			})
			require.Zero(t, rig.refused(t, "service_not_listed"))
		})
	}
}
