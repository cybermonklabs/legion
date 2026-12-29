package rolecaller_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolecaller"
)

func TestTheQuestionIsTheContracts(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/role-question.json")
	require.NoError(t, err)
	var shared struct {
		AuthorityHeader string `json:"authority_header"`
		Subjects        []struct{ Kind, Identity, Subject string }
	}
	require.NoError(t, json.Unmarshal(raw, &shared))
	require.NotEmpty(t, shared.Subjects)
	require.Equal(t, shared.AuthorityHeader, rolecaller.AuthorityHeader)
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

func TestTheSummaryIsTheListeners(t *testing.T) {
	for _, message := range []string{
		"", " \t\r\n\n", "one line", "\n \t\r first \r\nsecond", "  spaces after  \nnext", "\u00a0\nafter a line of white space",
		strings.Repeat("é", 160), strings.Repeat("é", 161), "\n" + strings.Repeat("a", 500) + "\nb", "cut \xff here",
	} {
		require.Equal(t, contracts.OneLineSummary(message), rolecaller.OneLineSummary(message), "%q", message)
	}
}
