package frameprojects

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestADirectMessagesKeysAreTheOnesDispatchWrites(t *testing.T) {
	t.Parallel()
	excluded := map[string]string{
		"trees":                              "model.Event: filled only for a caller that sent Dispatch-Trees: 1 and on /ws/live frames",
		"references_changed":                 "model.ReferenceChangesPayload: a delivery frame carries model.ReferenceChanges{} (finishPendingMessageDelivery)",
		"references_changed_truncated":       "model.ReferenceChangesPayload: as references_changed",
		"references_changed_truncated_kinds": "model.ReferenceChangesPayload: as references_changed",
		"thread_logins":                      "model.MessageEventPayload: carried by message.created and message.answered events, absent on a delivery frame",
	}
	for _, c := range []struct {
		name    string
		of      reflect.Type
		allowed []string
	}{
		{"the event", reflect.TypeFor[model.Event](), directMessageEventKeys},
		{"the message", reflect.TypeFor[model.MessageEventPayload](), directMessageKeys},
	} {
		keys := jsonKeysOf(c.of)
		if len(keys) < 8 {
			t.Fatalf("%s: read %d JSON keys of %s, too few to be the type's", c.name, len(keys), c.of)
		}
		for _, key := range keys {
			if _, named := excluded[key]; !named && !slices.Contains(c.allowed, key) {
				t.Errorf("%s: %s writes the key %q, which DirectMessageTo's list leaves out and this test names no reason for", c.name, c.of, key)
			}
		}
		for _, key := range c.allowed {
			if !slices.Contains(keys, key) {
				t.Errorf("%s: DirectMessageTo's list holds %q, which %s does not write", c.name, key, c.of)
			}
		}
	}
}

func jsonKeysOf(of reflect.Type) []string {
	var keys []string
	for index := range of.NumField() {
		field := of.Field(index)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		switch {
		case name == "-":
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			keys = append(keys, jsonKeysOf(field.Type)...)
		case !field.IsExported():
		case name == "":
			keys = append(keys, field.Name)
		default:
			keys = append(keys, name)
		}
	}
	return keys
}
