//go:build natslive

// The catch-up wire's closed lists, its export list, the committed vectors of every wire type,
// which packages/contracts' src/envoy-catchup.test.ts runs too, and the encoded maxima. None of
// these needs a server; the file carries the natslive tag because the catch-up checks rely on its
// tests, and each such test runs in the natslive step.

package listenerwire_test

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// catchupVectorRow is one row of a committed vector file: a refused value, or a valid one with the
// exact text both encoders write for it, which is Encoded when the value is not that text itself
// (a body holding a field it does not know, or white space), and Value otherwise.
type catchupVectorRow struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Encoded string `json:"encoded,omitempty"`
}

// canonical is the text both encoders write for a valid row's value.
func (row catchupVectorRow) canonical() string {
	if row.Encoded != "" {
		return row.Encoded
	}
	return row.Value
}

type catchupVectors struct {
	Type    string             `json:"type"`
	Valid   []catchupVectorRow `json:"valid"`
	Refused []catchupVectorRow `json:"refused"`
	// Builders are the subjects and keys a type's file holds beside its values: each builder by
	// its Go name, its arguments and what it builds, null for arguments it refuses.
	Builders []struct {
		Fn   string   `json:"fn"`
		Args []string `json:"args"`
		Want *string  `json:"want"`
	} `json:"builders"`
}

// catchupBuilders is each builder a vector file names.
var catchupBuilders = map[string]func(args []string) (string, error){
	"CatchupReplaySubject": func(args []string) (string, error) { return listenerwire.CatchupReplaySubject(args[0]) },
	"CatchupServedDirectGetSubject": func([]string) (string, error) {
		return listenerwire.CatchupServedDirectGetSubject(), nil
	},
	"CatchupGenerationKey": func(args []string) (string, error) { return listenerwire.CatchupGenerationKey(args[0]) },
	"ParseCatchupGenerationKey": func(args []string) (string, error) {
		generation, ok := listenerwire.ParseCatchupGenerationKey(args[0])
		if !ok {
			return "", fmt.Errorf("not a generation key")
		}
		return generation, nil
	},
	"CatchupDeadLetterDedupeKey": func(args []string) (string, error) {
		return listenerwire.CatchupDeadLetterDedupeKey(args[0], args[1], args[2])
	},
	"CatchupBudgetKeyDigest": func(args []string) (string, error) {
		return listenerwire.CatchupBudgetKeyDigest(args[0], args[1])
	},
	"CatchupDispatchUnfollowSubject": func(args []string) (string, error) {
		return listenerwire.CatchupDispatchUnfollowSubject(args[0])
	},
	"CatchupDispatchFollowsSubject": func(args []string) (string, error) {
		return listenerwire.CatchupDispatchFollowsSubject(args[0])
	},
	"CatchupDispatchReplyPrefix": func(args []string) (string, error) {
		return listenerwire.CatchupDispatchReplyPrefix(args[0])
	},
	"CatchupDispatchUnfollowChangeID": func(args []string) (string, error) {
		return listenerwire.CatchupDispatchUnfollowChangeID(args[0], args[1])
	},
	"ValidCatchupDispatchSessionID": func(args []string) (string, error) {
		return args[0], listenerwire.ValidCatchupDispatchSessionID(args[0])
	},
	"CatchupFollowerIndexKey": func(args []string) (string, error) {
		return listenerwire.CatchupFollowerIndexKey(args[0], args[1])
	},
	"CatchupPatternIndexKey": func(args []string) (string, error) {
		return listenerwire.CatchupPatternIndexKey(args[0], args[1])
	},
	"ParseCatchupIndexKey": func(args []string) (string, error) {
		ckey, topic, pattern, ok := listenerwire.ParseCatchupIndexKey(args[0])
		if !ok {
			return "", fmt.Errorf("not an index key")
		}
		return fmt.Sprintf("ckey=%s topic=%s pattern=%t", ckey, topic, pattern), nil
	},
}

func readCatchupVectors(t *testing.T, name string) (catchupVectors, error) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", name+".json"))
	if err != nil {
		return catchupVectors{}, err
	}
	var vectors catchupVectors
	if err := json.Unmarshal(raw, &vectors); err != nil {
		return catchupVectors{}, fmt.Errorf("decode testdata/catchup/%s.json: %w", name, err)
	}
	return vectors, nil
}

// catchupCodec is a wire type's decoder alone, which a refused value must meet with its own
// refusal, and its round trip: decode raw, encode it and decode that again, answering the
// encoding and refusing when the two decodes differ.
type catchupCodec struct {
	decode    func([]byte) error
	roundTrip func([]byte) ([]byte, error)
}

func codecOf[T listenerwire.CatchupWireType]() catchupCodec {
	return catchupCodec{
		decode: func(raw []byte) error {
			_, err := listenerwire.DecodeCatchup[T](raw)
			return err
		},
		roundTrip: func(raw []byte) ([]byte, error) {
			first, err := listenerwire.DecodeCatchup[T](raw)
			if err != nil {
				return nil, err
			}
			encoded, err := listenerwire.EncodeCatchup(first)
			if err != nil {
				return nil, fmt.Errorf("encode the decoded value: %w", err)
			}
			second, err := listenerwire.DecodeCatchup[T](encoded)
			if err != nil {
				return nil, fmt.Errorf("decode the encoding %s: %w", encoded, err)
			}
			if !reflect.DeepEqual(first, second) {
				return nil, fmt.Errorf("decoded %+v, then %+v from its encoding %s", first, second, encoded)
			}
			return encoded, nil
		},
	}
}

// catchupCodecs is the codec of each wire type by its name. A type of AllCatchupWireTypes missing
// here fails TestEveryCatchupWireTypeRoundTripsItsCommittedVector.
var catchupCodecs = map[string]func() catchupCodec{
	"CatchupTailRequest":               codecOf[listenerwire.CatchupTailRequest],
	"CatchupTailAnswer":                codecOf[listenerwire.CatchupTailAnswer],
	"CatchupInheritedRequest":          codecOf[listenerwire.CatchupInheritedRequest],
	"CatchupInheritedAnswer":           codecOf[listenerwire.CatchupInheritedAnswer],
	"CatchupCatchupRequest":            codecOf[listenerwire.CatchupCatchupRequest],
	"CatchupCatchupAnswer":             codecOf[listenerwire.CatchupCatchupAnswer],
	"CatchupRegisterRequest":           codecOf[listenerwire.CatchupRegisterRequest],
	"CatchupRegisterResult":            codecOf[listenerwire.CatchupRegisterResult],
	"CatchupFollowRequest":             codecOf[listenerwire.CatchupFollowRequest],
	"CatchupUnfollowRequest":           codecOf[listenerwire.CatchupUnfollowRequest],
	"CatchupRetireRequest":             codecOf[listenerwire.CatchupRetireRequest],
	"CatchupDeadLetterRequest":         codecOf[listenerwire.CatchupDeadLetterRequest],
	"CatchupDeadLetterAnswer":          codecOf[listenerwire.CatchupDeadLetterAnswer],
	"CatchupReserveRequest":            codecOf[listenerwire.CatchupReserveRequest],
	"CatchupReserveAnswer":             codecOf[listenerwire.CatchupReserveAnswer],
	"CatchupSettleRequest":             codecOf[listenerwire.CatchupSettleRequest],
	"CatchupSettleAnswer":              codecOf[listenerwire.CatchupSettleAnswer],
	"CatchupStoredReadRequest":         codecOf[listenerwire.CatchupStoredReadRequest],
	"CatchupStoredReadAnswer":          codecOf[listenerwire.CatchupStoredReadAnswer],
	"CatchupTextsRequest":              codecOf[listenerwire.CatchupTextsRequest],
	"CatchupTextsAnswer":               codecOf[listenerwire.CatchupTextsAnswer],
	"CatchupDaemonReadRequest":         codecOf[listenerwire.CatchupDaemonReadRequest],
	"CatchupDaemonReadAnswer":          codecOf[listenerwire.CatchupDaemonReadAnswer],
	"CatchupReplayRequest":             codecOf[listenerwire.CatchupReplayRequest],
	"CatchupReplayAnswer":              codecOf[listenerwire.CatchupReplayAnswer],
	"CatchupQueuedRequest":             codecOf[listenerwire.CatchupQueuedRequest],
	"CatchupContextRecord":             codecOf[listenerwire.CatchupContextRecord],
	"CatchupRepositoryAuthorityRecord": codecOf[listenerwire.CatchupRepositoryAuthorityRecord],
	"CatchupPassRecord":                codecOf[listenerwire.CatchupPassRecord],
	"CatchupAuthorityIndex":            codecOf[listenerwire.CatchupAuthorityIndex],
	"CatchupDeadLetterRecord":          codecOf[listenerwire.CatchupDeadLetterRecord],
	"CatchupDeadLetterNotice":          codecOf[listenerwire.CatchupDeadLetterNotice],
	"CatchupBudgetRecord":              codecOf[listenerwire.CatchupBudgetRecord],
	"CatchupContextHead":               codecOf[listenerwire.CatchupContextHead],
	"CatchupContextCreation":           codecOf[listenerwire.CatchupContextCreation],
	"CatchupContextSync":               codecOf[listenerwire.CatchupContextSync],
	"CatchupRecoveryRecord":            codecOf[listenerwire.CatchupRecoveryRecord],
	"CatchupBucketRecoveryRecord":      codecOf[listenerwire.CatchupBucketRecoveryRecord],
	"CatchupOwnerRetirementRequest":    codecOf[listenerwire.CatchupOwnerRetirementRequest],
	"CatchupPredecessorProgress":       codecOf[listenerwire.CatchupPredecessorProgress],
	"CatchupResolutionVector":          codecOf[listenerwire.CatchupResolutionVector],
	"CatchupDispatchUnfollowRequest":   codecOf[listenerwire.CatchupDispatchUnfollowRequest],
	"CatchupDispatchUnfollowAnswer":    codecOf[listenerwire.CatchupDispatchUnfollowAnswer],
	"CatchupDispatchUnfollowResult":    codecOf[listenerwire.CatchupDispatchUnfollowResult],
	"CatchupServedMarker":              codecOf[listenerwire.CatchupServedMarker],
	"CatchupDispatchFollowsRequest":    func() catchupCodec { return followsRequestCodec(contracts.TopicOfForms) },
	"CatchupDispatchFollowsAnswer":     codecOf[listenerwire.CatchupDispatchFollowsAnswer],
	"CatchupVisibilityConfirmation":    codecOf[listenerwire.CatchupVisibilityConfirmation],
	"CatchupWitness":                   codecOf[listenerwire.CatchupWitness],
	"CatchupSlotRecord":                codecOf[listenerwire.CatchupSlotRecord],
	"CatchupContextHold":               codecOf[listenerwire.CatchupContextHold],
	"CatchupContextByteBudget":         codecOf[listenerwire.CatchupContextByteBudget],
}

func followsRequestCodec(topicOf func(forms []string) (string, bool)) catchupCodec {
	codec := codecOf[listenerwire.CatchupDispatchFollowsRequest]()
	decode := func(raw []byte) error {
		_, err := listenerwire.DecodeCatchupDispatchFollowsRequest(raw, topicOf)
		return err
	}
	return catchupCodec{
		decode: decode,
		roundTrip: func(raw []byte) ([]byte, error) {
			if err := decode(raw); err != nil {
				return nil, err
			}
			return codec.roundTrip(raw)
		},
	}
}

// The followers request's decoder refuses forms of two topics through the topic function it is
// given alone: given one that takes any forms as one topic, it decodes exactly the committed rows
// of two topics, which the decoder given contracts.TopicOfForms refuses, so those rows fail a
// decoder that drops the one-topic rule.
func TestTheFollowsRequestVectorsRefuseADecoderGivenNoTopicRule(t *testing.T) {
	t.Parallel()
	vectors, err := readCatchupVectors(t, "CatchupDispatchFollowsRequest")
	if err != nil {
		t.Fatal(err)
	}
	anyForms := followsRequestCodec(func([]string) (string, bool) { return "", true })
	var decoded []string
	for _, row := range vectors.Refused {
		if anyForms.decode([]byte(row.Value)) == nil {
			decoded = append(decoded, row.Name)
		}
	}
	if want := []string{"the forms of two topics", "a topic's old form and another topic's new form"}; !slices.Equal(decoded, want) {
		t.Errorf("a decoder that takes any forms as one topic decodes the refused rows %q, want %q", decoded, want)
	}
}

// Catch-up's marker on the key served is the one field served_at: with nine fraction digits it
// encodes in CatchupServedMarkerMaxBytes, 46 bytes, and a decoder refuses one byte more.
func TestTheLongestServedMarkerEncodesInItsStatedBytes(t *testing.T) {
	t.Parallel()
	const want = `{"served_at":"2999-12-31T23:59:59.999999999Z"}`
	longest, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Date(2999, 12, 31, 23, 59, 59, 999999999, time.UTC)})
	if err != nil || string(longest) != want {
		t.Fatalf("the longest marker encodes to %s, %v; want %s", longest, err, want)
	}
	if listenerwire.CatchupServedMarkerMaxBytes != 46 || len(longest) != listenerwire.CatchupServedMarkerMaxBytes {
		t.Errorf("the longest marker encodes to %d bytes, CatchupServedMarkerMaxBytes is %d; want 46 each", len(longest), listenerwire.CatchupServedMarkerMaxBytes)
	}
	past := want[:len(want)-1] + " }"
	if marker, err := listenerwire.DecodeCatchupServedMarker([]byte(past)); err == nil {
		t.Errorf("a marker one byte past CatchupServedMarkerMaxBytes decodes to %+v", marker)
	}
}

// closingRow is a row of a closing record's committed vectors, whose Case names its part in
// TestTheClosingRecordsEncodeWithinTheirStatedBytes: the longest legal value, that value written
// with white space to one byte past CatchupClosingRecordMaxBytes, and a confirmation record of a
// form other than 3, form 2 and form 4 among them, alone (unknown_form) or beside a field of the
// wrong type (unknown_form_wrong_type), or of form 3 beside one (wrong_type).
type closingRow struct {
	catchupVectorRow
	Case string `json:"case"`
}

func readClosingVectors(t *testing.T, name string) (valid, refused []closingRow) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Valid   []closingRow `json:"valid"`
		Refused []closingRow `json:"refused"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/%s.json: %v", name, err)
	}
	return file.Valid, file.Refused
}

// R9's closing records over their committed vectors, which src/envoy-catchup.test.ts runs too: the
// longest legal confirmation record and witness, each field at its longest, are the files' longest
// rows and encode at 322 and 183 bytes, within CatchupClosingRecordMaxBytes, 512; that longest
// written with white space to one byte past the bound is refused; and DecodeCatchupConfirmation
// reads the form first, before the text rule too, so a form other than 3 is ErrCatchupUnknownForm
// whatever else the record breaks, and every other refusal, a form-3 record with a field of the
// wrong type or an escaped lone surrogate among them, is not. L, contracts.CatchupSendingLife, is
// ten minutes.
func TestTheClosingRecordsEncodeWithinTheirStatedBytes(t *testing.T) {
	t.Parallel()
	if listenerwire.CatchupClosingRecordMaxBytes != 512 || contracts.CatchupSendingLife != 10*time.Minute {
		t.Errorf("CatchupClosingRecordMaxBytes, CatchupSendingLife = %d, %v; want 512, 10m0s", listenerwire.CatchupClosingRecordMaxBytes, contracts.CatchupSendingLife)
	}
	at := time.Date(2999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	stream := strings.Repeat("s", native.StreamIDMaxBytes)
	confirmation, err := listenerwire.EncodeCatchup(listenerwire.CatchupVisibilityConfirmation{
		StreamID: stream, Confirmed: native.JSONSequenceMax, ConfirmedAt: at,
		SendingLifeMs: native.JSONSequenceMax, MarginMs: native.JSONSequenceMax, WaitBegan: at, WaitEnded: at,
	})
	if err != nil {
		t.Fatalf("the longest confirmation record: %v", err)
	}
	witness, err := listenerwire.EncodeCatchup(listenerwire.CatchupWitness{
		StreamID: stream, PassSeq: native.JSONSequenceMax, Connection: strings.Repeat("f", 32), Attempt: native.JSONSequenceMax,
	})
	if err != nil {
		t.Fatalf("the longest witness: %v", err)
	}
	for _, c := range []struct {
		name     string
		longest  []byte
		measured int
		decode   func([]byte) error
	}{
		{"CatchupVisibilityConfirmation", confirmation, 322, func(raw []byte) error {
			_, err := listenerwire.DecodeCatchupConfirmation(raw)
			return err
		}},
		{"CatchupWitness", witness, 183, func(raw []byte) error {
			_, err := listenerwire.DecodeCatchup[listenerwire.CatchupWitness](raw)
			return err
		}},
	} {
		valid, refused := readClosingVectors(t, c.name)
		var longest []string
		for _, row := range valid {
			if row.Case == "longest" {
				longest = append(longest, row.canonical())
			}
		}
		if !slices.Equal(longest, []string{string(c.longest)}) {
			t.Errorf("%s's longest rows are %q, want the longest legal value %s", c.name, longest, c.longest)
		}
		if len(c.longest) != c.measured || len(c.longest) > listenerwire.CatchupClosingRecordMaxBytes {
			t.Errorf("the longest %s encodes in %d bytes, want %d, within %d", c.name, len(c.longest), c.measured, listenerwire.CatchupClosingRecordMaxBytes)
		}
		past := 0
		for _, row := range refused {
			if row.Case != "past_bound" {
				continue
			}
			past++
			var compact bytes.Buffer
			if err := json.Compact(&compact, []byte(row.Value)); err != nil || len(row.Value) != listenerwire.CatchupClosingRecordMaxBytes+1 || compact.String() != string(c.longest) {
				t.Errorf("%s's refused %q is %d bytes that compact to %s (%v); want the longest legal value written in %d", c.name, row.Name, len(row.Value), compact.Bytes(), err, listenerwire.CatchupClosingRecordMaxBytes+1)
			}
			if err := c.decode([]byte(row.Value)); err == nil {
				t.Errorf("%s's refused %q, one byte past CatchupClosingRecordMaxBytes, decodes", c.name, row.Name)
			}
		}
		if past == 0 {
			t.Errorf("%s holds no refused row one byte past CatchupClosingRecordMaxBytes", c.name)
		}
	}

	_, refused := readClosingVectors(t, "CatchupVisibilityConfirmation")
	held := map[string]bool{}
	for _, row := range refused {
		held[row.Case] = true
		_, err := listenerwire.DecodeCatchupConfirmation([]byte(row.Value))
		if want := strings.HasPrefix(row.Case, "unknown_form"); err == nil || errors.Is(err, listenerwire.ErrCatchupUnknownForm) != want {
			t.Errorf("refused %q decodes with error %v; want a refusal that is ErrCatchupUnknownForm: %t", row.Name, err, want)
		}
	}
	for _, c := range []string{"unknown_form", "unknown_form_wrong_type", "unknown_form_text", "wrong_type", "text"} {
		if !held[c] {
			t.Errorf("CatchupVisibilityConfirmation.json holds no refused row of case %s", c)
		}
	}
}

// The marker's own codec, which catch-up's store and Dispatch's read call, takes the committed
// vectors of CatchupServedMarker as DecodeCatchup does: each valid value decodes, encodes to its
// own text and decodes again to the same marker, and each refused value is refused.
func TestEveryServedMarkerVectorRoundTripsThroughTheMarkersCodec(t *testing.T) {
	t.Parallel()
	vectors, err := readCatchupVectors(t, "CatchupServedMarker")
	if err != nil || len(vectors.Valid) == 0 || len(vectors.Refused) == 0 {
		t.Fatalf("UNKNOWN: testdata/catchup/CatchupServedMarker.json holds no valid and refused rows: %v", err)
	}
	for _, row := range vectors.Valid {
		marker, err := listenerwire.DecodeCatchupServedMarker([]byte(row.Value))
		if err != nil {
			t.Errorf("valid %q: refused: %v", row.Name, err)
			continue
		}
		encoded, err := listenerwire.EncodeCatchupServedMarker(marker)
		if err != nil || string(encoded) != row.canonical() {
			t.Errorf("valid %q encodes to %s, %v; want %s", row.Name, encoded, err, row.canonical())
			continue
		}
		if again, err := listenerwire.DecodeCatchupServedMarker(encoded); err != nil || !again.ServedAt.Equal(marker.ServedAt) {
			t.Errorf("valid %q decodes again to %+v, %v; want %+v", row.Name, again, err, marker)
		}
	}
	for _, row := range vectors.Refused {
		if marker, err := listenerwire.DecodeCatchupServedMarker([]byte(row.Value)); err == nil {
			t.Errorf("refused %q decodes to %+v", row.Name, marker)
		}
	}
}

// Each wire type has its committed vector file, every valid value of it decodes, encodes to its
// own text and decodes again to the same value, and every refused value is refused by the type's
// decoder itself. The file of each type is what the TypeScript decoders and the libraries'
// conformance suite read.
func TestEveryCatchupWireTypeRoundTripsItsCommittedVector(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllCatchupWireTypes) == 0 {
		t.Fatal("UNKNOWN: AllCatchupWireTypes names no type")
	}
	for name := range catchupCodecs {
		if !slices.Contains(listenerwire.AllCatchupWireTypes, name) {
			t.Errorf("the round trip of %s names no type of AllCatchupWireTypes", name)
		}
	}
	for _, name := range listenerwire.AllCatchupWireTypes {
		t.Run(name, func(t *testing.T) {
			codecFor, ok := catchupCodecs[name]
			if !ok {
				t.Fatalf("%s has no codec in catchupCodecs", name)
			}
			codec := codecFor()
			vectors, err := readCatchupVectors(t, name)
			if err != nil {
				t.Fatalf("%s has no committed vector: %v", name, err)
			}
			if vectors.Type != name || len(vectors.Valid) == 0 || len(vectors.Refused) == 0 {
				t.Fatalf("testdata/catchup/%s.json names type %q with %d valid and %d refused values; want %s with at least one of each",
					name, vectors.Type, len(vectors.Valid), len(vectors.Refused), name)
			}
			for _, row := range vectors.Valid {
				encoded, err := codec.roundTrip([]byte(row.Value))
				if err != nil {
					t.Errorf("valid %q: %v", row.Name, err)
				} else if string(encoded) != row.canonical() {
					t.Errorf("valid %q encodes to\n%s\nwant\n%s", row.Name, encoded, row.canonical())
				}
			}
			for _, row := range vectors.Refused {
				if err := codec.decode([]byte(row.Value)); err == nil {
					t.Errorf("refused %q decodes", row.Name)
				}
			}
			for _, row := range vectors.Builders {
				build, ok := catchupBuilders[row.Fn]
				if !ok {
					t.Errorf("no builder %s", row.Fn)
					continue
				}
				got, err := build(row.Args)
				switch {
				case row.Want == nil && err == nil:
					t.Errorf("%s(%.40q) = %q, want a refusal", row.Fn, row.Args, got)
				case row.Want != nil && (err != nil || got != *row.Want):
					t.Errorf("%s(%.40q) = %q, %v; want %q", row.Fn, row.Args, got, err, *row.Want)
				}
			}
		})
	}
}

// Every context value carries version 2, and each decoder refuses another: for each wire type of
// kind context_value in the generated table, each committed valid value, written with its v at 1
// or at 3 in place of 2, is refused.
func TestEveryCatchupContextValueRefusesAnotherVersion(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllCatchupContextValueTypes) == 0 {
		t.Fatal("UNKNOWN: AllCatchupContextValueTypes names no type")
	}
	for _, name := range listenerwire.AllCatchupContextValueTypes {
		t.Run(name, func(t *testing.T) {
			codecFor, ok := catchupCodecs[name]
			if !ok {
				t.Fatalf("%s has no codec in catchupCodecs", name)
			}
			codec := codecFor()
			vectors, err := readCatchupVectors(t, name)
			if err != nil || len(vectors.Valid) == 0 {
				t.Fatalf("%s has no committed valid value: %v", name, err)
			}
			for _, row := range vectors.Valid {
				rest, ok := strings.CutPrefix(row.canonical(), `{"v":2,`)
				if !ok {
					t.Fatalf("valid %q encodes to %s, which does not open with v 2", row.Name, row.canonical())
				}
				for _, version := range []string{"1", "3"} {
					if err := codec.decode([]byte(`{"v":` + version + "," + rest)); err == nil {
						t.Errorf("valid %q at v %s decodes", row.Name, version)
					}
				}
			}
		})
	}
}

// ENVOY_NOTIFICATIONS's least source limit admits the largest head the bucket's source stores
// there: the 4,608-byte header block of a sourced head over a head of CatchupContextHeadMaxBytes.
func TestTheSourceLimitFloorAdmitsTheLargestContextHead(t *testing.T) {
	t.Parallel()
	const sourcedHeaderBlockBytes = 4608
	if want := listenerwire.CatchupContextHeadMaxBytes + sourcedHeaderBlockBytes; native.NotificationsSourceLimitMinBytes < want {
		t.Errorf("NotificationsSourceLimitMinBytes = %d, below CatchupContextHeadMaxBytes + %d = %d", native.NotificationsSourceLimitMinBytes, sourcedHeaderBlockBytes, want)
	}
}

// The verbs are one closed list, each once, and each verb's request and answer are wire types no
// other verb names. Each verb's subject is the session service subject of that verb, which
// envoy.catchup.v1.<verb>.session.<sid>.<ctx> reads back, and no verb is the operator's replay.
func TestTheCatchupVerbsAreOneClosedList(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllCatchupVerbs) == 0 {
		t.Fatal("UNKNOWN: AllCatchupVerbs names no verb")
	}
	if len(slices.Compact(slices.Sorted(slices.Values(listenerwire.AllCatchupVerbs)))) != len(listenerwire.AllCatchupVerbs) {
		t.Errorf("AllCatchupVerbs names a verb twice: %v", listenerwire.AllCatchupVerbs)
	}
	if len(listenerwire.CatchupVerbTypes) != len(listenerwire.AllCatchupVerbs) {
		t.Errorf("CatchupVerbTypes names %d verbs, AllCatchupVerbs %d", len(listenerwire.CatchupVerbTypes), len(listenerwire.AllCatchupVerbs))
	}
	named := map[string]listenerwire.CatchupVerb{}
	sid, ctx := "ses_a", strings.Repeat("c", 64)
	for _, verb := range listenerwire.AllCatchupVerbs {
		types, ok := listenerwire.CatchupVerbTypes[verb]
		if !ok {
			t.Errorf("verb %s has no request and answer type", verb)
			continue
		}
		for _, name := range types {
			if !slices.Contains(listenerwire.AllCatchupWireTypes, name) {
				t.Errorf("verb %s names %s, which is no wire type", verb, name)
			}
			if other, taken := named[name]; taken {
				t.Errorf("verbs %s and %s both name %s", other, verb, name)
			}
			named[name] = verb
		}
		if !strings.HasSuffix(types[0], "Request") {
			t.Errorf("verb %s names %v, want a request first", verb, types)
		}
		switch verb {
		case listenerwire.CatchupVerbRegister:
			if !slices.Equal(types[:], []string{"CatchupRegisterRequest", "CatchupRegisterResult"}) {
				t.Errorf("registration names %v, want its request and bare result", types)
			}
		case listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow, listenerwire.CatchupVerbRetire:
			if len(types) != 1 {
				t.Errorf("verb %s names %v; its bare native answer has no catch-up container", verb, types)
			}
		default:
			if len(types) != 2 || !strings.HasSuffix(types[1], "Answer") {
				t.Errorf("verb %s names %v, want a request and then an answer", verb, types)
			}
		}
		subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
		if err != nil {
			t.Errorf("verb %s has no session subject: %v", verb, err)
			continue
		}
		if tokens := strings.Split(subject, "."); len(tokens) != 7 || tokens[3] != string(verb) || tokens[4] != string(listenerwire.CatchupStoredReadSession) {
			t.Errorf("verb %s's subject %s does not read back as envoy.catchup.v1.%s.session.<sid>.<ctx>", verb, subject, verb)
		}
		if string(verb) == listenerwire.CatchupReplayVerb {
			t.Errorf("verb %s is the operator's replay, which no session sends", verb)
		}
	}
}

// catchupSubjectMatches reports whether subject is one pattern covers under NATS wildcard rules:
// '*' one token, '>' as the last token one or more.
func catchupSubjectMatches(pattern, subject string) bool {
	patternTokens, tokens := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range patternTokens {
		switch {
		case token == ">":
			return i == len(patternTokens)-1 && len(tokens) > i
		case i >= len(tokens):
			return false
		case token != "*" && token != tokens[i]:
			return false
		}
	}
	return len(tokens) == len(patternTokens)
}

// The session account imports one service export, whose response threshold is the setting R: it
// covers the subject of every session verb of every context, and neither the daemon's trusted read
// nor the operator's replay nor a verb of another caller kind.
func TestTheExportListIsTheSessionVerbsAlone(t *testing.T) {
	t.Parallel()
	if len(listenerwire.CatchupSessionExports) != 1 {
		t.Fatalf("CatchupSessionExports holds %d exports, want the one session export", len(listenerwire.CatchupSessionExports))
	}
	export := listenerwire.CatchupSessionExports[0]
	if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
		t.Errorf("the export's response threshold is %q, want the setting %s", export.ResponseThresholdSetting, listenerwire.CatchupResponseThresholdSetting)
	}
	for _, sid := range []string{"ses_a", strings.Repeat("s", native.NativeSessionIDMaxBytes)} {
		for _, ctx := range []string{strings.Repeat("0", 64), strings.Repeat("f", 64)} {
			for _, verb := range listenerwire.AllCatchupVerbs {
				subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
				if err != nil {
					t.Fatalf("SessionServiceSubject(%s): %v", verb, err)
				}
				if !catchupSubjectMatches(export.Subject, subject) {
					t.Errorf("the export %s does not cover %s", export.Subject, subject)
				}
			}
		}
	}
	daemon, err := native.DaemonReadSubject("infra")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := listenerwire.CatchupReplaySubject("operator-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{
		daemon,
		replay,
		"envoy.catchup.v1.read.daemon.infra.extra",
		"envoy.catchup.v1.replay.operator.operator-1.ses_a",
		"envoy.catchup.v1.tail.daemon.infra.x",
		"envoy.catchup.v1.read.operator.ses_a.x",
		"envoy.catchup.v1.tail.session",
		"envoy.catchup.v2.tail.session.ses_a.x",
		"envoy.live.session.ses_a.x",
	} {
		if catchupSubjectMatches(export.Subject, subject) {
			t.Errorf("the export %s covers %s, which no session may reach", export.Subject, subject)
		}
	}
}

// Every refusal code and reason an answer vector carries is in its closed list, every code and
// reason of the lists is carried by one, and a refusal of a code or a reason outside its list is
// refused.
func TestEveryCatchupRefusalCodeIsInTheClosedList(t *testing.T) {
	t.Parallel()
	carried := map[listenerwire.CatchupRefusalCode]bool{}
	reasons := map[listenerwire.CatchupRefusalReason]bool{}
	for _, name := range listenerwire.AllCatchupWireTypes {
		if !strings.HasSuffix(name, "Answer") {
			continue
		}
		vectors, err := readCatchupVectors(t, name)
		if err != nil {
			t.Fatalf("%s has no committed vector: %v", name, err)
		}
		for _, row := range vectors.Valid {
			var answer struct {
				Refusal *struct {
					Code   listenerwire.CatchupRefusalCode   `json:"code"`
					Reason listenerwire.CatchupRefusalReason `json:"reason"`
				} `json:"refusal"`
			}
			if err := json.Unmarshal([]byte(row.Value), &answer); err != nil {
				t.Fatalf("%s %q: %v", name, row.Name, err)
			}
			if answer.Refusal == nil {
				continue
			}
			if !slices.Contains(listenerwire.AllCatchupRefusalCodes, answer.Refusal.Code) {
				t.Errorf("%s %q carries %q, which is not in the closed list", name, row.Name, answer.Refusal.Code)
			}
			carried[answer.Refusal.Code] = true
			if reason := answer.Refusal.Reason; reason != "" {
				if !slices.Contains(listenerwire.AllCatchupRefusalReasons, reason) {
					t.Errorf("%s %q carries the reason %q, which is not in the closed list", name, row.Name, reason)
				}
				reasons[reason] = true
			}
		}
	}
	for _, code := range listenerwire.AllCatchupRefusalCodes {
		if !carried[code] {
			t.Errorf("no answer vector carries the refusal %s", code)
		}
	}
	for _, reason := range listenerwire.AllCatchupRefusalReasons {
		if !reasons[reason] {
			t.Errorf("no answer vector carries the refusal reason %s", reason)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(listenerwire.AllCatchupRefusalCodes)))) != len(listenerwire.AllCatchupRefusalCodes) {
		t.Errorf("AllCatchupRefusalCodes names a code twice: %v", listenerwire.AllCatchupRefusalCodes)
	}
	for _, unlisted := range []string{
		`{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"not_a_code"}}`,
		`{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"unavailable","retry_after_ms":1000,"reason":"not_a_reason"}}`,
	} {
		if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer]([]byte(unlisted)); err == nil {
			t.Errorf("the refusal %s decodes as %+v", unlisted, answer)
		}
	}
}

// wideText is n bytes of a character JSON writes as two, the most a bounded text holds.
func wideText(n int) string {
	return strings.Repeat(`"`, n)
}

// wideToken is a subject token of n bytes, each one JSON writes as two, that tells apart each i
// below 2^bits by its first bits characters: '"' for a 0 bit and '\' for a 1 bit.
func wideToken(i, bits, n int) string {
	var token strings.Builder
	for b := bits - 1; b >= 0; b-- {
		token.WriteByte(`"\`[(i>>b)&1])
	}
	token.WriteString(wideText(n - bits))
	return token.String()
}

// maximalTopics is n followed subjects of the given bytes each, each byte past notifications. one
// JSON writes as two.
func maximalTopics(n, bytes int) []string {
	topics := make([]string, n)
	for i := range topics {
		topics[i] = "notifications." + wideToken(i, 9, bytes-len("notifications."))
	}
	return topics
}

// vectorRegistration is the first valid registration of the committed vector, whose token answer
// fields (scope, read_only, projects) the measured registration takes, since they state no bound.
func vectorRegistration(t *testing.T) listenerwire.CatchupRegisterRequest {
	t.Helper()
	vectors, err := readCatchupVectors(t, "CatchupRegisterRequest")
	if err != nil || len(vectors.Valid) == 0 {
		t.Fatalf("UNKNOWN: no committed registration vector: %v", err)
	}
	registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest]([]byte(vectors.Valid[0].Value))
	if err != nil {
		t.Fatalf("decode the committed registration vector: %v", err)
	}
	return registration
}

var (
	maximalRequestID = "0123456789abcdef0123456789abcdef"
	// maximalChangeID is a change id, 32 lowercase hexadecimal characters as every one is.
	maximalChangeID  = "fedcba9876543210fedcba9876543210"
	maximalStreamID  = strings.Repeat("s", native.StreamIDMaxBytes)
	maximalContextID = strings.Repeat("c", 64)
	// maximalSessionID is the widest session id: native.NativeSessionIDMaxBytes bytes of its
	// alphabet, none of which JSON escapes.
	maximalSessionID = strings.Repeat("s", native.NativeSessionIDMaxBytes)
	maximalSeq       = uint64(native.JSONSequenceMax)
	maximalTime      = time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)
)

// maximalBinding is the largest native binding: a retired one, each field at its longest with
// numbers at native.JSONSequenceMax, as listenerwire/native's sizes test builds it.
func maximalBinding() native.ContextBinding {
	return native.ContextBinding{
		Context: maximalContextID, Generation: maximalStreamID, Revision: maximalSeq,
		State: strings.Repeat("f", 64), History: strings.Repeat("f", 64), Reason: native.ContextChallengeRetired,
		Retirement: &native.ContextRetirementPair{Seq: maximalSeq, Stream: maximalStreamID}, At: maximalTime,
	}
}

func encodedSize[T listenerwire.CatchupWireType](t *testing.T, v T) int {
	t.Helper()
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("EncodeCatchup(maximal %T): %v", v, err)
	}
	return len(raw)
}

// The token answer's scope and projects state no bound. A registration whose topics are at their
// bounds, CatchupTopicsMax topics of CatchupTopicMaxBytes each, every byte one JSON writes as two,
// with the token answer's fields of the committed vector and acknowledges at the largest native
// binding, encodes to exactly CatchupRequestMaxBytes, so an encoder that grows fails; the largest
// manifest that acknowledges that binding fits native.ContextManifestMaxBytes.
// The largest request of each other verb, of the daemon's read and of the replay is smaller, a tail
// check's and an inherited read's among them with a progress report of every predecessor the
// largest inherited answer at NATS's default max_payload covers, and a registration one topic or
// one topic byte past those bounds is refused. The largest queued request, of either form, encodes
// to CatchupQueuedRequestMaxBytes: a merged-view catch-up request, or an inherited read, which its
// endpoint queues with no progress report after storing it, going on from the longest session id.
func TestTheLargestCatchupRequestEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	vector := vectorRegistration(t)
	register := listenerwire.CatchupRegisterRequest{
		RequestID:     maximalRequestID,
		Change:        maximalChangeID,
		Scope:         vector.Scope,
		ReadOnly:      vector.ReadOnly,
		Projects:      vector.Projects,
		Topics:        maximalTopics(listenerwire.CatchupTopicsMax, listenerwire.CatchupTopicMaxBytes),
		Start:         &maximalSeq,
		ExpectsChange: new(maximalChangeID),
	}
	binding := maximalBinding()
	register.Acknowledges = &binding
	largest := encodedSize(t, register)
	t.Logf("a registration at the topic bounds encodes to %d bytes", largest)
	if largest != listenerwire.CatchupRequestMaxBytes {
		t.Errorf("a registration at the topic bounds encodes to %d bytes, want CatchupRequestMaxBytes = %d", largest, listenerwire.CatchupRequestMaxBytes)
	}
	manifestTopics := make([]native.ContextManifestTopic, native.ContextManifestMaxTopics)
	for i := range manifestTopics {
		manifestTopics[i] = native.ContextManifestTopic{Digest: fmt.Sprintf("%064x", i)}
	}
	manifest, err := native.EncodeContextManifest(native.ContextManifest{
		Change: maximalChangeID, Kind: native.ContextChangeRegistration,
		Topics: manifestTopics, Parts: maximalSeq, ExpectsChange: new(maximalChangeID), Acknowledges: &binding,
	})
	t.Logf("the largest manifest that acknowledges a binding encodes to %d bytes", len(manifest))
	if err != nil || len(manifest) > native.ContextManifestMaxBytes {
		t.Errorf("the largest manifest that acknowledges a binding encodes to %d bytes, %v; want at most ContextManifestMaxBytes = %d", len(manifest), err, native.ContextManifestMaxBytes)
	}
	roleToken := wideText(native.SubjectMaxBytes - len(native.RoleMailboxPrefix+"P000000000."))
	topics := maximalTopics(listenerwire.CatchupTopicsMax, listenerwire.CatchupTopicMaxBytes)
	progress := maximalProgress(t)
	others := map[string]int{
		"tail":       encodedSize(t, listenerwire.CatchupTailRequest{RequestID: maximalRequestID, Progress: (*listenerwire.CatchupProgressReport)(&progress)}),
		"inherited":  encodedSize(t, listenerwire.CatchupInheritedRequest{Request: maximalRequestID, Progress: progress, From: maximalSessionID}),
		"catchup":    encodedSize(t, listenerwire.CatchupCatchupRequest{RequestID: maximalRequestID, MailboxStreamID: maximalStreamID, ReadSeq: &maximalSeq}),
		"follow":     encodedSize(t, listenerwire.CatchupFollowRequest{RequestID: maximalRequestID, Change: maximalChangeID, Topics: topics}),
		"unfollow":   encodedSize(t, listenerwire.CatchupUnfollowRequest{RequestID: maximalRequestID, Change: maximalChangeID, Topics: topics}),
		"retire":     encodedSize(t, listenerwire.CatchupRetireRequest{RequestID: maximalRequestID, Change: maximalChangeID}),
		"deadletter": encodedSize(t, listenerwire.CatchupDeadLetterRequest{RequestID: maximalRequestID, MailboxSeq: maximalSeq, Reason: "r" + strings.Repeat("e", listenerwire.CatchupReasonMaxBytes-1), Detail: wideText(listenerwire.CatchupDetailMaxBytes)}),
		"reserve":    encodedSize(t, listenerwire.CatchupReserveRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Source: "a" + strings.Repeat("g", listenerwire.CatchupSourceMaxBytes-1)}),
		"settle":     encodedSize(t, listenerwire.CatchupSettleRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Instance: maximalRequestID, Outcome: listenerwire.CatchupSettleNotCaptured}),
		"read":       encodedSize(t, listenerwire.CatchupStoredReadRequest{RequestID: maximalRequestID, Subject: wideText(native.SubjectMaxBytes), StreamID: maximalStreamID, AfterSeq: &maximalSeq, WaitMs: native.StoredReadMaxWaitMs, Max: native.StoredReadPageMaxItems}),
		"daemon":     encodedSize(t, listenerwire.CatchupDaemonReadRequest{RequestID: maximalRequestID, Project: "P000000000", Role: roleToken, StreamID: maximalStreamID, AfterSeq: &maximalSeq, WaitMs: native.StoredReadMaxWaitMs, Max: native.StoredReadPageMaxItems}),
		"replay":     encodedSize(t, listenerwire.CatchupReplayRequest{RequestID: maximalRequestID, SessionID: maximalSessionID, ContextID: maximalContextID, AfterSeq: maximalSeq}),
	}
	for verb, size := range others {
		if size >= largest {
			t.Errorf("the largest %s request encodes to %d bytes, not below the registration's %d", verb, size, largest)
		}
	}

	overCount := register
	overCount.Topics = maximalTopics(listenerwire.CatchupTopicsMax+1, listenerwire.CatchupTopicMaxBytes)
	overBytes := register
	overBytes.Topics = maximalTopics(1, listenerwire.CatchupTopicMaxBytes+1)
	for name, over := range map[string]listenerwire.CatchupRegisterRequest{"topic count": overCount, "topic bytes": overBytes} {
		if raw, err := listenerwire.EncodeCatchup(over); err == nil {
			t.Errorf("a registration with its %s one past its bound encodes to %d bytes, want a refusal", name, len(raw))
		}
	}

	queued := listenerwire.CatchupQueuedRequest{
		SessionID:    maximalSessionID,
		ContextID:    maximalContextID,
		Request:      &listenerwire.CatchupCatchupRequest{RequestID: maximalRequestID, MailboxStreamID: maximalStreamID, ReadSeq: &maximalSeq},
		ReplySubject: wideText(native.SubjectMaxBytes),
		ReceivedAt:   maximalTime,
	}
	catchup := encodedSize(t, queued)
	queued.Request = nil
	queued.Inherited = &listenerwire.CatchupInheritedRequest{Request: maximalRequestID, Progress: native.ProgressReport{}, From: maximalSessionID}
	inherited := encodedSize(t, queued)
	t.Logf("the largest queued catch-up request encodes to %d bytes, and the largest queued inherited read to %d", catchup, inherited)
	if size := max(catchup, inherited); size != listenerwire.CatchupQueuedRequestMaxBytes {
		t.Errorf("the largest queued request encodes to %d bytes, want CatchupQueuedRequestMaxBytes = %d", size, listenerwire.CatchupQueuedRequestMaxBytes)
	}
	queued.Inherited.Progress = progress[:1]
	if raw, err := listenerwire.EncodeCatchup(queued); err == nil {
		t.Errorf("a queued inherited read that carries a progress report encodes to %d bytes, want a refusal", len(raw))
	}
}

// maximalProgress is a progress report of every predecessor the largest inherited answer covers at
// NATS's default max_payload as the source limit: session ids of native.NativeSessionIDMaxBytes,
// each at the largest sequence.
func maximalProgress(t *testing.T) native.ProgressReport {
	t.Helper()
	const defaultMaxPayload = 1 << 20
	chain := make([]native.PredecessorSeq, 2000)
	for i := range chain {
		chain[i] = native.PredecessorSeq{Session: fmt.Sprintf("%04x", i) + strings.Repeat("s", native.NativeSessionIDMaxBytes-4), LastSeq: maximalSeq}
	}
	answer, err := native.BuildInheritedReadAnswer(maximalRequestID, chain, defaultMaxPayload)
	if err != nil || answer.Next == "" {
		t.Fatalf("UNKNOWN: the largest inherited answer at %d bytes covers %d of %d predecessors (%v)", defaultMaxPayload, len(answer.Covered), len(chain), err)
	}
	return native.ProgressReport(answer.Covered)
}

// dispatchRequestText is a request of Dispatch's removal as JSON writes it, its fields in table
// order, which may hold a value the encoder refuses.
func dispatchRequestText(t *testing.T, sid string, topics []string, kind, id string) []byte {
	t.Helper()
	type asker struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		RequestID string   `json:"request_id"`
		SID       string   `json:"sid"`
		Topics    []string `json:"topics"`
		Change    string   `json:"change"`
		Asker     asker    `json:"asker"`
	}{maximalRequestID, sid, topics, maximalChangeID, asker{kind, id}}); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(text.Bytes(), []byte("\n"))
}

// dispatchResultText is a success answer of Dispatch's removal whose result holds contexts and, when
// seq is not empty, seq.
func dispatchResultText(contexts, seq string) []byte {
	if seq != "" {
		seq = `,"seq":` + seq
	}
	return []byte(`{"request_id":"` + maximalRequestID + `","result":{"change":"` + maximalChangeID + `","contexts":` + contexts + seq + `}}`)
}

// dispatchRefusalText is a refusal answer of Dispatch's removal: transfer_pending with
// retry_after_ms retry, a code longer than unavailable, so that it reaches past the refusal
// answer's maximum with a legal number.
func dispatchRefusalText(retry string) []byte {
	return []byte(`{"request_id":"` + maximalRequestID + `","refusal":{"code":"transfer_pending","retry_after_ms":` + retry + `}}`)
}

// Case (27) of catchup-v-records, one row for each of its inputs, as src/envoy-catchup.test.ts runs
// it: the request's decoder takes 16 topics, a person asker's id of 256 bytes, a session asker
// whose id is a sid of 1,905 bytes, a sid that holds '*', '>', '.' or ':', which fails the native
// session-id rule and which the endpoint refuses not_native, and a session asker whose sid of
// 1,905 bytes is a double quote throughout, each byte written escaped, at exactly
// CatchupDispatchUnfollowRequestMaxBytes; it refuses 17 topics, a person asker's id of 257 bytes,
// the asker kind operator, a session asker whose id is not sid, a sid of 1,906 bytes, one that
// holds a control character, one that is not UTF-8, both bodies of a change in parts, that widest
// request one byte longer, and a valid request written past CatchupDispatchUnfollowRequestMaxBytes
// in six-byte escapes. The answer's decoder takes contexts 0 and contexts above 0 with no seq, and
// a refusal answer of exactly CatchupDispatchUnfollowRefusalAnswerMaxBytes, and refuses contexts 0
// with a seq, a seq of 0, and a refusal answer one byte longer, though it is within the success
// answer's maximum. Each accepted value encodes back to its own text, the padded one to its text
// with no padding, and each refused one is refused by its decoder alone.
func TestTheDispatchUnfollowDecodersDecideEachCaseOf27(t *testing.T) {
	t.Parallel()
	sixteen := make([]string, listenerwire.CatchupDispatchUnfollowTopicsMax)
	for i := range sixteen {
		sixteen[i] = fmt.Sprintf("notifications.topic.%d", i)
	}
	plainTopics := make([]string, listenerwire.CatchupDispatchUnfollowTopicsMax)
	escapedTopics := make([]string, len(plainTopics))
	for i := range plainTopics {
		plainTopics[i] = fmt.Sprintf("notifications.%02x", i) + strings.Repeat("t", 2000)
		var escaped strings.Builder
		for _, b := range []byte(plainTopics[i]) {
			fmt.Fprintf(&escaped, `\u%04x`, b)
		}
		escapedTopics[i] = `"` + escaped.String() + `"`
	}
	plain := dispatchRequestText(t, "ses_a", plainTopics, "person", "person-1")
	escaped := regexp.MustCompile(`"topics":\[.*\]`).ReplaceAll(plain, []byte(`"topics":[`+strings.Join(escapedTopics, ",")+`]`))
	var plainValue, escapedValue any
	if json.Unmarshal(plain, &plainValue) != nil || json.Unmarshal(escaped, &escapedValue) != nil || !reflect.DeepEqual(plainValue, escapedValue) {
		t.Fatalf("UNKNOWN: the escaped request is not the plain one's value")
	}
	if len(escaped) <= listenerwire.CatchupDispatchUnfollowRequestMaxBytes {
		t.Fatalf("UNKNOWN: the escaped request is %d bytes, not past %d", len(escaped), listenerwire.CatchupDispatchUnfollowRequestMaxBytes)
	}
	quoted := wideText(native.NativeSessionIDMaxBytes)
	widest := dispatchRequestText(t, quoted, maximalTopics(listenerwire.CatchupDispatchUnfollowTopicsMax, listenerwire.CatchupTopicMaxBytes), "session", quoted)
	room := listenerwire.CatchupDispatchUnfollowRequestMaxBytes - len(widest)
	if room < 0 {
		t.Fatalf("the widest removal request is %d bytes, past CatchupDispatchUnfollowRequestMaxBytes = %d", len(widest), listenerwire.CatchupDispatchUnfollowRequestMaxBytes)
	}
	padded := func(spaces int) []byte {
		return bytes.Replace(widest, []byte(`,"change"`), []byte(","+strings.Repeat(" ", spaces)+`"change"`), 1)
	}
	notUTF8 := bytes.Replace(dispatchRequestText(t, "ses_NOTUTF8", sixteen[:1], "person", "person-1"), []byte("NOTUTF8"), []byte("\xff"), 1)
	partRequest, err := native.EncodeContextPartRequest(native.ContextPartRequest{
		Change: maximalChangeID,
		Items:  []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte("notifications.topic.0")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := native.EncodeContextManifest(native.ContextManifest{
		Change: maximalChangeID, Kind: native.ContextChangeUnfollow,
		Topics: []native.ContextManifestTopic{{Digest: strings.Repeat("f", 64)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	refusalAtMax, refusalPastMax := dispatchRefusalText("100000000000000"), dispatchRefusalText("1000000000000000")
	if len(refusalAtMax) != listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes || len(refusalPastMax) != listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes+1 {
		t.Fatalf("UNKNOWN: the refusal answers are %d and %d bytes, not %d and one more", len(refusalAtMax), len(refusalPastMax), listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes)
	}
	request := codecOf[listenerwire.CatchupDispatchUnfollowRequest]()
	answer := codecOf[listenerwire.CatchupDispatchUnfollowAnswer]()
	for _, row := range []struct {
		name     string
		body     []byte
		codec    catchupCodec
		accepted bool
		// encoded is the text an accepted body encodes to, where that is not the body itself.
		encoded []byte
	}{
		{"16 topics", dispatchRequestText(t, "ses_a", sixteen, "person", "person-1"), request, true, nil},
		{"17 topics", dispatchRequestText(t, "ses_a", append(slices.Clone(sixteen), "notifications.topic.16"), "person", "person-1"), request, false, nil},
		{"a person asker with a 256-byte id", dispatchRequestText(t, "ses_a", sixteen[:1], "person", strings.Repeat("é", 128)), request, true, nil},
		{"a person asker with a 257-byte id", dispatchRequestText(t, "ses_a", sixteen[:1], "person", strings.Repeat("é", 128)+"a"), request, false, nil},
		{"a session asker whose id is a sid of 1,905 bytes", dispatchRequestText(t, maximalSessionID, sixteen[:1], "session", maximalSessionID), request, true, nil},
		{"an asker kind operator", dispatchRequestText(t, "ses_a", sixteen[:1], "operator", "operator-1"), request, false, nil},
		{"a session asker whose id is not sid", dispatchRequestText(t, "ses_a", sixteen[:1], "session", "ses_b"), request, false, nil},
		{"a sid that holds *", dispatchRequestText(t, "ses*a", sixteen[:1], "person", "person-1"), request, true, nil},
		{"a sid that holds >", dispatchRequestText(t, "ses>a", sixteen[:1], "person", "person-1"), request, true, nil},
		{"a sid that holds .", dispatchRequestText(t, "ses.a", sixteen[:1], "person", "person-1"), request, true, nil},
		{"a sid that holds :", dispatchRequestText(t, "legion-daemon:INFRA", sixteen[:1], "session", "legion-daemon:INFRA"), request, true, nil},
		{"a sid of 1,906 bytes", dispatchRequestText(t, maximalSessionID+"s", sixteen[:1], "person", "person-1"), request, false, nil},
		{"a sid that holds a control character", dispatchRequestText(t, "ses\x01a", sixteen[:1], "person", "person-1"), request, false, nil},
		{"a sid that is not valid UTF-8", notUTF8, request, false, nil},
		{"a part request body", partRequest, request, false, nil},
		{"a manifest body", manifest, request, false, nil},
		{"a session asker whose sid of 1,905 bytes is a double quote throughout, every byte escaped, at 136,840 bytes", padded(room), request, true, widest},
		{"that request one byte longer", padded(room + 1), request, false, nil},
		{"a request of long topics written plainly", plain, request, true, nil},
		{"the same request with each topic byte in a six-byte escape", escaped, request, false, nil},
		{"contexts 0 and no seq", dispatchResultText("0", ""), answer, true, nil},
		{"contexts 0 and a seq", dispatchResultText("0", "7"), answer, false, nil},
		{"a seq of 0", dispatchResultText("2", "0"), answer, false, nil},
		{"contexts above 0 and no seq", dispatchResultText("2", ""), answer, true, nil},
		{"a refusal answer of exactly 120 bytes", refusalAtMax, answer, true, nil},
		{"a refusal answer of 121 bytes", refusalPastMax, answer, false, nil},
	} {
		if !row.accepted {
			if err := row.codec.decode(row.body); err == nil {
				t.Errorf("%s: decodes", row.name)
			}
			continue
		}
		want := row.body
		if row.encoded != nil {
			want = row.encoded
		}
		if encoded, err := row.codec.roundTrip(row.body); err != nil {
			t.Errorf("%s: refused: %v", row.name, err)
		} else if !bytes.Equal(encoded, want) {
			t.Errorf("%s: encodes to %.80s, want %.80s", row.name, encoded, want)
		}
	}
}

// R7's maxima of Dispatch's removal count every sid byte and every topic byte as two JSON bytes and
// numbers of 20 digits: CatchupDispatchUnfollowRequestMaxBytes, 136,840 bytes for a session asker,
// against 133,541 for a person asker, CatchupDispatchUnfollowResultAnswerMaxBytes, 163, and
// CatchupDispatchUnfollowRefusalAnswerMaxBytes, 120, for unavailable with its retry interval. The
// largest legal request, a sid of 1,905 bytes that JSON writes as two each and a session asker that
// names it, measured with the real encoder, reaches exactly 14 bytes of each topic less, since
// notifications. is written as it is, and so does a person asker's; the largest answers reach less,
// since numbers stop at native.JSONSequenceMax. The largest request, a session asker's, is longer
// than a person asker's; each fits its maximum, and the request's decoder and the answer's, for a
// success and for a refusal, take their encoding padded to exactly the maximum and refuse one byte
// more.
func TestTheLargestDispatchUnfollowRequestAndAnswersEncodeWithinTheirStatedBytes(t *testing.T) {
	t.Parallel()
	const personRequestMaxBytes = 133541
	if got := []int{listenerwire.CatchupDispatchUnfollowRequestMaxBytes, listenerwire.CatchupDispatchUnfollowResultAnswerMaxBytes, listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes}; !slices.Equal(got, []int{136840, 163, 120}) {
		t.Errorf("the stated maxima are %v, want R7's 136,840, 163 and 120", got)
	}
	quoted := wideText(native.NativeSessionIDMaxBytes)
	largest := listenerwire.CatchupDispatchUnfollowRequest{
		RequestID: maximalRequestID,
		SessionID: quoted,
		Topics:    maximalTopics(listenerwire.CatchupDispatchUnfollowTopicsMax, listenerwire.CatchupTopicMaxBytes),
		Change:    maximalChangeID,
		Asker:     listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerSession, ID: quoted},
	}
	request, err := listenerwire.EncodeCatchup(largest)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest removal request): %v", err)
	}
	byPerson := largest
	byPerson.Asker = listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerPerson, ID: wideText(listenerwire.CatchupDispatchPersonIDMaxBytes)}
	person := encodedSize(t, byPerson)
	result, err := listenerwire.EncodeCatchup(listenerwire.CatchupDispatchUnfollowAnswer{
		RequestID: maximalRequestID,
		Result:    &listenerwire.CatchupDispatchUnfollowResult{Change: maximalChangeID, Contexts: maximalSeq, Seq: &maximalSeq},
	})
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest success answer): %v", err)
	}
	retry := maximalSeq
	refusal, err := listenerwire.EncodeCatchup(listenerwire.CatchupDispatchUnfollowAnswer{
		RequestID: maximalRequestID,
		Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry},
	})
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest refusal answer): %v", err)
	}
	t.Logf("the largest removal request encodes to %d bytes (%d with a person asker), the largest success answer to %d and the largest refusal answer to %d",
		len(request), person, len(result), len(refusal))
	if person >= len(request) {
		t.Errorf("a person asker's largest request encodes to %d bytes, not below a session asker's %d", person, len(request))
	}
	unescaped := listenerwire.CatchupDispatchUnfollowTopicsMax * len("notifications.")
	for _, size := range []struct {
		name      string
		got, want int
	}{
		{"session asker's request", len(request), listenerwire.CatchupDispatchUnfollowRequestMaxBytes},
		{"person asker's request", person, personRequestMaxBytes},
	} {
		if size.want-size.got != unescaped {
			t.Errorf("the largest removal %s encodes to %d bytes, not %d below its stated %d, the bytes of notifications. JSON writes as they are", size.name, size.got, unescaped, size.want)
		}
	}
	for _, size := range []struct {
		name      string
		got, want int
	}{
		{"success answer", len(result), listenerwire.CatchupDispatchUnfollowResultAnswerMaxBytes},
		{"refusal answer", len(refusal), listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes},
	} {
		if size.got > size.want {
			t.Errorf("the largest removal %s encodes to %d bytes, past its stated %d", size.name, size.got, size.want)
		}
	}
	for _, padded := range []struct {
		name, marker string
		raw          []byte
		max          int
		decode       func([]byte) error
	}{
		{"request", `,"change"`, request, listenerwire.CatchupDispatchUnfollowRequestMaxBytes, func(raw []byte) error {
			_, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](raw)
			return err
		}},
		{"success answer", `,"result"`, result, listenerwire.CatchupDispatchUnfollowResultAnswerMaxBytes, func(raw []byte) error {
			_, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](raw)
			return err
		}},
		{"refusal answer", `,"refusal"`, refusal, listenerwire.CatchupDispatchUnfollowRefusalAnswerMaxBytes, func(raw []byte) error {
			_, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](raw)
			return err
		}},
	} {
		pad := func(spaces int) []byte {
			return bytes.Replace(padded.raw, []byte(padded.marker), []byte(","+strings.Repeat(" ", spaces)+padded.marker[1:]), 1)
		}
		room := padded.max - len(padded.raw)
		if err := padded.decode(pad(room)); err != nil {
			t.Errorf("a removal %s of exactly its maximum, %d bytes, is refused: %v", padded.name, padded.max, err)
		}
		if err := padded.decode(pad(room + 1)); err == nil {
			t.Errorf("a removal %s one byte past its maximum, %d bytes, decodes", padded.name, padded.max)
		}
	}
}

// The bounds Dispatch's removal holds a sid to are ValidCatchupDispatchSessionID's, which the
// request's decoder calls and Dispatch's removal of a subscriber calls too: it takes a session id
// that fails the native session-id rule, up to native.NativeSessionIDMaxBytes bytes, and refuses an
// empty one, one byte more, a control character and the byte 0xFF. A body that holds 0xFF never
// reaches it, since the decoder's check of the whole body refuses such a body first, so only this
// call sees that refusal.
func TestValidCatchupDispatchSessionIDRefusesEachBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sid string
		valid     bool
	}{
		{"a native session id", "ses_a", true},
		{"a native session id of 1,905 bytes", maximalSessionID, true},
		{"1,905 double quotes", wideText(native.NativeSessionIDMaxBytes), true},
		{"one that holds *", "ses*a", true},
		{"one that holds >", "ses>a", true},
		{"one that holds .", "ses.a", true},
		{"one that holds :", "legion-daemon:INFRA", true},
		{"1,905 bytes of characters past ASCII", strings.Repeat("é", 952) + "s", true},
		{"an empty one", "", false},
		{"1,906 bytes", maximalSessionID + "s", false},
		{"1,906 bytes of characters past ASCII", strings.Repeat("é", 953), false},
		{"a C0 control character", "ses\x01a", false},
		{"DEL", "ses\x7fa", false},
		{"a C1 control character", "ses\u0085a", false},
		{"the byte 0xFF", "ses\xffa", false},
	} {
		err := listenerwire.ValidCatchupDispatchSessionID(row.sid)
		if row.valid && err != nil {
			t.Errorf("%s: refused: %v", row.name, err)
		}
		if !row.valid && err == nil {
			t.Errorf("%s (%.40q): taken", row.name, row.sid)
		}
	}
}

// Dispatch's followers read answers one page of at most CatchupDispatchFollowsAnswerMaxBytes,
// 524,288 bytes, the bound of a part request body. The largest page, measured with the real
// encoder, holds followers each at the native session-id bound and following both forms of a
// topic, each form of CatchupTopicMaxBytes with every byte past notifications. one JSON writes as
// two, and a cursor at its last sid: as many as fit, so its encoding is at most the maximum and
// one follower more is refused. The answer's decoder takes that page padded to exactly the maximum
// and refuses one byte more, and a follower of CatchupDispatchFollowsTopicsMax such topics, with
// the count of the rest at its longest, fits a page alone.
func TestTheLargestDispatchFollowsPageEncodesAtItsStatedBytes(t *testing.T) {
	t.Parallel()
	const pageMaxBytes = 524288
	if listenerwire.CatchupDispatchFollowsAnswerMaxBytes != pageMaxBytes || native.ContextPartRequestMaxBytes != pageMaxBytes {
		t.Errorf("CatchupDispatchFollowsAnswerMaxBytes is %d and a part request body's bound %d, want 524,288 for both",
			listenerwire.CatchupDispatchFollowsAnswerMaxBytes, native.ContextPartRequestMaxBytes)
	}
	forms := maximalTopics(2, listenerwire.CatchupTopicMaxBytes)
	page := func(n int) listenerwire.CatchupDispatchFollowsAnswer {
		followers := make([]listenerwire.CatchupDispatchFollower, n)
		for i := range followers {
			followers[i] = listenerwire.CatchupDispatchFollower{SessionID: fmt.Sprintf("%05d", i) + maximalSessionID[5:], Topics: forms}
		}
		return listenerwire.CatchupDispatchFollowsAnswer{
			RequestID: maximalRequestID,
			Result:    &listenerwire.CatchupDispatchFollowsPage{Followers: followers, Cursor: followers[n-1].SessionID},
		}
	}
	one, two := encodedSize(t, page(1)), encodedSize(t, page(2))
	follower := two - one
	n := 1 + (listenerwire.CatchupDispatchFollowsAnswerMaxBytes-one)/follower
	largest, err := listenerwire.EncodeCatchup(page(n))
	if err != nil {
		t.Fatalf("EncodeCatchup(a page of %d followers): %v", n, err)
	}
	t.Logf("the largest page holds %d followers of %d bytes each and encodes to %d bytes", n, follower, len(largest))
	if len(largest) > listenerwire.CatchupDispatchFollowsAnswerMaxBytes {
		t.Errorf("the largest page encodes to %d bytes, past CatchupDispatchFollowsAnswerMaxBytes = %d", len(largest), listenerwire.CatchupDispatchFollowsAnswerMaxBytes)
	}
	if raw, err := listenerwire.EncodeCatchup(page(n + 1)); err == nil {
		t.Errorf("a page of %d followers, one past the largest, encodes to %d bytes", n+1, len(raw))
	}
	padded := func(spaces int) []byte {
		return bytes.Replace(largest, []byte(`,"cursor"`), []byte(","+strings.Repeat(" ", spaces)+`"cursor"`), 1)
	}
	room := listenerwire.CatchupDispatchFollowsAnswerMaxBytes - len(largest)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchFollowsAnswer](padded(room)); err != nil {
		t.Errorf("an answer of exactly CatchupDispatchFollowsAnswerMaxBytes is refused: %v", err)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchFollowsAnswer](padded(room + 1)); err == nil {
		t.Errorf("an answer one byte past CatchupDispatchFollowsAnswerMaxBytes decodes")
	}
	widest := listenerwire.CatchupDispatchFollower{
		SessionID: maximalSessionID,
		Topics:    maximalTopics(listenerwire.CatchupDispatchFollowsTopicsMax, listenerwire.CatchupTopicMaxBytes),
		More:      maximalSeq,
	}
	alone := encodedSize(t, listenerwire.CatchupDispatchFollowsAnswer{
		RequestID: maximalRequestID,
		Result:    &listenerwire.CatchupDispatchFollowsPage{Followers: []listenerwire.CatchupDispatchFollower{widest}, Cursor: widest.SessionID},
	})
	t.Logf("a page of the widest follower alone encodes to %d bytes", alone)
}

// The change id a context's commit of Dispatch's removal takes is its TypeScript twin's: each
// committed row of CatchupDispatchUnfollowRequest.json, which src/envoy-catchup.test.ts runs too,
// is CatchupDispatchUnfollowChangeID's answer, and is the first 16 bytes of SHA-256 over
// CatchupDispatchUnfollowChangeTag, Dispatch's change id and the context id, each as its byte length
// (an unsigned 64-bit big-endian integer) and its bytes, in lowercase hexadecimal, never the digest
// without the tag; each refused row is refused.
func TestTheDispatchUnfollowChangeIDIsItsTwinsDigest(t *testing.T) {
	t.Parallel()
	vectors, err := readCatchupVectors(t, "CatchupDispatchUnfollowRequest")
	if err != nil {
		t.Fatalf("CatchupDispatchUnfollowRequest has no committed vector: %v", err)
	}
	digest := func(parts ...string) string {
		var input []byte
		for _, part := range parts {
			input = append(binary.BigEndian.AppendUint64(input, uint64(len(part))), part...)
		}
		sum := sha256.Sum256(input)
		return hex.EncodeToString(sum[:16])
	}
	valid, refused := 0, 0
	for _, row := range vectors.Builders {
		if row.Fn != "CatchupDispatchUnfollowChangeID" {
			continue
		}
		got, err := listenerwire.CatchupDispatchUnfollowChangeID(row.Args[0], row.Args[1])
		if row.Want == nil {
			refused++
			if err == nil {
				t.Errorf("CatchupDispatchUnfollowChangeID(%q, %q) = %q, want a refusal", row.Args[0], row.Args[1], got)
			}
			continue
		}
		valid++
		if err != nil || got != *row.Want {
			t.Errorf("CatchupDispatchUnfollowChangeID(%q, %q) = %q, %v; want its twin's %q", row.Args[0], row.Args[1], got, err, *row.Want)
		}
		if want := digest(listenerwire.CatchupDispatchUnfollowChangeTag, row.Args[0], row.Args[1]); *row.Want != want {
			t.Errorf("the committed change id of (%q, %q) is %q, not the tagged digest %q", row.Args[0], row.Args[1], *row.Want, want)
		}
		if untagged := digest(row.Args[0], row.Args[1]); got == untagged {
			t.Errorf("CatchupDispatchUnfollowChangeID(%q, %q) = %q, the digest without the tag", row.Args[0], row.Args[1], got)
		}
	}
	if valid == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the vector file holds %d valid and %d refused change-id rows, want at least one of each", valid, refused)
	}
}

// readNativeCatchupVectors reads the native contracts' vector file name into v.
func readNativeCatchupVectors(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envoy-native", name+".json"))
	if err != nil {
		t.Fatalf("read the native %s vectors: %v", name, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode the native %s vectors: %v", name, err)
	}
}

// tailRegistration is the registration member a tail result carries, which a piece the tests set in
// a result keeps beside it.
const tailRegistration = `,"registration":{"change":"5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5","seq":4210,"stream":"9c56cc51b374c3ba189210d5b6d4bf57790d351c96c47c02190ecf1e430635ab","watermark":{"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","seq":1186,"at":"2026-12-12T09:30:00.5Z"},"accounted_seq":0}`

// The tail answer holds restored_through to the native rule against its own identity and tail: each
// of the native contracts' restored_through vectors, set in a tail answer's result, decodes to the
// same value or is refused as that rule says.
func TestTheTailAnswerKeepsTheNativeRestoredThroughVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		RestoredThrough []struct {
			Name            string  `json:"name"`
			MailboxStreamID string  `json:"mailbox_stream_id"`
			Tail            string  `json:"tail"`
			RestoredThrough *string `json:"restored_through"`
			Decoded         *string `json:"decoded"`
			Refused         bool    `json:"refused"`
		} `json:"restored_through"`
	}
	readNativeCatchupVectors(t, "frames", &vectors)
	if len(vectors.RestoredThrough) < 11 {
		t.Fatalf("UNKNOWN: the native restored_through vectors hold %d rows, want at least 11", len(vectors.RestoredThrough))
	}
	for _, row := range vectors.RestoredThrough {
		restored := ""
		if row.RestoredThrough != nil {
			restored = `,"restored_through":` + *row.RestoredThrough
		}
		identity, _ := json.Marshal(row.MailboxStreamID)
		text := `{"request_id":"0123456789abcdef0123456789abcdef","result":{"mailbox_stream_id":` + string(identity) + `,"tail_seq":` + row.Tail +
			`,"tail_at":"2026-12-12T09:30:00.5Z","predecessor_mail":false` + restored + tailRegistration + `}}`
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer]([]byte(text))
		if row.Refused {
			if err == nil {
				t.Errorf("%s: the tail answer %s decodes, want a refusal", row.Name, text)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: the tail answer %s is refused: %v", row.Name, text, err)
			continue
		}
		got := "null"
		if answer.Result.RestoredThrough != nil {
			got = strconv.FormatUint(*answer.Result.RestoredThrough, 10)
		}
		if want := cmp.Or(deref(row.Decoded), "null"); got != want {
			t.Errorf("%s: restored_through decodes to %s, want %s", row.Name, got, want)
		}
		if encoded, err := listenerwire.EncodeCatchup(answer); err != nil || string(encoded) != text {
			t.Errorf("%s: the tail answer encodes to %s (%v), want %s", row.Name, encoded, err, text)
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Each container carries a native piece by that piece's own codec: every progress report, request
// and answer of the native contracts' inherited-read vectors is the tail request's progress, the
// inherited read's request and the inherited answer's result byte for byte; every binding of the
// context-records vectors is a registration's acknowledges and every challenge answer the tail
// answer's challenge, each encoded in its canonical order; and the container's decoder itself
// refuses each piece those vectors refuse, a piece padded past its bound or naming a member twice
// among them, a row's splice put in place of the first of its text's at as raw bytes that are not
// UTF-8.
func TestEachCatchupContainerCarriesTheNativePiecesBytes(t *testing.T) {
	t.Parallel()
	// row is a native vector: its piece's text, which the inherited-read vectors name encoded and
	// the context-records vectors value, and for a piece out of its canonical order the text it
	// encodes to.
	type splice struct {
		At    string `json:"at"`
		Bytes []int  `json:"bytes"`
	}
	type row struct {
		Name      string  `json:"name"`
		Encoded   string  `json:"encoded"`
		Value     string  `json:"value"`
		Canonical string  `json:"canonical"`
		Splice    *splice `json:"splice"`
	}
	var inherited struct {
		ProgressReports         []row `json:"progress_reports"`
		ProgressReportRefusals  []row `json:"progress_report_refusals"`
		PredecessorMail         []row `json:"predecessor_mail"`
		PredecessorMailRefusals []row `json:"predecessor_mail_refusals"`
		Requests                []row `json:"requests"`
		RequestRefusals         []row `json:"request_refusals"`
		Answers                 []row `json:"answers"`
		AnswerRefusals          []row `json:"answer_refusals"`
	}
	readNativeCatchupVectors(t, "inherited-read", &inherited)
	var records struct {
		Bindings         []row `json:"bindings"`
		BindingOrders    []row `json:"binding_orders"`
		BindingRefused   []row `json:"binding_refused"`
		Challenges       []row `json:"challenges"`
		ChallengeOrders  []row `json:"challenge_orders"`
		ChallengeRefused []row `json:"challenge_refused"`
	}
	readNativeCatchupVectors(t, "context-records", &records)
	if len(records.Bindings) == 0 || len(records.Challenges) == 0 {
		t.Fatal("native binding and challenge vectors missing")
	}
	for _, piece := range []struct {
		source  row
		refused *[]row
	}{
		{records.Bindings[0], &records.BindingRefused},
		{records.Challenges[0], &records.ChallengeRefused},
	} {
		bad := piece.source
		bad.Name = "a native member name contains non-UTF-8 bytes"
		bad.Splice = &splice{At: `"context"`, Bytes: []int{34, 255, 34}}
		*piece.refused = append(*piece.refused, bad)
	}
	const requestID = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	containers := []struct {
		valid, refused []row
		contain        func(piece string) string
		codec          catchupCodec
	}{
		{inherited.ProgressReports, inherited.ProgressReportRefusals, func(piece string) string {
			return `{"request_id":"` + requestID + `","progress":` + piece + `}`
		}, codecOf[listenerwire.CatchupTailRequest]()},
		{inherited.PredecessorMail, inherited.PredecessorMailRefusals, func(piece string) string {
			return `{"request_id":"` + requestID + `","result":{"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","tail_seq":1186,"tail_at":"2026-12-12T09:30:00.5Z","predecessor_mail":` + piece + tailRegistration + `}}`
		}, codecOf[listenerwire.CatchupTailAnswer]()},
		{inherited.Requests, inherited.RequestRefusals, func(piece string) string { return piece }, codecOf[listenerwire.CatchupInheritedRequest]()},
		{inherited.Answers, inherited.AnswerRefusals, func(piece string) string {
			return `{"request_id":"` + requestID + `","result":` + piece + `}`
		}, codecOf[listenerwire.CatchupInheritedAnswer]()},
		{slices.Concat(records.Bindings, records.BindingOrders), records.BindingRefused, func(piece string) string {
			return `{"request_id":"` + requestID + `","change":"` + requestID + `","scope":"projects","read_only":false,"projects":[],"topics":[],"acknowledges":` + piece + `}`
		}, codecOf[listenerwire.CatchupRegisterRequest]()},
		{slices.Concat(records.Challenges, records.ChallengeOrders), records.ChallengeRefused, func(piece string) string {
			return `{"request_id":"` + requestID + `","challenge":` + piece + `}`
		}, codecOf[listenerwire.CatchupTailAnswer]()},
	}
	for i, c := range containers {
		if len(c.valid) == 0 || len(c.refused) == 0 {
			t.Fatalf("UNKNOWN: container %d has %d valid and %d refused native rows", i, len(c.valid), len(c.refused))
		}
		for _, r := range c.valid {
			text := c.contain(cmp.Or(r.Encoded, r.Value))
			want := c.contain(cmp.Or(r.Canonical, r.Encoded, r.Value))
			if encoded, err := c.codec.roundTrip([]byte(text)); err != nil || string(encoded) != want {
				t.Errorf("container %d, %s: %s round-trips to %s (%v), want %s", i, r.Name, text, encoded, err, want)
			}
		}
		for _, r := range c.refused {
			body := []byte(c.contain(cmp.Or(r.Encoded, r.Value)))
			if r.Splice != nil {
				body = spliced(t, body, r.Splice.At, r.Splice.Bytes)
			}
			if err := c.codec.decode(body); err == nil {
				t.Errorf("container %d, %s: the container's decoder takes the refused piece", i, r.Name)
			}
		}
	}
}

// spliced is body with the first at in it replaced by splice, a native vector's raw bytes that no
// JSON text can hold.
func spliced(t *testing.T, body []byte, at string, splice []int) []byte {
	t.Helper()
	i := bytes.Index(body, []byte(at))
	if i < 0 {
		t.Fatalf("the text %s holds no %s", body, at)
	}
	raw := make([]byte, len(splice))
	for j, b := range splice {
		raw[j] = byte(b)
	}
	return slices.Concat(body[:i], raw, body[i+len(at):])
}

// A registration's bare result carries the native commit answer by that piece's own codec: each
// commit answer of the context-records vectors whose seq is its registration_seq is the result's
// commit byte for byte and decodes to native's value, one whose seq is another is refused, since
// no registration answers so, and the result's decoder itself refuses each commit answer those
// vectors refuse, a row's splice put in place of its text's at as raw bytes that are not UTF-8.
// The TypeScript twin is "a bare registration result carries the native commit answer's own
// bytes" in src/envoy-catchup.test.ts.
func TestABareRegistrationResultCarriesTheNativeCommitAnswersBytes(t *testing.T) {
	t.Parallel()
	type row struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Splice *struct {
			At    string `json:"at"`
			Bytes []int  `json:"bytes"`
		} `json:"splice"`
	}
	var records struct {
		CommitAnswers       []row `json:"commit_answers"`
		CommitAnswerRefused []row `json:"commit_answer_refused"`
	}
	readNativeCatchupVectors(t, "context-records", &records)
	if len(records.CommitAnswers) == 0 || len(records.CommitAnswerRefused) == 0 {
		t.Fatal("UNKNOWN: the native commit answer vectors are missing")
	}
	result := func(commit []byte) []byte {
		return slices.Concat([]byte(`{"commit":`), commit, []byte(`,"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","accounted_seq":0}`))
	}
	codec := codecOf[listenerwire.CatchupRegisterResult]()
	anotherSeq := 0
	for _, r := range records.CommitAnswers {
		answer, err := native.DecodeContextCommitAnswer([]byte(r.Value))
		if err != nil {
			t.Fatalf("%s: native refuses its own vector: %v", r.Name, err)
		}
		text := result([]byte(r.Value))
		if answer.Seq != answer.RegistrationSeq {
			anotherSeq++
			if err := codec.decode(text); err == nil {
				t.Errorf("%s: a result whose commit answer's seq is not its registration_seq decodes", r.Name)
			}
			continue
		}
		if encoded, err := codec.roundTrip(text); err != nil || !bytes.Equal(encoded, text) {
			t.Errorf("%s: %s round-trips to %s (%v)", r.Name, text, encoded, err)
		}
		if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](text); err != nil || !reflect.DeepEqual(decoded.Commit, answer) {
			t.Errorf("%s: the result's commit decodes to %+v (%v), want native's %+v", r.Name, decoded.Commit, err, answer)
		}
	}
	if anotherSeq == 0 {
		t.Error("UNKNOWN: no commit answer vector names a seq other than its registration_seq")
	}
	for _, r := range records.CommitAnswerRefused {
		body := result([]byte(r.Value))
		if r.Splice != nil {
			body = spliced(t, body, r.Splice.At, r.Splice.Bytes)
		}
		if err := codec.decode(body); err == nil {
			t.Errorf("%s: the result's decoder takes the refused commit answer", r.Name)
		}
	}
}

// Spec v51 states the sender budget's sizes: an entry encodes in at most CatchupBudgetEntryMaxBytes
// and a separating comma, and the record's own fields in at most CatchupBudgetRecordFieldsMaxBytes,
// so the largest record, CatchupBudgetEntriesMax entries at the largest burst of 2,000 and the
// rate's largest of 60,000 a minute, in CatchupBudgetRecordMaxBytes, 966,050 bytes. The largest
// entry, open, open and marked reused, and charged, encodes within its size, since the mark leaves
// the entry's largest encoding unchanged. The largest legal record, its balance the largest burst,
// every time the largest number, the burst's entries open, each marked reused with its made time
// kept, and the rest charged, encodes within those sizes and is read back; one entry more is
// refused by the encoder, and an encoding one byte past CatchupBudgetRecordMaxBytes by the
// decoder, while one of exactly that many bytes decodes.
func TestTheLargestBudgetRecordEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	if stated := listenerwire.CatchupBudgetEntriesMax*(listenerwire.CatchupBudgetEntryMaxBytes+1) + listenerwire.CatchupBudgetRecordFieldsMaxBytes; listenerwire.CatchupBudgetRecordMaxBytes != stated {
		t.Errorf("CatchupBudgetRecordMaxBytes is %d, but %d entries of %d bytes and a comma with %d bytes of fields are %d",
			listenerwire.CatchupBudgetRecordMaxBytes, listenerwire.CatchupBudgetEntriesMax, listenerwire.CatchupBudgetEntryMaxBytes, listenerwire.CatchupBudgetRecordFieldsMaxBytes, stated)
	}
	if listenerwire.CatchupBudgetRecordMaxBytes != 966050 {
		t.Errorf("CatchupBudgetRecordMaxBytes is %d, want v51's 966,050", listenerwire.CatchupBudgetRecordMaxBytes)
	}
	entry := func(i int) listenerwire.CatchupBudgetEntry {
		e := listenerwire.CatchupBudgetEntry{KeyDigest: fmt.Sprintf("%064x", i), Instance: strings.Repeat("f", 32)}
		if i < listenerwire.CatchupSenderBurstMax {
			e.ReusedMadeMicros = &maximalSeq
		} else {
			e.ChargedMadeMicros = &maximalSeq
		}
		return e
	}
	record := listenerwire.CatchupBudgetRecord{Balance: listenerwire.CatchupSenderBurstMax, RefilledMicros: maximalSeq}
	fields := encodedSize(t, record)
	if fields > listenerwire.CatchupBudgetRecordFieldsMaxBytes {
		t.Errorf("the largest budget record's own fields encode to %d bytes, past %d", fields, listenerwire.CatchupBudgetRecordFieldsMaxBytes)
	}
	open := entry(0)
	open.OpenMadeMicros, open.ReusedMadeMicros = open.ReusedMadeMicros, nil
	for _, e := range []listenerwire.CatchupBudgetEntry{open, entry(0), entry(listenerwire.CatchupSenderBurstMax)} {
		one := record
		one.Entries = []listenerwire.CatchupBudgetEntry{e}
		if size := encodedSize(t, one) - fields; size > listenerwire.CatchupBudgetEntryMaxBytes {
			t.Errorf("the largest entry %+v encodes to %d bytes, past %d", e, size, listenerwire.CatchupBudgetEntryMaxBytes)
		}
	}
	record.Entries = make([]listenerwire.CatchupBudgetEntry, listenerwire.CatchupBudgetEntriesMax)
	for i := range record.Entries {
		record.Entries[i] = entry(i)
	}
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest budget record): %v", err)
	}
	t.Logf("the largest budget record holds %d entries and encodes to %d bytes, its own fields to %d", len(record.Entries), len(raw), fields)
	if len(raw) > listenerwire.CatchupBudgetRecordMaxBytes {
		t.Fatalf("the largest budget record encodes to %d bytes, past CatchupBudgetRecordMaxBytes = %d", len(raw), listenerwire.CatchupBudgetRecordMaxBytes)
	}
	decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](raw)
	if err != nil {
		t.Errorf("DecodeCatchup(the largest budget record): %v", err)
	}
	over := record
	over.Entries = append(slices.Clone(record.Entries), entry(listenerwire.CatchupBudgetEntriesMax))
	if raw, err := listenerwire.EncodeCatchup(over); err == nil {
		t.Errorf("a budget record of %d entries encodes to %d bytes, want a refusal", len(over.Entries), len(raw))
	}
	padded := func(spaces int) []byte {
		return []byte(strings.Replace(string(raw), `,"e"`, ","+strings.Repeat(" ", spaces)+`"e"`, 1))
	}
	room := listenerwire.CatchupBudgetRecordMaxBytes - len(raw)
	if got, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](padded(room)); err != nil || !reflect.DeepEqual(got, decoded) {
		t.Errorf("the largest budget record padded to CatchupBudgetRecordMaxBytes decodes to a record equal to its own %t (%v), want it read back", reflect.DeepEqual(got, decoded), err)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](padded(room + 1)); err == nil {
		t.Errorf("a budget record one byte past CatchupBudgetRecordMaxBytes decodes")
	}
}

// R2 states the slot record's largest legal case at a context cap of 64: 64 entries of at most 160
// bytes each with the 63 commas between them and a latch of at most 96 bytes, 16 + 64 × 160 + 63 +
// 1 + 9 + 96 + 1 = 10,426 bytes. With the real encoder the longest entry and the longest latch stay
// within their bounds, 64 longest entries with the longest latch encode in at most 10,426 bytes,
// and a record of 65 entries is refused by the encoder and, written out, by the decoder.
func TestTheSlotRecordsLargestCaseIsAtMost10426Bytes(t *testing.T) {
	t.Parallel()
	const slots, stated = 64, 10426
	if listenerwire.CatchupSlotsMax != slots || listenerwire.CatchupSlotRecordMaxBytes != stated {
		t.Errorf("CatchupSlotsMax, CatchupSlotRecordMaxBytes = %d, %d; want R2's %d, %d", listenerwire.CatchupSlotsMax, listenerwire.CatchupSlotRecordMaxBytes, slots, stated)
	}
	if sum := len(`{"v":1,"slots":[`) + slots*listenerwire.CatchupSlotEntryMaxBytes + slots - 1 + len(`]`) + len(`,"latch":`) + listenerwire.CatchupSlotLatchMaxBytes + len(`}`); sum != stated {
		t.Errorf("%d entries of %d bytes and a latch of %d sum to %d bytes, want %d", slots, listenerwire.CatchupSlotEntryMaxBytes, listenerwire.CatchupSlotLatchMaxBytes, sum, stated)
	}
	entry := func(i int) listenerwire.CatchupSlot {
		return listenerwire.CatchupSlot{Context: fmt.Sprintf("%064x", i), Change: strings.Repeat("f", 32)}
	}
	latch := &listenerwire.CatchupSlotLatch{Transfer: strings.Repeat("f", 32), Place: maximalSeq}
	empty := encodedSize(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}})
	if size := encodedSize(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{entry(0)}}) - empty; size > listenerwire.CatchupSlotEntryMaxBytes {
		t.Errorf("the longest entry encodes to %d bytes, past CatchupSlotEntryMaxBytes = %d", size, listenerwire.CatchupSlotEntryMaxBytes)
	}
	if size := encodedSize(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}, Latch: latch}) - empty - len(`,"latch":`); size > listenerwire.CatchupSlotLatchMaxBytes {
		t.Errorf("the longest latch encodes to %d bytes, past CatchupSlotLatchMaxBytes = %d", size, listenerwire.CatchupSlotLatchMaxBytes)
	}
	record := listenerwire.CatchupSlotRecord{Slots: make([]listenerwire.CatchupSlot, slots), Latch: latch}
	for i := range record.Slots {
		record.Slots[i] = entry(i)
	}
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest slot record): %v", err)
	}
	t.Logf("the largest slot record holds %d entries and encodes to %d bytes", len(record.Slots), len(raw))
	if len(raw) > stated {
		t.Errorf("the largest slot record encodes to %d bytes, past %d", len(raw), stated)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](raw); err != nil {
		t.Errorf("DecodeCatchup(the largest slot record): %v", err)
	}
	padded := func(spaces int) []byte {
		return []byte(strings.Replace(string(raw), `,"slots"`, ","+strings.Repeat(" ", spaces)+`"slots"`, 1))
	}
	room := stated - len(raw)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](padded(room)); err != nil {
		t.Errorf("the largest slot record padded to %d bytes is refused: %v", stated, err)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](padded(room + 1)); err == nil {
		t.Errorf("a slot record one byte past %d decodes", stated)
	}
	over := record
	over.Slots = append(slices.Clone(record.Slots), entry(slots))
	if raw, err := listenerwire.EncodeCatchup(over); err == nil {
		t.Errorf("a slot record of %d entries encodes to %d bytes, want a refusal", len(over.Slots), len(raw))
	}
	extra := fmt.Sprintf(`,{"ctx":%q,"change":%q}`, entry(slots).Context, entry(slots).Change)
	written := strings.Replace(string(raw), `],"latch"`, extra+`],"latch"`, 1)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord]([]byte(written)); !errors.Is(err, listenerwire.ErrCatchupListPastBound) {
		t.Errorf("a slot record of %d entries in %d bytes decodes with %v, want a refusal of its list past its bound", slots+1, len(written), err)
	}
}

// longestProjects is n project keys of catchupProjectKeyPattern's longest form, ten characters, in
// ascending order.
func longestProjects(n int) []string {
	projects := make([]string, n)
	for i := range projects {
		projects[i] = "P" + fmt.Sprintf("%09s", strings.ToUpper(strconv.FormatInt(int64(i), 36)))
	}
	return projects
}

// sharedKeyNames is n repository names of 100 characters, in ascending order, that a subject
// writes alike: the bits of each one's index choose '.' or '_' at its odd positions.
func sharedKeyNames(n int) []string {
	bits := 0
	for 1<<bits < n {
		bits++
	}
	names := make([]string, n)
	for i := range names {
		name := []byte(strings.Repeat("n", 100))
		for b := range bits {
			name[1+2*b] = ".\x5f"[(i>>(bits-1-b))&1]
		}
		names[i] = string(name)
	}
	slices.Sort(names)
	return names
}

// A dead letter's record, its notice's payload and the notice's envelope with every field at its
// bound encode at their stated maxima, each below ENVOY_NOTIFICATIONS' source limit floor, and a
// record or a payload one byte past its maximum is refused. The mailbox subject is the longest
// session mailbox. The record and the payload are largest with a quote at each byte of every other
// subject and of the detail, which the catch-up codec writes as two bytes; the envelope, which
// json.Marshal writes, with a `<` there and a control character at each of the 256 bytes of
// source_event_id, each of which it writes as six.
// packages/contracts' src/envoy-catchup.test.ts builds the same three.
func TestTheLargestDeadLetterRecordAndNoticeEncodeAtTheirStatedBytes(t *testing.T) {
	t.Parallel()
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	ctx := strings.Repeat("c", 64)
	digest := strings.Repeat("d", 64)
	reason := strings.Repeat("r", listenerwire.CatchupReasonMaxBytes)
	quotes := strings.Repeat(`"`, native.SubjectMaxBytes)
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	payload := listenerwire.CatchupDeadLetterNotice{
		RecipientSessionID: sid,
		RecipientContextID: ctx,
		MailboxSubject:     mailbox,
		MailboxSeq:         native.JSONSequenceMax,
		PublicationDigest:  digest,
		OriginSubject:      quotes,
		Reason:             reason,
		Detail:             strings.Repeat(`"`, listenerwire.CatchupDetailMaxBytes),
	}
	record := listenerwire.CatchupDeadLetterRecord{
		RecipientSessionID: sid,
		RecipientContextID: ctx,
		MailboxStreamID:    strings.Repeat("m", native.StreamIDMaxBytes),
		MailboxSubject:     mailbox,
		MailboxSeq:         native.JSONSequenceMax,
		PublicationDigest:  digest,
		OriginSubject:      quotes,
		OriginProject:      "PROJECTKEY",
		Reason:             reason,
		Detail:             payload.Detail,
		NoticeSubject:      quotes,
		NoticeNonce:        strings.Repeat("f", 32),
	}
	largestRecord, err := listenerwire.EncodeCatchup(record)
	if err != nil || len(largestRecord) != listenerwire.CatchupDeadLetterRecordMaxBytes {
		t.Fatalf("the largest dead-letter record encodes to %d bytes, %v; want CatchupDeadLetterRecordMaxBytes, %d", len(largestRecord), err, listenerwire.CatchupDeadLetterRecordMaxBytes)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](bytes.Replace(largestRecord, []byte(`,"mailbox_seq"`), []byte(`, "mailbox_seq"`), 1)); err == nil {
		t.Errorf("a dead-letter record one byte past CatchupDeadLetterRecordMaxBytes decodes")
	}
	largestPayload, err := listenerwire.EncodeCatchup(payload)
	if err != nil || len(largestPayload) != listenerwire.CatchupDeadLetterNoticeMaxBytes {
		t.Fatalf("the largest notice payload encodes to %d bytes, %v; want CatchupDeadLetterNoticeMaxBytes, %d", len(largestPayload), err, listenerwire.CatchupDeadLetterNoticeMaxBytes)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterNotice](bytes.Replace(largestPayload, []byte(`,"mailbox_seq"`), []byte(`, "mailbox_seq"`), 1)); err == nil {
		t.Errorf("a notice payload one byte past CatchupDeadLetterNoticeMaxBytes decodes")
	}

	angles := strings.Repeat("<", native.SubjectMaxBytes)
	angled := payload
	angled.OriginSubject = angles
	angled.Detail = strings.Repeat("<", listenerwire.CatchupDetailMaxBytes)
	angledPayload, err := listenerwire.EncodeCatchup(angled)
	if err != nil {
		t.Fatal(err)
	}
	key, err := listenerwire.CatchupDeadLetterDedupeKey(sid, ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	largestEnvelope, err := json.Marshal(listenerwire.Envelope{
		EventID:        strings.Repeat("e", 32),
		Source:         listenerwire.CatchupDeadLetterNoticeSource,
		SourceEventID:  strings.Repeat("\x01", listenerwire.CatchupDeadLetterSourceEventIDMaxBytes),
		Topic:          angles,
		DedupeKey:      key,
		IssuedAt:       native.JSONSequenceMax,
		PayloadSummary: "Session " + sid + " refused your message for good: " + reason + ".",
		Payload:        string(angledPayload),
		TraceID:        strings.Repeat("f", 32),
	})
	if err != nil || len(largestEnvelope) != listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes {
		t.Fatalf("the largest notice envelope encodes to %d bytes, %v; want CatchupDeadLetterNoticeEnvelopeMaxBytes, %d", len(largestEnvelope), err, listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes)
	}
	for name, size := range map[string]int{"record": len(largestRecord), "notice payload": len(largestPayload), "notice envelope": len(largestEnvelope)} {
		if size >= native.NotificationsSourceLimitMinBytes {
			t.Errorf("the largest dead-letter %s encodes to %d bytes, not below NotificationsSourceLimitMinBytes = %d", name, size, native.NotificationsSourceLimitMinBytes)
		}
	}
}

// The repositories of one authority record share one key, so ENVOY_NOTIFICATIONS' floor of
// 87,791 bytes bounds the record and the index only through the counts the decoders refuse past.
// The largest legal record, a predecessor at native.JSONSequenceMax and
// CatchupAuthorityRepositoriesMax repositories of one key with owner and name at their longest,
// CatchupAuthorityProjectsMax projects of ten characters among them, encodes in 6,194 bytes, and
// the largest legal index, CatchupAuthorityIndexKeysMax keys of 140 bytes with sequences at
// native.JSONSequenceMax, in 69,623, each below that floor, and each is read back; one repository,
// project or key more is refused, and so are repositories of two keys. A pass record with both
// sequences and its covered sequence at native.JSONSequenceMax, both identities at
// native.StreamIDMaxBytes and a covered time with nine fraction digits encodes in 359 bytes with
// no project, and each longest project line, both revisions at native.JSONSequenceMax and
// refused_added at CatchupAuthorityIndexKeysMax, adds 206 bytes and a comma between lines, so the
// largest legal pass encodes in 53,350 bytes. A validation record's header line at the largest
// sequence it can name, one below the largest sequence, is 50 bytes.
func TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor(t *testing.T) {
	t.Parallel()
	owner := strings.Repeat("o", 39)
	record := func(repositories, projects int) listenerwire.CatchupRepositoryAuthorityRecord {
		r := listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: maximalSeq, Repositories: []listenerwire.CatchupAuthorityRepository{}}
		for _, repo := range sharedKeyNames(repositories) {
			r.Repositories = append(r.Repositories, listenerwire.CatchupAuthorityRepository{Owner: owner, Repo: repo, Projects: longestProjects(projects)})
		}
		return r
	}
	perRepository := listenerwire.CatchupAuthorityProjectsMax / listenerwire.CatchupAuthorityRepositoriesMax
	largest := record(listenerwire.CatchupAuthorityRepositoriesMax, perRepository)
	split := record(2, 129)
	split.Repositories[1].Projects = longestProjects(128)
	raw, err := listenerwire.EncodeCatchup(largest)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest authority record): %v", err)
	}
	if len(raw) != 6194 {
		t.Errorf("the largest authority record encodes to %d bytes, want its measured 6,194", len(raw))
	}
	if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](raw); err != nil || !reflect.DeepEqual(decoded, largest) {
		t.Errorf("the largest authority record reads back equal to itself %t (%v), want it read back", reflect.DeepEqual(decoded, largest), err)
	}
	for name, over := range map[string]listenerwire.CatchupRepositoryAuthorityRecord{
		"one repository past the most":         record(listenerwire.CatchupAuthorityRepositoriesMax+1, 1),
		"one project past the most":            record(1, listenerwire.CatchupAuthorityProjectsMax+1),
		"257 projects across two repositories": split,
		"repositories of two keys": {Repositories: []listenerwire.CatchupAuthorityRepository{
			{Owner: "acme", Repo: "site_io", Projects: []string{"INFRA"}},
			{Owner: "acme", Repo: "web", Projects: []string{"INFRA"}},
		}},
	} {
		if raw, err := listenerwire.EncodeCatchup(over); err == nil {
			t.Errorf("an authority record of %s encodes to %d bytes, want a refusal", name, len(raw))
		}
	}

	index := func(n int) listenerwire.CatchupAuthorityIndex {
		x := listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}}
		for i := range n {
			x.Keys = append(x.Keys, listenerwire.CatchupAuthorityIndexKey{Key: owner + ".k" + fmt.Sprintf("%099s", strconv.FormatInt(int64(i), 36)), Seq: maximalSeq})
		}
		return x
	}
	largestIndex, err := listenerwire.EncodeCatchup(index(listenerwire.CatchupAuthorityIndexKeysMax))
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest authority index): %v", err)
	}
	if raw, err := listenerwire.EncodeCatchup(index(listenerwire.CatchupAuthorityIndexKeysMax + 1)); err == nil {
		t.Errorf("an authority index of %d keys encodes to %d bytes, want a refusal", listenerwire.CatchupAuthorityIndexKeysMax+1, len(raw))
	}
	t.Logf("the largest authority record encodes to %d bytes and the largest authority index, %d keys of %d bytes, to %d", len(raw), listenerwire.CatchupAuthorityIndexKeysMax, len(index(1).Keys[0].Key), len(largestIndex))
	for name, size := range map[string]int{"authority record": len(raw), "authority index": len(largestIndex)} {
		if size >= native.NotificationsSourceLimitMinBytes {
			t.Errorf("the largest %s encodes to %d bytes, not below NotificationsSourceLimitMinBytes = %d", name, size, native.NotificationsSourceLimitMinBytes)
		}
	}
	if len(index(1).Keys[0].Key) != 140 || len(largestIndex) != 69623 {
		t.Errorf("the largest authority index holds keys of %d bytes and encodes to %d bytes, want 140 and its measured 69,623", len(index(1).Keys[0].Key), len(largestIndex))
	}
	if listenerwire.CatchupAuthorityRepositoriesMax != 16 || listenerwire.CatchupAuthorityProjectsMax != 256 || listenerwire.CatchupAuthorityIndexKeysMax != 400 || native.NotificationsSourceLimitMinBytes != 87791 {
		t.Errorf("the bounds are %d repositories, %d projects, %d keys and a floor of %d bytes, want 16, 256, 400 and 87,791",
			listenerwire.CatchupAuthorityRepositoriesMax, listenerwire.CatchupAuthorityProjectsMax, listenerwire.CatchupAuthorityIndexKeysMax, native.NotificationsSourceLimitMinBytes)
	}
	refused := uint64(listenerwire.CatchupAuthorityIndexKeysMax)
	pass := func(n int) listenerwire.CatchupPassRecord {
		r := listenerwire.CatchupPassRecord{
			PredecessorSeq: maximalSeq, AuthorityIndexSeq: maximalSeq, Projects: []listenerwire.CatchupPassProject{},
			ControlStreamID: strings.Repeat("c", native.StreamIDMaxBytes), NotificationsStreamID: strings.Repeat("n", native.StreamIDMaxBytes),
			CoveredSeq: maximalSeq, CoveredAt: time.Date(2026, 12, 21, 9, 30, 0, 123456789, time.UTC),
		}
		for _, project := range longestProjects(n) {
			r.Projects = append(r.Projects, listenerwire.CatchupPassProject{
				Project: project, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &maximalSeq, Visibility: native.ProjectVisibilityPrivate,
				VisibilityRevision: &maximalSeq, FanoutAppliedRevision: &maximalSeq, RefusedAdded: &refused,
			})
		}
		return r
	}
	for _, row := range []struct{ n, bytes int }{{0, 359}, {1, 565}, {2, 772}, {listenerwire.CatchupAuthorityProjectsMax, 53350}} {
		value := pass(row.n)
		encoded, err := listenerwire.EncodeCatchup(value)
		if err != nil {
			t.Fatalf("encode the pass with %d longest project lines: %v", row.n, err)
		}
		if len(encoded) != row.bytes {
			t.Errorf("the pass with %d longest project lines encodes to %d bytes, want %d", row.n, len(encoded), row.bytes)
		}
		if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](encoded); err != nil || !reflect.DeepEqual(decoded, value) {
			t.Errorf("the pass with %d longest project lines reads back as %+v, %v; want %+v", row.n, decoded, err, value)
		}
		t.Logf("pass framing with %d longest project lines: %d bytes", row.n, len(encoded))
	}
	if raw, err := listenerwire.EncodeCatchup(pass(listenerwire.CatchupAuthorityProjectsMax + 1)); err == nil {
		t.Errorf("a pass of %d project lines encodes to %d bytes, want a refusal", listenerwire.CatchupAuthorityProjectsMax+1, len(raw))
	}
	over := pass(listenerwire.CatchupAuthorityProjectsMax + 1)
	body, err := json.Marshal(map[string]any{
		"protocol": 5, "predecessor_seq": over.PredecessorSeq, "authority_index_seq": over.AuthorityIndexSeq, "projects": over.Projects,
		"control_stream_id": over.ControlStreamID, "notifications_stream_id": over.NotificationsStreamID,
		"covered_seq": over.CoveredSeq, "covered_at": over.CoveredAt,
	})
	if err != nil {
		t.Fatalf("encode a pass of %d project lines by hand: %v", listenerwire.CatchupAuthorityProjectsMax+1, err)
	}
	if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](body); err == nil {
		t.Errorf("a pass of %d project lines decodes to %d lines, want a refusal", listenerwire.CatchupAuthorityProjectsMax+1, len(decoded.Projects))
	}
	if line := listenerwire.CatchupAuthorityValidationHeader + ": " + native.FormatSequence(math.MaxUint64-1) + "\r\n"; len(line) != 50 {
		t.Errorf("a validation record's header line %q at the largest sequence it can name is %d bytes, want 50", line, len(line))
	}
}

// decodeCatchupChainRow is what DecodeCatchupChained reads of one message of a T's subject: whether
// it is a validation record and the sequence it names. It refuses a validation record that holds a
// record, and a record other than the one DecodeCatchup reads from body.
func decodeCatchupChainRow[T listenerwire.CatchupChainedRecord](seq uint64, validation []string, body []byte) (bool, uint64, error) {
	link, err := listenerwire.DecodeCatchupChained[T](seq, validation, body)
	switch {
	case err != nil:
		return false, 0, err
	case link.Validation:
		if !reflect.ValueOf(link.Record).IsZero() {
			return false, 0, fmt.Errorf("a validation record holds the record %+v", link.Record)
		}
		return true, link.Names, nil
	}
	record, err := listenerwire.DecodeCatchup[T](body)
	if err != nil || !reflect.DeepEqual(record, link.Record) {
		return false, 0, fmt.Errorf("the record read is %+v, but DecodeCatchup reads %+v, %v", link.Record, record, err)
	}
	return false, link.Names, nil
}

// Each committed message of an authority subject or the pass subject is a validation record or a
// record as its row says and names the sequence its row gives, and each refused message is refused.
// src/envoy-catchup.test.ts runs the same file.
func TestEveryCatchupAuthorityChainVectorNamesItsRowsSequence(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", "CatchupAuthorityChain.json"))
	if err != nil {
		t.Fatalf("CatchupAuthorityChain has no committed vector: %v", err)
	}
	var file struct {
		Type string `json:"type"`
		Rows []struct {
			Name       string   `json:"name"`
			Type       string   `json:"type"`
			Seq        uint64   `json:"seq"`
			Validation []string `json:"validation"`
			Body       string   `json:"body"`
			Want       *struct {
				Validation bool   `json:"validation"`
				Names      uint64 `json:"names"`
			} `json:"want"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/CatchupAuthorityChain.json: %v", err)
	}
	decoders := map[string]func(uint64, []string, []byte) (bool, uint64, error){
		"CatchupRepositoryAuthorityRecord": decodeCatchupChainRow[listenerwire.CatchupRepositoryAuthorityRecord],
		"CatchupPassRecord":                decodeCatchupChainRow[listenerwire.CatchupPassRecord],
	}
	valid, refused := 0, 0
	for _, row := range file.Rows {
		decode, ok := decoders[row.Type]
		if !ok {
			t.Errorf("%q names the type %q, which no subject of the chain holds", row.Name, row.Type)
			continue
		}
		validation, names, err := decode(row.Seq, row.Validation, []byte(row.Body))
		switch {
		case row.Want == nil:
			refused++
			if err == nil {
				t.Errorf("refused %q decodes as a validation record %t naming %d", row.Name, validation, names)
			}
		case err != nil:
			valid++
			t.Errorf("valid %q: %v", row.Name, err)
		default:
			valid++
			if validation != row.Want.Validation || names != row.Want.Names {
				t.Errorf("valid %q decodes as a validation record %t naming %d, want %t naming %d", row.Name, validation, names, row.Want.Validation, row.Want.Names)
			}
		}
	}
	if file.Type != "CatchupAuthorityChain" || valid == 0 || refused == 0 {
		t.Errorf("testdata/catchup/CatchupAuthorityChain.json names type %q with %d valid and %d refused rows; want CatchupAuthorityChain with at least one of each", file.Type, valid, refused)
	}
}

// Fan-out stores each pass first as its leading copy on ENVOY_CONTROL's pass subject, then as the
// pass record in ENVOY_NOTIFICATIONS, and the two carry the same decided fields byte for byte and
// differ only in predecessor_seq, each naming the message before it on its own stream's pass
// subject. Each committed pair's two bodies hold the same fields with the same bytes but
// predecessor_seq, which differs, and DecodeCatchupChained reads each at its own sequence as a
// record equal to the other's but for PredecessorSeq. src/envoy-catchup.test.ts runs the same pairs.
func TestALeadingCopyAndItsPassRecordDecodeToTheSameDecidedFields(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", "CatchupAuthorityChain.json"))
	if err != nil {
		t.Fatalf("CatchupAuthorityChain has no committed vector: %v", err)
	}
	type message struct {
		Seq  uint64 `json:"seq"`
		Body string `json:"body"`
	}
	var file struct {
		Pairs []struct {
			Name string  `json:"name"`
			Copy message `json:"copy"`
			Pass message `json:"pass"`
		} `json:"pairs"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/CatchupAuthorityChain.json: %v", err)
	}
	if len(file.Pairs) == 0 {
		t.Fatal("testdata/catchup/CatchupAuthorityChain.json holds no pair of a leading copy and its pass record")
	}
	for _, pair := range file.Pairs {
		var fields [2]map[string]json.RawMessage
		var records [2]listenerwire.CatchupPassRecord
		for i, m := range []message{pair.Copy, pair.Pass} {
			if err := json.Unmarshal([]byte(m.Body), &fields[i]); err != nil {
				t.Fatalf("%q: the body at %d is no JSON object: %v", pair.Name, m.Seq, err)
			}
			link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](m.Seq, nil, []byte(m.Body))
			if err != nil || link.Validation {
				t.Fatalf("%q: the message at %d reads as a validation record %t (%v), want a record", pair.Name, m.Seq, link.Validation, err)
			}
			records[i] = link.Record
		}
		names := slices.Sorted(maps.Keys(fields[0]))
		if passNames := slices.Sorted(maps.Keys(fields[1])); !slices.Equal(names, passNames) {
			t.Errorf("%q: the copy holds the fields %q and its pass %q, want the same fields", pair.Name, names, passNames)
		}
		for _, name := range names {
			copyValue, passValue := fields[0][name], fields[1][name]
			if same := bytes.Equal(copyValue, passValue); same == (name == "predecessor_seq") {
				t.Errorf("%q: the copy's %s is %s and its pass's %s; want them to differ in predecessor_seq alone", pair.Name, name, copyValue, passValue)
			}
		}
		copyRecord, passRecord := records[0], records[1]
		if copyRecord.PredecessorSeq == passRecord.PredecessorSeq {
			t.Errorf("%q: the copy and its pass both name predecessor_seq %d, want each its own stream's", pair.Name, copyRecord.PredecessorSeq)
		}
		copyRecord.PredecessorSeq, passRecord.PredecessorSeq = 0, 0
		if !reflect.DeepEqual(copyRecord, passRecord) {
			t.Errorf("%q: the copy decodes to the decided fields %+v and its pass to %+v, want the same", pair.Name, copyRecord, passRecord)
		}
	}
}

// The chain fields hold an unsigned integer of at most 20 digits, from this test's own rows. A
// validation record's header value of 20 digits, 18446744073709551614, the largest sequence a record
// below the largest can name, decodes below its own sequence, and its header line is 50 bytes; one of
// 21 digits is refused. A body's predecessor_seq decodes at 9007199254740991, the largest sequence
// a body field holds, in an authority record and in a pass record alike, and is refused at 21 digits.
func TestTheChainFieldsRefuseAValueOf21Digits(t *testing.T) {
	t.Parallel()
	const (
		twenty     = "18446744073709551614"
		bodyBound  = uint64(9007199254740991)
		twentyOne  = "100000000000000000000"
		bodyDigits = `"predecessor_seq":9007199254740991`
	)
	if line := listenerwire.CatchupAuthorityValidationHeader + ": " + twenty + "\r\n"; len(line) != 50 {
		t.Errorf("a validation record's header line %q at 20 digits is %d bytes, want 50", line, len(line))
	}
	authority, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: bodyBound, Repositories: []listenerwire.CatchupAuthorityRepository{}})
	if err != nil {
		t.Fatalf("encode an authority record at predecessor_seq %d: %v", bodyBound, err)
	}
	pass, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
		PredecessorSeq: bodyBound, AuthorityIndexSeq: 1, Projects: []listenerwire.CatchupPassProject{},
		ControlStreamID: "control", NotificationsStreamID: "notifications", CoveredSeq: 1, CoveredAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("encode a pass record at predecessor_seq %d: %v", bodyBound, err)
	}
	for _, body := range [][]byte{authority, pass} {
		if !bytes.Contains(body, []byte(bodyDigits)) {
			t.Fatalf("the encoded record %s holds no %s", body, bodyDigits)
		}
	}
	over := func(body []byte) []byte {
		return bytes.Replace(body, []byte(bodyDigits), []byte(`"predecessor_seq":`+twentyOne), 1)
	}
	decoders := map[string]func(uint64, []string, []byte) (bool, uint64, error){
		"CatchupRepositoryAuthorityRecord": decodeCatchupChainRow[listenerwire.CatchupRepositoryAuthorityRecord],
		"CatchupPassRecord":                decodeCatchupChainRow[listenerwire.CatchupPassRecord],
	}
	for _, row := range []struct {
		name, record string
		validation   []string
		body         []byte
		valid        bool
		names        uint64
	}{
		{"an authority validation record naming 20 digits", "CatchupRepositoryAuthorityRecord", []string{twenty}, nil, true, math.MaxUint64 - 1},
		{"a pass validation record naming 20 digits", "CatchupPassRecord", []string{twenty}, nil, true, math.MaxUint64 - 1},
		{"an authority validation record naming 21 digits", "CatchupRepositoryAuthorityRecord", []string{twentyOne}, nil, false, 0},
		{"a pass validation record naming 21 digits", "CatchupPassRecord", []string{twentyOne}, nil, false, 0},
		{"an authority record whose predecessor_seq is the body's bound", "CatchupRepositoryAuthorityRecord", nil, authority, true, bodyBound},
		{"a pass record whose predecessor_seq is the body's bound", "CatchupPassRecord", nil, pass, true, bodyBound},
		{"an authority record whose predecessor_seq has 21 digits", "CatchupRepositoryAuthorityRecord", nil, over(authority), false, 0},
		{"a pass record whose predecessor_seq has 21 digits", "CatchupPassRecord", nil, over(pass), false, 0},
	} {
		validation, names, err := decoders[row.record](math.MaxUint64, row.validation, row.body)
		switch {
		case !row.valid && err == nil:
			t.Errorf("%s decodes as a validation record %t naming %d, want a refusal", row.name, validation, names)
		case row.valid && err != nil:
			t.Errorf("%s: %v", row.name, err)
		case row.valid && (validation != (row.body == nil) || names != row.names):
			t.Errorf("%s decodes as a validation record %t naming %d, want %t naming %d", row.name, validation, names, row.body == nil, row.names)
		}
	}
}

// readCatchupRows reads the committed vector file of a context value that is bytes rather than
// JSON, a topic text or the authority parts, whose rows name each value in standard base64, which
// encoding/json reads into a []byte.
func readCatchupRows[Row any](t *testing.T, name string) (valid, refused []Row) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", name+".json"))
	if err != nil {
		t.Fatalf("%s has no committed vector: %v", name, err)
	}
	var file struct {
		Type    string `json:"type"`
		Valid   []Row  `json:"valid"`
		Refused []Row  `json:"refused"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/%s.json: %v", name, err)
	}
	if file.Type != name || len(file.Valid) == 0 || len(file.Refused) == 0 {
		t.Fatalf("testdata/catchup/%s.json names type %q with %d valid and %d refused values; want %s with at least one of each",
			name, file.Type, len(file.Valid), len(file.Refused), name)
	}
	return file.Valid, file.Refused
}

// Each committed topic text decodes to its topic and its topic encodes to it, and each refused
// value is refused. src/envoy-catchup.test.ts runs the same file.
func TestEveryCatchupTopicTextVectorDecodesAndEncodes(t *testing.T) {
	t.Parallel()
	type row struct {
		Name  string `json:"name"`
		Bytes []byte `json:"bytes"`
		Topic string `json:"topic"`
	}
	valid, refused := readCatchupRows[row](t, "CatchupTopicText")
	for _, r := range valid {
		if topic, err := listenerwire.DecodeCatchupTopicText(r.Bytes); err != nil || topic != r.Topic {
			t.Errorf("valid %q decodes to %.40q, %v; want %.40q", r.Name, topic, err, r.Topic)
		}
		if encoded, err := listenerwire.EncodeCatchupTopicText(r.Topic); err != nil || !bytes.Equal(encoded, r.Bytes) {
			t.Errorf("valid %q encodes to %.40q, %v; want %.40q", r.Name, encoded, err, r.Bytes)
		}
	}
	for _, r := range refused {
		if topic, err := listenerwire.DecodeCatchupTopicText(r.Bytes); err == nil {
			t.Errorf("refused %q decodes to %.40q", r.Name, topic)
		}
	}
}

// The follower and pattern index keys and values of a topic text round-trip their committed vectors,
// which src/envoy-catchup.test.ts runs too: each valid value decodes under its key to its sid, ctx
// and, for a pattern value, topic, those fields encode to it, and its key is the one the key
// builders give from the topic's digest and the context's ckey; each refused value is refused under
// its key, one row for each rule of the decoders; and each builder row answers as it says.
func TestTheIndexKeysAndValuesRoundTripTheirCommittedVectors(t *testing.T) {
	t.Parallel()
	type row struct {
		Name  string `json:"name"`
		Key   string `json:"key"`
		Bytes []byte `json:"bytes"`
		SID   string `json:"sid"`
		Ctx   string `json:"ctx"`
		Topic string `json:"topic"`
	}
	for _, kind := range []struct {
		name    string
		pattern bool
		decode  func(key string, value []byte) (sid, ctx, topic string, err error)
		encode  func(r row) ([]byte, error)
	}{
		{"CatchupFollowerIndex", false,
			func(key string, value []byte) (string, string, string, error) {
				sid, ctx, err := listenerwire.DecodeCatchupFollowerIndex(key, value)
				return sid, ctx, "", err
			},
			func(r row) ([]byte, error) { return listenerwire.EncodeCatchupFollowerIndex(r.SID, r.Ctx) }},
		{"CatchupPatternIndex", true,
			func(key string, value []byte) (string, string, string, error) {
				return listenerwire.DecodeCatchupPatternIndex(key, value)
			},
			func(r row) ([]byte, error) { return listenerwire.EncodeCatchupPatternIndex(r.SID, r.Ctx, r.Topic) }},
	} {
		t.Run(kind.name, func(t *testing.T) {
			valid, refused := readCatchupRows[row](t, kind.name)
			for _, r := range valid {
				sid, ctx, topic, err := kind.decode(r.Key, r.Bytes)
				want := r.Topic
				if !kind.pattern {
					want = ""
				}
				if err != nil || sid != r.SID || ctx != r.Ctx || topic != want {
					t.Errorf("valid %q decodes to %q, %q, %.40q, %v; want %q, %q, %.40q", r.Name, sid, ctx, topic, err, r.SID, r.Ctx, want)
				}
				if encoded, err := kind.encode(r); err != nil || !bytes.Equal(encoded, r.Bytes) {
					t.Errorf("valid %q encodes to %q, %v; want %q", r.Name, encoded, err, r.Bytes)
				}
				ckey, err := native.ContextCkey(r.SID, r.Ctx)
				if err != nil {
					t.Fatalf("valid %q: the ckey of its context: %v", r.Name, err)
				}
				digest, err := native.TopicDigest(r.Topic)
				if err != nil {
					t.Fatalf("valid %q: the digest of its topic: %v", r.Name, err)
				}
				key, err := listenerwire.CatchupFollowerIndexKey(digest, ckey)
				if kind.pattern {
					key, err = listenerwire.CatchupPatternIndexKey(ckey, digest)
				}
				if err != nil || key != r.Key {
					t.Errorf("valid %q names the key %s, but its context and topic give %s, %v", r.Name, r.Key, key, err)
				}
			}
			for _, r := range refused {
				if sid, ctx, topic, err := kind.decode(r.Key, r.Bytes); err == nil {
					t.Errorf("refused %q decodes to %q, %q, %.40q", r.Name, sid, ctx, topic)
				}
			}
			vectors, err := readCatchupVectors(t, kind.name)
			if err != nil || len(vectors.Builders) == 0 {
				t.Fatalf("UNKNOWN: testdata/catchup/%s.json holds no builder row: %v", kind.name, err)
			}
			for _, b := range vectors.Builders {
				got, err := catchupBuilders[b.Fn](b.Args)
				switch {
				case b.Want == nil && err == nil:
					t.Errorf("%s(%.40q) = %q, want a refusal", b.Fn, b.Args, got)
				case b.Want != nil && (err != nil || got != *b.Want):
					t.Errorf("%s(%.40q) = %q, %v; want %q", b.Fn, b.Args, got, err, *b.Want)
				}
			}
		})
	}
}

// Each index key of a topic text is 131 bytes, and 157 as a subject of envoy_context_records,
// whatever the session id's length, and the largest index values encode at exactly their stated
// maxima: a follower value of a sid of native.NativeSessionIDMaxBytes and a context id, at
// CatchupFollowerIndexMaxBytes, 1,970 bytes, and a pattern value of those and a topic of
// CatchupTopicMaxBytes, at CatchupPatternIndexMaxBytes, 6,003. Each decodes under its key, and a
// sid or a topic one byte longer is refused.
func TestTheLargestIndexValuesEncodeAtTheirStatedBytes(t *testing.T) {
	t.Parallel()
	if got := []int{listenerwire.CatchupFollowerIndexMaxBytes, listenerwire.CatchupPatternIndexMaxBytes}; !slices.Equal(got, []int{1970, 6003}) {
		t.Errorf("the stated maxima are %v, want R7's 1,970 and 6,003", got)
	}
	longest := "notifications." + strings.Repeat("t", listenerwire.CatchupTopicMaxBytes-len("notifications."))
	ckey, err := native.ContextCkey(maximalSessionID, maximalContextID)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := native.TopicDigest(longest)
	if err != nil {
		t.Fatal(err)
	}
	follower, err := listenerwire.CatchupFollowerIndexKey(digest, ckey)
	if err != nil {
		t.Fatal(err)
	}
	pattern, err := listenerwire.CatchupPatternIndexKey(ckey, digest)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{follower, pattern} {
		if subject := "$KV." + native.ContextRecordsBucket + "." + key; len(key) != 131 || len(subject) != 157 {
			t.Errorf("the index key %s is %d bytes and its subject %d, want 131 and 157", key, len(key), len(subject))
		}
	}
	value, err := listenerwire.EncodeCatchupFollowerIndex(maximalSessionID, maximalContextID)
	if err != nil || len(value) != listenerwire.CatchupFollowerIndexMaxBytes {
		t.Errorf("the largest follower value encodes to %d bytes, %v; want CatchupFollowerIndexMaxBytes = %d", len(value), err, listenerwire.CatchupFollowerIndexMaxBytes)
	}
	if _, _, err := listenerwire.DecodeCatchupFollowerIndex(follower, value); err != nil {
		t.Errorf("the largest follower value is refused under its key: %v", err)
	}
	value, err = listenerwire.EncodeCatchupPatternIndex(maximalSessionID, maximalContextID, longest)
	if err != nil || len(value) != listenerwire.CatchupPatternIndexMaxBytes {
		t.Errorf("the largest pattern value encodes to %d bytes, %v; want CatchupPatternIndexMaxBytes = %d", len(value), err, listenerwire.CatchupPatternIndexMaxBytes)
	}
	if _, _, _, err := listenerwire.DecodeCatchupPatternIndex(pattern, value); err != nil {
		t.Errorf("the largest pattern value is refused under its key: %v", err)
	}
	if value, err := listenerwire.EncodeCatchupFollowerIndex(maximalSessionID+"s", maximalContextID); err == nil {
		t.Errorf("a follower value of a sid one byte past the bound encodes to %d bytes", len(value))
	}
	if value, err := listenerwire.EncodeCatchupPatternIndex(maximalSessionID, maximalContextID, longest+"t"); err == nil {
		t.Errorf("a pattern value of a topic one byte past the bound encodes to %d bytes", len(value))
	}
}

// Each committed authority's parts decode to it, it encodes to them and its context id is the
// one native.ContextID gives, and each refused set of parts is refused. src/envoy-catchup.test.ts
// runs the same file.
func TestEveryCatchupAuthorityPartsVectorDecodesAndEncodes(t *testing.T) {
	t.Parallel()
	type row struct {
		Name     string   `json:"name"`
		SID      string   `json:"sid"`
		Ctx      string   `json:"ctx"`
		Parts    [][]byte `json:"parts"`
		Scope    string   `json:"scope"`
		ReadOnly bool     `json:"read_only"`
		Projects []string `json:"projects"`
	}
	valid, refused := readCatchupRows[row](t, "CatchupAuthorityParts")
	for _, r := range valid {
		if ctx, err := native.ContextID(r.SID, r.Scope, r.ReadOnly, r.Projects); err != nil || ctx != r.Ctx {
			t.Errorf("valid %q names context %s, but its authority's id is %s, %v", r.Name, r.Ctx, ctx, err)
		}
		scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(r.SID, r.Ctx, r.Parts)
		if err != nil || scope != r.Scope || readOnly != r.ReadOnly || !slices.Equal(projects, r.Projects) {
			t.Errorf("valid %q decodes to %q, %t, %q, %v; want %q, %t, %q", r.Name, scope, readOnly, projects, err, r.Scope, r.ReadOnly, r.Projects)
		}
		parts, err := listenerwire.EncodeCatchupAuthorityParts(r.SID, r.Scope, r.ReadOnly, r.Projects)
		if err != nil || !reflect.DeepEqual(parts, r.Parts) {
			t.Errorf("valid %q encodes to %q, %v; want %q", r.Name, parts, err, r.Parts)
		}
	}
	for _, r := range refused {
		func() {
			// A decoder that panics on a refused value refuses nothing: the panic would end the
			// binary rather than fail this row.
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("refused %q panics the decoder: %v", r.Name, p)
				}
			}()
			if scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(r.SID, r.Ctx, r.Parts); err == nil {
				t.Errorf("refused %q decodes to %.40q, %t, %q", r.Name, scope, readOnly, projects)
			}
		}()
	}
}

// storedHeaderMaxBytes is the most bytes the spec lets a stored value's header block take, every
// value's but a sourced head's.
const storedHeaderMaxBytes = 256

// Each context record's largest legal value encodes within its stated maximum, the maxima the
// spec states: a topic text of 4,032 bytes, an f index value of 1,970 and a w index value of 6,003
// with the sid at 1,905 bytes, an authority part of 262,144, a head of 83,183, a creation record of
// 21 and of 61 with collect, a sync record of 50 and an owner's retirement request of 23,735 bytes,
// under a header block of at most 256 bytes at the owner's copy fence.
// The largest legal head, with its transfer's Place and ExpectedRevision, encodes to 83,170 bytes
// (13 below CatchupContextHeadMaxBytes because its 13 numeric fields cap at 16-digit
// native.JSONSequenceMax and retirement requires change.kind "retirement"). The tail result's
// largest registration adds at most CatchupTailRegistrationMaxBytes with its member key, and with
// the requested set at most CatchupTailRegistrationSetMaxBytes, below 64 KiB. The native encoders'
// largest binding and challenge answer, the pieces a registration and a tail answer carry, fit
// native.ContextBindingMaxBytes and native.ContextChallengeMaxBytes. Each form of a flagged
// challenge, the restored answer over an activating retired head and the restored answer with the
// latched transfer's topics, encodes at its largest to the native challenge and the sum of its own
// fields, and the larger is within CatchupTailChallengeMaxBytes, below 64 KiB.
func TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes(t *testing.T) {
	t.Parallel()
	if got, want := []int{
		listenerwire.CatchupTopicMaxBytes, listenerwire.CatchupFollowerIndexMaxBytes, listenerwire.CatchupPatternIndexMaxBytes,
		listenerwire.CatchupAuthorityPartMaxBytes, listenerwire.CatchupContextHeadMaxBytes, listenerwire.CatchupContextCreationMaxBytes,
		listenerwire.CatchupContextSyncMaxBytes, listenerwire.CatchupOwnerRetirementRequestMaxBytes,
	}, []int{4032, 1970, 6003, 262144, 83183, 61, 50, 23735}; !slices.Equal(got, want) {
		t.Errorf("the stated maxima are %v, want the spec's %v", got, want)
	}
	digests := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%064x", i)
		}
		return out
	}
	// Each touched topic follows false and followed false, the longer word of a JSON boolean.
	touched := make([]listenerwire.CatchupHeadTouch, 2*listenerwire.CatchupTopicsMax)
	for i, digest := range digests(len(touched)) {
		touched[i] = listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest}}
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: maximalStreamID, Revision: &maximalSeq}
	head := listenerwire.CatchupContextHead{
		Status:       listenerwire.CatchupStatusRegistered,
		StatusBefore: listenerwire.CatchupStatusRegistered,
		Registration: listenerwire.CatchupHeadRegistration{
			ContextRetirementPair: &native.ContextRetirementPair{Seq: maximalSeq, Stream: strings.Repeat("f", 64)},
			ID:                    maximalRequestID,
			Identity:              identity,
			Witness:               &listenerwire.CatchupHeadWitness{Identity: identity, ContextRetirementPair: native.ContextRetirementPair{Seq: maximalSeq, Stream: strings.Repeat("f", 64)}},
			Accepted:              digests(listenerwire.CatchupTopicsMax),
			Watermark:             listenerwire.CatchupHeadWatermark{MailboxStreamID: maximalStreamID, ContextWatermark: native.ContextWatermark{Seq: maximalSeq, At: maximalTime}},
			Transfer:              &listenerwire.CatchupHeadTransfer{ID: maximalRequestID, Start: maximalSeq},
			Place:                 &maximalSeq,
		},
		Follows: digests(listenerwire.CatchupTopicsMax),
		// An owner's retirement member comes only with a retirement change.
		Change:           listenerwire.CatchupHeadChange{ID: maximalRequestID, Identity: identity, Kind: listenerwire.CatchupChangeRetirement, Topics: touched},
		Parts:            maximalSeq,
		Retirement:       &listenerwire.CatchupHeadRetirement{Term: maximalSeq, Revision: maximalSeq},
		Collect:          &listenerwire.CatchupHeadCollect{Keys: maximalSeq},
		Lost:             listenerwire.CatchupLostStale,
		ExpectedRevision: maximalSeq,
	}
	raw, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest head): %v", err)
	}
	t.Logf("the largest head encodes to %d bytes", len(raw))
	if len(raw) != 83170 {
		t.Errorf("the largest legal head encodes to %d bytes, want 83170", len(raw))
	}
	padded := func(spaces int) []byte {
		return []byte(strings.Replace(string(raw), `,"follows"`, ","+strings.Repeat(" ", spaces)+`"follows"`, 1))
	}
	if room := listenerwire.CatchupContextHeadMaxBytes - len(raw); room < 0 {
		t.Errorf("the largest head encodes to %d bytes, past CatchupContextHeadMaxBytes = %d", len(raw), listenerwire.CatchupContextHeadMaxBytes)
	} else {
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](padded(room)); err != nil {
			t.Errorf("a head of exactly CatchupContextHeadMaxBytes is refused: %v", err)
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](padded(room + 1)); err == nil {
			t.Errorf("a head one byte past CatchupContextHeadMaxBytes decodes")
		}
	}
	pastAccepted, pastFollows, pastTouched := head, head, head
	pastAccepted.Registration.Accepted = digests(listenerwire.CatchupTopicsMax + 1)
	pastFollows.Follows = digests(listenerwire.CatchupTopicsMax + 1)
	pastTouched.Change.Topics = append(slices.Clone(touched), listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: strings.Repeat("e", 64)}})
	for name, over := range map[string]listenerwire.CatchupContextHead{
		"accepted digests": pastAccepted, "followed digests": pastFollows, "touched topics": pastTouched,
	} {
		if raw, err := listenerwire.EncodeCatchup(over); err == nil {
			t.Errorf("a head with its %s one past their bound encodes to %d bytes, want a refusal", name, len(raw))
		}
	}

	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil || string(creation) != `{"v":2,"create":true}` {
		t.Errorf("a creation record encodes to %s, %v; want the 21 bytes {\"v\":2,\"create\":true}", creation, err)
	}
	abandoned := encodedSize(t, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: maximalSeq}})
	sync := encodedSize(t, listenerwire.CatchupContextSync{Nonce: maximalRequestID})
	request := encodedSize(t, listenerwire.CatchupOwnerRetirementRequest{SessionID: maximalSessionID, ContextID: maximalContextID, Term: maximalSeq, Revision: maximalSeq})
	t.Logf("the largest abandoned creation, sync record and owner's retirement request encode to %d, %d and %d bytes", abandoned, sync, request)
	if abandoned > listenerwire.CatchupContextCreationMaxBytes {
		t.Errorf("the largest collection record of an abandoned creation encodes to %d bytes, past CatchupContextCreationMaxBytes = %d", abandoned, listenerwire.CatchupContextCreationMaxBytes)
	}
	if sync != listenerwire.CatchupContextSyncMaxBytes {
		t.Errorf("a sync record encodes to %d bytes, want CatchupContextSyncMaxBytes = %d", sync, listenerwire.CatchupContextSyncMaxBytes)
	}
	if request > listenerwire.CatchupOwnerRetirementRequestMaxBytes {
		t.Errorf("the largest owner's retirement request encodes to %d bytes, past CatchupOwnerRetirementRequestMaxBytes = %d", request, listenerwire.CatchupOwnerRetirementRequestMaxBytes)
	}
	// The owner's copy fence names its partition's fence subject and the sequence it expects there;
	// each number is at its longest.
	fence, err := native.EncodeHeaderBlock(native.Headers{
		{Name: native.HeaderNatsExpectedLastSubjectSequence, Value: strconv.FormatUint(math.MaxUint64, 10)},
		{Name: native.HeaderNatsExpectedLastSubjectSequenceSubject, Value: native.CopyFenceSubject(math.MaxUint64)},
	})
	t.Logf("the owner's retirement request takes a header block of %d bytes at its copy fence", len(fence))
	if err != nil || len(fence) > storedHeaderMaxBytes {
		t.Errorf("the owner's retirement request takes a header block of %d bytes at its copy fence, %v; want at most %d", len(fence), err, storedHeaderMaxBytes)
	}
	result := listenerwire.CatchupTailResult{MailboxStreamID: maximalStreamID, TailSeq: maximalSeq, TailAt: maximalTime, Registration: listenerwire.CatchupTailRegistration{
		Change: maximalChangeID, ContextRetirementPair: native.ContextRetirementPair{Seq: maximalSeq, Stream: strings.Repeat("f", 64)},
		Watermark: head.Registration.Watermark, AccountedSeq: maximalSeq, AccountedAt: maximalTime,
	}}
	answer, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: maximalRequestID, Result: &result})
	if err != nil {
		t.Fatalf("encode the largest tail answer: %v", err)
	}
	// The registration member is the result's last, so it runs from its key to the two braces that
	// close the result and the answer.
	registration := len(answer) - len(`}}`) - strings.Index(string(answer), `,"registration":`)
	binding, bindingErr := native.EncodeContextBinding(maximalBinding())
	challenge, challengeErr := native.EncodeContextChallenge(native.ContextChallenge{Change: maximalChangeID, Challenge: maximalBinding(), GenerationSeen: maximalTime})
	t.Logf("the largest tail registration adds %d bytes with its member key; the largest native binding and challenge answer encode to %d and %d", registration, len(binding), len(challenge))
	if registration > listenerwire.CatchupTailRegistrationMaxBytes {
		t.Errorf("the largest tail registration adds %d bytes, past CatchupTailRegistrationMaxBytes = %d", registration, listenerwire.CatchupTailRegistrationMaxBytes)
	}
	result.Registration.RegistrationSet = new(true)
	result.Registration.NewestChange = maximalChangeID
	result.Registration.SessionTransfer, result.Registration.SessionPlace = maximalChangeID, &maximalSeq
	result.Registration.Transfer = &listenerwire.CatchupHeadTransfer{ID: maximalChangeID, Start: maximalSeq}
	result.Registration.Place = &maximalSeq
	result.Registration.Accepted = make([]string, listenerwire.CatchupTopicsMax)
	for i := range result.Registration.Accepted {
		result.Registration.Accepted[i] = fmt.Sprintf("%064x", i)
	}
	result.Registration.Follows = slices.Clone(result.Registration.Accepted)
	setAnswer, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: maximalRequestID, Result: &result})
	if err != nil {
		t.Fatal(err)
	}
	setBytes := len(setAnswer) - len(`}}`) - strings.Index(string(setAnswer), `,"registration":`)
	if setBytes != 35019 || setBytes > listenerwire.CatchupTailRegistrationSetMaxBytes || listenerwire.CatchupTailRegistrationSetMaxBytes >= 64<<10 {
		t.Errorf("the largest requested registration set adds %d bytes, want 35019 within %d, below 64 KiB", setBytes, listenerwire.CatchupTailRegistrationSetMaxBytes)
	}
	if bindingErr != nil || len(binding) > native.ContextBindingMaxBytes {
		t.Errorf("the largest binding encodes to %d bytes, %v; want at most ContextBindingMaxBytes = %d", len(binding), bindingErr, native.ContextBindingMaxBytes)
	}
	if challengeErr != nil || len(challenge) > native.ContextChallengeMaxBytes {
		t.Errorf("the largest challenge answer encodes to %d bytes, %v; want at most ContextChallengeMaxBytes = %d", len(challenge), challengeErr, native.ContextChallengeMaxBytes)
	}
	// restored is the fields both forms of a restored challenge add to the native one, and activated
	// and latched those each form adds alone, as they encode at their largest.
	largestNative := native.ContextChallenge{Change: maximalChangeID, Challenge: maximalBinding(), GenerationSeen: maximalTime}
	set := `["` + strings.Join(digests(listenerwire.CatchupTopicsMax), `","`) + `"]`
	restored := len(fmt.Sprintf(`,"registration_set":true,"session_transfer":%q,"session_place":%d,"restored":true`, maximalChangeID, maximalSeq))
	activated := len(fmt.Sprintf(`,"transfer":{"id":%q,"start":%d,"floor_unknown":false},"place":%d,"accepted":`, maximalChangeID, maximalSeq, maximalSeq)) + len(set)
	latched := len(`,"transfer_topics":`) + len(set)
	form := func(own func(*listenerwire.CatchupTailChallenge)) ([]byte, int) {
		value := listenerwire.CatchupTailChallenge{
			ContextChallenge: largestNative, RegistrationSet: new(true),
			SessionTransfer: maximalChangeID, SessionPlace: &maximalSeq, Restored: new(true),
		}
		own(&value)
		answer, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: maximalRequestID, Challenge: &value})
		if err != nil {
			t.Fatal(err)
		}
		if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](answer); err != nil || !reflect.DeepEqual(decoded.Challenge, &value) {
			t.Errorf("a largest flagged challenge decodes to %+v, %v; want it read back", decoded.Challenge, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(answer, &fields); err != nil {
			t.Fatal(err)
		}
		return answer, len(fields["challenge"])
	}
	activatedAnswer, activatedBytes := form(func(value *listenerwire.CatchupTailChallenge) {
		value.Transfer = &listenerwire.CatchupHeadTransfer{ID: maximalChangeID, Start: maximalSeq}
		value.Place, value.Accepted = &maximalSeq, digests(listenerwire.CatchupTopicsMax)
	})
	_, latchedBytes := form(func(value *listenerwire.CatchupTailChallenge) {
		value.TransferTopics = digests(listenerwire.CatchupTopicsMax)
	})
	if want := len(challenge) + restored + activated; activatedBytes != want || want != 18041 {
		t.Errorf("the largest restored challenge over an activating retired head encodes to %d bytes, want the %d its fields add up to, 18041", activatedBytes, want)
	}
	if want := len(challenge) + restored + latched; latchedBytes != want || want != 17923 {
		t.Errorf("the largest restored challenge with the latched transfer's topics encodes to %d bytes, want the %d its fields add up to, 17923", latchedBytes, want)
	}
	if larger := max(activatedBytes, latchedBytes); listenerwire.CatchupTailChallengeMaxBytes < larger || listenerwire.CatchupTailChallengeMaxBytes >= 64<<10 {
		t.Errorf("CatchupTailChallengeMaxBytes is %d, want at least the larger form's %d and below 64 KiB", listenerwire.CatchupTailChallengeMaxBytes, larger)
	}
	paddedChallenge := func(spaces int) []byte {
		return []byte(strings.Replace(string(activatedAnswer), `,"registration_set":`, ","+strings.Repeat(" ", spaces)+`"registration_set":`, 1))
	}
	if room := listenerwire.CatchupTailChallengeMaxBytes - activatedBytes; room >= 0 {
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](paddedChallenge(room)); err != nil {
			t.Errorf("a flagged challenge at its byte bound is refused: %v", err)
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](paddedChallenge(room + 1)); err == nil {
			t.Error("a flagged challenge one byte past its bound decodes")
		}
	}

	longest := "notifications." + strings.Repeat("t", listenerwire.CatchupTopicMaxBytes-len("notifications."))
	if text, err := listenerwire.EncodeCatchupTopicText(longest); err != nil || len(text) != listenerwire.CatchupTopicMaxBytes {
		t.Errorf("the longest topic text encodes to %d bytes, %v; want CatchupTopicMaxBytes = %d", len(text), err, listenerwire.CatchupTopicMaxBytes)
	}
	if _, err := listenerwire.EncodeCatchupTopicText(longest + "t"); err == nil {
		t.Errorf("a topic text one byte past CatchupTopicMaxBytes encodes")
	}
	if _, err := listenerwire.DecodeCatchupTopicText([]byte(longest + "t")); err == nil {
		t.Errorf("a topic text one byte past CatchupTopicMaxBytes decodes")
	}
	if value, err := listenerwire.EncodeCatchupFollowerIndex(maximalSessionID, maximalContextID); err != nil || len(value) > listenerwire.CatchupFollowerIndexMaxBytes {
		t.Errorf("the largest f index value encodes to %d bytes, %v; want at most CatchupFollowerIndexMaxBytes = %d", len(value), err, listenerwire.CatchupFollowerIndexMaxBytes)
	}
	if value, err := listenerwire.EncodeCatchupPatternIndex(maximalSessionID, maximalContextID, longest); err != nil || len(value) > listenerwire.CatchupPatternIndexMaxBytes {
		t.Errorf("the largest w index value encodes to %d bytes, %v; want at most CatchupPatternIndexMaxBytes = %d", len(value), err, listenerwire.CatchupPatternIndexMaxBytes)
	}

	const sid = "ses_a"
	scope, projects := strings.Repeat("s", 2*listenerwire.CatchupAuthorityPartMaxBytes+1000), []string{"INFRA", "LEGION"}
	ctx, err := native.ContextID(sid, scope, false, projects)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, false, projects)
	if err != nil {
		t.Fatalf("EncodeCatchupAuthorityParts(an authority past two parts): %v", err)
	}
	sizes := make([]int, len(parts))
	for i, part := range parts {
		sizes[i] = len(part)
	}
	last := 1000 + len(`["envoy-context-v1","ses_a","",false,["INFRA","LEGION"]]`)
	if want := []int{listenerwire.CatchupAuthorityPartMaxBytes, listenerwire.CatchupAuthorityPartMaxBytes, last}; !slices.Equal(sizes, want) {
		t.Errorf("an authority past two parts spans parts of %v bytes, want %v", sizes, want)
	}
	if gotScope, readOnly, gotProjects, err := listenerwire.DecodeCatchupAuthorityParts(sid, ctx, parts); err != nil || gotScope != scope || readOnly || !slices.Equal(gotProjects, projects) {
		t.Errorf("an authority past two parts decodes to a scope of %d bytes, %t, %q, %v", len(gotScope), readOnly, gotProjects, err)
	}
	reversed := slices.Clone(parts)
	slices.Reverse(reversed)
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, ctx, reversed); err == nil {
		t.Errorf("an authority's parts in reverse order decode")
	}
	// One part one byte past the bound is refused, though its bytes are the authority's.
	wide := strings.Repeat("s", listenerwire.CatchupAuthorityPartMaxBytes+1-len(`["envoy-context-v1","ses_a","",false,[]]`))
	wideCtx, err := native.ContextID(sid, wide, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	wideParts, err := listenerwire.EncodeCatchupAuthorityParts(sid, wide, false, nil)
	if err != nil || len(wideParts) != 2 || len(wideParts[0]) != listenerwire.CatchupAuthorityPartMaxBytes || len(wideParts[1]) != 1 {
		t.Fatalf("an authority one byte past one part encodes to %d parts, %v; want one of CatchupAuthorityPartMaxBytes and one of 1 byte", len(wideParts), err)
	}
	whole := append(slices.Clone(wideParts[0]), wideParts[1]...)
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, wideCtx, [][]byte{whole}); err == nil {
		t.Errorf("one authority part of CatchupAuthorityPartMaxBytes + 1 bytes decodes")
	}
	// A full part followed by an empty one is refused, though their bytes are the authority's.
	full := strings.Repeat("s", listenerwire.CatchupAuthorityPartMaxBytes-len(`["envoy-context-v1","ses_a","",false,[]]`))
	fullCtx, err := native.ContextID(sid, full, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	fullParts, err := listenerwire.EncodeCatchupAuthorityParts(sid, full, false, nil)
	if err != nil || len(fullParts) != 1 || len(fullParts[0]) != listenerwire.CatchupAuthorityPartMaxBytes {
		t.Fatalf("an authority of exactly one part encodes to %d parts, %v; want one of CatchupAuthorityPartMaxBytes", len(fullParts), err)
	}
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, fullCtx, [][]byte{fullParts[0], {}}); err == nil {
		t.Errorf("an authority's one full part followed by an empty part decodes")
	}

	// The largest predecessor progress: CatchupPredecessorProgressUnsentMax ranges of two sequences,
	// one sequence between each range and the next, progress just below the first and sent_through
	// at the native bound, so every sequence has 16 digits.
	progress := listenerwire.CatchupPredecessorProgress{
		MailboxStreamID: strings.Repeat("m", native.StreamIDMaxBytes),
		Progress:        native.JSONSequenceMax - 3*listenerwire.CatchupPredecessorProgressUnsentMax - 1,
		SentThrough:     native.JSONSequenceMax,
	}
	for i := range uint64(listenerwire.CatchupPredecessorProgressUnsentMax) {
		first := progress.Progress + 1 + 3*i
		progress.Unsent = append(progress.Unsent, listenerwire.CatchupUnsentRange{First: first, Last: first + 1})
	}
	if raw, err := listenerwire.EncodeCatchup(progress); err != nil || len(raw) != listenerwire.CatchupPredecessorProgressMaxBytes {
		t.Errorf("the largest predecessor progress encodes to %d bytes, %v; want CatchupPredecessorProgressMaxBytes, %d", len(raw), err, listenerwire.CatchupPredecessorProgressMaxBytes)
	}
	ninth := progress
	ninth.Unsent = append(slices.Clone(progress.Unsent), listenerwire.CatchupUnsentRange{First: native.JSONSequenceMax, Last: native.JSONSequenceMax})
	if _, err := listenerwire.EncodeCatchup(ninth); err == nil {
		t.Errorf("a predecessor progress of %d ranges encodes", len(ninth.Unsent))
	}
	past := progress
	past.Unsent, past.Progress = nil, past.SentThrough
	past.SentThrough--
	if _, err := listenerwire.EncodeCatchup(past); err == nil {
		t.Errorf("a predecessor progress whose progress is past sent_through encodes")
	}
}

func TestTheContextHoldEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	value := listenerwire.CatchupContextHold{Replica: "ffffffffffffffff", Attempt: "ffffffffffffffff"}
	raw, err := listenerwire.EncodeCatchup(value)
	if err != nil || string(raw) != `{"r":"ffffffffffffffff","a":"ffffffffffffffff"}` || len(raw) != 47 {
		t.Fatalf("the longest hold = %s (%d bytes), %v; want its 47-byte encoding", raw, len(raw), err)
	}
	checkContextRecordVectors(t, "CatchupContextHold", codecOf[listenerwire.CatchupContextHold]())
}

func TestTheContextByteBudgetEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		balance int64
		bytes   int
	}{
		{20157440, 55},
		{-264448, 54},
	} {
		raw, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextByteBudget{Balance: row.balance, AtMs: 9999999999999, Nonce: "ffffffffffffffff"})
		if err != nil || len(raw) != row.bytes {
			t.Errorf("balance %d = %s (%d bytes), %v; want %d bytes", row.balance, raw, len(raw), err, row.bytes)
		}
	}
	checkContextRecordVectors(t, "CatchupContextByteBudget", codecOf[listenerwire.CatchupContextByteBudget]())
}

func checkContextRecordVectors(t *testing.T, name string, codec catchupCodec) {
	t.Helper()
	rows, err := readCatchupVectors(t, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows.Valid {
		encoded, err := codec.roundTrip([]byte(row.Value))
		if err != nil || string(encoded) != row.canonical() {
			t.Errorf("%s %s = %s, %v; want %s", name, row.Name, encoded, err, row.canonical())
		}
	}
	for _, row := range rows.Refused {
		if _, err := codec.roundTrip([]byte(row.Value)); err == nil {
			t.Errorf("%s accepted %s: %s", name, row.Name, row.Value)
		}
	}
}

// A texts request takes 1 and 64 distinct digests. The largest texts answer is 64 texts of
// CatchupTopicMaxBytes, each JSON-escaped to twice its bytes, which encodes below NATS's 1 MiB
// payload and decodes against its request; a result of 64 texts and 64 missing digests, the most
// each list holds, which no request's decoder takes, stays below it too. A request of 0 digests, of
// 65 or of one digest twice is refused, and so is an empty texts or a result with neither list.
// src/envoy-catchup.test.ts builds the same requests and answers.
func TestTextsRequestsAndAnswersStayWithinOneMessage(t *testing.T) {
	t.Parallel()
	digests := make([]string, listenerwire.CatchupTextsDigestsMax)
	texts := make([]string, len(digests))
	for i := range digests {
		prefix := fmt.Sprintf("notifications.%02d", i)
		texts[i] = prefix + strings.Repeat(`"`, listenerwire.CatchupTopicMaxBytes-len(prefix))
		digest, err := native.TopicDigest(texts[i])
		if err != nil {
			t.Fatal(err)
		}
		digests[i] = digest
	}
	request := listenerwire.CatchupTextsRequest{RequestID: maximalRequestID, Digests: digests}
	for _, taken := range [][]string{digests[:1], digests} {
		if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupTextsRequest{RequestID: maximalRequestID, Digests: taken}); err != nil {
			t.Fatalf("%d distinct digests were refused: %v", len(taken), err)
		}
	}
	for _, result := range []listenerwire.CatchupTextsResult{{Texts: texts}, {Missing: digests}} {
		answer := listenerwire.CatchupTextsAnswer{RequestID: maximalRequestID, Result: &result}
		raw, err := listenerwire.EncodeCatchup(answer)
		if err != nil || len(raw) >= 1<<20 {
			t.Fatalf("the answer of %d texts and %d missing digests encodes to %d bytes, %v, want below 1 MiB", len(result.Texts), len(result.Missing), len(raw), err)
		}
		if got, err := listenerwire.DecodeCatchupTextsAnswer(raw, request); err != nil || !reflect.DeepEqual(got, answer) {
			t.Errorf("the answer of %d texts and %d missing digests decodes against its request to %+v, %v; want %+v", len(result.Texts), len(result.Missing), got, err, answer)
		}
	}
	both := listenerwire.CatchupTextsAnswer{RequestID: maximalRequestID, Result: &listenerwire.CatchupTextsResult{Texts: texts, Missing: digests}}
	raw, err := listenerwire.EncodeCatchup(both)
	if err != nil || len(raw) >= 1<<20 {
		t.Fatalf("64 texts and 64 missing digests encode to %d bytes, %v, want below 1 MiB", len(raw), err)
	}
	if _, err := listenerwire.DecodeCatchupTextsAnswer(raw, request); err == nil {
		t.Error("an answer of each requested digest twice decoded against its request")
	}
	for name, refused := range map[string][]string{"0 digests": {}, "65 digests": append(slices.Clone(digests), strings.Repeat("f", 64)), "a digest twice": {digests[0], digests[0]}} {
		if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupTextsRequest{RequestID: maximalRequestID, Digests: refused}); err == nil {
			t.Errorf("a request of %s was accepted", name)
		}
	}
	for _, result := range []listenerwire.CatchupTextsResult{{Texts: []string{}}, {}} {
		if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupTextsAnswer{RequestID: maximalRequestID, Result: &result}); err == nil {
			t.Errorf("the result %+v was accepted", result)
		}
	}
}

// catchupTextsAnswerRow is a texts answer of testdata/catchup/CatchupTextsAnswer.json paired with
// the request it answers, and for a refused one the end of its refusal where the row names it.
type catchupTextsAnswerRow struct {
	Name    string `json:"name"`
	Request string `json:"request"`
	Value   string `json:"value"`
	Reason  string `json:"reason"`
}

// The texts answers paired with their requests, which src/envoy-catchup.test.ts runs too: each
// valid one decodes against its request to the value DecodeCatchup reads, and they hold a result of
// texts alone, one of missing alone and one of both; each refused one is refused, for its reason
// where its row names one: an empty texts, an empty missing, neither, a missing digest the request
// did not name, a text or a missing digest not at its place, a digest answered twice or not at all,
// and another request's answer.
func TestEveryTextsAnswerVectorDecodesAgainstItsRequest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", "CatchupTextsAnswer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Answers        []catchupTextsAnswerRow `json:"answers"`
		AnswerRefusals []catchupTextsAnswerRow `json:"answer_refusals"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/CatchupTextsAnswer.json: %v", err)
	}
	requestOf := func(row catchupTextsAnswerRow) listenerwire.CatchupTextsRequest {
		t.Helper()
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupTextsRequest]([]byte(row.Request))
		if err != nil {
			t.Fatalf("%s: the request %s does not decode: %v", row.Name, row.Request, err)
		}
		return request
	}
	forms := map[[2]bool]bool{}
	for _, row := range file.Answers {
		want, err := listenerwire.DecodeCatchup[listenerwire.CatchupTextsAnswer]([]byte(row.Value))
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if got, err := listenerwire.DecodeCatchupTextsAnswer([]byte(row.Value), requestOf(row)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s decodes against its request to %+v, %v; want %+v", row.Name, got, err, want)
		}
		if want.Result != nil {
			forms[[2]bool{want.Result.Texts != nil, want.Result.Missing != nil}] = true
		}
	}
	if want := map[[2]bool]bool{{true, false}: true, {false, true}: true, {true, true}: true}; !maps.Equal(forms, want) {
		t.Errorf("the answers hold results of texts and missing %v, want texts alone, missing alone and both", forms)
	}
	if len(file.AnswerRefusals) < 10 {
		t.Fatalf("testdata/catchup/CatchupTextsAnswer.json holds %d refused answers, want at least 10", len(file.AnswerRefusals))
	}
	for _, row := range file.AnswerRefusals {
		_, err := listenerwire.DecodeCatchupTextsAnswer([]byte(row.Value), requestOf(row))
		if err == nil || !strings.HasSuffix(err.Error(), row.Reason) {
			t.Errorf("%s decodes against its request with %v, want a refusal ending %q", row.Name, err, row.Reason)
		}
	}
}
