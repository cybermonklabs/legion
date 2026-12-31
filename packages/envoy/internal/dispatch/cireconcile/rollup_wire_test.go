package cireconcile

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestRollupGraphQLRequestBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		heads     []rollupHead
		variables string
	}{
		{name: "empty", variables: `{}`},
		{name: "one", heads: []rollupHead{{owner: "acme", name: "widgets", sha: "head"}}, variables: `{"n0":"widgets","o0":"acme","s0":"head"}`},
		{name: "numbered ordering", heads: []rollupHead{{owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}, {owner: "o", name: "n", sha: "s"}}, variables: `{"n0":"n","n1":"n","n10":"n","n2":"n","n3":"n","n4":"n","n5":"n","n6":"n","n7":"n","n8":"n","n9":"n","o0":"o","o1":"o","o10":"o","o2":"o","o3":"o","o4":"o","o5":"o","o6":"o","o7":"o","o8":"o","o9":"o","s0":"s","s1":"s","s10":"s","s2":"s","s3":"s","s4":"s","s5":"s","s6":"s","s7":"s","s8":"s","s9":"s"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			var body []byte
			handle := func(w http.ResponseWriter, r *http.Request) {
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				_, _ = io.WriteString(w, `{"data":{}}`)
			}
			client := fake.clientAt(githubtest.Server(t, githubtest.Spec{Handle: handle}), nil)
			query, vars := rollupQuery(row.heads)
			if _, _, _, _, err := client.GraphQLTimed(t.Context(), "installation-token", query, vars, githubapp.GraphQLBulk); err != nil {
				t.Fatal(err)
			}
			encodedQuery, err := json.Marshal(query)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"query":` + string(encodedQuery) + `,"variables":` + row.variables + `}`
			if string(body) != want {
				t.Errorf("request bytes = %s, want %s", body, want)
			}
		})
	}
}
