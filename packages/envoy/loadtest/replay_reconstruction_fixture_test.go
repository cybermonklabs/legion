package main

import (
	"encoding/json"
	"testing"
	"time"
)

var (
	tAt    = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	tUntil = tAt.Add(30 * time.Minute)
)

func mins(m float64) time.Time { return tAt.Add(time.Duration(m * float64(time.Minute))) }

func sess(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id, "origin": map[string]any{"session_title": "title-" + id, "machine": "m1", "cwd": "/w"}}
}

// mkEvent builds a served event as Dispatch would send it.
func mkEvent(t *testing.T, id int64, key, typ string, at time.Time, actor map[string]any, payload any) replayEvent {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"id": id, "issue_key": key, "artifact_id": nil, "project": "PRJ", "seq": id, "type": typ,
		"actor": actor, "notify": false, "created_at": at.Format(time.RFC3339Nano), "payload": payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := parseReplayEvent(b)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func issueSnap(key, title, status string, extra map[string]any) map[string]any {
	m := map[string]any{"key": key, "title": title, "status": status, "labels": []string{"a"}, "claim": nil,
		"created_at": mins(-100).Format(time.RFC3339Nano), "created_by": sess("s0"), "primary_artifact_id": "art-1"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func comment(id string, extra map[string]any) map[string]any {
	m := map[string]any{"id": id, "body": "body " + id, "author": map[string]any{"kind": "session", "id": "s1"},
		"anchor": nil, "reply_to": nil, "resolved": false, "created_at": mins(-50).Format(time.RFC3339Nano)}
	for k, v := range extra {
		m[k] = v
	}
	return m
}
