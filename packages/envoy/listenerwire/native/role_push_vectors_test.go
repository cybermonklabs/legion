//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestRolePushVectors(t *testing.T) {
	var vectors struct {
		Pushes []struct {
			Name    string `json:"name"`
			Encoded string `json:"encoded"`
			Decoded struct {
				Role        string `json:"role"`
				HolderEpoch uint64 `json:"holder_epoch"`
			} `json:"decoded"`
			Canonical string `json:"canonical"`
		} `json:"pushes"`
		Refusals []struct {
			Name    string      `json:"name"`
			Encoded string      `json:"encoded"`
			Splice  *byteSplice `json:"splice"`
			Reason  string      `json:"reason"`
		} `json:"refusals"`
		SessionFrames []struct {
			Name    string      `json:"name"`
			Headers [][2]string `json:"headers"`
			Body    string      `json:"body"`
			Item    string      `json:"item"`
			Push    struct {
				Role        string `json:"role"`
				HolderEpoch uint64 `json:"holder_epoch"`
			} `json:"push"`
		} `json:"session_frames"`
	}
	readVectors(t, "role-push", &vectors)
	atLeast(t, "role pushes", len(vectors.Pushes), 6)
	atLeast(t, "role push refusals", len(vectors.Refusals), 22)
	for _, vector := range vectors.Pushes {
		t.Run(vector.Name, func(t *testing.T) {
			want := native.RolePush{Role: vector.Decoded.Role, HolderEpoch: vector.Decoded.HolderEpoch}
			if got, err := native.DecodeRolePush([]byte(vector.Encoded)); err != nil || got != want {
				t.Fatalf("DecodeRolePush = %+v (%v), want %+v", got, err, want)
			}
			text := vector.Canonical
			if text == "" {
				text = vector.Encoded
			}
			if got, err := native.EncodeRolePush(want); err != nil || string(got) != text {
				t.Fatalf("EncodeRolePush = %s (%v), want %s", got, err, text)
			}
		})
	}
	atLeast(t, "session frames that read as a push", len(vectors.SessionFrames), 1)
	for _, vector := range vectors.SessionFrames {
		t.Run(vector.Name, func(t *testing.T) {
			headers := headersOf(vector.Headers).Map()
			if frame, err := native.DecodeFrame(headers, []byte(vector.Body)); err != nil || frame.Item.Type != vector.Item {
				t.Fatalf("DecodeFrame = %+v (%v), want a frame that holds a %s", frame, err, vector.Item)
			}
			want := native.RolePush{Role: vector.Push.Role, HolderEpoch: vector.Push.HolderEpoch}
			if got, err := native.DecodeRolePush([]byte(vector.Body)); err != nil || got != want {
				t.Fatalf("DecodeRolePush = %+v (%v), want %+v", got, err, want)
			}
			if len(headers[native.HeaderNatsStream]) != 1 {
				t.Fatalf("the frame's headers %v lack %s", headers, native.HeaderNatsStream)
			}
		})
	}
	for _, vector := range vectors.Refusals {
		t.Run("refuses "+vector.Name, func(t *testing.T) {
			if got, err := native.DecodeRolePush(spliced(vector.Encoded, vector.Splice)); !refusedFor(err, vector.Reason) {
				t.Fatalf("DecodeRolePush = %+v (%v), want a refusal that ends with %q", got, err, vector.Reason)
			}
		})
	}
}

func TestTheRolePushEncoderRefusesWhatItsReaderRefuses(t *testing.T) {
	const role = "legion-acme-acme-12-architect"
	for _, push := range []native.RolePush{
		{Role: "", HolderEpoch: 1},
		{Role: "ACME." + role, HolderEpoch: 1},
		{Role: "\xff", HolderEpoch: 1},
		{Role: role, HolderEpoch: 0},
		{Role: role, HolderEpoch: native.JSONSequenceMax + 1},
	} {
		if text, err := native.EncodeRolePush(push); err == nil {
			t.Errorf("EncodeRolePush(%+v) = %s, want a refusal", push, text)
		}
	}
}

func TestTheLongestRoleIsTheLongestAMailboxSubjectHolds(t *testing.T) {
	longest := strings.Repeat("r", native.RoleMaxBytes)
	if subject, err := native.RoleMailboxSubject("_", longest); err != nil || len(subject) != native.SubjectMaxBytes || !native.ValidRole(longest) {
		t.Errorf("a role of %d bytes: a mailbox subject of %d bytes (%v), valid %t; want %d bytes and a valid role", len(longest), len(subject), err, native.ValidRole(longest), native.SubjectMaxBytes)
	}
	if _, err := native.RoleMailboxSubject("_", longest+"r"); err == nil || native.ValidRole(longest+"r") {
		t.Errorf("a role of %d bytes: mailbox subject error %v, valid %t; want both refused", len(longest)+1, err, native.ValidRole(longest+"r"))
	}
}
