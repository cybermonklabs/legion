package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// slackBodies names each kind's published source. message uses it unchanged; mention derives
// an AppMentionEvent in generated output only.
var slackBodies = map[string]string{
	"message": "event_callback.json",
	"mention": "event_callback.json",
}

// slackKind follows contracts.SlackKind at da67df11d1d53b299ca696c978749a0efdb5b539,
// packages/envoy/internal/contracts/normalize.go: app_mention is mention, every other event is
// message. That implementation is not in this checkout, so the generator keeps this local rule.
func slackKind(doc any) string {
	if inner, _ := lookup(doc, "event.type"); inner == "app_mention" {
		return "mention"
	}
	return "message"
}

// validateSlackPayload checks the callback and listener labels, and a mention's documented
// fields (validateAppMention).
func validateSlackPayload(doc any, key pairKey) error {
	outer, _ := lookup(doc, "type")
	inner, _ := lookup(doc, "event.type")
	kind := slackKind(doc)
	if outer != "event_callback" || kind != key.Event || key.Action != "none" {
		return fmt.Errorf("a body of type %v and inner event %v (kind %s), not %s", outer, inner, kind, key)
	}
	if kind != "mention" {
		return nil
	}
	return validateAppMention(doc)
}

// validateAppMention checks the required string fields of Slack's AppMentionEvent and a string
// user when present, as documented at
// https://docs.slack.dev/tools/node-slack-sdk/reference/types/interfaces/AppMentionEvent.
// event.type is the string app_mention already, since slackKind gave the body the kind mention.
// These are documented-field checks, not an octokit JSON schema validation.
func validateAppMention(doc any) error {
	for _, path := range []string{"event.channel", "event.text", "event.ts", "event.event_ts"} {
		value, _ := lookup(doc, path)
		if _, isString := value.(string); !isString {
			return fmt.Errorf("%s: AppMentionEvent requires a string", path)
		}
	}
	if user, exists := lookup(doc, "event.user"); exists {
		if _, isString := user.(string); !isString {
			return errors.New("event.user: AppMentionEvent requires a string when present")
		}
	}
	return nil
}

// loadSlackPayload reads a published callback, derives mention where requested, and checks the
// resulting kind and documented field types. loadPayload scans and pads the resulting document.
func loadSlackPayload(dir string, key pairKey) (*payload, any, error) {
	name, ok := slackBodies[key.Event]
	if !ok {
		return nil, nil, fmt.Errorf("%s: no generator body of Slack kind %s", key, key.Event)
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: no Slack body: %w", key, err)
	}
	doc, err := decodeJSON(b)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	p := &payload{key: key, file: name, sha256: sha256Hex(b)}
	if key.Event == "mention" {
		info := &derivedInfo{
			From:          name,
			FromSHA256:    p.sha256,
			Schema:        "", // no JSON schema: validateAppMention checks Slack's documented fields
			FieldsAdded:   make([]string, 0, 3),
			FieldsChanged: []string{"event.type"},
			FieldsRemoved: []string{"event.item", "event.item_user", "event.reaction"},
		}
		if err := setField(doc, "event.type", "app_mention"); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", key, err)
		}
		for _, f := range []struct{ path, value string }{
			{"event.channel", "C123ABC456"},
			{"event.text", "A generated test mention"},
			{"event.ts", "1465244570.336841"},
		} {
			if err := addField(doc, f.path, f.value); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", key, err)
			}
			info.FieldsAdded = append(info.FieldsAdded, f.path)
		}
		for _, path := range info.FieldsRemoved {
			if err := removeField(doc, path); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", key, err)
			}
		}
		p.derivedBody = compact(doc)
		p.file, p.sha256 = "payloads/derived/slack-mention.json", sha256Hex(p.derivedBody)
		p.derived = info
	}
	if err := validateSlackPayload(doc, key); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", p.file, err)
	}
	return p, doc, nil
}
