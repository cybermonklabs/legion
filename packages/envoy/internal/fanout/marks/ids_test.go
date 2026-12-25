package marks_test

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type laneMsgIDRow struct {
	Name   string   `json:"name"`
	Key    string   `json:"key"`
	Kind   string   `json:"kind"`
	Inputs []string `json:"inputs"`
	ID     string   `json:"id"`
}

func laneMsgIDVectors(t *testing.T) map[string]laneMsgIDRow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "envoy-native", "marks.json"))
	if err != nil {
		t.Fatalf("read the shared marks vectors: %v", err)
	}
	var v struct {
		LaneMsgIDs []laneMsgIDRow `json:"lane_msg_ids"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode the shared marks vectors: %v", err)
	}
	rows := make(map[string]laneMsgIDRow, len(v.LaneMsgIDs))
	for _, row := range v.LaneMsgIDs {
		rows[row.Name] = row
	}
	return rows
}

// vectorRow takes the row whose name starts with prefix out of rows, so the rows left at the end
// are the vectors no check read.
func vectorRow(t *testing.T, rows map[string]laneMsgIDRow, prefix, kind string, inputs int) (laneMsgIDRow, []byte) {
	t.Helper()
	for name, row := range rows {
		if strings.HasPrefix(name, prefix) {
			delete(rows, name)
			if row.Kind != kind || len(row.Inputs) != inputs {
				t.Fatalf("vector %q is a %s of %d inputs, want a %s of %d", name, row.Kind, len(row.Inputs), kind, inputs)
			}
			key, err := hex.DecodeString(row.Key)
			if err != nil {
				t.Fatalf("vector %q: key: %v", name, err)
			}
			return row, key
		}
	}
	t.Fatalf("the vectors hold no row named %q…", prefix)
	return laneMsgIDRow{}, nil
}

func number(t *testing.T, text string) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		t.Fatalf("vector input %q: %v", text, err)
	}
	return n
}

func TestEarliestFrontierAtIsOneNanosecondAfterTheZeroTime(t *testing.T) {
	t.Parallel()
	if got := marks.EarliestFrontierAt.UTC().Format(time.RFC3339Nano); got != "0001-01-01T00:00:00.000000001Z" {
		t.Errorf("EarliestFrontierAt = %s, want 0001-01-01T00:00:00.000000001Z", got)
	}
}

// A re-store in interval i and a copy wake whose lowest unhandled record is i, of one session, lane
// and P, get different ids: the re-store's id word, marked_mail_rewake, stands in its HMAC input and
// its prefix, while the message it stores stays a marked_mail.
func TestARestoreAndACopyWakeOfOneIndexGetDifferentIDs(t *testing.T) {
	t.Parallel()
	rows := laneMsgIDVectors(t)
	restore, key := vectorRow(t, rows, "a re-store", native.LaneKindMarkedMailRewake, 4)
	equal, _ := vectorRow(t, rows, "a copy wake whose lowest unhandled record equals", native.LaneKindMarkedMail, 4)
	if !slices.Equal(equal.Inputs, restore.Inputs) {
		t.Fatalf("vector %q has the inputs %q, want the re-store's %q", equal.Name, equal.Inputs, restore.Inputs)
	}
	sid, lane, p, index := restore.Inputs[0], restore.Inputs[1], number(t, restore.Inputs[2]), number(t, restore.Inputs[3])
	rewake, copyWake := marks.RewakeID(key, sid, lane, p, int64(index)), marks.WakeID(key, sid, lane, p, index)
	if rewake != restore.ID || copyWake != equal.ID || rewake == copyWake {
		t.Errorf("the re-store in interval %d has the id %s (vector %s) and the copy wake of lowest record %d %s (vector %s), want each its vector's, apart", index, rewake, restore.ID, index, copyWake, equal.ID)
	}
}

func TestWakeIDsAreKeyedAndStable(t *testing.T) {
	t.Parallel()
	rows := laneMsgIDVectors(t)

	first, key := vectorRow(t, rows, "a first wake", native.LaneKindMarkedMail, 4)
	sid, lane := first.Inputs[0], first.Inputs[1]
	p, oldest := number(t, first.Inputs[2]), number(t, first.Inputs[3])
	if got := marks.WakeID(key, sid, lane, p, oldest); got != first.ID {
		t.Errorf("WakeID of %q = %s, want %s", first.Name, got, first.ID)
	}
	other, otherKey := vectorRow(t, rows, "the same first wake under another key", native.LaneKindMarkedMail, 4)
	if got := marks.WakeID(otherKey, sid, lane, p, oldest); got != other.ID || got == first.ID {
		t.Errorf("WakeID under another key = %s, want %s, not the first key's %s", got, other.ID, first.ID)
	}
	lapse, _ := vectorRow(t, rows, "a presence-lapse wake", native.LaneKindMarkedMail, 5)
	presenceRev := number(t, lapse.Inputs[4])
	if got := marks.LapseWakeID(key, sid, lane, p, oldest, presenceRev); got != lapse.ID {
		t.Errorf("LapseWakeID of %q = %s, want %s", lapse.Name, got, lapse.ID)
	}
	restore, _ := vectorRow(t, rows, "a re-store", native.LaneKindMarkedMailRewake, 4)
	restoreP, interval := number(t, restore.Inputs[2]), int64(number(t, restore.Inputs[3]))
	if got := marks.RewakeID(key, restore.Inputs[0], restore.Inputs[1], restoreP, interval); got != restore.ID {
		t.Errorf("RewakeID of %q = %s, want %s", restore.Name, got, restore.ID)
	}
	equal, _ := vectorRow(t, rows, "a copy wake whose lowest unhandled record equals", native.LaneKindMarkedMail, 4)
	if got := marks.WakeID(key, equal.Inputs[0], equal.Inputs[1], number(t, equal.Inputs[2]), number(t, equal.Inputs[3])); got != equal.ID || got == restore.ID {
		t.Errorf("WakeID of %q = %s, want %s, not the re-store's %s", equal.Name, got, equal.ID, restore.ID)
	}
	restored, _ := vectorRow(t, rows, "a restore wake", native.LaneKindMarksRestored, 3)
	wakeOwner, ok := strings.CutPrefix(restored.Inputs[0], native.OwnerWakePrefix)
	if !ok {
		t.Fatalf("vector %q names %q, not an owner lane", restored.Name, restored.Inputs[0])
	}
	bucket, identity := restored.Inputs[1], restored.Inputs[2]
	if got := marks.RestoreWakeID(key, wakeOwner, bucket, identity); got != restored.ID {
		t.Errorf("RestoreWakeID of %q = %s, want %s", restored.Name, got, restored.ID)
	}
	answer, _ := vectorRow(t, rows, "a mark's answer", native.LaneKindMarkAnswer, 4)
	n, publication := number(t, answer.Inputs[2]), answer.Inputs[3]
	if got := marks.MarkAnswerID(key, sid, lane, n, publication); got != answer.ID {
		t.Errorf("MarkAnswerID of %q = %s, want %s", answer.Name, got, answer.ID)
	}
	ownerEnd, _ := vectorRow(t, rows, "an owner's end answer", native.LaneKindEndAnswer, 7)
	ownerPlace := marks.EndKeyPlace{Subject: ownerEnd.Inputs[4], Seq: number(t, ownerEnd.Inputs[5]), StreamID: ownerEnd.Inputs[6]}
	keyedA := marks.KeyedEnd{Case: marks.KeyedCase(ownerEnd.Inputs[3]), Place: ownerPlace}
	if got := marks.EndAnswerID(key, sid, lane, number(t, ownerEnd.Inputs[2]), keyedA); got != ownerEnd.ID {
		t.Errorf("EndAnswerID of %q = %s, want %s", ownerEnd.Name, got, ownerEnd.ID)
	}
	operatorEnd, _ := vectorRow(t, rows, "an operator's end answer", native.LaneKindEndAnswer, 7)
	operatorPlace := marks.EndKeyPlace{Subject: operatorEnd.Inputs[4], Seq: number(t, operatorEnd.Inputs[5]), StreamID: operatorEnd.Inputs[6]}
	if got := marks.EndAnswerID(key, sid, lane, number(t, operatorEnd.Inputs[2]), marks.KeyedEnd{Case: marks.KeyedCase(operatorEnd.Inputs[3]), Place: operatorPlace}); got != operatorEnd.ID {
		t.Errorf("EndAnswerID of %q = %s, want %s", operatorEnd.Name, got, operatorEnd.ID)
	}
	var unkeyedIDs []string
	for _, prefix := range []string{"an end (m) answer", "the same end (m) answer in another binding generation", "an end (c) answer"} {
		row, _ := vectorRow(t, rows, prefix, native.LaneKindEndAnswer, 5)
		end := marks.UnkeyedEnd{Case: marks.UnkeyedCase(row.Inputs[3]), BindingGeneration: number(t, row.Inputs[4])}
		if got := marks.EndAnswerID(key, row.Inputs[0], row.Inputs[1], number(t, row.Inputs[2]), end); got != row.ID {
			t.Errorf("EndAnswerID of %q = %s, want %s", row.Name, got, row.ID)
		}
		if slices.Contains(unkeyedIDs, row.ID) {
			t.Errorf("vector %q shares its id %s with another keyless end answer", row.Name, row.ID)
		}
		unkeyedIDs = append(unkeyedIDs, row.ID)
	}
	for name := range rows {
		t.Errorf("vector %q is checked by no row of this test", name)
	}

	ids := map[string]func(key []byte) string{
		"WakeID":        func(k []byte) string { return marks.WakeID(k, sid, lane, p, oldest) },
		"LapseWakeID":   func(k []byte) string { return marks.LapseWakeID(k, sid, lane, p, oldest, presenceRev) },
		"RewakeID":      func(k []byte) string { return marks.RewakeID(k, sid, lane, restoreP, interval) },
		"RestoreWakeID": func(k []byte) string { return marks.RestoreWakeID(k, wakeOwner, bucket, identity) },
		"MarkAnswerID":  func(k []byte) string { return marks.MarkAnswerID(k, sid, lane, n, publication) },
		"EndAnswerID of a keyed end": func(k []byte) string {
			return marks.EndAnswerID(k, sid, lane, n, keyedA)
		},
		"EndAnswerID of an unkeyed end": func(k []byte) string {
			return marks.EndAnswerID(k, sid, lane, n, marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: 2})
		},
	}
	kinds := map[string]string{
		"WakeID": native.LaneKindMarkedMail, "LapseWakeID": native.LaneKindMarkedMail, "RewakeID": native.LaneKindMarkedMailRewake,
		"RestoreWakeID": native.LaneKindMarksRestored, "MarkAnswerID": native.LaneKindMarkAnswer,
		"EndAnswerID of a keyed end": native.LaneKindEndAnswer, "EndAnswerID of an unkeyed end": native.LaneKindEndAnswer,
	}
	for name, id := range ids {
		got := id(key)
		if again := id(key); again != got {
			t.Errorf("%s gives %s and then %s for the same inputs", name, got, again)
		}
		if under := id(otherKey); under == got {
			t.Errorf("%s gives %s under another key too", name, got)
		}
		if kind, _, err := native.ParseLaneMsgID(got); err != nil || kind != kinds[name] {
			t.Errorf("%s = %q parses as kind %q, %v; want a LaneMsgID of kind %s", name, got, kind, err, kinds[name])
		}
	}

	if got := marks.LapseWakeID(key, sid, lane, p, oldest, presenceRev); got == marks.WakeID(key, sid, lane, p, oldest) {
		t.Errorf("a lapse wake at the copy wake's lowest record shares its id %s", got)
	}
	if marks.LapseWakeID(key, sid, lane, p, oldest, presenceRev) == marks.LapseWakeID(key, sid, lane, p, oldest, presenceRev+1) {
		t.Errorf("lapse wakes after two presence puts share an id")
	}
	if marks.MarkAnswerID(key, sid, lane, n, publication) == marks.MarkAnswerID(key, sid, lane, n, strings.Repeat("a", 32)) {
		t.Errorf("a retry under another publication_id shares its answer's id")
	}
	if marks.MarkAnswerID(key, sid, lane, n, publication) == marks.MarkAnswerID(key, sid, lane, n+1, publication) {
		t.Errorf("marks of two N share an answer's id")
	}
	keyedDiffers := map[string]marks.KeyedEnd{
		"another case":          {Case: marks.KeyedB, Place: ownerPlace},
		"another key sequence":  {Case: marks.KeyedA, Place: marks.EndKeyPlace{Subject: ownerPlace.Subject, Seq: ownerPlace.Seq + 1, StreamID: ownerPlace.StreamID}},
		"another ends identity": {Case: marks.KeyedA, Place: marks.EndKeyPlace{Subject: ownerPlace.Subject, Seq: ownerPlace.Seq, StreamID: "ENDS9other"}},
		"another key subject":   {Case: marks.KeyedA, Place: operatorPlace},
	}
	base := marks.EndAnswerID(key, sid, lane, n, keyedA)
	for name, end := range keyedDiffers {
		if marks.EndAnswerID(key, sid, lane, n, end) == base {
			t.Errorf("an end answer of %s shares its id %s", name, base)
		}
	}
	if marks.EndAnswerID(key, sid, lane, n, keyedA) == marks.EndAnswerID(key, sid, lane, n+1, keyedA) {
		t.Errorf("end answers of two N share an id")
	}
	endC := marks.EndAnswerID(key, sid, lane, n, marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: 2})
	if want := native.LaneMsgID(key, native.LaneKindEndAnswer, sid, lane, strconv.FormatUint(n, 10), native.MarkEndCaseC, "2"); endC != want {
		t.Errorf("an end (c) answer's id = %s, want %s, built from its case and binding generation with no key place", endC, want)
	}
	unkeyedDiffers := map[string]marks.UnkeyedEnd{
		"another case":               {Case: marks.UnkeyedM, BindingGeneration: 2},
		"another binding generation": {Case: marks.UnkeyedC, BindingGeneration: 3},
	}
	for name, end := range unkeyedDiffers {
		if marks.EndAnswerID(key, sid, lane, n, end) == endC {
			t.Errorf("an end (c) answer of %s shares its id %s", name, endC)
		}
	}
}
