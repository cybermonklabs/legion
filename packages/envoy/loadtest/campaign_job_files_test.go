package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCampaignRefusesARunWhoseFilesOneConfigMapCannotHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mix     int
		refused bool
	}{
		{name: "files that fit", mix: 700 << 10},
		{name: "files that do not fit", mix: 1000 << 10, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			mix := filepath.Join(t.TempDir(), "mix.json")
			if err := os.WriteFile(mix, bytes.Repeat([]byte(" "), tc.mix), 0o600); err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal([]string{"--mix", mix, "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak"})
			if err != nil {
				t.Fatal(err)
			}
			replay := filepath.Join(t.TempDir(), "replay-args.json")
			if err := os.WriteFile(replay, args, 0o600); err != nil {
				t.Fatal(err)
			}
			err = c.run(append(dropFlags(c.start, "-replay-args"), "-replay-args", replay)...)
			if !tc.refused {
				if err != nil || len(c.cluster.creates) == 0 {
					t.Fatalf("a campaign whose runs' files fit ended with %v and made %v", err, c.cluster.creates)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "mix.json 1024000 bytes") || !strings.Contains(err.Error(), "ConfigMap") || len(c.cluster.creates) != 0 {
				t.Errorf("a campaign whose run's files do not fit ended with %v and made %v, want it refused naming the mix before any create", err, c.cluster.creates)
			}
		})
	}
}
