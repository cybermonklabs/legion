package rolelease_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

var updateRecordVectors = flag.Bool("update-record-vectors", false, "write rolelease/testdata/records from the vectors the tests build")

func recBubble(t *testing.T, name string, f func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { synctest.Test(t, f) })
}

type recRow[I any] struct {
	name  string
	check func(impl I) error
}

type recFault[I any] struct {
	name    string
	row     string
	variant I
}

func recRunRows[I any](t *testing.T, real I, rows []recRow[I], faults []recFault[I]) {
	t.Helper()
	for _, fault := range faults {
		if !slices.ContainsFunc(rows, func(r recRow[I]) bool { return r.name == fault.row }) {
			t.Fatalf("planted fault %q names row %q, which the test has not", fault.name, fault.row)
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				if err := row.check(real); err != nil {
					t.Fatalf("row %s: %v", row.name, err)
				}
			})
			for _, fault := range faults {
				if fault.row != row.name {
					continue
				}
				t.Run(fault.name, func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						if row.check(fault.variant) == nil {
							t.Errorf("planted fault %q: row %s passes with it", fault.name, row.name)
						}
					})
				})
			}
		})
	}
}

func recDecodeError(err error, kind rolelease.Kind) error {
	var decodeErr *rolelease.DecodeError
	switch {
	case err == nil:
		return errors.New("decoded, want a refusal")
	case !errors.As(err, &decodeErr):
		return fmt.Errorf("refused with %v, want a *DecodeError", err)
	case decodeErr.Kind != kind || !errors.Is(err, rolelease.ErrMalformed):
		return fmt.Errorf("refused with kind %q (%v), want kind %q", decodeErr.Kind, err, kind)
	}
	return nil
}

type recVector struct {
	Name  string `json:"name"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

type recSize struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
}

type recVectors struct {
	Kind       rolelease.Kind `json:"kind"`
	Valid      []recVector    `json:"valid"`
	Malformed  []recVector    `json:"malformed"`
	Largest    recSize        `json:"largest_value"`
	LongestKey recSize        `json:"longest_key"`
	Sizes      []recSize      `json:"sizes,omitzero"`
}

func (v *recVectors) valid(name, key string, value []byte, err error) {
	if err != nil {
		panic(fmt.Sprintf("vector %s of %s: %v", name, v.Kind, err))
	}
	v.Valid = append(v.Valid, recVector{Name: name, Key: key, Value: string(value)})
}

func (v *recVectors) malformed(name, key, value string) {
	v.Malformed = append(v.Malformed, recVector{Name: name, Key: key, Value: value})
}

func (v *recVectors) sized() {
	for _, vector := range v.Valid {
		if len(vector.Value) > v.Largest.Bytes {
			v.Largest = recSize{Name: vector.Name, Bytes: len(vector.Value)}
		}
		if len(vector.Key) > v.LongestKey.Bytes {
			v.LongestKey = recSize{Name: vector.Name, Bytes: len(vector.Key)}
		}
	}
}

func recVectorFile(kind rolelease.Kind) string {
	return filepath.Join("testdata", "records", string(kind)+".json")
}

func recCheckVectors(t *testing.T, built recVectors, roundTrip func(key string, value []byte) ([]byte, error)) {
	t.Helper()
	built.sized()
	for _, vector := range built.Valid {
		again, err := roundTrip(vector.Key, []byte(vector.Value))
		if err != nil || !bytes.Equal(again, []byte(vector.Value)) {
			t.Errorf("valid vector %s of %s: round trip gives %q, %v; want its own bytes", vector.Name, built.Kind, again, err)
		}
	}
	for _, vector := range built.Malformed {
		_, err := roundTrip(vector.Key, []byte(vector.Value))
		if err := recDecodeError(err, built.Kind); err != nil {
			t.Errorf("malformed vector %s of %s: %v", vector.Name, built.Kind, err)
		}
	}
	file := recVectorFile(built.Kind)
	encoded, err := json.Marshal(built, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if *updateRecordVectors {
		if err := os.WriteFile(file, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	stored, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the vectors of %s: %v", built.Kind, err)
	}
	var recorded recVectors
	if err := json.Unmarshal(stored, &recorded, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if !bytes.Equal(stored, encoded) {
		t.Errorf("%s records %d valid and %d malformed vectors, largest value %+v and longest key %+v; the codec now builds largest value %+v and longest key %+v; rerun with -update-record-vectors after checking the change",
			file, len(recorded.Valid), len(recorded.Malformed), recorded.Largest, recorded.LongestKey, built.Largest, built.LongestKey)
	}
}

const (
	recStream      = "0123456789abcdef0123456789abcdef"
	recOtherStream = "fedcba9876543210fedcba9876543210"
	recActivation  = "aaaaaaaabbbbbbbbccccccccdddddddd"
	recOtherMove   = "11111111222222223333333344444444"
	recWakeID      = "5555555566666666777777778888888a"
	recIDHash      = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
	recDigest      = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	recRole        = "INFRA.reviewer"
	recProject     = "INFRA"
	recSession     = "ses_01holder"
	recSender      = "ses_02sender"
)

var recNow = time.Date(2026, 12, 24, 17, 33, 1, 762298000, time.UTC)

const (
	recAccountsMovedKey     = "accounts.moved"
	recSuccessionMarkersKey = "markers"
)

func recAt(offset time.Duration) time.Time { return recNow.Add(offset) }

func recHolder() *rolelease.HolderSnapshot {
	return &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: rolelease.HolderLive}
}

func recLeaseHolder() *rolelease.HolderSnapshot {
	h := recHolder()
	h.Pair = leasetest.Pair(3, 7)
	return h
}

func recImportedHolder() *rolelease.HolderSnapshot {
	h := recHolder()
	h.Pair = leasetest.Pair(3, 1)
	return h
}

func recSet(t *testing.T, value []byte, member string, replacement any) []byte {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(value, &object); err != nil {
		t.Fatal(err)
	}
	path := strings.Split(member, ".")
	parent := object
	for _, step := range path[:len(path)-1] {
		next, ok := parent[step].(map[string]any)
		if !ok {
			t.Fatalf("member %q has no object %q", member, step)
		}
		parent = next
	}
	if replacement == recDelete {
		delete(parent, path[len(path)-1])
	} else {
		parent[path[len(path)-1]] = replacement
	}
	out, err := json.Marshal(object, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type recDeleteMarker struct{}

var recDelete = recDeleteMarker{}

func recordRegistryRows(t testing.TB) []registryKindRow {
	t.Helper()
	const overMax = "9007199254740992"
	rows := []struct {
		kind      rolelease.Kind
		valid     string
		from, to  string
		noCounter bool
	}{
		{kind: rolelease.KindAdmission, valid: "send-stored-wake-pending", from: `"sequence":88`, to: `"sequence":` + overMax},
		{kind: rolelease.KindIndex, valid: "project-role", noCounter: true},
		{kind: rolelease.KindForward, valid: "empty-creation", from: `"outstanding":0`, to: `"outstanding":` + overMax},
		{kind: rolelease.KindRebuilt, valid: "rebuilt", noCounter: true},
		{kind: rolelease.KindRebuiltClosed, valid: "closed", from: `"generation":5`, to: `"generation":67108864`},
		{kind: rolelease.KindCopyRecord, valid: "told-by-a-notice", from: `"sequence":12`, to: `"sequence":` + overMax},
		{kind: rolelease.KindSuspended, valid: "complete", from: `"n":5`, to: `"n":` + overMax},
		{kind: rolelease.KindImportGroup, valid: "four-occurrences", from: `"sequence":10`, to: `"sequence":` + overMax},
		{kind: rolelease.KindImportCoverage, valid: "held", from: `"upper_sequence":31`, to: `"upper_sequence":` + overMax},
		{kind: rolelease.KindMoveDecision, valid: "stored-own-copy", from: `"sequence":9`, to: `"sequence":` + overMax},
		{kind: rolelease.KindControlHead, valid: "open", from: `"open":0`, to: `"open":` + overMax},
		{kind: rolelease.KindControlOperation, valid: "control", noCounter: true},
		{kind: rolelease.KindAccountsMoved, valid: "moved", noCounter: true},
		{kind: rolelease.KindMarkerCheckpoint, valid: "lease-bucket", from: `"frontier":1042`, to: `"frontier":` + overMax},
		{kind: rolelease.KindSuccessionLink, valid: "new-link", noCounter: true},
		{kind: rolelease.KindSuccessionCheckpoint, valid: "fresh", from: `"version":1`, to: `"version":` + overMax},
	}
	var out []registryKindRow
	for _, r := range rows {
		stored, err := os.ReadFile(recVectorFile(r.kind))
		if err != nil {
			t.Fatal(err)
		}
		var vectors recVectors
		if err := json.Unmarshal(stored, &vectors); err != nil {
			t.Fatal(err)
		}
		row := registryKindRow{kind: r.kind}
		for _, v := range vectors.Valid {
			if v.Name == r.valid {
				row.key, row.valid = v.Key, []byte(v.Value)
			}
		}
		if row.valid == nil {
			t.Fatalf("%s holds no valid vector %s", recVectorFile(r.kind), r.valid)
		}
		for _, v := range vectors.Malformed {
			if v.Key == row.key {
				row.malformed = append(row.malformed, kindVector{v.Name, []byte(v.Value)})
			}
		}
		row.unknown = slices.Concat(bytes.TrimSuffix(row.valid, []byte("}")), []byte(`,"x_unknown":1}`))
		if !r.noCounter {
			row.overMax = bytes.Replace(row.valid, []byte(r.from), []byte(r.to), 1)
			if bytes.Equal(row.overMax, row.valid) {
				t.Fatalf("the %s vector %s holds no %s", r.kind, r.valid, r.from)
			}
		}
		out = append(out, row)
		keyed := map[string]bool{row.key: true}
		if r.kind != rolelease.KindAdmission {
			continue
		}
		for _, v := range vectors.Valid {
			if keyed[v.Key] || v.Key == "" {
				continue
			}
			keyed[v.Key] = true
			extra := registryKindRow{kind: r.kind, key: v.Key, valid: []byte(v.Value)}
			for _, m := range vectors.Malformed {
				if m.Key == v.Key {
					extra.malformed = append(extra.malformed, kindVector{m.Name, []byte(m.Value)})
				}
			}
			if len(extra.malformed) > 0 {
				extra.unknown = slices.Concat(bytes.TrimSuffix(extra.valid, []byte("}")), []byte(`,"x_unknown":1}`))
				out = append(out, extra)
			}
		}
	}
	return out
}
