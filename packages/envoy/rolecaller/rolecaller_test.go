package rolecaller_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolecaller"
)

func TestTheQuestionIsTheContracts(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/role-question.json")
	require.NoError(t, err)
	var shared struct {
		Subjects []struct{ Kind, Identity, Subject string }
	}
	require.NoError(t, json.Unmarshal(raw, &shared))
	require.NotEmpty(t, shared.Subjects)
	for _, row := range shared.Subjects {
		subject, err := rolecaller.QuestionSubject(row.Kind, row.Identity)
		require.Equal(t, row.Subject, subject, "%+v", row)
		require.Equal(t, row.Subject == "", err != nil, "%+v: %v", row, err)
		if err == nil {
			verb, caller, ok := native.ParseRoleServiceSubject(subject)
			require.True(t, ok, subject)
			require.Equal(t, native.RoleCallVerbRead, verb)
			require.Equal(t, native.RoleServiceCaller{Kind: row.Kind, Identity: row.Identity}, caller)
		}
	}
}
