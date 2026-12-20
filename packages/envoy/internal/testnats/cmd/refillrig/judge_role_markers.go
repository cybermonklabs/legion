package main

import (
	"flag"
	"fmt"
	"path/filepath"
	"strings"
)

func judgeRoleMarkers(args []string) (verdict, error) {
	flags := flag.NewFlagSet("judge role-markers", flag.ContinueOnError)
	dir := flags.String("dir", "", "scenario evidence directory")
	var v verdict
	if err := flags.Parse(args); err != nil {
		return v, err
	}
	var released, live []claimEvidence
	var newest int64
	var last uint64
	for _, file := range []string{"early.json", "late.json", "live.json", "again.json"} {
		var claims []claimEvidence
		if err := readJSON(filepath.Join(*dir, file), &claims); err != nil {
			return v.setInvalid(err.Error()), nil
		}
		for _, claim := range claims {
			if claim.Error != "" || claim.Claim.Sequence == 0 || claim.Claim.Claim.HolderSessionID != claim.Session || claim.Claim.Claim.ClientInstanceID != claim.Instance {
				return v.setInvalid("a real listener claim was not confirmed: " + claim.Error), nil
			}
			last = max(last, claim.Claim.Sequence)
			if file == "early.json" || file == "late.json" {
				if claim.ReleaseStarted == 0 || claim.Released < claim.ReleaseStarted || claim.MarkerReadEnded < claim.Released {
					return v.setInvalid("release and direct get are out of order"), nil
				}
				if claim.MarkerReadEnded-claim.ReleaseStarted >= int64(markerAge) {
					return v.setInvalid("the direct marker check overran its per-release 100-second window"), nil
				}
				if claim.MarkerError != "" {
					v.fail("%s had no readable release marker inside its purge-age window: %s", claim.Claim.Key, claim.MarkerError)
				} else if claim.Marker.Stored <= 0 || claim.Marker.Read-claim.Marker.Stored >= int64(markerAge) {
					return v.setInvalid("a release marker was read after its 100-second window"), nil
				}
				if claim.Marker.Sequence <= claim.Claim.Sequence || (claim.Marker.Operation != "DEL" && claim.Marker.Operation != "PURGE") {
					v.fail("%s did not have its release marker before purge age", claim.Claim.Key)
				}
				released = append(released, claim)
				newest = max(newest, claim.Marker.Stored)
				last = max(last, claim.Marker.Sequence)
			} else {
				live = append(live, claim)
			}
		}
	}
	if len(released) != 10000 || len(live) != 4 {
		return v.setInvalid(fmt.Sprintf("claimed/released %d roles and kept %d live claims; need 10000 and 4", len(released), len(live))), nil
	}
	later := live[len(live)-1]
	if later.Claim.Key != "refill-early-0" || later.Claim.Sequence <= released[0].Marker.Sequence {
		return v.setInvalid("the later same-key survivor was not planted after its marker"), nil
	}
	lines, err := readProofLog(filepath.Join(*dir, "listener.log"))
	if err != nil {
		return v.setInvalid(err.Error()), nil
	}
	pass, ok := rolePass(lines, newest+int64(markerAge))
	if !ok {
		return v.setInvalid("no actual reaper/batch completion after every marker reached purge age"), nil
	}
	if pass.Reason != "" {
		return v.setInvalid("role collector batch refused: " + pass.Reason), nil
	}
	for _, line := range lines {
		if strings.Contains(line.msg, "role marker collection could not purge") {
			return v.setInvalid("role purge was refused; this is not an old-marker control"), nil
		}
	}
	var stream roleStreamEvidence
	if err := readJSON(filepath.Join(*dir, "roles-final.json"), &stream); err != nil {
		return v.setInvalid(err.Error()), nil
	}
	if stream.Before.At <= pass.at || stream.Before.ServerTime.IsZero() || stream.Before.ServerTime.UnixNano() < newest+int64(markerAge) {
		return v.setInvalid("stream observation preceded the actual purge-age pass"), nil
	}
	if stream.Before.Info.Config.Replicas != 3 || raftGroup(stream.Before.Info) == "" {
		return v.setInvalid("role bucket was not in the real three-member cluster"), nil
	}
	if stream.Before.Info.State.LastSeq != last || stream.After.Info.State.LastSeq != last {
		return v.setInvalid("the role bucket was written after releases and the later survivor claim"), nil
	}
	if stream.Before.Info.State.Msgs != stream.After.Info.State.Msgs || uint64(len(stream.Messages)) != stream.After.Info.State.Msgs {
		return v.setInvalid("the final stream scan overlapped another purge or was incomplete"), nil
	}
	want := make(map[string]roleMessage, len(live))
	for _, claim := range live {
		want[claim.Claim.Key] = claim.Claim
	}
	seen := make(map[string]bool, len(want))
	young, old, puts := 0, 0, 0
	for _, message := range stream.Messages {
		if message.Operation == "DEL" || message.Operation == "PURGE" {
			if message.Stored <= 0 {
				return v.setInvalid("marker has no server stored time"), nil
			}
			if stream.Before.ServerTime.UnixNano()-message.Stored >= int64(markerAge) {
				old++
			} else {
				young++
			}
			continue
		}
		puts++
		expected, ok := want[message.Key]
		if !ok {
			v.fail("unexpected live role %s at revision %d", message.Key, message.Sequence)
			continue
		}
		if seen[message.Key] || message.Sequence != expected.Sequence || message.Claim.HolderSessionID != expected.Claim.HolderSessionID || message.Claim.ClientInstanceID != expected.Claim.ClientInstanceID {
			v.fail("live/later claim %s changed during marker purge", message.Key)
		}
		seen[message.Key] = true
	}
	if old > 0 {
		v.fail("%d role markers older than 100 seconds remain after the actual reaper pass", old)
	}
	if puts != len(want) || len(seen) != len(want) {
		v.fail("the stream holds %d live claims, want the %d planted live/later claims; %d of the planted keys still hold one", puts, len(want), len(seen))
	}
	if stream.After.Info.State.Msgs != uint64(len(want)+young) {
		v.fail("stream has %d messages, want %d live claims plus %d young markers", stream.After.Info.State.Msgs, len(want), young)
	}
	v.notes = append(v.notes, fmt.Sprintf("10,000 real route releases directly confirmed before age; %d live/later claims survived; %d young markers and no old marker remain; last sequence stayed %d", len(want), young, last))
	return v, nil
}
