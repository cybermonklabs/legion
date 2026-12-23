package routing

import "testing"

func TestMatch(t *testing.T) {
	const slackThread = "notifications.slack.T123.C456.thread.*.message"
	const whatsappChat = "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net"
	cases := []struct {
		pattern string
		topic   string
		ok      bool
	}{
		{pattern: "notifications.github.sjawhar.envoy.pr", topic: "notifications.github.sjawhar.envoy.pr", ok: true},
		{pattern: "notifications.slack.*.*.mention", topic: "notifications.slack.T123.C123.mention", ok: true},
		{pattern: "notifications.github.>", topic: "notifications.github.sjawhar.envoy.pr", ok: true},
		{pattern: "notifications.github.*.envoy.pr", topic: "notifications.github.sjawhar.envoy.pr", ok: true},
		{pattern: "notifications.github.*.envoy.issue", topic: "notifications.github.sjawhar.envoy.pr", ok: false},
		// An underscore keeps a normalized thread timestamp in one token.
		{pattern: slackThread, topic: "notifications.slack.T123.C456.thread.1234567890_123456.message", ok: true},
		{pattern: slackThread, topic: "notifications.slack.T123.C456.thread.1234567890.123456.message", ok: false},
		// The dots in a chat identifier are literal parts of the subscription prefix.
		{pattern: whatsappChat + ".>", topic: whatsappChat + ".message", ok: true},
		{pattern: whatsappChat + ".>", topic: "notifications.whatsapp.15551234567.group-abc@g.us.message", ok: false},
	}
	for _, item := range cases {
		got := Match(item.pattern, item.topic)
		if got != item.ok {
			t.Fatalf("pattern=%s topic=%s expected=%v got=%v", item.pattern, item.topic, item.ok, got)
		}
	}
}

func TestNATSMultiTokenWildcardRequiresSuffix(t *testing.T) {
	pattern := "pr.42.>"
	cases := []struct {
		topic string
		ok    bool
	}{
		{topic: "pr.42", ok: false},
		{topic: "pr.42.checks", ok: true},
		{topic: "pr.43.checks", ok: false},
		{topic: "pr.42.comment", ok: true},
	}
	for _, item := range cases {
		if got := Match(pattern, item.topic); got != item.ok {
			t.Fatalf("pattern=%s topic=%s expected=%v got=%v", pattern, item.topic, item.ok, got)
		}
	}
	if !Match("pr.*.checks", "pr.42.checks") {
		t.Fatal("* should match exactly one token")
	}
	if Match("pr.*.checks", "pr.42.extra.checks") {
		t.Fatal("* should not match multiple tokens")
	}
}
