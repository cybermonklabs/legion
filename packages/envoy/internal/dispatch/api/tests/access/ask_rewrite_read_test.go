//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

// An ask on a file of an agent's conversation belongs to no project, so nobody can have it
// rewritten, while a party to the conversation reads it. To that party its rewrite is the empty
// one: null in JSON, and a stream of one end frame.
func TestTheRewriteOfAConversationFilesAskReadsEmptyToItsParty(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	ask := rig.FileAsk(t, "")
	rig.MakePrivate(t)
	party := rig.Presenting(t, rig.FileSessionToken())
	const path = "/api/v2/asks/{id}/rewrite"
	read := rig.SendWrite(apitest.AskWrite{Route: "GET " + path, Path: path}, "", ask, 0, "", party, "")
	if read.Code != http.StatusOK || strings.TrimSpace(read.Body.String()) != "null" {
		t.Errorf("the party's read of the rewrite: %d %s, want 200 null", read.Code, read.Body)
	}
	stream := rig.SendWrite(apitest.AskWrite{Route: "GET " + path, Path: path, Accept: apitest.EventStream}, "", ask, 0, "", party, "")
	if frames := apitest.StreamFrames(stream.Body.String()); stream.Code != http.StatusOK || !slices.Equal(frames, []string{"end {}"}) {
		t.Errorf("the party's stream of the rewrite: %d %s, want 200 and one end frame", stream.Code, stream.Body)
	}
	pressed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/asks/"+ask+"/rewrite", nil, apitest.ListedPerson)
	if pressed.Code != http.StatusNotFound || !answerRefusesWith(t, pressed, apicode.AskNotFound) {
		t.Errorf("a Rewrite of an ask of no project: %d %s, want 404 ASK_NOT_FOUND", pressed.Code, pressed.Body)
	}
}
