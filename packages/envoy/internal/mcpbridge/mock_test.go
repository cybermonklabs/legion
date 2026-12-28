package mcpbridge

import "encoding/json"

func mockServerConfig(scriptPath string) string {
	cfg := map[string]any{
		"servers": []map[string]any{
			{
				"name":           "whatsapp",
				"transport":      "stdio",
				"command":        []string{scriptPath},
				"source":         "whatsapp",
				"topic_template": "notifications.whatsapp.{phone}.{jid}.message",
				"uri_pattern":    "whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)",
				"resources":      []string{"whatsapp://messages/new"},
			},
		},
	}
	data, _ := json.Marshal(cfg)
	return string(data)
}
