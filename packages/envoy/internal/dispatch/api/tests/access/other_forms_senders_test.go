//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// The lists of writes name a row as the table does, and each of their senders asks for that row where
// a client does: an entry at the address of its route, whether or not its old address is still served.
func TestAListedWriteIsSentWhereItsRowIsServed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	const title = "The issue of a listed write"
	issue := rig.Issue(t, apitest.BrokerTestProject, title, nil)
	person := func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }
	const titles = "/api/v2/_test/issues/{key}/made-up-titles"
	for _, row := range []struct{ name, path, want string }{
		{testserver.MadeUpReadingOfATitle, titles, `{"reading":"titled"}`},
		{testserver.MadeUpReadingOfMine + " (titled)", titles, `{"reading":"titled","heading":"` + title + `"}`},
		{testserver.MadeUpReadingOfAnIssue, "/api/v2/_test/issues/{key}/made-up-readings", `{"reading":"` + title + `"}`},
	} {
		answer := rig.SendWrite(t, apitest.AskWrite{Route: row.name, Path: row.path}, issue, "", 0, "", person, "")
		if answer.Code != http.StatusOK || strings.TrimSpace(answer.Body.String()) != row.want {
			t.Errorf("%s answers %d %s, want %s", row.name, answer.Code, answer.Body, row.want)
		}
	}
	sender := &testserver.UnreadableRowSender{Rig: rig}
	caller := apitest.UnreadableRowCaller{Name: "a person", Request: apitest.UnreadableStateAtABrowser(apitest.BrokerTestPerson)}
	write := testserver.UnreadableRowWrite{Route: testserver.MadeUpWritingOfAnIssue, Method: http.MethodPost, Path: "/api/v2/_test/issues/{key}/made-up-writings"}
	if answer := sender.Send(t, caller, write, map[string]any{}, issue, ""); answer.Code != http.StatusOK || strings.TrimSpace(answer.Body.String()) != `{"writing":"note"}` {
		t.Errorf("%s answers %d %s, want the note of the case", write.Route, answer.Code, answer.Body)
	}
}
