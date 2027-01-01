//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// brokerExchange is one read that the secrets broker makes of Dispatch, and Dispatch's answer.
// Caller names the credential that asks. Body holds the members that the broker reads and no other,
// so a member that the broker ignores does not change the sample. A member that the broker starts to
// read is missing here until its name is added to the readMembers of its read.
type brokerExchange struct {
	Caller  string `json:"caller"`
	Request string `json:"request"`
	Status  int    `json:"status"`
	Body    any    `json:"body"`
}

// readMembers names the members of an answer that its reader reads. A nil readMembers is the whole value,
// and the readMembers of a list are those of each of its elements.
type readMembers map[string]readMembers

func (m readMembers) of(value any) any {
	if m == nil {
		return value
	}
	switch value := value.(type) {
	case map[string]any:
		read := map[string]any{}
		for name, members := range m {
			if member, answered := value[name]; answered {
				read[name] = members.of(member)
			}
		}
		return read
	case []any:
		read := make([]any, len(value))
		for i, element := range value {
			read[i] = m.of(element)
		}
		return read
	}
	return value
}

// brokerExchangeOf is the exchange of caller's GET of path, which response answers. Of a refusal the
// broker reads the code alone, whatever it reads of an answer.
func brokerExchangeOf(t *testing.T, caller, path string, response *httptest.ResponseRecorder, reads readMembers) brokerExchange {
	t.Helper()
	if response.Code != http.StatusOK {
		reads = readMembers{"code": nil}
	}
	return brokerExchange{Caller: caller, Request: http.MethodGet + " " + path, Status: response.Code, Body: reads.of(apitest.DecodeBody[any](t, response))}
}

// holdBrokerExchanges requires file, a path from the repository's root, to hold exchanges, with each
// time replaced by one fixed time and each UUID by its number in order of appearance. The broker's
// test that names file runs the broker's own client on it.
func holdBrokerExchanges(t *testing.T, file string, exchanges ...brokerExchange) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(exchanges); err != nil {
		t.Fatalf("encode the broker's exchanges: %v", err)
	}
	numbered := map[string]string{}
	answered := apitest.KeywordUUID.ReplaceAllStringFunc(apitest.KeywordTime.ReplaceAllLiteralString(encoded.String(), "2000-01-01T00:00:00Z"), func(id string) string {
		if numbered[id] == "" {
			numbered[id] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(numbered)+1)
		}
		return numbered[id]
	})

	path := filepath.Join(testcheckout.RepositoryRoot(t), filepath.FromSlash(file))
	if *apitest.UpdateFixtures {
		if err := os.WriteFile(path, []byte(answered), 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
		return
	}
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; Dispatch answers:\n%s", file, err, answered)
	}
	var want, got any
	if err := json.Unmarshal(held, &want); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if err := json.Unmarshal([]byte(answered), &got); err != nil {
		t.Fatalf("decode the broker's exchanges: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Dispatch does not answer the broker as %s holds; run this test with -update, then the broker's test that names the file. Dispatch answers:\n%s", file, answered)
	}
}
