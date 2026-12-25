package natsurl

import "testing"

func TestLocalNATSURL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		url   string
		local bool
	}{
		{"nats://localhost:4222", true},
		{"tls://LOCALHOST.:4222", true},
		{"localhost:4222", true},
		{" \tnats://127.0.0.1:4222\n", true},
		{"nats://127.42.0.1:4222", true},
		{"ws://[::1]:4222/nats", true},
		{"nats://[::ffff:127.0.0.1]:4222", true},
		{"nats://user:password@localhost:4222", true},
		{"nats://localhost.example:4222", false},
		{"nats://envoy-nats:4222", false},
		{"nats://192.0.2.1:4222", false},
		{"nats://0.0.0.0:4222", false},
		{"nats://[::]:4222", false},
		{"nats://[::1", false},
		{"nats://localhost:bad", false},
		{"", false},
		{" ", false},
	} {
		t.Run(row.url, func(t *testing.T) {
			if got := LocalNATSURL(row.url); got != row.local {
				t.Errorf("LocalNATSURL(%q) = %v, want %v", row.url, got, row.local)
			}
		})
	}
}
