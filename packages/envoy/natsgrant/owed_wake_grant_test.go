package natsgrant_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheListenerFamilyAloneHoldsThePrivateWakeLanesAndTheOwedWakeBucket(t *testing.T) {
	t.Parallel()
	owned := []string{"private.*.notifications.legion.*.wake", "$KV.envoy_owed_wakes.>", "$JS.API.STREAM.CREATE.KV_envoy_owed_wakes"}
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("m"),
		"ListenerHost":        natsgrant.ListenerHost("m"),
		"WebhookListener":     natsgrant.WebhookListener("m"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("m"),
		"Dispatch":            natsgrant.Dispatch("m"),
	} {
		for _, subject := range owned {
			if !slices.Contains(grant.Publish, subject) {
				t.Errorf("%s publishes no %s, which the wake publisher needs", name, subject)
			}
		}
	}
	edge, err := natsgrant.Edge("m", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	for name, grant := range map[string]natsgrant.Permissions{"Edge": edge, "Host": natsgrant.Host("m")} {
		for _, subject := range owned {
			if slices.Contains(grant.Publish, subject) {
				t.Errorf("%s publishes %s, though it publishes no Legion wake", name, subject)
			}
		}
	}
}

func TestTheEdgeGoldenItsHubUserCopiesIsTheEdgeGrant(t *testing.T) {
	t.Parallel()
	edge, err := natsgrant.Edge("m", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/edge.golden.json")
	if err != nil {
		t.Fatalf("read the edge golden: %v", err)
	}
	var golden struct {
		Publish     []string `json:"publish"`
		Subscribe   []string `json:"subscribe"`
		PublishDeny []string `json:"publish_deny"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the edge golden: %v", err)
	}
	if !slices.Equal(golden.Publish, edge.Publish) || !slices.Equal(golden.Subscribe, edge.Subscribe) || !slices.Equal(golden.PublishDeny, edge.PublishDeny) {
		t.Errorf("testdata/edge.golden.json differs from natsgrant.Edge(\"m\", [PRIV]):\ngolden deny %q, grant deny %q\ngolden publish %q\ngrant publish %q",
			golden.PublishDeny, edge.PublishDeny, golden.Publish, edge.Publish)
	}
}
