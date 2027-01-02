package natslayout_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const digestGraph = `accounts {
  JETSTREAM {
    jetstream: enabled
    users: [{"user": "user-one", "password": "pw-1", "permissions": {"publish": {"allow": ["foo"], "deny": ["bar"]}}}]
    exports: [
      {"service": "service.>", "accounts": ["CLIENTS", "OTHER"], "response_type": "stream", "response_threshold": "2m"}
      {"stream": "events.>", "accounts": ["CLIENTS"]}
    ]
    mappings: {"source.*": [{"destination": "dest.$1", "weight": 60, "cluster": "east"}, {"destination": "backup.$1", "weight": 40, "cluster": "west"}]}
  }
  CLIENTS {
    imports: [
      {"service": {"account": "JETSTREAM", "subject": "service.>"}, "to": "local.>"}
      {"stream": {"account": "JETSTREAM", "subject": "events.>"}, "prefix": "local"}
    ]
  }
  OTHER {}
}
`

func graphDigest(t *testing.T, text string) string {
	t.Helper()
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(text))
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{64}$`, digest)
	return digest
}

func parsedGraph(t *testing.T, text string) map[string]any {
	t.Helper()
	parsed, err := conf.Parse(text)
	require.NoError(t, err)
	return parsed
}

// The graph holds each setting that a server reads from the accounts, also who may sign in and the
// crossings of one machine, which the digest leaves out.
func TestDeclaredGraphHoldsWhatItsDigestLeavesOutOfTheAccounts(t *testing.T) {
	t.Parallel()
	machine := natsgrant.EdgeInboxPrefix("example-machine") + ".>"
	const layout = "PING_MAX: 2\nping_interval: \"2m\"\nno_auth_user: \"example\"\nserver_tags: [\"envoy-layout-first-hold\"]\nserver_metadata: {\"region\": \"example\"}\nMax_Payload: 1024\n"
	export := `      {"stream": "` + machine + `", "accounts": ["CLIENTS"]}` + "\n"
	text := strings.Replace(digestGraph, "    exports: [\n", "    exports: [\n"+export, 1)
	text = strings.Replace(text, "    imports: [\n", "    imports: [\n"+`      {"stream": {"account": "JETSTREAM", "subject": "`+machine+`"}}`+"\n", 1) + layout
	graph, err := natslayout.DeclaredGraphOf([]byte(text))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"max_payload": int64(1024)}, graph.Options)
	require.ElementsMatch(t, []string{"jetstream", "users", "exports", "mappings"}, slices.Collect(maps.Keys(graph.Accounts["JETSTREAM"])))
	require.Contains(t, graph.Accounts["JETSTREAM"]["exports"], map[string]any{"stream": machine, "accounts": []any{"CLIENTS"}})
	require.Len(t, graph.Accounts["CLIENTS"]["imports"], 3)
	require.Equal(t, graphDigest(t, digestGraph+layout), graphDigest(t, text))
}

func graphJSON(t *testing.T, value any) string {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(value))
	return out.String()
}

func TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph(t *testing.T) {
	baseline := graphDigest(t, digestGraph)
	t.Run("independent canonical digest fixtures", func(t *testing.T) {
		require.Equal(t, "4151d9fe00e96043d867971beb750a7614cba0fe7434335ed9aace71f2e67812", graphDigest(t, `accounts { A {} }`))
		require.Equal(t, "3ab0514b775ab507ddb622a010d661937f03f56e2aba3b297c3e05ba9f3b9a19", graphDigest(t, `accounts { A {}, B {} }`))
	})
	t.Run("the link of the old servers is graph, and its variable stays one", func(t *testing.T) {
		t.Setenv(natslayout.HubLinkSeedVariable, "a seed that nothing reads")
		linked := graphDigest(t, digestGraph+"\n"+linkToNewServers)
		require.NotEqual(t, baseline, linked)
		require.Equal(t, linked, graphDigest(t, digestGraph+"\n"+strings.Replace(linkToNewServers, "$"+natslayout.HubLinkSeedVariable, `"validation-seed"`, 1)))
		_, err := natslayout.DeclaredGraphOf([]byte(strings.Replace(linkToNewServers, natslayout.HubLinkSeedVariable, "HOME", 1)))
		require.ErrorContains(t, err, "a variable reference")
	})
	t.Run("layout tag alone is not graph", func(t *testing.T) {
		for _, tag := range []string{"first-hold", "containment"} {
			require.Equal(t, baseline, graphDigest(t, digestGraph+"\nserver_tags: [\"envoy-layout-"+tag+"\"]\n"))
		}
	})
	t.Run("a login level is not graph", func(t *testing.T) {
		for _, level := range []string{"0", "1"} {
			require.Equal(t, baseline, graphDigest(t, digestGraph+"\nserver_metadata: {\"envoy-login-level\": \""+level+"\"}\n"))
		}
	})
	t.Run("users credentials and permissions are not graph", func(t *testing.T) {
		changed := strings.NewReplacer("user-one", "another-user", "pw-1", "pw-2", `["foo"]`, `["different"]`, `["bar"]`, `["other"]`).Replace(digestGraph)
		require.Equal(t, baseline, graphDigest(t, changed))
		withDefaults := strings.Replace(digestGraph, "jetstream: enabled", `jetstream: enabled
 default_permissions: {"publish": ["one"], "subscribe": ["two"]}`, 1)
		require.Equal(t, baseline, graphDigest(t, withDefaults))
		require.Equal(t, baseline, graphDigest(t, strings.Replace(withDefaults, `"publish": ["one"]`, `"publish": ["different"]`, 1)))
	})
	t.Run("row order account order comments and formatting", func(t *testing.T) {
		parsed := parsedGraph(t, digestGraph)
		accounts := parsed["accounts"].(map[string]any)
		for _, raw := range accounts {
			account := raw.(map[string]any)
			for _, key := range []string{"imports", "exports"} {
				if rows, ok := account[key].([]any); ok && len(rows) == 2 {
					rows[0], rows[1] = rows[1], rows[0]
				}
			}
		}
		jetstream := accounts["JETSTREAM"].(map[string]any)
		exports := jetstream["exports"].([]any)
		for _, raw := range exports {
			row := raw.(map[string]any)
			if _, ok := row["service"]; ok {
				row["accounts"] = []any{"OTHER", "CLIENTS"}
			}
		}
		mappings := jetstream["mappings"].(map[string]any)["source.*"].([]any)
		mappings[0], mappings[1] = mappings[1], mappings[0]
		require.Equal(t, baseline, graphDigest(t, "# include /not/read and $ENV are comments\n"+graphJSON(t, parsed)))
	})
	for _, row := range []struct{ name, old, replacement string }{
		{"account membership", "OTHER {}", "OTHER {}\n NEW {}"},
		{"JetStream membership", "jetstream: enabled", "jetstream: false"},
		{"service import source", `"account": "JETSTREAM", "subject": "service.>"`, `"account": "OTHER", "subject": "service.>"`},
		{"service import subject", `"subject": "service.>"`, `"subject": "service.changed.>"`},
		{"service local mapping", `"to": "local.>"`, `"to": "other.>"`},
		{"stream import source", `"account": "JETSTREAM", "subject": "events.>"`, `"account": "OTHER", "subject": "events.>"`},
		{"stream import subject", `"subject": "events.>"`, `"subject": "events.changed.>"`},
		{"stream local prefix", `"prefix": "local"`, `"prefix": "different"`},
		{"stream local mapping", `"prefix": "local"`, `"to": "mapped.>"`},
		{"service export subject", `"service": "service.>"`, `"service": "service.changed.>"`},
		{"stream export subject", `"stream": "events.>"`, `"stream": "other.>"`},
		{"approved destinations", `["CLIENTS", "OTHER"]`, `["CLIENTS"]`},
		{"response type", `"response_type": "stream"`, `"response_type": "singleton"`},
		{"response threshold", `"response_threshold": "2m"`, `"response_threshold": "3m"`},
		{"mapping source", `"source.*"`, `"other-source.*"`},
		{"mapping destination", "dest.$1", "other.$1"},
		{"mapping weight", `"weight": 60`, `"weight": 59`},
		{"mapping cluster", `"cluster": "east"`, `"cluster": "central"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := strings.Replace(digestGraph, row.old, row.replacement, 1)
			require.NotEqual(t, digestGraph, changed)
			require.NotEqual(t, baseline, graphDigest(t, changed))
		})
	}
	type inboxRow struct{ exporter, subject string }
	for _, fixture := range []struct {
		name      string
		unrelated []inboxRow
	}{
		{"authorization-first-hold.golden", []inboxRow{
			{"SERVING", "_INBOX_envoy_edge_example-edge.>"},
			{"JETSTREAM", "_INBOX_envoy_edge_example-edge.other.>"},
		}},
		{"authorization-containment.golden", []inboxRow{
			{"SERVING", "_INBOX_envoy_edge_example-edge.>"},
			{"JETSTREAM", "_INBOX_envoy_edge_example-edge.other.>"},
			{"JETSTREAM", "_INBOX_envoy_edge_example-edge.>"},
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "infra", "core", "testdata", fixture.name))
			require.NoError(t, err)
			text := string(data)
			digest := graphDigest(t, text)
			changed := strings.ReplaceAll(text, "_INBOX_envoy_edge_example-edge", "_INBOX_envoy_edge_other%2Ehost")
			require.NotEqual(t, text, changed)
			require.Equal(t, digest, graphDigest(t, changed))
			var without []string
			for _, line := range strings.Split(text, "\n") {
				if !strings.Contains(line, "_INBOX_envoy_edge_example-edge") {
					without = append(without, line)
				}
			}
			require.Equal(t, digest, graphDigest(t, strings.Join(without, "\n")))
			for _, row := range fixture.unrelated {
				t.Run("unrelated inbox row "+row.exporter+" "+row.subject, func(t *testing.T) {
					parsed := parsedGraph(t, text)
					accounts := parsed["accounts"].(map[string]any)
					exporter := accounts[row.exporter].(map[string]any)
					exporter["exports"] = append(exporter["exports"].([]any), map[string]any{"stream": row.subject, "accounts": []any{"CLIENTS"}})
					clients := accounts["CLIENTS"].(map[string]any)
					clients["imports"] = append(clients["imports"].([]any), map[string]any{"stream": map[string]any{"account": row.exporter, "subject": row.subject}})
					require.NotEqual(t, digest, graphDigest(t, graphJSON(t, parsed)))
				})
			}
			unpaired := strings.Replace(text, `{"accounts": ["CLIENTS"], "stream": "_INBOX_envoy_edge_example-edge`, `{"accounts": ["OTHER"], "stream": "_INBOX_envoy_edge_example-edge`, 1)
			require.NotEqual(t, text, unpaired)
			require.NotEqual(t, digest, graphDigest(t, unpaired))
			for _, change := range []struct {
				name     string
				imported bool
				mutate   func(map[string]any)
			}{
				{"export extra property", false, func(row map[string]any) { row["future_export"] = true }},
				{"export response", false, func(row map[string]any) { row["response_type"] = "stream" }},
				{"import prefix", true, func(row map[string]any) { row["prefix"] = "other" }},
				{"import mapping", true, func(row map[string]any) { row["to"] = "other.>" }},
				{"import extra property", true, func(row map[string]any) { row["future_import"] = true }},
			} {
				t.Run(change.name, func(t *testing.T) {
					parsed := parsedGraph(t, text)
					accounts := parsed["accounts"].(map[string]any)
					name, key := "JETSTREAM", "exports"
					if change.imported {
						name, key = "CLIENTS", "imports"
					}
					var mutated bool
					for _, raw := range accounts[name].(map[string]any)[key].([]any) {
						row := raw.(map[string]any)
						subject, _ := row["stream"].(string)
						if ref, ok := row["stream"].(map[string]any); ok {
							subject, _ = ref["subject"].(string)
						}
						if strings.HasPrefix(subject, "_INBOX_envoy_edge_example-edge.") {
							change.mutate(row)
							mutated = true
							break
						}
					}
					require.True(t, mutated)
					require.NotEqual(t, digest, graphDigest(t, graphJSON(t, parsed)))
				})
			}
		})
	}
	t.Run("unknown graph fields are preserved or refused", func(t *testing.T) {
		for _, text := range []string{
			strings.Replace(digestGraph, "jetstream: enabled", "jetstream: enabled\n future_graph: {\"enabled\": true}", 1),
			strings.Replace(digestGraph, `"response_type": "stream"`, `"future_export": true, "response_type": "stream"`, 1),
			strings.Replace(digestGraph, `"prefix": "local"`, `"prefix": "local", "future_import": true`, 1),
			digestGraph + "future_graph: {\"enabled\": true}\n",
			strings.Replace(digestGraph, `"account": "JETSTREAM", "subject": "events.>"`, `"account": "JETSTREAM", "subject": "events.>", "future_reference": true`, 1),
			strings.Replace(digestGraph, `"cluster": "east"`, `"cluster": "east", "future_mapping": true`, 1),
		} {
			digest, err := natslayout.DeclaredGraphDigestOf([]byte(text))
			if err == nil {
				require.NotEqual(t, baseline, digest)
			}
		}
	})
	t.Run("malformed graph has no configuration contents", func(t *testing.T) {
		for _, text := range []string{`accounts: "private-config-value"`, `accounts { A: "private-config-value" }`, `accounts { A { imports: "private-config-value" } }`, `accounts { A { exports: ["private-config-value"] } }`, `accounts { A { mappings: "private-config-value" } }`, `accounts { private-config-value`} {
			_, err := natslayout.DeclaredGraphDigestOf([]byte(text))
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-config-value")
		}
	})
	t.Run("no includes or environment lookup", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("graph.conf", []byte("accounts { FROM_FILE {} }"), 0600))
		t.Setenv("ENVOY_DIGEST_GRAPH_TEST", "{ FROM_ENV {} }")
		for _, row := range []struct{ text, followed string }{
			{"include graph.conf", "FROM_FILE"},
			{"InClUdE 'graph.conf'", "FROM_FILE"},
			{`accounts { include "graph.conf" }`, "FROM_FILE"},
			{"accounts: $ENVOY_DIGEST_GRAPH_TEST", "FROM_ENV"},
			{"accounts { A { imports: $ENVOY_DIGEST_GRAPH_TEST } }", "FROM_ENV"},
			{"ping_max: -1# x \"\ninclude graph.conf\n# \"", "FROM_FILE"},
			{"ping_max: -1# x \"\naccounts: $ENVOY_DIGEST_GRAPH_TEST\n# \"", "FROM_ENV"},
			{"# x\rinclude graph.conf", "FROM_FILE"},
		} {
			t.Run(row.text, func(t *testing.T) {
				require.Contains(t, graphJSON(t, parsedGraph(t, row.text)), row.followed)
				_, err := natslayout.DeclaredGraphDigestOf([]byte(row.text))
				require.ErrorContains(t, err, "without includes or variables")
				require.NotContains(t, err.Error(), "graph.conf")
				require.NotContains(t, err.Error(), "ENVOY_DIGEST_GRAPH_TEST")
			})
		}
		t.Run("the review's probe with its comment on a line of its own", func(t *testing.T) {
			require.Equal(t, graphDigest(t, "ping_max: -1\n"), graphDigest(t, "ping_max: -1\n# x \"\n# include graph.conf\n# \""))
		})
	})
}
