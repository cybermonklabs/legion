package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/store"
)

func writeJudgeJSON(t *testing.T, dir, name string, value any) {
	t.Helper()
	if err := writeJSON(filepath.Join(dir, name), value); err != nil {
		t.Fatal(err)
	}
}

func writeRoleMarkerEvidence(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	var sequence uint64
	for _, set := range []string{"early", "late", "live", "again"} {
		count := 5000
		if set == "live" {
			count = 3
		} else if set == "again" {
			count = 1
		}
		claims := make([]claimEvidence, count)
		for i := range claims {
			sequence++
			proof := &claims[i]
			proof.Session, proof.Instance = sessionID(set, i), "refill-"+set
			key := fmt.Sprintf("refill-%s-%d", set, i)
			if set == "again" {
				key = "refill-early-0"
			}
			proof.Claimed = base.UnixNano()
			proof.Claim = roleMessage{
				Key: key, Sequence: sequence, Stored: base.UnixNano(), Read: base.UnixNano(), Operation: "PUT",
				Claim: store.RoleClaim{HolderSessionID: proof.Session, ClientInstanceID: proof.Instance},
			}
			if set == "early" || set == "late" {
				sequence++
				proof.ReleaseStarted = base.Add(time.Second).UnixNano()
				proof.Released = proof.ReleaseStarted + 1
				proof.MarkerReadEnded = proof.Released + 2
				proof.Marker = roleMessage{Key: key, Sequence: sequence, Stored: proof.Released, Read: proof.MarkerReadEnded, Operation: "DEL"}
			}
		}
		writeJudgeJSON(t, dir, set+".json", claims)
	}
	pass := base.Add(102 * time.Second)
	line := fmt.Sprintf(`{"time":%q,"msg":"role markers collected","read1_server_time":%q}`+"\n", pass.Format(time.RFC3339Nano), pass.Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(dir, "listener.log"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	state := makeStreamEvidence(base.Add(103*time.Second), 4, 20001, 20004, 3, "role-group")
	stream := roleStreamEvidence{Before: state, After: state}
	for _, set := range []string{"live", "again"} {
		var claims []claimEvidence
		if err := readJSON(filepath.Join(dir, set+".json"), &claims); err != nil {
			t.Fatal(err)
		}
		for _, claim := range claims {
			stream.Messages = append(stream.Messages, claim.Claim)
		}
	}
	writeJudgeJSON(t, dir, "roles-final.json", stream)
	return dir
}

func TestJudgeRoleMarkersKeepsFailuresBeforeInvalidEvidence(t *testing.T) {
	for _, row := range []struct {
		name, invalid string
		mutate        func(*testing.T, string, []claimEvidence)
	}{
		{"later claim", "real listener claim", func(t *testing.T, dir string, early []claimEvidence) {
			early[1].Error = "claim was not acknowledged"
			writeJudgeJSON(t, dir, "early.json", early)
		}},
		{"later release order", "out of order", func(t *testing.T, dir string, early []claimEvidence) {
			early[1].Released = early[1].ReleaseStarted - 1
			writeJudgeJSON(t, dir, "early.json", early)
		}},
		{"later release window", "per-release 100-second window", func(t *testing.T, dir string, early []claimEvidence) {
			early[1].MarkerReadEnded = early[1].ReleaseStarted + int64(markerAge)
			writeJudgeJSON(t, dir, "early.json", early)
		}},
		{"later marker window", "marker was read after", func(t *testing.T, dir string, early []claimEvidence) {
			early[1].Marker.Stored = 0
			writeJudgeJSON(t, dir, "early.json", early)
		}},
		{"incomplete release batch", "claimed/released", func(t *testing.T, dir string, _ []claimEvidence) {
			writeJudgeJSON(t, dir, "late.json", []claimEvidence{})
		}},
		{"later survivor setup", "same-key survivor", func(t *testing.T, dir string, _ []claimEvidence) {
			var again []claimEvidence
			if err := readJSON(filepath.Join(dir, "again.json"), &again); err != nil {
				t.Fatal(err)
			}
			again[0].Claim.Key = "another-role"
			writeJudgeJSON(t, dir, "again.json", again)
		}},
		{"missing completed pass", "no actual reaper", func(t *testing.T, dir string, _ []claimEvidence) {
			if err := os.WriteFile(filepath.Join(dir, "listener.log"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"invalid final stream", "three-member cluster", func(t *testing.T, dir string, _ []claimEvidence) {
			var stream roleStreamEvidence
			if err := readJSON(filepath.Join(dir, "roles-final.json"), &stream); err != nil {
				t.Fatal(err)
			}
			stream.Before.Info.Config.Replicas = 1
			writeJudgeJSON(t, dir, "roles-final.json", stream)
		}},
		{"unreadable final stream", "roles-final.json", func(t *testing.T, dir string, _ []claimEvidence) {
			if err := os.Remove(filepath.Join(dir, "roles-final.json")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := writeRoleMarkerEvidence(t)
			var early []claimEvidence
			if err := readJSON(filepath.Join(dir, "early.json"), &early); err != nil {
				t.Fatal(err)
			}
			early[0].Marker.Operation = "PUT"
			writeJudgeJSON(t, dir, "early.json", early)
			row.mutate(t, dir, early)
			v, err := judgeRoleMarkers([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) == 0 || !strings.Contains(v.problems[0], "refill-early-0 did not have its release marker") || !strings.Contains(v.invalid, row.invalid) {
				t.Fatalf("got problems=%v invalid=%q, want the marker FAIL preserved with later invalid %q", v.problems, v.invalid, row.invalid)
			}
		})
	}
}

func TestJudgeRoleMarkersChecksEveryLiveAndLaterClaim(t *testing.T) {
	for _, key := range []string{"", "refill-live-0", "refill-early-0"} {
		t.Run("missing-"+key, func(t *testing.T) {
			dir := writeRoleMarkerEvidence(t)
			if key != "" {
				var stream roleStreamEvidence
				if err := readJSON(filepath.Join(dir, "roles-final.json"), &stream); err != nil {
					t.Fatal(err)
				}
				for i, message := range stream.Messages {
					if message.Key == key {
						stream.Messages = append(stream.Messages[:i], stream.Messages[i+1:]...)
						break
					}
				}
				stream.Before.Info.State.Msgs = 3
				stream.After.Info.State.Msgs = 3
				writeJudgeJSON(t, dir, "roles-final.json", stream)
			}
			v, err := judgeRoleMarkers([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if v.invalid != "" || (len(v.problems) > 0) != (key != "") {
				t.Fatalf("missing %q: problems=%v invalid=%q", key, v.problems, v.invalid)
			}
		})
	}
}
