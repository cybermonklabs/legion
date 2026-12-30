package sessionuse

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	floorHashA     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	floorHashB     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	floorWireHashA = "ASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4mrze8"
	floorWireHashB = "_ty6mHZUMhD-3LqYdlQyEP7cuph2VDIQ_ty6mHZUMhA"
)

func TestFloorRoundTripKeepsExactIdentitiesAtMaxInt64(t *testing.T) {
	t.Parallel()
	input := Floor{
		Broker: math.MaxInt64,
		Outstanding: []store.SessionUseOutstanding{
			{Number: math.MaxInt64, SessionSHA256: floorHashB},
			{Number: 123, SessionSHA256: floorHashA},
		},
	}
	before := slices.Clone(input.Outstanding)
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"broker":"9223372036854775807","outstanding":[["123","` + floorWireHashA + `"],["9223372036854775807","` + floorWireHashB + `"]]}`
	if string(body) != want {
		t.Fatalf("wire = %s, want %s", body, want)
	}
	if !slices.Equal(input.Outstanding, before) {
		t.Fatalf("marshal changed caller entries: %+v", input.Outstanding)
	}
	decoded, err := ParseFloor(body)
	if err != nil {
		t.Fatal(err)
	}
	expected := Floor{
		Broker: math.MaxInt64,
		Outstanding: []store.SessionUseOutstanding{
			{Number: 123, SessionSHA256: floorHashA},
			{Number: math.MaxInt64, SessionSHA256: floorHashB},
		},
	}
	if !reflect.DeepEqual(decoded, expected) {
		t.Fatalf("round trip = %+v, want %+v", decoded, expected)
	}
	again, err := json.Marshal(decoded)
	if err != nil || string(again) != want {
		t.Fatalf("second marshal = %s (%v), want %s", again, err, want)
	}
}

func TestFloorParsingKeepsEveryIdentityRegardlessOfInputOrder(t *testing.T) {
	t.Parallel()
	body := []byte(`{"outstanding":[["9007199254740993","` + floorWireHashB + `"],["7","` + floorWireHashA + `"]],"broker":"0"}`)
	before := slices.Clone(body)
	got, err := ParseFloor(body)
	if err != nil {
		t.Fatal(err)
	}
	want := Floor{
		Outstanding: []store.SessionUseOutstanding{
			{Number: 7, SessionSHA256: floorHashA},
			{Number: 9007199254740993, SessionSHA256: floorHashB},
		},
	}
	if !reflect.DeepEqual(got, want) || !slices.Equal(body, before) {
		t.Fatalf("parsed = %+v, want %+v, input unchanged = %t", got, want, slices.Equal(body, before))
	}
}

func TestFloorEmptyOutstandingListIsExplicit(t *testing.T) {
	t.Parallel()
	for _, input := range []Floor{{}, {Outstanding: []store.SessionUseOutstanding{}}} {
		body, err := json.Marshal(input)
		if err != nil || string(body) != `{"broker":"0","outstanding":[]}` {
			t.Fatalf("empty floor = %s (%v)", body, err)
		}
		decoded, err := ParseFloor(body)
		if err != nil || decoded.Broker != 0 || decoded.Outstanding == nil || len(decoded.Outstanding) != 0 {
			t.Fatalf("parsed empty floor = %+v (%v)", decoded, err)
		}
	}
}

func TestFloorMergeKeepsHolesDespiteHigherNumbers(t *testing.T) {
	t.Parallel()
	old := Floor{
		Broker: 8,
		Outstanding: []store.SessionUseOutstanding{
			{Number: 11, SessionSHA256: floorHashB},
			{Number: 9, SessionSHA256: floorHashA},
		},
	}
	newer := Floor{
		Broker: 10,
		Outstanding: []store.SessionUseOutstanding{
			{Number: math.MaxInt64, SessionSHA256: floorHashA},
			{Number: 12, SessionSHA256: floorHashB},
		},
	}
	want := Floor{
		Broker: 10,
		Outstanding: []store.SessionUseOutstanding{
			{Number: 9, SessionSHA256: floorHashA},
			{Number: 11, SessionSHA256: floorHashB},
			{Number: 12, SessionSHA256: floorHashB},
			{Number: math.MaxInt64, SessionSHA256: floorHashA},
		},
	}
	for _, pair := range [][2]Floor{{old, newer}, {newer, old}} {
		got, err := pair[0].Merge(pair[1])
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("merged = %+v (%v), want %+v", got, err, want)
		}
	}
	for _, pair := range [][2]Floor{{want, {Broker: math.MaxInt64}}, {{Broker: math.MaxInt64}, want}} {
		got, err := pair[0].Merge(pair[1])
		expected := Floor{Broker: math.MaxInt64, Outstanding: want.Outstanding}
		if err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("merge with empty list = %+v (%v), want %+v", got, err, expected)
		}
	}
}

func TestFloorMergeUnionsSameBrokerAndIsIdempotent(t *testing.T) {
	t.Parallel()
	left := Floor{Broker: 17, Outstanding: []store.SessionUseOutstanding{{Number: 9, SessionSHA256: floorHashA}}}
	right := Floor{
		Broker: 17,
		Outstanding: []store.SessionUseOutstanding{
			{Number: 11, SessionSHA256: floorHashB},
			{Number: 9, SessionSHA256: floorHashA},
		},
	}
	want := Floor{
		Broker: 17,
		Outstanding: []store.SessionUseOutstanding{
			{Number: 9, SessionSHA256: floorHashA},
			{Number: 11, SessionSHA256: floorHashB},
		},
	}
	for _, pair := range [][2]Floor{{left, right}, {right, left}, {right, right}, {want, want}} {
		got, err := pair[0].Merge(pair[1])
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("merged = %+v (%v), want %+v", got, err, want)
		}
	}
}

func TestFloorMergeRefusesConflictingIdentity(t *testing.T) {
	t.Parallel()
	left := Floor{Broker: 8, Outstanding: []store.SessionUseOutstanding{{Number: 9, SessionSHA256: floorHashA}}}
	right := Floor{Broker: 10, Outstanding: []store.SessionUseOutstanding{{Number: 9, SessionSHA256: floorHashB}}}
	for _, pair := range [][2]Floor{{left, right}, {right, left}} {
		got, err := pair[0].Merge(pair[1])
		if !errors.Is(err, store.ErrBrokerUseConflict) || !reflect.DeepEqual(got, Floor{}) {
			t.Fatalf("conflicting merge = %+v (%v), want no floor and conflict", got, err)
		}
	}
	if left.Outstanding[0].SessionSHA256 != floorHashA || right.Outstanding[0].SessionSHA256 != floorHashB {
		t.Fatal("conflicting merge changed its inputs")
	}
}

func TestFloorMarshalAndMergeDoNotModifyOrShareCallerStorage(t *testing.T) {
	t.Parallel()
	backing := []store.SessionUseOutstanding{
		{Number: 11, SessionSHA256: floorHashB},
		{Number: 9, SessionSHA256: floorHashA},
		{Number: 123, SessionSHA256: floorHashB},
	}
	left := Floor{Broker: 8, Outstanding: backing[:2]}
	right := Floor{Broker: 10, Outstanding: []store.SessionUseOutstanding{{Number: 12, SessionSHA256: floorHashA}}}
	beforeLeft, beforeRight := slices.Clone(backing), slices.Clone(right.Outstanding)
	if _, err := json.Marshal(left); err != nil {
		t.Fatal(err)
	}
	got, err := left.Merge(right)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(backing, beforeLeft) || !slices.Equal(right.Outstanding, beforeRight) {
		t.Fatal("marshal or merge changed an input or its spare capacity")
	}
	got.Outstanding[0].SessionSHA256 = floorHashB
	got.Outstanding[2].SessionSHA256 = floorHashB
	if !slices.Equal(backing, beforeLeft) || !slices.Equal(right.Outstanding, beforeRight) {
		t.Fatal("merged entries share caller storage")
	}
	only, err := right.Merge(Floor{})
	if err != nil {
		t.Fatal(err)
	}
	only.Outstanding[0].SessionSHA256 = floorHashB
	if !slices.Equal(right.Outstanding, beforeRight) {
		t.Fatal("merge with an empty list shares caller storage")
	}
}

func TestFloorOutstandingCapacityNeverEvictsAnIdentity(t *testing.T) {
	t.Parallel()
	entries := make([]store.SessionUseOutstanding, 10000)
	var raw strings.Builder
	raw.WriteString(`{"broker":"0","outstanding":[`)
	for i := range entries {
		number := int64(i + 1)
		entries[i] = store.SessionUseOutstanding{Number: number, SessionSHA256: floorHashA}
		if i != 0 {
			raw.WriteByte(',')
		}
		fmt.Fprintf(&raw, `["%d","%s"]`, number, floorWireHashA)
	}
	atCapacity := raw.String() + `]}`
	parsed, err := ParseFloor([]byte(atCapacity))
	if err != nil || !slices.Equal(parsed.Outstanding, entries) {
		t.Fatalf("parse at capacity returned %d entries (%v)", len(parsed.Outstanding), err)
	}
	full := Floor{Outstanding: entries}
	body, err := json.Marshal(full)
	if err != nil || string(body) != atCapacity {
		t.Fatalf("marshal at capacity returned %d bytes (%v)", len(body), err)
	}
	merged, err := (Floor{Outstanding: entries[:9999]}).Merge(Floor{Outstanding: entries[9999:]})
	if err != nil || !slices.Equal(merged.Outstanding, entries) {
		t.Fatalf("merge at capacity returned %d entries (%v)", len(merged.Outstanding), err)
	}
	merged, err = full.Merge(full)
	if err != nil || !slices.Equal(merged.Outstanding, entries) {
		t.Fatalf("idempotent merge at capacity returned %d entries (%v)", len(merged.Outstanding), err)
	}
	extra := store.SessionUseOutstanding{Number: 10001, SessionSHA256: floorHashB}
	overCapacity := raw.String() + `,["10001","` + floorWireHashB + `"]]}`
	if got, err := ParseFloor([]byte(overCapacity)); !errors.Is(err, store.ErrSessionUseOutstandingFull) || !reflect.DeepEqual(got, Floor{}) {
		t.Fatalf("parse past capacity returned %d entries (%v)", len(got.Outstanding), err)
	}
	if _, err := json.Marshal(Floor{Outstanding: append(slices.Clone(entries), extra)}); !errors.Is(err, store.ErrSessionUseOutstandingFull) {
		t.Fatalf("marshal past capacity = %v", err)
	}
	for _, pair := range [][2]Floor{{full, {Outstanding: []store.SessionUseOutstanding{extra}}}, {{Outstanding: []store.SessionUseOutstanding{extra}}, full}} {
		got, err := pair[0].Merge(pair[1])
		if !errors.Is(err, store.ErrSessionUseOutstandingFull) || !reflect.DeepEqual(got, Floor{}) {
			t.Fatalf("merge past capacity returned %d entries (%v)", len(got.Outstanding), err)
		}
	}
	if !slices.Equal(full.Outstanding, parsed.Outstanding) {
		t.Fatal("capacity refusal changed an outstanding identity")
	}
}

func TestFloorFullInt64CapacityFitsRawAndBase64ReplyBudget(t *testing.T) {
	t.Parallel()
	input := Floor{Broker: math.MaxInt64, Outstanding: make([]store.SessionUseOutstanding, 10000)}
	for i := range input.Outstanding {
		hash := floorHashA
		if i%2 != 0 {
			hash = floorHashB
		}
		input.Outstanding[i] = store.SessionUseOutstanding{Number: math.MaxInt64 - int64(9999-i), SessionSHA256: hash}
	}
	before := slices.Clone(input.Outstanding)
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 700048 {
		t.Fatalf("full signed-int64 floor uses %d bytes, want 700048", len(body))
	}
	encodedLength := base64.StdEncoding.EncodedLen(len(body))
	if encodedLength != 933400 {
		t.Fatalf("base64 data uses %d bytes, want 933400", encodedLength)
	}
	const replyEnvelopeReserve = 64 << 10
	const payloadLimit = 1 << 20
	if len(body)+replyEnvelopeReserve > payloadLimit || encodedLength+replyEnvelopeReserve > payloadLimit {
		t.Fatalf("full floor exceeds %d bytes with %d bytes reserved: raw=%d base64=%d", payloadLimit, replyEnvelopeReserve, len(body), encodedLength)
	}
	decoded, err := ParseFloor(body)
	if err != nil || decoded.Broker != math.MaxInt64 || !slices.Equal(decoded.Outstanding, before) {
		t.Fatalf("full-capacity round trip returned %d entries (%v)", len(decoded.Outstanding), err)
	}
	if !slices.Equal(input.Outstanding, before) {
		t.Fatal("full-capacity encoding changed the caller's identities")
	}
}

func TestFloorRejectsMissingNullUnknownAndDuplicateFields(t *testing.T) {
	t.Parallel()
	entry := `["1","` + floorWireHashA + `"]`
	otherEntry := `["1","` + floorWireHashB + `"]`
	for name, body := range map[string]string{
		"empty":                    ``,
		"missing both fields":      `{}`,
		"null floor":               `null`,
		"array floor":              `[]`,
		"scalar floor":             `"floor"`,
		"missing broker":           `{"outstanding":[]}`,
		"null broker":              `{"broker":null,"outstanding":[]}`,
		"missing outstanding":      `{"broker":"0"}`,
		"null outstanding":         `{"broker":"0","outstanding":null}`,
		"object outstanding":       `{"broker":"0","outstanding":{}}`,
		"unknown floor field":      `{"broker":"0","outstanding":[],"extra":0}`,
		"legacy maxima":            `{"broker":"0","own_any":"1","own_project":"1"}`,
		"legacy maxima with list":  `{"broker":"0","outstanding":[],"own_any":"1","own_project":"1"}`,
		"wrong broker case":        `{"Broker":"0","outstanding":[]}`,
		"wrong list case":          `{"broker":"0","Outstanding":[]}`,
		"duplicate broker":         `{"broker":"0","broker":"0","outstanding":[]}`,
		"conflicting broker":       `{"broker":"0","broker":"1","outstanding":[]}`,
		"escaped duplicate broker": `{"broker":"0","\u0062roker":"0","outstanding":[]}`,
		"duplicate list":           `{"broker":"0","outstanding":[],"outstanding":[]}`,
		"conflicting list":         `{"broker":"0","outstanding":[` + entry + `],"outstanding":[]}`,
		"null entry":               `{"broker":"0","outstanding":[null]}`,
		"scalar entry":             `{"broker":"0","outstanding":["entry"]}`,
		"empty tuple":              `{"broker":"0","outstanding":[[]]}`,
		"missing number":           `{"broker":"0","outstanding":[["` + floorWireHashA + `"]]}`,
		"null number":              `{"broker":"0","outstanding":[[null,"` + floorWireHashA + `"]]}`,
		"object number":            `{"broker":"0","outstanding":[[{},"` + floorWireHashA + `"]]}`,
		"missing hash":             `{"broker":"0","outstanding":[["1"]]}`,
		"null hash":                `{"broker":"0","outstanding":[["1",null]]}`,
		"numeric hash":             `{"broker":"0","outstanding":[["1",123]]}`,
		"object hash":              `{"broker":"0","outstanding":[["1",{}]]}`,
		"array hash":               `{"broker":"0","outstanding":[["1",[]]]}`,
		"extra tuple element":      `{"broker":"0","outstanding":[["1","` + floorWireHashA + `","extra"]]}`,
		"extra null element":       `{"broker":"0","outstanding":[["1","` + floorWireHashA + `",null]]}`,
		"swapped tuple":            `{"broker":"0","outstanding":[["` + floorWireHashA + `","1"]]}`,
		"old object identity":      `{"broker":"0","outstanding":[{"number":"1","session_sha256":"` + floorHashA + `"}]}`,
		"duplicate identity":       `{"broker":"0","outstanding":[` + entry + `,` + entry + `]}`,
		"conflicting identity":     `{"broker":"0","outstanding":[` + entry + `,` + otherEntry + `]}`,
		"trailing value":           `{"broker":"0","outstanding":[]} {}`,
		"trailing text":            `{"broker":"0","outstanding":[]} broken`,
		"truncated":                `{"broker":"0","outstanding":[`,
		"trailing comma":           `{"broker":"0","outstanding":[],}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseFloor([]byte(body))
			if err == nil || !reflect.DeepEqual(got, Floor{}) {
				t.Fatalf("accepted %s as %+v (%v)", body, got, err)
			}
		})
	}
}

func TestFloorRejectsNoncanonicalDecimalStrings(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		`""`, `"-1"`, `"-0"`, `"+1"`, `"01"`, `"00"`, `" 1"`, `"1 "`,
		`"1.0"`, `"1e0"`, `"0x10"`, `"9223372036854775808"`, `"١"`,
		`"1\n"`, `0`, `1`, `1.0`, `1e0`, `true`, `{}`, `[]`,
	} {
		t.Run(value, func(t *testing.T) {
			for _, body := range []string{
				`{"broker":` + value + `,"outstanding":[]}`,
				`{"broker":"0","outstanding":[[` + value + `,"` + floorWireHashA + `"]]}`,
			} {
				if got, err := ParseFloor([]byte(body)); err == nil || !reflect.DeepEqual(got, Floor{}) {
					t.Fatalf("accepted %s as %+v (%v)", body, got, err)
				}
			}
		})
	}
	if got, err := ParseFloor([]byte(`{"broker":"0","outstanding":[["0","` + floorWireHashA + `"]]}`)); err == nil || !reflect.DeepEqual(got, Floor{}) {
		t.Fatalf("accepted zero outstanding number as %+v (%v)", got, err)
	}
}

func TestFloorRejectsMalformedSessionHashes(t *testing.T) {
	t.Parallel()
	for _, hash := range []string{
		"", floorWireHashA[:42], floorWireHashA + "A", floorWireHashA + "=",
		floorWireHashA[:42] + "9", floorHashA, "*" + floorWireHashA[1:],
		strings.Replace(floorWireHashB, "_", "/", 1),
		strings.Replace(floorWireHashB, "-", "+", 1),
		floorWireHashA[:42] + "\n", floorWireHashA[:42] + "\r",
		floorWireHashA[:20] + "\r\n" + floorWireHashA[20:],
	} {
		body := `{"broker":"0","outstanding":[["1",` + strconv.Quote(hash) + `]]}`
		if got, err := ParseFloor([]byte(body)); err == nil || !reflect.DeepEqual(got, Floor{}) {
			t.Fatalf("accepted hash %q as %+v (%v)", hash, got, err)
		}
	}
}

func TestFloorMarshalAndMergeRefuseInvalidOperands(t *testing.T) {
	t.Parallel()
	valid := Floor{Broker: 8, Outstanding: []store.SessionUseOutstanding{{Number: 9, SessionSHA256: floorHashA}}}
	for name, invalid := range map[string]Floor{
		"negative broker": {Broker: -1},
		"zero number":     {Outstanding: []store.SessionUseOutstanding{{Number: 0, SessionSHA256: floorHashA}}},
		"negative number": {Outstanding: []store.SessionUseOutstanding{{Number: -1, SessionSHA256: floorHashA}}},
		"malformed hash":  {Outstanding: []store.SessionUseOutstanding{{Number: 1, SessionSHA256: "invalid"}}},
		"uppercase hash":  {Outstanding: []store.SessionUseOutstanding{{Number: 1, SessionSHA256: strings.ToUpper(floorHashA)}}},
		"duplicate number": {
			Outstanding: []store.SessionUseOutstanding{
				{Number: 1, SessionSHA256: floorHashA},
				{Number: 1, SessionSHA256: floorHashA},
			},
		},
		"conflicting number": {
			Outstanding: []store.SessionUseOutstanding{
				{Number: 1, SessionSHA256: floorHashA},
				{Number: 1, SessionSHA256: floorHashB},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := slices.Clone(invalid.Outstanding)
			if body, err := json.Marshal(invalid); err == nil {
				t.Fatalf("marshaled invalid floor as %s", body)
			}
			for _, pair := range [][2]Floor{{valid, invalid}, {invalid, valid}} {
				got, err := pair[0].Merge(pair[1])
				if err == nil || !reflect.DeepEqual(got, Floor{}) {
					t.Fatalf("merged invalid floor as %+v (%v)", got, err)
				}
			}
			if !slices.Equal(invalid.Outstanding, before) {
				t.Fatal("invalid operand changed")
			}
		})
	}
}
