package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestARowTakesTheTopicsOfAReturnOverOnce(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	_, kv := rawInterestBucket(t, conn)
	const before, back, since = "notifications.dispatch.issue.KEY-1.>", "notifications.dispatch.issue.KEY-2.>", "notifications.dispatch.issue.KEY-3.>"
	for sessionID, held := range map[string]func(sessionID string){
		"ses_live": func(sessionID string) {
			if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work"}, []string{contracts.LegacyAgentSubject(sessionID), before}); err != nil {
				t.Fatal(err)
			}
		},
		"ses_none": func(string) {},
		"ses_damaged": func(sessionID string) {
			if _, err := kv.Put(sessionID, []byte("{")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		held(sessionID)
		live, own := sessionID == "ses_live", contracts.LegacyAgentSubject(sessionID)
		want := []string{back}
		if live {
			want = []string{own, back}
		}
		requireRow := func(stay uint64, stopped bool, want []string) {
			t.Helper()
			row, _, err := reg.RefreshAtLeader(t.Context(), sessionID)
			if err != nil || row.Stay != stay || row.Stopped != stopped || !slices.Equal(row.Topics, want) || (row.MachineID == "") != stopped {
				t.Fatalf("%s: the row is %+v, %v; want stay %d, stopped %t, topics %v", sessionID, row, err, stay, stopped, want)
			}
		}
		if _, err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, false, nil); err != nil {
			t.Fatal(err)
		}
		requireRow(8, !live, want)

		if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1"}, []string{own, since}); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.TakeReturn(t.Context(), sessionID, 8, []string{back}, false, nil); err != nil {
			t.Fatal(err)
		}
		requireRow(8, false, []string{own, back, since})

		if _, err := reg.TakeReturn(t.Context(), sessionID, 12, []string{before}, false, nil); err != nil {
			t.Fatal(err)
		}
		requireRow(12, false, []string{own, before})

		if err := kv.Delete(sessionID); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.TakeReturn(t.Context(), sessionID, 12, []string{before}, true, nil); err != nil {
			t.Fatal(err)
		}
		requireRow(12, true, nil)
	}
}
