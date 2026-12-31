package listenerwire_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type endpointBody struct {
	Endpoint string          `json:"endpoint"`
	Name     string          `json:"name"`
	Body     json.RawMessage `json:"body"`
	Read     json.RawMessage `json:"read"`
}

func rewritten[T any](decode func([]byte) (T, error)) func([]byte) ([]byte, error) {
	return func(raw []byte) ([]byte, error) {
		body, err := decode(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(body)
	}
}

func rewrittenResolve(raw []byte) ([]byte, error) {
	form, err := listenerwire.DecodeSendsResolveForm(raw)
	switch {
	case err != nil:
		return nil, err
	case form.Read != nil:
		return json.Marshal(form.Read)
	case form.Move != nil:
		return json.Marshal(form.Move)
	}
	return json.Marshal(form.Act)
}

// The Go half of fixtures/envoy-native/dispatch-endpoints.json, which envoy-dispatch-endpoints.test.ts of
// packages/contracts reads too.
func TestEachEndpointBodyIsReadAsTheContractsReadIt(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envoy-native", "dispatch-endpoints.json"))
	require.NoError(t, err)
	var vectors struct {
		Requests        []endpointBody `json:"requests"`
		RefusedRequests []endpointBody `json:"refused_requests"`
		Answers         []endpointBody `json:"answers"`
		RefusedAnswers  []endpointBody `json:"refused_answers"`
		WidenedAnswers  []endpointBody `json:"widened_answers"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	requests := map[string]func([]byte) ([]byte, error){
		"interests_list":      rewritten(listenerwire.DecodeInterestsListRequest),
		"interests_unfollow":  rewritten(listenerwire.DecodeInterestsUnfollowRequest),
		"sends_resolve":       rewrittenResolve,
		"sessions_successors": rewritten(listenerwire.DecodeSessionsSuccessorsRequest),
		"sessions_roles":      rewritten(listenerwire.DecodeSessionsRolesRequest),
	}
	answers := map[string]func([]byte) ([]byte, error){
		"interests_list":      rewritten(listenerwire.DecodeInterestsListAnswer),
		"interests_unfollow":  rewritten(listenerwire.DecodeInterestsUnfollowAnswer),
		"sends_resolve":       rewritten(listenerwire.DecodeSendsResolveAnswer),
		"sessions_successors": rewritten(listenerwire.DecodeSessionsSuccessorsAnswer),
		"sessions_roles":      rewritten(listenerwire.DecodeSessionsRolesAnswer),
	}
	for _, section := range []struct {
		name    string
		readers map[string]func([]byte) ([]byte, error)
		rows    []endpointBody
		refused bool
	}{
		{"requests", requests, vectors.Requests, false},
		{"refused_requests", requests, vectors.RefusedRequests, true},
		{"answers", answers, vectors.Answers, false},
		{"refused_answers", answers, vectors.RefusedAnswers, true},
		{"widened_answers", answers, vectors.WidenedAnswers, false},
	} {
		require.NotEmpty(t, section.rows, section.name)
		for _, row := range section.rows {
			t.Run(section.name+"/"+row.Endpoint+"/"+row.Name, func(t *testing.T) {
				t.Parallel()
				read, known := section.readers[row.Endpoint]
				require.True(t, known)
				got, err := read(row.Body)
				if section.refused {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				want := row.Body
				if row.Read != nil {
					want = row.Read
				}
				require.JSONEq(t, string(want), string(got))
			})
		}
	}
}

func TestARequestsNamesAreReadWhereTheyRead(t *testing.T) {
	t.Parallel()
	type names = listenerwire.DispatchRequestNames
	for body, want := range map[string]names{
		`{"request_id":"req-1"}`:                                                {RequestID: "req-1"},
		`{"request_id":"req-1","session_id":"ses_a","x":[]}`:                    {RequestID: "req-1", SessionID: "ses_a"},
		`{"request_id":"req-1","session_id":"ses_a","asker":{"kind":"person"}}`: {RequestID: "req-1", SessionID: "ses_a", Asker: "person"},
		`{"request_id":"two words","session_id":"ses_a"}`:                       {SessionID: "ses_a"},
		`{"request_id":7,"session_id":"ses_a"}`:                                 {SessionID: "ses_a"},
		`{"request_id":"req-1","session_id":7,"asker":"person"}`:                {RequestID: "req-1"},
		`{"request_id":"req-1","asker":{"kind":"nobody"}}`:                      {RequestID: "req-1"},
		`{"request_id":"req-1"`:                                                 {},
		`not json`:                                                              {},
		`{"subject":"notifications.none"}`:                                      {},
	} {
		require.Equal(t, want, listenerwire.ReadDispatchRequestNames([]byte(body)), body)
	}
}
