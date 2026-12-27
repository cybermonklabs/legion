package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

func TestAReleaseNoVariableNamesAServerForIsRefusedByThatVariable(t *testing.T) {
	t.Setenv("TESTNATS_SERVER_2_15_4", "")
	reply, stop, err := startRelease(t.Context(), helper.StartArgs{Release: "2.15.4"}, nil)
	if stop != nil {
		t.Cleanup(func() {
			if err := stop(); err != nil {
				t.Errorf("stop the nats-server 2.15.4 the helper started: %v", err)
			}
		})
	}
	if err == nil || !strings.Contains(err.Error(), "TESTNATS_SERVER_2_15_4") {
		t.Fatalf("start nats-server 2.15.4 with TESTNATS_SERVER_2_15_4 empty = %+v, %v; want a refusal that names TESTNATS_SERVER_2_15_4", reply, err)
	}
}
