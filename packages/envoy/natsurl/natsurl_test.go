package natsurl

import (
	"slices"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name     string
		urls     []string
		position int
		reason   string
	}{
		{"a nats and tls list whose URLs each pass", []string{" nats://127.0.0.1:4222 ", "tls://legion@host:4223"}, 0, ""},
		{"a websocket URL with a path and a query that pass", []string{"ws://host/nats?x=1"}, 0, ""},
		{"a first URL with a user name and no scheme", []string{"legion@host:4222"}, 0, ""},
		{"a URL that does not parse", []string{"nats://host:4222", "nats://user:head/tail@host:4222"}, 2, UnparsedReason},
		{"an @ after the host", []string{"nats://head/tail@host:4222"}, 1, UserinfoPastHostReason},
		{"a later URL with a user name and no scheme", []string{"nats://user:8472", "tail@host:4222"}, 2, TailReason},
		{"a later URL with a user name and a scheme no NATS server is written with", []string{"nats://head", "x://tail@host:4222"}, 2, TailReason},
		{"a websocket path that stops parsing once decoded", []string{"ws://host/%25zz?x=1"}, 1, HandshakeReason},
		{"a ws list's later URL with no scheme whose path stops parsing once decoded", []string{"ws://host:4222", "host:4223/%25zz?x=1"}, 2, HandshakeReason},
		{"a wss list's later URL with no scheme whose path stops parsing once decoded", []string{"WSS://host:4222", "host:4223/%25zz?x=1"}, 2, HandshakeReason},
		{"a nats list's later URL with no scheme and the same path", []string{"nats://host:4222", "host:4223/%25zz?x=1"}, 0, ""},
		{"an empty first entry, then a ws list's later URL with no scheme whose path stops parsing", []string{"", "ws://host:4222", "host:4223/%25zz?x=1"}, 3, HandshakeReason},
		{"a blank first entry, then a ws URL and a later URL with a user name and no scheme", []string{" ", "ws://host:4222", "tail@host:4223"}, 3, TailReason},
		{"empty entries only", []string{"", " "}, 0, ""},
		{"an opaque ws first URL, then a later URL with no scheme whose path stops parsing", []string{"ws:opaque://x", "host:4223/%25zz?x=1"}, 2, HandshakeReason},
		{"a nats URL, then a ws one", []string{"nats://127.0.0.1:4222", "ws://127.0.0.1:8080"}, 2, MixedReason},
		{"a URL with no scheme, then a wss one", []string{"host:4222", "", "WSS://host"}, 3, MixedReason},
		{"a wss URL, one with no scheme, then a tls one", []string{"wss://host", "host:80", "tls://host:4222"}, 3, MixedReason},
		{"a ws URL, a wss one and one with no scheme", []string{"ws://host", "wss://host", "host:80"}, 0, ""},
		{"a websocket host that stops parsing once decoded", []string{"ws://host%25zz:4222/nats"}, 1, HandshakeHostReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialled, position, reason := Check(tc.urls)
			if position != tc.position || reason != tc.reason {
				t.Fatalf("Check = %d, %q; want %d, %q", position, reason, tc.position, tc.reason)
			}
			for _, server := range dialled {
				if server == "" || server != strings.TrimSpace(server) {
					t.Fatalf("Check returned %q, an entry nats.go would not dial as written", server)
				}
			}
		})
	}
	if dialled, _, _ := Check([]string{" nats://host:4222\t", "", "nats://host:4223"}); len(dialled) != 2 || dialled[0] != "nats://host:4222" {
		t.Fatalf("Check = %q, want the two URLs trimmed and the empty entry dropped", dialled)
	}
}

func TestTokenRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		urls     []string
		position int
		reason   string
	}{
		{"a nats URL", []string{"nats://host:4222"}, 0, ""},
		{"a host and port with no scheme", []string{"host:4222"}, 0, ""},
		{"a tls, a nats and a scheme-less URL", []string{"tls://a:4222", "nats://b:4222", "c:4222"}, 0, ""},
		{"a wss URL and a scheme-less one", []string{"wss://a/nats", "b:443"}, 0, ""},
		{"an @ before the host", []string{"nats://a:4222", "nats://user:pass@b:4222"}, 2, TokenUserinfoReason},
		{"an @ in the path", []string{"ws://a/x@y"}, 1, TokenUserinfoReason},
		{"an https URL", []string{"https://a:4222"}, 1, TokenSchemeReason},
		{"an http URL after a nats one", []string{"nats://a:4222", "http://b:4222"}, 2, TokenSchemeReason},
		{"a nats URL with no host", []string{"nats://:4222"}, 1, TokenHostReason},
		{"a scheme-less URL with no host", []string{":4222"}, 1, TokenHostReason},
		{"a ws URL with no host", []string{"ws://:8080/"}, 1, TokenHostReason},
		{"a URL that does not parse", []string{"nats://a:not-a-port"}, 1, UnparsedReason},
		{"a nats URL, then a ws one", []string{"nats://a:4222", "ws://b:8080"}, 2, MixedReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if position, reason := TokenRefusal(tc.urls); position != tc.position || reason != tc.reason {
				t.Fatalf("TokenRefusal = %d, %q; want %d, %q", position, reason, tc.position, tc.reason)
			}
		})
	}
}

func TestCheckEntries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		urls     []string
		position int
		reason   string
	}{
		{"a later entry with a user name and another scheme", []string{"nats://head", "x://tail@host:4222"}, 0, ""},
		{"a later entry with a user name and no scheme", []string{"nats://user:8472", "tail@host:4222"}, 0, ""},
		{"a ws list's later scheme-less entry whose path stops parsing", []string{"", "ws://host:4222", "host:4223/%25zz?x=1"}, 3, HandshakeReason},
		{"an @ after the host", []string{"nats://head/tail@host:4222"}, 1, UserinfoPastHostReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, position, reason := CheckEntries(tc.urls); position != tc.position || reason != tc.reason {
				t.Fatalf("CheckEntries = %d, %q; want %d, %q", position, reason, tc.position, tc.reason)
			}
		})
	}
}

func TestEntryRefusal(t *testing.T) {
	for _, tc := range []struct{ server, reason string }{
		{"nats://host:4222", ""},
		{"nats://host:4222,nats://host:4223", CommaReason},
		{"nats://" + "user" + ":" + "head,tail@host:4222", CommaReason},
		{"nats://head/tail@host:4222", UserinfoPastHostReason},
		{"ws://host/%25zz", HandshakeReason},
	} {
		if got := EntryRefusal(tc.server); got != tc.reason {
			t.Errorf("EntryRefusal(%q) = %q, want %q", tc.server, got, tc.reason)
		}
	}
}

func TestNamedGivesEachServerTheSchemeThatTheListGivesIt(t *testing.T) {
	for _, tc := range []struct{ list, named []string }{
		{[]string{"host:4222", "other:4222"}, []string{"nats://host:4222", "nats://other:4222"}},
		{[]string{"tls://host:4222", "other:4222"}, []string{"tls://host:4222", "nats://other:4222"}},
		{[]string{"WSS://host", "other:443"}, []string{"WSS://host", "wss://other:443"}},
		{[]string{"ws://host", "other:80", "wss://third"}, []string{"ws://host", "ws://other:80", "wss://third"}},
	} {
		if named := Named(tc.list); !slices.Equal(named, tc.named) {
			t.Errorf("Named(%q) = %q, want %q", tc.list, named, tc.named)
		}
	}
}

func TestAsksForTLSReadsTheSchemeAsTheClientDoes(t *testing.T) {
	for server, want := range map[string]bool{
		"tls://host:4222": true, "TLS://host:4222": true, "wss://host": true, "tls:x://host": true,
		"nats://host:4222": false, "ws://host": false, "host:4222": false, "tls:4222": false,
	} {
		if asks := AsksForTLS(server); asks != want {
			t.Errorf("AsksForTLS(%q) = %t, want %t", server, asks, want)
		}
	}
}
