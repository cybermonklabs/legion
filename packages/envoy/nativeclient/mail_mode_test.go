package nativeclient

import "testing"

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
