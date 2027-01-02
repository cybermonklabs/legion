//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type readerOwner struct {
	Name string `json:"name"`
}

type newReader struct {
	Name   string       `json:"name" required:"true"`
	Scopes []string     `json:"scopes"`
	Owner  *readerOwner `json:"owner"`
}

type strictReader struct {
	_      struct{} `json:"-" additionalProperties:"false"`
	Name   string   `json:"name" required:"true"`
	Scopes []string `json:"scopes"`
}

type openReader struct {
	State string `json:"state"`
	Hours int    `json:"hours"`
}

func hearing[B any](noun string, form routing.BodyForm, heard *[]any) routing.Binding {
	return routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[writtenInput[B], testserver.PaintOutput]) {
		operation.Huma.Path, operation.Policy.Versions, operation.Body = "/projects/{key}/"+noun, routing.OnlyV2, form
	}), func(_ context.Context, in *writtenInput[B]) (*testserver.PaintOutput, error) {
		*heard = append(*heard, in.Body)
		return &testserver.PaintOutput{Status: http.StatusOK}, nil
	}, routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) {
		return apitest.BrokerTestProject, false, nil
	}})
}

// TestHumaReadsNoBodyWithAMemberInAnotherLetterCase: without the refusal the handler runs without what
// that member gives, and its caller is answered as if it had been read.
func TestHumaReadsNoBodyWithAMemberInAnotherLetterCase(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	var heard []any
	server := served(t, rig.Deps(),
		hearing[newReader]("readers", routing.BodyForm{}, &heard),
		hearing[newReader]("checked-readers", routing.BodyForm{TextChecked: true}, &heard),
		hearing[newReader]("sensitive-readers", routing.BodyForm{Sensitive: true}, &heard),
		hearing[strictReader]("strict-readers", routing.BodyForm{}, &heard),
		hearing[newReader]("served-readers", routing.BodyForm{}, &heard).AtServedAddress(),
		hearing[any]("states", routing.BodyForm{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"open": reflect.TypeFor[openReader]()}}, &heard))
	type sending struct {
		noun, body string
		heard      any
		refused    string
	}
	sendings := []sending{
		{"served-readers", `{"Name":"x","Scopes":["read"],"owner":{"NAME":"o"}}`, newReader{Name: "x", Scopes: []string{"read"}, Owner: &readerOwner{Name: "o"}}, ""},
		{"states", `{"state":"open","hours":2,"unstated":1}`, openReader{State: "open", Hours: 2}, ""},
		{"states", `{"state":"open","Hours":2}`, nil, "body.Hours: the member is named hours, and letter case counts"},
		{"states", `{"State":"open","hours":2}`, nil, "body.State: the member is named state, and letter case counts"},
		{"strict-readers", `{"name":"x","Scopes":["read"]}`, nil, "body.Scopes: the member is named scopes, and letter case counts"},
		{"strict-readers", `{"name":"x","unstated":1}`, nil, "body.unstated: unexpected property"},
	}
	for _, noun := range []string{"readers", "checked-readers", "sensitive-readers"} {
		sendings = append(sendings,
			sending{noun, `{"name":"x","scopes":["read"],"unstated":1}`, newReader{Name: "x", Scopes: []string{"read"}}, ""},
			sending{noun, `{"name":"x","Scopes":["read"]}`, nil, "body.Scopes: the member is named scopes, and letter case counts"},
			sending{noun, `{"name":"x","scopes":["read"],"SCOPES":["write"]}`, nil, "body.SCOPES: the member is named scopes, and letter case counts"},
			sending{noun, `{"name":"x","owner":{"Name":"o"}}`, nil, "body.owner.Name: the member is named name, and letter case counts"},
			sending{noun, `{"Name":"x"}`, nil, "body.Name: the member is named name, and letter case counts"})
	}
	for _, sent := range sendings {
		heard = nil
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/"+sent.noun, json.RawMessage(sent.body)))
		if sent.refused == "" {
			if response.Code != http.StatusOK || !reflect.DeepEqual(heard, []any{sent.heard}) {
				t.Errorf("%s %s: answered %d %s and the handler heard %+v, want %+v", sent.noun, sent.body, response.Code, response.Body, heard, sent.heard)
			}
			continue
		}
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_INPUT"`) ||
			!strings.Contains(response.Body.String(), `"error":"`+sent.refused+`"`) || heard != nil {
			t.Errorf("%s %s: answered %d %s and the handler heard %+v, want 400 INVALID_INPUT that says %q alone, before the handler",
				sent.noun, sent.body, response.Code, response.Body, heard, sent.refused)
		}
	}
}

func TestABodyRefusedForALetterCaseLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	var heard []any
	server := served(t, rig.Deps(), hearing[newReader]("readers", routing.BodyForm{}, &heard), hearing[newReader]("sensitive-readers", routing.BodyForm{Sensitive: true}, &heard))
	for _, noun := range []string{"readers", "sensitive-readers"} {
		heard = nil
		key := "a-key-of-" + noun
		send := func(body string) *httptest.ResponseRecorder {
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/"+noun, json.RawMessage(body))
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			return response
		}
		kept := func() bool { return apitest.RequestKeysNaming(t, rig.Deps().Store, key)[key] != "" }
		if refused := send(`{"name":"x","Scopes":["read"]}`); refused.Code != http.StatusBadRequest || heard != nil || kept() {
			t.Errorf("%s: answered %d %s, the handler heard %+v, and the key is kept: %t, want 400 and nothing of it", noun, refused.Code, refused.Body, heard, kept())
		}
		const repaired = `{"name":"x","scopes":["read"]}`
		want := []any{newReader{Name: "x", Scopes: []string{"read"}}}
		if first := send(repaired); first.Code != http.StatusOK || apitest.Replayed(first) || !reflect.DeepEqual(heard, want) || !kept() {
			t.Errorf("%s: the repaired body under the same key answered %d %s, replayed: %t, the handler heard %+v, and the key is kept: %t, want a fresh 200 that is kept",
				noun, first.Code, first.Body, apitest.Replayed(first), heard, kept())
		}
		if again := send(repaired); again.Code != http.StatusOK || !apitest.Replayed(again) || len(heard) != 1 {
			t.Errorf("%s: the repaired body again answered %d %s, replayed: %t, after %d runs of the handler, want the kept answer", noun, again.Code, again.Body, apitest.Replayed(again), len(heard))
		}
	}
}
