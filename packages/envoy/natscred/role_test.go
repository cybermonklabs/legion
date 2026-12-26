package natscred_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
)

func TestRoleCredentialsKeepSeparateSelectorsAcrossConnects(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("first-token\n"), 0o600))
	reader := natscred.ServiceFile(file, "ROLE_TOKEN_FILE")
	for _, row := range []struct {
		user string
		make func(natscred.TokenReader) (nats.Option, natscred.Keeper)
	}{
		{"role-rpc", natscred.RoleRPC},
		{"role-storage", natscred.RoleStorage},
	} {
		t.Run(row.user, func(t *testing.T) {
			require.NoError(t, os.WriteFile(file, []byte("first-token\n"), 0o600))
			option, keeper := row.make(reader)
			require.NotNil(t, keeper)
			user, token := userInfo(t, option)
			require.Equal(t, row.user, user)
			require.Equal(t, "first-token", token)
			require.NoError(t, os.WriteFile(file, []byte("second-token\n"), 0o600))
			user, token = userInfo(t, option)
			require.Equal(t, row.user, user)
			require.Equal(t, "second-token", token)
			require.NoError(t, os.Remove(file))
			user, token = userInfo(t, option)
			require.Equal(t, row.user, user)
			require.Empty(t, token)
		})
	}
}
