package graphstore

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Red controls: drop CallerCredentialOf's Proven copy, or put the workload branch before the
// proved-session branch in dispatch_graph_author. The ownerless proved-session rows then differ.
func TestTheSQLAuthorAndAuthenticatedViewerUseTheCanonicalGoRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	owner, empty, service := " ALICE ", "", "system:serviceaccount:example:worker"
	for _, actor := range []model.Actor{
		{Kind: "user", ID: " Alice "},
		{Kind: "session", ID: "named", Owner: &owner},
		{Kind: "session", ID: "proved-owned", Owner: &owner, Proven: true},
		{Kind: "session", ID: "proved-unowned", Proven: true},
		{Kind: "session", ID: "claimed-unowned"},
		{Kind: "session", ID: "proved-with-workload", Proven: true, Service: &service},
		{Kind: "session", ID: "claimed-with-workload", Service: &service},
		{Service: &service},
		{Kind: "service", ID: service},
		{Kind: "session", Owner: &empty},
		{},
		{ID: "opaque"},
	} {
		want, proved := provedAuthor(actor)
		for _, input := range []struct {
			name  string
			value any
		}{{"stored actor", actor}, {"authenticated viewer", model.CallerCredentialOf(actor)}} {
			encoded, err := json.Marshal(input.value)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := database.Pool.QueryRow(t.Context(), `select public.dispatch_graph_author($1::jsonb)`, encoded).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if !proved {
				if raw != nil {
					t.Errorf("%s of %+v names %s, want no author", input.name, actor, raw)
				}
				continue
			}
			var got author
			var members map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &members); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) || len(members) != 2 {
				t.Errorf("%s of %+v = %s, want exactly %+v", input.name, actor, raw, want)
			}
		}
	}
}
