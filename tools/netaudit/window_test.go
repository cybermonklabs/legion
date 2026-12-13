package main

import (
	"context"
	"errors"
	"testing"
)

func TestWindowRestoresOnFailure(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//.github/scripts:gh_read_test")
	if err := c.arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.fail = "during"
	if err := c.handle(context.Background(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}); err == nil {
		t.Fatal("failed restriction probe was accepted")
	}
	if !errors.Is(c.failure, errProbe) {
		t.Fatalf("session lost the probe failure: %v", c.failure)
	}
	if h.ownRules() || h.sliceActive || c.state.Armed {
		t.Fatalf("failed window leaked rules, slice or armed state: rules=%v slice=%v armed=%v", h.ownRules(), h.sliceActive, c.state.Armed)
	}
}
