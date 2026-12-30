package natscensus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func captured(t *testing.T, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	require.NoError(t, err)
	return raw
}

func rewritten(t *testing.T, raw []byte, edit func(data map[string]any)) []byte {
	t.Helper()
	var answer map[string]any
	require.NoError(t, json.Unmarshal(raw, &answer))
	edit(answer["data"].(map[string]any))
	out, err := json.Marshal(answer)
	require.NoError(t, err)
	return out
}

const capturedServerID = "NBFSQOKJUU43LIE3MATDWX4JL4TTXWP6UOC7AZMXWIZIURJLIZGYHHNM"

// The captured CONNZ page is the first three of n-1's five connections: each comes back with the
// account, the authorized user and the CONNECT name the server reports, apart, the nkey user's
// authorized user its public key. A connection the answer names no account for is the global
// account's, and an authorized user the answer leaves out or redacts is kept as the answer has it.
func TestTheCensusDecodesTheCapturedConnzPage(t *testing.T) {
	t.Parallel()
	raw := captured(t, "connz-page.json")
	a, err := decodeAnswer(raw)
	require.NoError(t, err)
	require.Equal(t, "n-1", a.Server.Name)
	require.Equal(t, capturedServerID, a.Server.ID)
	p, err := decodeConnz("n-1", a)
	require.NoError(t, err)
	require.Equal(t, connzPage{count: 3, total: 5, connections: []Connection{
		{Server: "n-1", CID: 7, Account: "ALPHA", AuthorizedUser: "alpha", ClientName: "alpha-reader"},
		{Server: "n-1", CID: 8, Account: "ALPHA", AuthorizedUser: "alpha", ClientName: "alpha-writer"},
		{Server: "n-1", CID: 9, Account: "ALPHA", AuthorizedUser: "UD2GL6T5XWSIDP6ROLKKD46UPMYZMHWMS2PAMDN6EPY2ML5N7GPDYZFB", ClientName: "alpha-static"},
	}}, p)

	for _, row := range []struct {
		name    string
		edit    func(conn map[string]any)
		account string
		user    string
	}{
		{"no-account", func(conn map[string]any) { delete(conn, "account") }, "$G", "alpha"},
		{"no-authorized-user", func(conn map[string]any) { delete(conn, "authorized_user") }, "ALPHA", ""},
		{"redacted", func(conn map[string]any) { conn["authorized_user"] = "[REDACTED]" }, "ALPHA", "[REDACTED]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, err := decodeAnswer(rewritten(t, raw, func(data map[string]any) {
				row.edit(data["connections"].([]any)[0].(map[string]any))
			}))
			require.NoError(t, err)
			p, err := decodeConnz("n-1", a)
			require.NoError(t, err)
			require.Equal(t, Connection{Server: "n-1", CID: 7, Account: row.account, AuthorizedUser: row.user, ClientName: "alpha-reader"}, p.connections[0])
		})
	}
}

// The captured unfiltered ACCOUNTZ answer is n-1's list of its accounts, the system and the global
// account among them.
func TestTheCensusDecodesTheCapturedAccountList(t *testing.T) {
	t.Parallel()
	a, err := decodeAnswer(captured(t, "accountz-list.json"))
	require.NoError(t, err)
	require.Equal(t, "n-1", a.Server.Name)
	require.Equal(t, capturedServerID, a.Server.ID)
	accounts, err := decodeAccountList(a)
	require.NoError(t, err)
	require.Equal(t, []string{"SYS", "BETA", "ALPHA", "$G"}, accounts)
}

// The captured ACCOUNTZ answer of ALPHA keeps each import and export as the server wrote it, the
// four the system account gives every account among the imports, and its mapping's destinations
// as the server reports them: the configured 60/40 split of orders.* into four rows of cumulative
// weights, the source subject taking what no configured destination takes, two of them scoped to
// the cluster c1.
func TestTheCensusDecodesTheCapturedAccountGraph(t *testing.T) {
	t.Parallel()
	a, err := decodeAnswer(captured(t, "accountz-account.json"))
	require.NoError(t, err)
	graph, err := decodeAccountGraph("n-1", "ALPHA", a)
	require.NoError(t, err)
	require.Equal(t, "n-1", graph.Server)
	require.Equal(t, "ALPHA", graph.Account)
	require.Equal(t, []Mapping{{Source: "orders.*", Destinations: []Destination{
		{Subject: "orders.$1", Weight: 40},
		{Subject: "orders.east.$1", Weight: 100},
		{Subject: "orders.west.$1", Weight: 40, Cluster: "c1"},
		{Subject: "orders.$1", Weight: 100, Cluster: "c1"},
	}}}, graph.Mappings)
	require.Len(t, graph.Exports, 1)
	require.JSONEq(t, `{"subject":"svc.alpha.>","type":"service","response_type":"Singleton"}`, string(graph.Exports[0]))
	require.Len(t, graph.Imports, 5)
	require.JSONEq(t, `{"subject":"events.beta.>","account":"BETA","local_subject":"events.beta.>","type":"stream","invalid":false,"share":false,"tracking":false}`, string(graph.Imports[0]))
	fromSystem := 0
	for _, imported := range graph.Imports {
		var entry struct{ Account string }
		require.NoError(t, json.Unmarshal(imported, &entry))
		if entry.Account == "SYS" {
			fromSystem++
		}
	}
	require.Equal(t, 4, fromSystem, "the imports the system account gives every account")
}

// A mapping destination is decoded strictly, as nats-server's MapDest: a field it does not have, or
// a weight that is no uint8, refuses the answer rather than reading it as some other destination.
func TestTheCensusRefusesAMappingItCannotDecodeStrictly(t *testing.T) {
	t.Parallel()
	raw := captured(t, "accountz-account.json")
	for _, row := range []struct {
		name string
		dest any
	}{
		{"unknown-field", map[string]any{"subject": "orders.$1", "weight": 40, "share": true}},
		{"weight-past-uint8", map[string]any{"subject": "orders.$1", "weight": 256}},
		{"weight-as-text", map[string]any{"subject": "orders.$1", "weight": "40"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, err := decodeAnswer(rewritten(t, raw, func(data map[string]any) {
				data["account_detail"].(map[string]any)["mappings"] = map[string]any{"orders.*": []any{row.dest}}
			}))
			require.NoError(t, err)
			_, err = decodeAccountGraph("n-1", "ALPHA", a)
			require.Error(t, err)
		})
	}
}

// A page must repeat at least one entry of the page before it and still move on, so Read refuses
// an overlap as large as a page, and a page of fewer than two, before it sends anything: nc is nil,
// which any request would dereference.
func TestTheCensusRefusesAnOverlapAsLargeAsAPage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		o    Options
	}{
		{"overlap-equal-to-page", Options{Servers: []string{"n-1"}, PageSize: 3, Overlap: 3}},
		{"overlap-past-page", Options{Servers: []string{"n-1"}, PageSize: 3, Overlap: 4}},
		{"default-overlap-past-page", Options{Servers: []string{"n-1"}, PageSize: 16}},
		{"page-of-one", Options{Servers: []string{"n-1"}, PageSize: 1}},
		{"negative-overlap", Options{Servers: []string{"n-1"}, PageSize: 3, Overlap: -1}},
		{"negative-wait", Options{Servers: []string{"n-1"}, PageSize: 3, Overlap: 1, Wait: -1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Read(t.Context(), nil, row.o)
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrPartial)
		})
	}
}

// A server that answers with an error in place of data leaves the census partial, and that refusal
// is no silent server's: the server answered.
func TestAnErrorAnswerRefusesAsNoSilentServer(t *testing.T) {
	t.Parallel()
	a, err := decodeAnswer([]byte(`{"server":{"name":"n-1","id":"` + capturedServerID + `"},"error":{"code":500,"description":"no account list"}}`))
	require.NoError(t, err)
	_, err = decodeAccountList(a)
	require.ErrorIs(t, err, ErrPartial)
	require.NotErrorIs(t, err, ErrServerSilent)
}

// The refusals of several servers are all named. They count as a silence only where each is one, so that
// a caller which asks silent servers again does not ask for another refusal's sake.
func TestTheRefusalsOfSeveralServersAreOneSilenceOnlyWhereEachIsSilent(t *testing.T) {
	t.Parallel()
	quiet := func(name string) error { return silent{fmt.Errorf("%w: %q did not answer", ErrPartial, name)} }
	loud := fmt.Errorf("%w: %q answered twice", ErrPartial, "n-2")
	require.NoError(t, refusalOf([]error{nil, nil}))

	err := refusalOf([]error{quiet("n-1"), nil, quiet("n-3")})
	require.ErrorIs(t, err, ErrServerSilent)
	require.ErrorContains(t, err, `"n-1"`)
	require.ErrorContains(t, err, `"n-3"`)

	err = refusalOf([]error{quiet("n-1"), loud, quiet("n-3")})
	require.ErrorIs(t, err, ErrPartial)
	require.NotErrorIs(t, err, ErrServerSilent)
	for _, name := range []string{`"n-1"`, `"n-2"`, `"n-3"`} {
		require.ErrorContains(t, err, name)
	}
}
