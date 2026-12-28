package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func (world *hiddenWriteWorld) diagnose(t *testing.T, drive compatibilityDrive, what string, reader hiddenWriteReader, answer hiddenWriteAnswer) {
	t.Helper()
	var body struct {
		Recipients *struct {
			Known    bool              `json:"known"`
			Items    []json.RawMessage `json:"items"`
			EventIDs []int64           `json:"event_ids"`
		} `json:"write_recipients"`
	}
	if !answer.accepted() || json.Unmarshal(answer.response.Body.Bytes(), &body) != nil || body.Recipients == nil {
		return
	}
	hidden := false
	for _, item := range body.Recipients.Items {
		hidden = hidden || strings.Contains(string(item), world.f.hiddenSession) || strings.Contains(string(item), hiddenWriteStoredAgent)
	}
	t.Logf("RECIPIENTS %s | %s | %s | known %t, events %d, items %d, hidden %t", drive.name, reader.name, what,
		body.Recipients.Known, len(body.Recipients.EventIDs), len(body.Recipients.Items), hidden)
	if strings.HasPrefix(drive.name, "PATCH /api/v2/issues/{key}") {
		for _, row := range world.keys(t, "the newest events", `select left((to_jsonb(e) - 'payload')::text, 1200) || ' PAYLOAD ' || left(payload::text, 700) from events e order by id desc limit 2`) {
			t.Logf("EVENT %s", row)
		}
	}
}
