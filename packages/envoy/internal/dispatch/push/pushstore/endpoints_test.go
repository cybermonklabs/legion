package pushstore

import "testing"

func TestAllowedEndpoint(t *testing.T) {
	t.Parallel()
	extra := []string{"https://relay.example.test:8443", "http://localhost:4040", "http://[::1]:4080", "http://relay.example.test"}
	for _, row := range []struct {
		endpoint string
		allow    bool
	}{
		{"https://fcm.googleapis.com/device", true},
		{"https://fcm.googleapis.com:443/device", true},
		{"https://fcm.googleapis.com:8443/device", false},
		{"https://web.push.apple.com/device", true},
		{"https://edge.push.apple.com/device", true},
		{"https://updates.push.services.mozilla.com/device", true},
		{"https://a.notify.windows.com/device", true},
		{"https://relay.example.test:8443/device", true},
		{"http://localhost:4040/device", true},
		{"http://[::1]:4080/device", true},
		{"https://relay.example.test:9443/device", false},
		{"http://localhost:4041/device", false},
		{"http://LOCALHOST:4040/device", false},
		{"http://relay.example.test/device", false},
		{"https://other.example.test/device", false},
		{"https://notpush.apple.com/device", false},
		{"https://web.push.apple.com.example.test/device", false},
		{"https://user@fcm.googleapis.com/device", false},
		{"https://fcm.googleapis.com/device#fragment", false},
		{"//fcm.googleapis.com/device", false},
	} {
		t.Run(row.endpoint, func(t *testing.T) {
			if err := AllowedEndpoint(row.endpoint, extra); (err == nil) != row.allow {
				t.Errorf("AllowedEndpoint(%q) = %v, want allowed=%t", row.endpoint, err, row.allow)
			}
		})
	}
}
