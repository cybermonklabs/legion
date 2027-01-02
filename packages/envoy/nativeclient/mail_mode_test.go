package nativeclient

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAModeIsAllowedOnlyIfTheSessionShowsIt(t *testing.T) {
	t.Parallel()
	for payload, want := range map[string]bool{
		"": true, `{}`: true, `not json`: true, `{"delivery":{"mode":"steer"}}`: true,
		`{"delivery":{"mode":"btw"}}`: false, `{"delivery":{"mode":5}}`: false, `{"delivery":null}`: false, `{"delivery":{}}`: false,
		`{"delivery":{"mode":null}}`: false, `{"delivery":{"mode":"bogus"}}`: false, `{"delivery":"abc"}`: false,
		`{"delivery":{"mode":"role-mail"}}`:          false,
		`{"delivery":{"mode":"steer","Mode":"btw"}}`: false, `{"delivery":{"mode":"steer"},"Delivery":{}}`: false,
	} {
		if got := mailModeAllowed(payload, []string{"steer", "bogus", "role-mail"}); got != want {
			t.Errorf("the payload %q is allowed %t, want %t", payload, got, want)
		}
	}
}

func TestAMessageThatASessionMaySendIsGivenToItsReader(t *testing.T) {
	t.Parallel()
	const session, id = "01a2679b-a305-7a62-8f59-b85a66b41e18", "0123456789abcdef0123456789abcdef"
	sender := native.SessionSender{Session: session, Rights: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:ada@example.com", Member: native.TokenMemberFull}}
	for text, want := range map[string]bool{
		"Please read it.":                                               true,
		"{\n \"item\": \"report\"\n}":                                   true,
		"{\"delivery\": \"friday\"}":                                    true,
		"{\n \"delivery\": {\"mode\": \"btw\"}\n}":                      true,
		"{\n \"delivery\": {\"mode\": \"bogus\"}\n}":                    false,
		"{\n \"delivery\": {\"mode\": \"btw\", \"Mode\": \"steer\"}\n}": false,
		"{\n \"delivery\": null\n}":                                     false,
		"{\n \"delivery\": {}\n}":                                       false,
		"{\n \"delivery\": \"friday\"\n}":                               false,
	} {
		sent, err := native.AgentSend(sender, native.AgentSendTarget{Session: session}, native.SessionSendText{Text: text}, native.SessionSendNames{ID: id, At: 1767322800000})
		if (err == nil) != want {
			t.Errorf("the text %q is sent %t, want %t (%v)", text, err == nil, want, err)
		}
		if err != nil {
			if mailModeAllowed(text, []string{"aside", "btw", "steer"}) {
				t.Errorf("the reader would take the text %q, which its sender may not send", text)
			}
			continue
		}
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(sent.Body, &envelope); err != nil {
			t.Fatal(err)
		}
		if !mailModeAllowed(envelope.Payload, []string{"aside", "btw", "steer"}) {
			t.Errorf("the text %q is sent, and its reader drops it", text)
		}
	}
}
