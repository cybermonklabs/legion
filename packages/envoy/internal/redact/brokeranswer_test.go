package redact_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/redact"
)

const answerSecret = "hunter2pwANSWER"

func foreignAnswer() *oauth2.RetrieveError {
	return &oauth2.RetrieveError{
		Response:  &http.Response{StatusCode: http.StatusBadRequest},
		ErrorCode: "invalid_client", ErrorDescription: "echo of " + answerSecret,
	}
}

func TestAnAnswerUnderClassIsNotTheBrokersOwn(t *testing.T) {
	addr := cipheraddr.New("https://broker.example")
	issuer := "https://" + "tokuser9f3" + ":" + answerSecret + "@issuer.example"
	serverAnswered := redact.Answered(http.StatusBadRequest, nil)
	brokerAnswered := addr.Error(&oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest}}).Error()
	if !strings.Contains(serverAnswered, "400") || !strings.Contains(brokerAnswered, "400") || serverAnswered == brokerAnswered {
		t.Fatalf("a 400's class is %q beside another server and %q beside the broker; want each to name the status, and the two to differ", serverAnswered, brokerAnswered)
	}
	for name, held := range map[string]error{
		"Class":  redact.Class(foreignAnswer()),
		"Masked": redact.Masked(foreignAnswer(), serverAnswered),
	} {
		t.Run(name, func(t *testing.T) {
			err := fmt.Errorf("renew the sign-in at %s: %w", issuer, held)
			if re, ok := redact.BrokerAnswer(err); ok {
				t.Errorf("BrokerAnswer found %q under %s, want no answer of the broker's", re, name)
			}
			for what, printed := range map[string]error{"Error": addr.Error(err), "Cause": addr.Cause(err)} {
				text := printed.Error()
				if strings.Contains(text, answerSecret) || strings.Contains(text, "tokuser9f3") {
					t.Errorf("%s = %q, which holds the credential", what, text)
				}
				if strings.Contains(text, brokerAnswered) || !strings.Contains(text, serverAnswered) {
					t.Errorf("%s = %q, want the class %s already gave it, naming the server", what, text, name)
				}
			}
		})
	}
	t.Run("control: the broker's own answer", func(t *testing.T) {
		own := &oauth2.RetrieveError{
			Response:  &http.Response{StatusCode: http.StatusBadRequest},
			ErrorCode: "invalid_request", ErrorDescription: "LOGIN_PENDING: a login is already pending",
		}
		err := fmt.Errorf("device authorization: %w", own)
		if re, ok := redact.BrokerAnswer(err); !ok || re != own {
			t.Errorf("BrokerAnswer = %v, %t; want the broker's own answer", re, ok)
		}
		for what, printed := range map[string]error{"Error": addr.Error(err), "Cause": addr.Cause(err)} {
			if text := printed.Error(); !strings.Contains(text, "invalid_request") || !strings.Contains(text, "a login is already pending") {
				t.Errorf("%s = %q, want the broker's code and description whole", what, text)
			}
		}
	})
}
