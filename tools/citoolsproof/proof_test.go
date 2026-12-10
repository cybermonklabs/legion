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

func TestCheckVersion(t *testing.T) {
	const jj = "0.46.0-sami.20261128-120945"
	for _, tc := range []struct {
		name   string
		pin    string
		exit   int
		stdout string
		match  bool
	}{
		{"exact pin", "1.2.3", 0, "tool 1.2.3\n", true},
		{"v-prefixed answer", "1.2.3", 0, "tool v1.2.3\n", true},
		{"answer with build metadata", "1.2.3", 0, "tool 1.2.3+build.7\n", true},
		{"fork tag answered as its upstream base", jj, 0, "jj 0.46.0\n", true},
		{"real jj answer: fork tag then build commit", jj, 0, "jj 0.46.0-sami.20261128-120945-bafe29d7455ccc5594e3adb9f40f7fea9b4c3651\n", true},
		{"nonzero exit with a matching answer", jj, 1, "jj 0.46.0-sami.20261128-120945-bafe29d7455ccc5594e3adb9f40f7fea9b4c3651\n", false},
		{"blank pin", "", 0, "tool 1.2.3\n", false},
		{"different fork tag with the same upstream", jj, 0, "jj 0.46.0-sami.20261128-120946-bafe29d7455ccc5594e3adb9f40f7fea9b4c3651\n", false},
		{"word starting with the pin without a dash", jj, 0, "jj 0.46.0-sami.20261128-1209450\n", false},
		{"fork tag then a bare trailing dash", jj, 0, "jj 0.46.0-sami.20261128-120945-\n", false},
		{"fork tag then a dash and only build metadata", jj, 0, "jj 0.46.0-sami.20261128-120945-+meta\n", false},
		{"fork tag then a dash and garbage", jj, 0, "jj 0.46.0-sami.20261128-120945-garbage\n", false},
		{"fork tag then a dash and a prerelease", jj, 0, "jj 0.46.0-sami.20261128-120945-rc1\n", false},
		{"fork tag then a dash and 39 hex characters", jj, 0, "jj 0.46.0-sami.20261128-120945-bafe29d7455ccc5594e3adb9f40f7fea9b4c365\n", false},
		{"fork tag then a dash and 41 hex characters", jj, 0, "jj 0.46.0-sami.20261128-120945-bafe29d7455ccc5594e3adb9f40f7fea9b4c36510\n", false},
		{"fork tag then a dash and 40 characters not all hex", jj, 0, "jj 0.46.0-sami.20261128-120945-gafe29d7455ccc5594e3adb9f40f7fea9b4c3651\n", false},
		{"plain pin answered with a prerelease", "1.2.3", 0, "tool 1.2.3-rc1\n", false},
		{"version only outside standard output", jj, 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckVersion(tc.pin, tc.exit, []byte(tc.stdout))
			if (err == nil) != tc.match {
				t.Fatalf("CheckVersion(%q, %d, %q) = %v, want match %t", tc.pin, tc.exit, tc.stdout, err, tc.match)
			}
		})
	}
}
