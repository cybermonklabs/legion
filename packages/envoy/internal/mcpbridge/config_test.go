package mcpbridge

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()
	const pattern = `whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)`
	const topic = `notifications.whatsapp.{phone}.{jid}.message`
	const renderedTopic = `notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message`
	const common = `"source":"whatsapp","resources":["whatsapp://messages/new"]`
	serverJSON := func(fields, template, uriPattern string) string {
		return `{"servers":[{` + fields + `,` + common + `,"topic_template":"` + template + `","uri_pattern":"` + uriPattern + `"}]}`
	}
	const stdio = `"name":"whatsapp","command":["echo","hello"]`
	const httpFields = `"name":"whatsapp","transport":"http"`
	expected := ServerConfig{
		Name: "whatsapp", Source: "whatsapp", TopicTemplate: topic, URIPattern: pattern,
		Resources: []string{"whatsapp://messages/new"},
	}
	plain := expected
	plain.Transport, plain.Command = "stdio", []string{"echo", "hello"}
	withEnv := plain
	withEnv.Env = map[string]string{"WHATSAPP_DATA_DIR": "/data/whatsapp"}
	httpConfig := expected
	httpConfig.Transport, httpConfig.URL = "http", "http://localhost:3456"
	httpsConfig := httpConfig
	httpsConfig.URL, httpsConfig.TopicTemplate = "https://mcp.example.com", "{phone}"

	for _, tc := range []struct {
		name, body, wantTopic, wantIssue string
		want                             ServerConfig
	}{
		{name: "stdio and env", body: serverJSON(stdio+`,"transport":"stdio","env":{"WHATSAPP_DATA_DIR":"/data/whatsapp"}`, topic, pattern), want: withEnv, wantTopic: renderedTopic},
		{name: "default stdio", body: serverJSON(stdio, topic, pattern), want: plain, wantTopic: renderedTopic},
		{name: "http", body: serverJSON(httpFields+`,"url":"http://localhost:3456"`, topic, pattern), want: httpConfig, wantTopic: renderedTopic},
		{name: "https with one placeholder", body: serverJSON(httpFields+`,"url":"https://mcp.example.com"`, "{phone}", pattern), want: httpsConfig, wantTopic: "15551234567"},
		{name: "file missing", wantIssue: "config read:"},
		{name: "bad JSON", body: `not json {{{`, wantIssue: "config parse:"},
		{name: "no servers", body: `{"servers":[]}`, wantIssue: "no servers"},
		{name: "missing name", body: serverJSON(`"transport":"stdio","command":["echo"]`, topic, pattern), wantIssue: "name is required"},
		{name: "unsupported transport", body: serverJSON(stdio+`,"transport":"grpc"`, topic, pattern), wantIssue: `"grpc"`},
		{name: "bad pattern", body: serverJSON(stdio, topic, `(?P<phone>[invalid`), wantIssue: "uri_pattern"},
		{name: "missing capture group", body: serverJSON(stdio, topic, `whatsapp://messages/(?P<phone>[^/]+)`), wantIssue: "{jid}"},
		{name: "no placeholders", body: serverJSON(stdio, "notifications.whatsapp.message", pattern), wantIssue: "no {placeholder}"},
		{name: "missing command binary", body: serverJSON(`"name":"whatsapp","command":["definitely_not_a_real_command_xyz_999"]`, topic, pattern), wantIssue: "command[0]"},
		{name: "http without URL", body: serverJSON(httpFields, topic, pattern), wantIssue: "url is required"},
		{name: "invalid URL scheme", body: serverJSON(httpFields+`,"url":"ftp://not-http.example.com"`, topic, pattern), wantIssue: "valid http:// or https:// URL"},
		{name: "http with command", body: serverJSON(httpFields+`,"url":"http://localhost:3456","command":["echo"]`, topic, pattern), wantIssue: "command must not be set"},
		{name: "stdio with URL", body: serverJSON(stdio+`,"transport":"stdio","url":"http://localhost:3456"`, topic, pattern), wantIssue: "url must not be set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if tc.body != "" {
				if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := LoadConfig(path)
			if tc.wantIssue != "" {
				if cfg != nil || err == nil || !strings.Contains(err.Error(), tc.wantIssue) {
					t.Fatalf("LoadConfig = %+v, %v; want no config and error naming %q", cfg, err, tc.wantIssue)
				}
				return
			}
			if err != nil || cfg == nil || len(cfg.Servers) != 1 {
				t.Fatalf("LoadConfig = %+v, %v; want one server", cfg, err)
			}
			got := cfg.Servers[0]
			if got.CompiledPattern() == nil {
				t.Fatal("server URI pattern was not compiled")
			}
			got.compiled = nil
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("server = %+v; want %+v", got, tc.want)
			}
			rendered, err := cfg.Servers[0].RenderTopic("whatsapp://messages/15551234567/5551234567@s.whatsapp.net")
			if err != nil || rendered != tc.wantTopic {
				t.Errorf("RenderTopic = %q, %v; want %q", rendered, err, tc.wantTopic)
			}
		})
	}
}

func TestRenderTopic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(`{"servers": [{"name": "whatsapp", "transport": "stdio", "command": ["echo"], "source": "whatsapp", "topic_template": "notifications.whatsapp.{phone}.{jid}.message", "uri_pattern": "whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)"}]}`), 0644)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cases := []struct {
		uri  string
		want string
		ok   bool
	}{
		{uri: "whatsapp://messages/15551234567/5551234567@s.whatsapp.net", want: "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message", ok: true},
		{uri: "whatsapp://messages/15559876543/group-abc@g.us", want: "notifications.whatsapp.15559876543.group-abc@g.us.message", ok: true},
		{uri: "something://else/entirely", ok: false},
	}
	for _, tc := range cases {
		got, err := cfg.Servers[0].RenderTopic(tc.uri)
		if tc.ok {
			if err != nil {
				t.Fatalf("RenderTopic(%s): unexpected error: %v", tc.uri, err)
			}
			if got != tc.want {
				t.Fatalf("RenderTopic(%s) = %s, want %s", tc.uri, got, tc.want)
			}
		} else if err == nil {
			t.Fatalf("RenderTopic(%s): expected error, got %s", tc.uri, got)
		}
	}
}
