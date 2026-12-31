package githubapi

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var updateContract = flag.Bool("update", false, "rewrite testdata/proxy-contract.json from the proxy's declarations")

const contractPath = "testdata/proxy-contract.json"

var contractQueries = []string{
	"head_sha=" + strings.Repeat("a", 40),
	"head_sha=" + strings.Repeat("a", 40) + "&per_page=100&page=2",
	"per_page=100&page=1",
	"head_sha=" + strings.Repeat("a", 40) + "&head_sha=" + strings.Repeat("b", 40),
	"head_sha=" + strings.Repeat("a", 40) + "&branch=main",
	"head_sha=" + strings.Repeat("a", 39),
	"head_sha=" + strings.Repeat("a", 64),
	"head_sha=" + strings.Repeat("a", 63),
	"",
}

var contractCheckRunsQueries = []string{
	"",
	"per_page=100&page=2",
	"page=1",
	"per_page=100&page=1&page=2",
	"per_page=100&filter=all",
	"head_sha=" + strings.Repeat("a", 40),
}

type proxyContract struct {
	Prefix             string          `json:"prefix"`
	Readable           string          `json:"readable"`
	ReferenceGroup     string          `json:"referenceGroup"`
	CheckRunsGroup     string          `json:"checkRunsGroup"`
	CheckRunsQuery     string          `json:"checkRunsQuery"`
	CheckRunsChecks    map[string]bool `json:"checkRunsQueries"`
	WorkflowRunsGroup  string          `json:"workflowRunsGroup"`
	WorkflowRunsQuery  string          `json:"workflowRunsQuery"`
	WorkflowRunsCommit string          `json:"workflowRunsCommit"`
	WorkflowRunsChecks map[string]bool `json:"workflowRunsQueries"`
	ErrorCodes         []string        `json:"errorCodes"`
	CheckRuns          any             `json:"checkRuns"`
	WorkflowRuns       any             `json:"workflowRuns"`
}

func fieldsOf(t reflect.Type) any {
	switch t.Kind() {
	case reflect.Struct:
		fields := map[string]any{}
		for i := range t.NumField() {
			field := t.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			fields[name] = fieldsOf(field.Type)
		}
		return fields
	case reflect.Slice:
		return []any{fieldsOf(t.Elem())}
	case reflect.Pointer:
		return map[string]any{"$nullable": fieldsOf(t.Elem())}
	case reflect.Int, reflect.Int64:
		return "integer"
	case reflect.String:
		return "string"
	}
	panic("fieldsOf: no JSON type for " + t.String())
}

func verdicts(group int, queries []string) map[string]bool {
	for _, read := range kinds {
		if read.group == group {
			verdicts := map[string]bool{}
			for _, query := range queries {
				verdicts[query] = read.query(query)
			}
			return verdicts
		}
	}
	panic("verdicts: no kind of read fills group " + readable.SubexpNames()[group])
}

func renderContract() []byte {
	names := readable.SubexpNames()
	contract := proxyContract{
		Prefix:             Prefix,
		Readable:           readable.String(),
		ReferenceGroup:     names[referenceGroup],
		CheckRunsGroup:     names[checksGroup],
		CheckRunsQuery:     pageQuery.String(),
		CheckRunsChecks:    verdicts(checksGroup, contractCheckRunsQueries),
		WorkflowRunsGroup:  names[runsGroup],
		WorkflowRunsQuery:  workflowRunsQuery.String(),
		WorkflowRunsCommit: workflowRunsCommit,
		WorkflowRunsChecks: verdicts(runsGroup, contractQueries),
		ErrorCodes:         []string{apicode.MethodNotAllowed.ServerName(), apicode.GitHubPathRefused.ServerName(), apicode.GitHubAppNotInstalled.ServerName(), apicode.GitHubTokenUnavailable.ServerName(), apicode.GitHubUpstream.ServerName(), apicode.GitHubRateLimited.ServerName(), apicode.GitHubStorageUnavailable.ServerName()},
		CheckRuns:          fieldsOf(reflect.TypeFor[checkRuns]()),
		WorkflowRuns:       fieldsOf(reflect.TypeFor[workflowRuns]()),
	}
	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(contract); err != nil {
		panic(err)
	}
	return rendered.Bytes()
}

func TestProxyContractFile(t *testing.T) {
	rendered := renderContract()
	if *updateContract {
		if err := os.WriteFile(contractPath, rendered, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("read %s: %v; write it with go test ./internal/dispatch/githubapi/ -run TestProxyContractFile -update", contractPath, err)
	}
	if !bytes.Equal(committed, rendered) {
		t.Fatalf("%s differs from the proxy's declarations; rewrite it with go test ./internal/dispatch/githubapi/ -run TestProxyContractFile -update\nrendered:\n%s", contractPath, rendered)
	}
}
