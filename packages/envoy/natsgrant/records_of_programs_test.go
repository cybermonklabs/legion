package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheReadServiceJudgesTheRecordsOfProgramsAsTheLoginDoes(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"everyone":{"follow":["notifications.>"]},"everyone":{"follow":[]}}`,
		`[]`,
		`{"programs":[]}`,
		`{"everyone":{"follow":["private.ALPHA.>"]},"later":1}`,
		`{"everyone":{"follow":[],"publish":[]},"programs":null}`,
		billingFile(`,"publish":["notifications.agent.ses_a","notifications.team.program.x"],"follow":["notifications.role.reviewer"]`),
		billingFile(`,"consumers":["notifications.team.deploys"]`),
		billingFile(`,"follow":null,"projects":["PRIV"]`),
	} {
		_, want := natsgrant.ParseProgramRecords([]byte(raw), nil, storeWords)
		require.Error(t, want, raw)
		_, err := natsgrant.ParseRecordsOfPrograms([]byte(raw))
		require.EqualError(t, err, want.Error(), raw)
	}

	const read = "notifications.team.deploys"
	raw := []byte(billingFile(`,"follow":["` + read + `"],"publish":["notifications.team.program.x"]`))
	whole, err := natsgrant.ParseProgramRecords(raw, nil, storeWords)
	require.NoError(t, err)
	programs, err := natsgrant.ParseRecordsOfPrograms(raw)
	require.NoError(t, err)
	for _, name := range []string{programNamed(t, clusterIssuer, billingAccount), programNamed(t, clusterIssuer, "system:serviceaccount:billing:other")} {
		require.Equal(t, whole.Program(name), programs.Program(name))
	}
	require.Equal(t, whole.Programs(), programs.Programs())
}

func TestTheReadServiceLeavesDispatchsRecordToTheLogin(t *testing.T) {
	t.Parallel()
	dispatch := []natsgrant.Service{{Kind: natsgrant.KindDispatch, MachineID: natsgrant.DispatchRecordMachineID, Account: "system:serviceaccount:example:dispatch"}}
	for name, row := range map[string]struct {
		raw      string
		services []natsgrant.Service
		refusal  string
	}{
		"a right that this release does not have": {
			`{"everyone":{"follow":[]},"dispatch":{"publish":{"allow":["example.later.>"],"deny":[]},"subscribe":{"allow":["example.later.>"],"deny":[]}}}`,
			dispatch, "a record may not add it",
		},
		"a record of another form":             {`{"everyone":{"follow":[]},"dispatch":{"publish":[]}}`, dispatch, "dispatch"},
		"no record where a Dispatch is listed": {`{"everyone":{"follow":[]}}`, dispatch, "dispatch: it is missing"},
		"an account of Envoy's own": {
			billingFile(""), []natsgrant.Service{{Kind: natsgrant.KindDaemon, Account: billingAccount}}, "the services give this account to a daemon",
		},
		"a Google account under an issuer that only the login knows": {
			`{"everyone":{"follow":[]},"programs":[{"issuer":"http://127.0.0.1:8080","account":"reports@example-project.iam.gserviceaccount.com"}]}`,
			nil, "signs no token of this account",
		},
	} {
		_, err := natsgrant.ParseProgramRecords([]byte(row.raw), row.services, storeWords)
		require.ErrorContains(t, err, row.refusal, name)
		records, err := natsgrant.ParseRecordsOfPrograms([]byte(row.raw))
		require.NoError(t, err, name)
		_, err = records.Dispatch(natsgrant.DispatchRecordMachineID)
		require.ErrorIs(t, err, natsgrant.ErrNoDispatchRecord, "%s: the read service gives Dispatch nothing", name)
	}
}
