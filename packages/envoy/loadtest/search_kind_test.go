package main

import (
	"encoding/json"
	"net/url"
	"testing"
)

func TestSearchProfileKindsReachTheServerFilter(t *testing.T) {
	c := writeTargetCopy(t)
	editTestOK(t, c.handler, "POST", "/api/v1/issues/ED-1/messages", "alice", map[string]any{"body": "queue"})
	editTestOK(t, c.handler, "POST", "/api/v1/issues/ED-1/comments", "alice", map[string]any{"body": "The queue drains."})
	d := searchDraw{searchCell: searchCell{Form: "one other word", Words: 1, Class: 1}, Kinds: "some", Text: "queue"}
	query, err := url.ParseQuery(d.query(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(query["kind"]) != 1 {
		t.Fatalf("profiled kind filter is not in the server's repeated kind parameter: %s", d.query(true))
	}
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		query.Set("kind", kind)
		code, raw := editTestCall(t, c.handler, "GET", "/api/v1/search?"+query.Encode(), "alice", nil)
		var response struct {
			Results []struct {
				Kind string `json:"kind"`
			} `json:"results"`
		}
		if code != 200 || json.Unmarshal(raw, &response) != nil {
			t.Fatalf("kind %s search answered %d %.300s", kind, code, raw)
		}
		if len(response.Results) == 0 {
			t.Fatalf("kind %s returned no item", kind)
		}
		for _, item := range response.Results {
			if item.Kind != kind {
				t.Fatalf("kind %s search returned %s", kind, item.Kind)
			}
		}
	}
	query.Set("kind", "unknown")
	code, _ := editTestCall(t, c.handler, "GET", "/api/v1/search?"+query.Encode(), "alice", nil)
	if code != 400 {
		t.Fatalf("unknown kind answered %d, want 400", code)
	}
}
