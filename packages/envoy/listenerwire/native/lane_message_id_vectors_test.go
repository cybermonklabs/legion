//go:build natslive

// The lane message id vectors, packages/contracts/fixtures/envoy-native/lane-message-id.json, which
// the TypeScript twin runs too (src/envoy-native-lane-message-id.test.ts). The file sits behind the
// natslive tag because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type laneMessageIDVectors struct {
	Builders []struct {
		Fn    string                   `json:"fn"`
		Nonce string                   `json:"nonce"`
		Want  string                   `json:"want"`
		Form  native.LaneMessageIDForm `json:"form"`
	} `json:"builders"`
	BuildersRefused []struct {
		Name  string `json:"name"`
		Fn    string `json:"fn"`
		Nonce string `json:"nonce"`
	} `json:"builders_refused"`
	Parse []struct {
		Name    string                   `json:"name"`
		MsgID   string                   `json:"msg_id"`
		Form    native.LaneMessageIDForm `json:"form"`
		Nonce   string                   `json:"nonce"`
		Refused bool                     `json:"refused"`
	} `json:"parse"`
	Vectors []struct {
		LaneSubject string `json:"lane_subject"`
		MsgID       string `json:"msg_id"`
		Allowed     bool   `json:"allowed"`
	} `json:"vectors"`
	OffLane []struct {
		LaneSubject string `json:"lane_subject"`
		MsgID       string `json:"msg_id"`
	} `json:"off_lane"`
}

var laneMessageIDBuilders = map[string]func(nonce string) (string, error){
	"brokerWakeMessageId":    native.BrokerWakeMessageID,
	"noticeKeptMessageId":    native.NoticeKeptMessageID,
	"noticeCatchupMessageId": native.NoticeCatchupMessageID,
}

func readLaneMessageIDVectors(t *testing.T) laneMessageIDVectors {
	t.Helper()
	var vectors laneMessageIDVectors
	readVectors(t, "lane-message-id", &vectors)
	atLeast(t, "lane message id builders", len(vectors.Builders), 4)
	atLeast(t, "lane message id refused nonces", len(vectors.BuildersRefused), 19)
	atLeast(t, "lane message id parse rows", len(vectors.Parse), 29)
	atLeast(t, "lane message id vectors", len(vectors.Vectors), 30)
	atLeast(t, "lane message id off-lane rows", len(vectors.OffLane), 11)
	return vectors
}

// Each builder writes its vector's id, which parses back to its form and nonce, and the builders
// cover every form; each refuses each nonce that is not 32 lowercase hexadecimal digits.
func TestLaneMessageIDBuilderVectors(t *testing.T) {
	t.Parallel()
	vectors := readLaneMessageIDVectors(t)
	var forms []native.LaneMessageIDForm
	for _, row := range vectors.Builders {
		build, ok := laneMessageIDBuilders[row.Fn]
		if !ok {
			t.Fatalf("the vectors name a builder, %s, with no twin", row.Fn)
		}
		if got, err := build(row.Nonce); err != nil || got != row.Want {
			t.Errorf("%s(%q) = %q, %v; want %q", row.Fn, row.Nonce, got, err, row.Want)
		}
		if form, nonce, ok := native.ParseLaneMessageID(row.Want); !ok || form != row.Form || nonce != row.Nonce {
			t.Errorf("ParseLaneMessageID(%q) = %q, %q, %t; want %q, %q, true", row.Want, form, nonce, ok, row.Form, row.Nonce)
		}
		forms = append(forms, row.Form)
	}
	slices.Sort(forms)
	want := []native.LaneMessageIDForm{native.LaneMessageIDBrokerWake, native.LaneMessageIDNoticeCatchup, native.LaneMessageIDNoticeKept}
	if forms = slices.Compact(forms); !slices.Equal(forms, want) {
		t.Errorf("the builder vectors name the forms %q, want %q", forms, want)
	}
	for _, row := range vectors.BuildersRefused {
		build, ok := laneMessageIDBuilders[row.Fn]
		if !ok {
			t.Fatalf("the vectors name a builder, %s, with no twin", row.Fn)
		}
		if got, err := build(row.Nonce); err == nil {
			t.Errorf("%s: %s(%q) = %q, want a refusal", row.Name, row.Fn, row.Nonce, got)
		}
	}
}

// ParseLaneMessageID answers each id's form and nonce, and refuses every other id.
func TestParseLaneMessageIDVectors(t *testing.T) {
	t.Parallel()
	for _, row := range readLaneMessageIDVectors(t).Parse {
		form, nonce, ok := native.ParseLaneMessageID(row.MsgID)
		if row.Refused {
			if ok {
				t.Errorf("%s: ParseLaneMessageID(%q) = %q, %q, true; want a refusal", row.Name, row.MsgID, form, nonce)
			}
			continue
		}
		if !ok || form != row.Form || nonce != row.Nonce {
			t.Errorf("%s: ParseLaneMessageID(%q) = %q, %q, %t; want %q, %q, true", row.Name, row.MsgID, form, nonce, ok, row.Form, row.Nonce)
		}
	}
}

// Each Nats-Msg-Id is allowed on its lane subject exactly when its vector says, and every writer's
// id, one that parses, is refused on a subject of neither lane.
func TestLaneMessageIDAllowedVectors(t *testing.T) {
	t.Parallel()
	vectors := readLaneMessageIDVectors(t)
	for _, vector := range vectors.Vectors {
		if got := native.LaneMessageIDAllowed(vector.LaneSubject, vector.MsgID); got != vector.Allowed {
			t.Errorf("LaneMessageIDAllowed(%q, %q) = %t, want %t", vector.LaneSubject, vector.MsgID, got, vector.Allowed)
		}
	}
	for _, row := range vectors.OffLane {
		_, _, parses := native.ParseLaneMessageID(row.MsgID)
		if allowed := native.LaneMessageIDAllowed(row.LaneSubject, row.MsgID); !parses || allowed {
			t.Errorf("LaneMessageIDAllowed(%q, %q) = %t with the id parsing %t; want false with it parsing", row.LaneSubject, row.MsgID, allowed, parses)
		}
	}
}
