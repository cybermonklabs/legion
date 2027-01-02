package native_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestDeliveryModeSharedRows(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../../contracts/fixtures/envoy-native/delivery-mode.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
		Nest    int    `json:"nest"`
		Mode    string `json:"mode"`
		Refused bool   `json:"refused"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if row.Nest > 0 {
				row.Payload = strings.Replace(row.Payload, "[]", strings.Repeat("[", row.Nest)+strings.Repeat("]", row.Nest), 1)
			}
			mode, err := native.DeliveryMode(row.Payload)
			if (err != nil) != row.Refused {
				t.Fatalf("mode %q, error %v, want refused %v", mode, err, row.Refused)
			}
			if !row.Refused && mode != row.Mode {
				t.Fatalf("mode %q, want %q", mode, row.Mode)
			}
		})
	}
}
