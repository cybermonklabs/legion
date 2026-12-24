package api

import (
	"testing"
)

func outageByItsDaemon(t *testing.T, tour *routeTour, key string, body map[string]any) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := liveDaemonTokenOf(caller.jkt, key)
	tour.brokerSays(token, answer)
	return tourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   tourCaller{Token: token, Broker: caller},
	}
}
