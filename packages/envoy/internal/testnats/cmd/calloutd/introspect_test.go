package main

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
)

func TestTheIntrospectorIsAnsweredByTheBroker(t *testing.T) {
	t.Parallel()
	broker := cipherfake.New()
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	token := broker.MintToken(cipherfake.Token{Session: "session-1", Person: "ada@example.com"})
	answer, err := introspector(server.URL+"/v1/oauth/introspect")(t.Context(), token)
	if err != nil || !answer.Active || answer.Session != "session-1" {
		t.Errorf("the session's token was answered %+v, %v; want session-1, active", answer, err)
	}
}
