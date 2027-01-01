package logread

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

func requiredSettings() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		DenyDelete: true, DenyPurge: true,
		Retention: jetstream.LimitsPolicy, Discard: jetstream.DiscardNew,
		MaxMsgsPerSubject: -1,
	}
}

func TestCheckSettings(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*jetstream.StreamConfig)
	}{
		{"deny_delete", func(c *jetstream.StreamConfig) { c.DenyDelete = false }},
		{"deny_purge", func(c *jetstream.StreamConfig) { c.DenyPurge = false }},
		{"allow_msg_ttl", func(c *jetstream.StreamConfig) { c.AllowMsgTTL = true }},
		{"retention", func(c *jetstream.StreamConfig) { c.Retention = jetstream.InterestPolicy }},
		{"discard", func(c *jetstream.StreamConfig) { c.Discard = jetstream.DiscardOld }},
		{"max_msgs_per_subject", func(c *jetstream.StreamConfig) { c.MaxMsgsPerSubject = 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := requiredSettings()
			test.change(&cfg)
			if err := CheckSettings(cfg); err == nil || !strings.Contains(err.Error(), test.name) {
				t.Fatalf("wrong %s: got %v, want an error naming the setting", test.name, err)
			}
		})
	}
	for _, limit := range []int64{-1, 0} {
		cfg := requiredSettings()
		cfg.MaxMsgsPerSubject = limit
		if err := CheckSettings(cfg); err != nil {
			t.Fatalf("required settings with subject limit %d: %v", limit, err)
		}
	}
	if err := CheckSettings(jetstream.StreamConfig{}); err == nil || !strings.Contains(err.Error(), "deny_delete") {
		t.Fatalf("several wrong settings: got %v, want deny_delete first", err)
	}
}
