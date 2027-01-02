//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type rolePassVectors struct {
	ReadSubject       string `json:"read_subject"`
	MailSubject       string `json:"mail_subject"`
	GroupNumberHeader string `json:"group_number_header"`
	SideChangedHeader string `json:"side_changed_header"`
	MoveHeader        string `json:"move_header"`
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
	Mail []struct {
		Name    string `json:"name"`
		Lenient bool   `json:"lenient"`
		Text    string `json:"text"`
		Mail    struct {
			Role        string `json:"role"`
			Project     string `json:"project"`
			HolderEpoch uint64 `json:"holder_epoch,string"`
			Session     string `json:"session"`
		} `json:"mail"`
	} `json:"mail"`
	MailRefused []struct {
		Name    string                     `json:"name"`
		Set     map[string]json.RawMessage `json:"set"`
		Unset   []string                   `json:"unset"`
		Refusal string                     `json:"refusal"`
	} `json:"mail_refused"`
	GroupNumbers []struct {
		Text   string  `json:"text"`
		Number *uint64 `json:"number"`
	} `json:"group_numbers"`
	SideChangedAnswers []struct {
		Call string          `json:"call"`
		Body json.RawMessage `json:"body"`
	} `json:"side_changed_answers"`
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

func TestTheWordThatMailWaitsIsTakenAndWrittenAgain(t *testing.T) {
	t.Parallel()
	vectors := readRolePassVectors(t)
	require.Equal(t, vectors.MailSubject, native.RolePassMailSubject)
	for _, row := range vectors.Mail {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			want := native.RolePassMail{
				HeldRole: native.HeldRole{Role: row.Mail.Role, Project: row.Mail.Project, HolderEpoch: row.Mail.HolderEpoch}, Session: row.Mail.Session,
			}
			mail, err := native.DecodeRolePassMail([]byte(row.Text))
			require.NoError(t, err)
			require.Equal(t, want, mail)
			text, err := native.EncodeRolePassMail(mail)
			require.NoError(t, err)
			if !row.Lenient {
				require.Equal(t, row.Text, string(text))
			}
		})
	}
	for _, row := range vectors.MailRefused {
		t.Run("not "+row.Name, func(t *testing.T) {
			t.Parallel()
			mail, err := native.DecodeRolePassMail(changedRecord(t, json.RawMessage(vectors.Mail[0].Text), row.Set, row.Unset))
			require.ErrorContains(t, err, row.Refusal)
			require.Zero(t, mail)
		})
	}
	_, err := native.EncodeRolePassMail(native.RolePassMail{HeldRole: native.HeldRole{Role: "a.b", Project: "INFRA", HolderEpoch: 1}, Session: "ses_a"})
	require.ErrorContains(t, err, "names no role mailbox")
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

func TestTheHeadersOfAMoveHaveOneNameInBothLanguages(t *testing.T) {
	t.Parallel()
	vectors := readRolePassVectors(t)
	require.Equal(t, vectors.SideChangedHeader, native.RoleSideChangedHeader)
	require.Equal(t, vectors.MoveHeader, native.RoleMoveHeader)
}

func TestAReaderThatDoesNotKnowThatTheSideHasChangedTriesAgain(t *testing.T) {
	t.Parallel()
	read := map[string]func(body []byte) (string, error){
		"send": func(body []byte) (string, error) {
			answer, err := native.DecodeRoleSendAnswer(body)
			return answer.Outcome, err
		},
		"read": func(body []byte) (string, error) {
			answer, err := native.DecodeRoleLeaseRead(body)
			return string(answer.Result), err
		},
		"claim": func(body []byte) (string, error) {
			answer, err := native.DecodeRoleClaimAnswer(body)
			return answer.Result, err
		},
		"release": func(body []byte) (string, error) {
			answer, err := native.DecodeRoleEndAnswer(body)
			return answer.Result, err
		},
	}
	rows := readRolePassVectors(t).SideChangedAnswers
	require.Len(t, rows, len(read))
	for _, row := range rows {
		var body bytes.Buffer
		require.NoError(t, json.Compact(&body, row.Body))
		result, err := read[row.Call](body.Bytes())
		require.NoError(t, err, row.Call)
		require.Equal(t, "unavailable", result, row.Call)
	}
}
