//go:build natslive

package native_test

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type rolePassVectors struct {
	ReadSubject       string `json:"read_subject"`
	GroupNumberHeader string `json:"group_number_header"`
	Questions         []struct {
		Name    string          `json:"name"`
		Lenient bool            `json:"lenient"`
		Body    json.RawMessage `json:"body"`
	} `json:"questions"`
	Refused []struct {
		Name    string                     `json:"name"`
		Set     map[string]json.RawMessage `json:"set"`
		Unset   []string                   `json:"unset"`
		Refusal string                     `json:"refusal"`
	} `json:"refused"`
	GroupNumbers []struct {
		Text   string  `json:"text"`
		Number *uint64 `json:"number"`
	} `json:"group_numbers"`
}

func readRolePassVectors(t *testing.T) rolePassVectors {
	t.Helper()
	var vectors rolePassVectors
	readVectors(t, "role-pass", &vectors)
	return vectors
}

func TestAQuestionWhoHoldsARoleIsTakenAndWrittenAgain(t *testing.T) {
	t.Parallel()
	vectors := readRolePassVectors(t)
	require.Equal(t, vectors.ReadSubject, native.RolePassReadSubject)
	for _, row := range vectors.Questions {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			var held struct {
				Role    string                         `json:"role"`
				Project string                         `json:"project"`
				Caller  native.VerifiedDelegatedCaller `json:"caller"`
			}
			want := row.Body
			if row.Lenient {
				want = vectors.Questions[0].Body
			}
			require.NoError(t, json.Unmarshal(want, &held))
			question, err := native.DecodeRolePassRead(row.Body)
			require.NoError(t, err)
			require.Equal(t, native.RolePassRead{Role: held.Role, Project: held.Project, Caller: held.Caller}, question)
			body, err := native.EncodeRolePassRead(question)
			require.NoError(t, err)
			require.JSONEq(t, string(want), string(body))
		})
	}
}

func TestAQuestionWhoHoldsARoleIsRefusedForItsReason(t *testing.T) {
	t.Parallel()
	vectors := readRolePassVectors(t)
	for _, row := range vectors.Refused {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			question, err := native.DecodeRolePassRead(changedRecord(t, vectors.Questions[0].Body, row.Set, row.Unset))
			require.ErrorContains(t, err, row.Refusal)
			require.Zero(t, question)
		})
	}
	question, err := native.DecodeRolePassRead(vectors.Questions[0].Body)
	require.NoError(t, err)
	question.Caller.Process = "\xff"
	_, err = native.EncodeRolePassRead(question)
	require.ErrorContains(t, err, "UTF-8")
}

func TestAHandOverNamesNoCallerWhomNobodyVerified(t *testing.T) {
	t.Parallel()
	public := func(onBehalfOf string) native.CanonicalScope {
		return native.CanonicalScope{Scope: native.RoleScopePublic, OnBehalfOf: onBehalfOf}
	}
	for name, caller := range map[string]native.VerifiedDelegatedCaller{
		"unnamed":    {Kind: native.RoleCallerUnnamed, Identity: native.RoleUnnamedIdentity, Scope: public("oidc:alex")},
		"unverified": {Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Scope: public(native.RoleUnverified)},
	} {
		request := rolePassRequest()
		request.Caller = caller
		_, err := native.EncodeRolePassRequest(request)
		require.ErrorContains(t, err, "caller is nobody whom the role service verified", name)
	}
}

func TestAGroupsNumberIsReadFromItsHeaderAsItIsWritten(t *testing.T) {
	t.Parallel()
	vectors := readRolePassVectors(t)
	require.Equal(t, vectors.GroupNumberHeader, native.RoleGroupNumberHeader)
	for _, row := range vectors.GroupNumbers {
		number, ok := native.ParseRoleGroupNumber(row.Text)
		require.Equal(t, row.Number != nil, ok, "%q", row.Text)
		if row.Number != nil {
			require.Equal(t, *row.Number, number)
			require.Equal(t, row.Text, strconv.FormatUint(number, 10))
			continue
		}
		require.Zero(t, number, "%q", row.Text)
	}
}
