package redact

import (
	"reflect"
	"strings"
	"testing"
)

// TestCredentialsFindsADispatchAgentToken: a Dispatch personal agent token, dsp_ and 43 characters
// of unpadded URL-safe base64, is found whole, and the start of one that runs to the text's end is
// found at the end. The controls are a token one character short, which is not found whole, and
// the start of one followed by more text, which is not found at the end. The fixture is written in
// pieces so no line of this file holds a whole credential shape, and its body spells NotASecret.
func TestCredentialsFindsADispatchAgentToken(t *testing.T) {
	t.Parallel()
	token := strings.Join([]string{"ds", "p_", strings.Repeat("NotA-Secret_", 4)[:43]}, "")
	text := "token " + token + " end"
	if got, want := Credentials(text), [][]int{{len("token "), len("token ") + len(token)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Credentials found %v in a text holding a token, want %v", got, want)
	}
	if got := Credentials("token " + token[:len(token)-1] + " end"); got != nil {
		t.Errorf("Credentials found %v in a text holding a token one character short, want none", got)
	}
	if got, want := CredentialAtEnd("cut "+token[:10]), []int{len("cut "), len("cut ") + 10}; !reflect.DeepEqual(got, want) {
		t.Errorf("CredentialAtEnd = %v for a token cut at the end, want %v", got, want)
	}
	if got := CredentialAtEnd("cut " + token[:10] + " more"); got != nil {
		t.Errorf("CredentialAtEnd = %v for a token start that does not run to the end, want none", got)
	}
}
