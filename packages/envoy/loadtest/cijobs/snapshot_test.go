package cijobs

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestThePopulationSelectsOnlyTheNewestCompleteSnapshot(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"installation-list.log", "installation-list-logging.json"} {
		t.Run(name, func(t *testing.T) {
			p, err := PopulationFromLogs(fixture(t, name), "0000000001")
			if err != nil || !p.Complete || len(p.Installations) != 3 || p.Proof == ProvisionalProof {
				t.Fatalf("snapshot %+v %v", p, err)
			}
		})
	}
	snapshot := func(count int, ids ...string) []byte {
		entries := []map[string]string{}
		for _, id := range ids {
			entries = append(entries, map[string]string{"id": id, "owner": "owner-a"})
		}
		b, _ := json.Marshal(map[string]any{"time": "2026-12-08T00:01:00Z", "msg": "github_installation_list", "app_id": "0000000001", "app_slug": "app-placeholder", "installations": count, "installation_list": entries})
		return append(b, '\n')
	}
	for _, row := range []struct {
		name     string
		raw      []byte
		complete bool
		count    int
	}{{"new installation added", snapshot(4, "1", "2", "3", "4"), true, 4}, {"removed installation stays removed", snapshot(2, "1", "2"), true, 2}, {"successful empty answer", snapshot(0), true, 0}, {"partial replacement", snapshot(3, "4"), false, -1}, {"wrong App ignored", bytes.ReplaceAll(snapshot(1, "4"), []byte(`"app_id":"0000000001"`), []byte(`"app_id":"0000000002"`)), true, 3}, {"latest list refused", []byte("{\"time\":\"2026-12-08T00:02:00Z\",\"msg\":\"github_rate_reading\",\"app_id\":\"0000000001\",\"error\":\"list the installations: refused\"}\n"), false, -1}} {
		t.Run(row.name, func(t *testing.T) {
			raw := append(bytes.Clone(fixture(t, "installation-list.log")), row.raw...)
			p, err := PopulationFromLogs(raw, "0000000001")
			if err != nil || p.Complete != row.complete || row.count >= 0 && len(p.Installations) != row.count {
				t.Fatalf("population %+v %v", p, err)
			}
		})
	}
}
