package projectcmd

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestLimitListPrintsTheTSTextAndTheLimitsObject(t *testing.T) {
	schema := readsFixture(t, "limits.json")
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-schema": {{Body: schema}}}}
	if err := readsRun(t, x, limitList, "limit"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "read-schema")
	if x.Calls[0].In.Query != nil || x.Calls[0].In.Body != nil {
		t.Errorf("read-schema sent %+v, want no query and no body", x.Calls[0].In)
	}
	printed := readsRequireText(t, x, readsTSText(t, "limits")+"\n")
	if printed.Kind != clikit.Resource {
		t.Errorf("kind = %q, want resource", printed.Kind)
	}
	var whole struct {
		Limits json.RawMessage `json:"limits"`
	}
	if err := json.Unmarshal(schema, &whole); err != nil {
		t.Fatal(err)
	}
	readsJSONEqual(t, printed.Body, whole.Limits)
}

func TestLimitListAnswerWithoutLimitsFails(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-schema": {{Body: []byte(`{"version":"v2"}`)}}}}
	readsRequireExit(t, x, readsRun(t, x, limitList, "limit"), clikit.Failed, "")
}

func TestLimitListDryRunSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, limitList, "limit"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{}\n")
}
