package apirefusal_test

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestLiveErrorsKeepTheirProtocolBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		sub     string
		code    apicode.Code
		message string
		want    string
	}{
		{"ordinary", "legion-1", apicode.LegionNotConfigured, "this project has no Legion daemon", `{"type":"error","sub":"legion-1","code":"LEGION_NOT_CONFIGURED","message":"this project has no Legion daemon"}`},
		{"renamed ordinary", "view-1", apicode.ParentCycle, "a parent loop", `{"type":"error","sub":"view-1","code":"PARENT_INPUT","message":"a parent loop"}`},
		{"v1 only", "view-1", apicode.APIV1Ended, "v1 ended", `{"type":"error","sub":"view-1","code":"API_V1_ENDED","message":"v1 ended"}`},
		{"frame", "view-1", apicode.InvalidFrame, "invalid view", `{"type":"error","sub":"view-1","code":"INVALID_FRAME","message":"invalid view"}`},
		{"no subscription", "", apicode.InvalidFrame, "invalid frame", `{"type":"error","code":"INVALID_FRAME","message":"invalid frame"}`},
		{"empty message", "view-1", apicode.TooManySubscriptions, "", `{"type":"error","sub":"view-1","code":"TOO_MANY_SUBSCRIPTIONS","message":""}`},
		{"escaped strings", "a <b> & \"c\" é\u2028\n", apicode.InvalidFrame, "a <b> & \"c\" é\u2028\n", `{"type":"error","sub":"a \u003cb\u003e \u0026 \"c\" é\u2028\n","code":"INVALID_FRAME","message":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := json.Marshal(apirefusal.LiveError(row.sub, row.code, row.message))
			if err != nil || string(got) != row.want {
				t.Errorf("frame = %q, %v; want %q", got, err, row.want)
			}
		})
	}
}
