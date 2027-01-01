package config

import (
	"reflect"
	"testing"
)

// A user file holding every member Dispatch knows, and another program's section, decodes into one
// struct of the whole file: each member in its Go type and as the file writes it, natsUrls not yet
// trimmed, and the other program's section in no field.
func TestTheFileDecodesIntoOneTypedStruct(t *testing.T) {
	data := []byte(`{
		"$schema": "https://schemas.example/envoy.json",
		"askgate": {"enabled": true, "nested": [null]},
		"dispatch": {"enabled": true, "serverUrl": "https://user.dispatch.example", "token": "dispatch-token"},
		"envoy": {
			"enabled": false,
			"url": "http://127.0.0.1:9020",
			"natsUrls": ["nats://one.internal.example:4222", " nats://two.internal.example:4222 "],
			"nativeNatsUrls": ["wss://native.internal.example"],
			"token": "envoy-token",
			"natsSeed": "!secrets get NATS_NKEY_SEED",
			"natsAuth": "broker",
			"inbound": "listener"
		}
	}`)
	got, err := decodeFile(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := member[envoyFile]{Set: true, Value: envoyFile{
		Schema: member[string]{Set: true, Value: "https://schemas.example/envoy.json"},
		Dispatch: member[dispatchSection]{Set: true, Value: dispatchSection{
			Enabled:   member[bool]{Set: true, Value: true},
			ServerURL: member[string]{Set: true, Value: "https://user.dispatch.example"},
			Token:     member[string]{Set: true, Value: "dispatch-token"},
		}},
		Envoy: member[envoySection]{Set: true, Value: envoySection{
			Enabled: member[bool]{Set: true, Value: false},
			URL:     member[string]{Set: true, Value: "http://127.0.0.1:9020"},
			NatsURLs: member[[]string]{Set: true, Value: []string{
				"nats://one.internal.example:4222",
				" nats://two.internal.example:4222 ",
			}},
			NativeNatsURLs: member[[]string]{Set: true, Value: []string{"wss://native.internal.example"}},
			Token:          member[string]{Set: true, Value: "envoy-token"},
			NatsSeed:       member[string]{Set: true, Value: "!secrets get NATS_NKEY_SEED"},
			NatsAuth:       member[string]{Set: true, Value: "broker"},
			Inbound:        member[string]{Set: true, Value: "listener"},
		}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded\n%+v\nwant\n%+v", got, want)
	}
}
