package citoolsproof

import (
	"os"
	"testing"
)

func TestRegistryPreconditions(t *testing.T) {
	t.Run("canary argument control", func(t *testing.T) {
		canary := "dummy-argument-canary"
		if err := regCanaryCheck([]byte("curl\x00-H\x00@-\x00"), []string{canary}); err != nil {
			t.Fatal(err)
		}
		if err := regCanaryCheck([]byte("curl\x00-H\x00Authorization: Bearer "+canary), []string{canary}); err == nil {
			t.Fatal("credential argument accepted")
		}
	})
}

func regRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
