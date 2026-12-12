package api

import (
	"encoding/json"
	"testing"
)

// The trace handler refuses a request without method or path. Its documents must
// require both, while an untagged Shape.Params key and the global session stay
// optional. The deploys handler likewise requires its repository query.
func TestTheAttemptTraceDocumentsItsRequiredQuery(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		version apiVersion
		path    string
		query   map[string]bool
	}{
		{
			name: "trace-v1", version: apiV1, path: "/api/v1/writes/_test/attempts",
			query: map[string]bool{"method": true, "path": true, "session": false},
		},
		{
			name: "trace-v2", version: apiV2, path: "/api/v2/_test/writes/attempts",
			query: map[string]bool{"method": true, "path": true, "session": false},
		},
		{
			name: "untagged-query", version: apiV1, path: "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
			query: map[string]bool{"wait": false},
		},
		{
			name: "deploy-repository", version: apiV1, path: "/api/v1/deploys",
			query: map[string]bool{"repo": true},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var document struct {
				Paths map[string]struct {
					Get struct {
						Parameters []struct {
							Name     string `json:"name"`
							In       string `json:"in"`
							Required bool   `json:"required"`
						} `json:"parameters"`
					} `json:"get"`
				} `json:"paths"`
			}
			if err := json.Unmarshal(renderOpenAPI(t, test.version), &document); err != nil {
				t.Fatal(err)
			}
			operation, ok := document.Paths[test.path]
			if !ok {
				t.Fatalf("GET %s is absent from OpenAPI", test.path)
			}
			found := make(map[string]bool, len(test.query))
			for _, parameter := range operation.Get.Parameters {
				if parameter.In != "query" {
					continue
				}
				if required, checked := test.query[parameter.Name]; checked {
					found[parameter.Name] = true
					if parameter.Required != required {
						t.Errorf("GET %s query %s required=%t, want %t to match its handler", test.path, parameter.Name, parameter.Required, required)
					}
				}
			}
			for name := range test.query {
				if !found[name] {
					t.Errorf("GET %s omits query parameter %s", test.path, name)
				}
			}
		})
	}
}
