package citoolsproof

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestRetryLadder(t *testing.T) {
	t.Run("stand-in decision logs only the request host", func(t *testing.T) {
		faulted := []string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "get.helm.sh"}
		r, err := NewLadderRecord("https://user:dummy-canary-not-a-secret@github.com/private/secret?dummy-canary#fragment", "", nil, faulted, "127.0.0.1:1", time.Second, 22)
		if err != nil || r.Host != "github.com" {
			t.Fatalf("%+v %v", r, err)
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"dummy-canary", "private", "fragment", "secret"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatalf("URL data leaked: %s", data)
			}
		}
	})
}
