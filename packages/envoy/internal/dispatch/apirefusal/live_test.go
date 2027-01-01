package apirefusal_test

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestLiveErrorsKeepTheirProtocolBytes(t *testing.T) {
	for _, row := range []struct {
		name    string
		sub     string
		code    apicode.Code
		message string
		want    string
		logged  int
	}{
		{"ordinary", "legion-1", apicode.LegionNotConfigured, "this project has no Legion daemon", `{"type":"error","sub":"legion-1","code":"LEGION_NOT_CONFIGURED","message":"this project has no Legion daemon"}`, 0},
		{"renamed ordinary", "view-1", apicode.ParentCycle, "a parent loop", `{"type":"error","sub":"view-1","code":"PARENT_INPUT","message":"a parent loop"}`, 0},
		{"v1 only", "view-1", apicode.APIV1Ended, "v1 ended", `{"type":"error","sub":"view-1","code":"API_V1_ENDED","message":"v1 ended"}`, 0},
		{"frame", "view-1", apicode.InvalidFrame, "invalid view", `{"type":"error","sub":"view-1","code":"INVALID_FRAME","message":"invalid view"}`, 0},
		{"a code of /api/v2 alone", "view-1", apicode.NoRoute, "no route", `{"type":"error","sub":"view-1","code":"INTERNAL","message":"no route"}`, 1},
		{"no code", "view-1", apicode.Code{}, "no code", `{"type":"error","sub":"view-1","code":"INTERNAL","message":"no code"}`, 1},
		{"no subscription", "", apicode.InvalidFrame, "invalid frame", `{"type":"error","code":"INVALID_FRAME","message":"invalid frame"}`, 0},
		{"empty message", "view-1", apicode.TooManySubscriptions, "", `{"type":"error","sub":"view-1","code":"TOO_MANY_SUBSCRIPTIONS","message":""}`, 0},
		{"escaped strings", "a <b> & \"c\" é\u2028\n", apicode.InvalidFrame, "a <b> & \"c\" é\u2028\n", `{"type":"error","sub":"a \u003cb\u003e \u0026 \"c\" é\u2028\n","code":"INVALID_FRAME","message":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := recordLogs(t)
			got, err := json.Marshal(apirefusal.LiveError(row.sub, row.code, row.message))
			if err != nil || string(got) != row.want {
				t.Errorf("frame = %q, %v; want %q", got, err, row.want)
			}
			logged := records.Records()
			if len(logged) != row.logged {
				t.Fatalf("LiveError logged %d records, want %d", len(logged), row.logged)
			}
			for _, record := range logged {
				attrs := attrsOf(record)
				if code, site := attrs["code"].String(), attrs["site"].String(); record.Level != slog.LevelError || code != row.code.String() || !strings.Contains(site, "live_test.go:") {
					t.Errorf("the log line is %s with code %q and site %q, want ERROR, %q and the line of this test", record.Level, code, site, row.code.String())
				}
			}
		})
	}
}
