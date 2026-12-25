package natsgrant_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestEveryListenerButTheEdgePublishesThePrivateWakeLanes(t *testing.T) {
	t.Parallel()
	const private = "private.*.notifications.legion.*.wake"
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("m"),
		"ListenerHost":        natsgrant.ListenerHost("m"),
		"WebhookListener":     natsgrant.WebhookListener("m"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("m"),
		"Dispatch":            natsgrant.Dispatch("m"),
	} {
		if !slices.Contains(grant.Publish, private) {
			t.Errorf("%s publishes no %s, where the wake publisher stores a private project's copy", name, private)
		}
	}
	edge, err := natsgrant.Edge("m", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(edge.Publish, private) {
		t.Errorf("the edge publishes %s, though it publishes no Legion wake", private)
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
