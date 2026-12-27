package rolelease_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/rolelease"
)

type stampFixture struct {
	name  string
	key   string
	value any
}

func stampFixtures() []stampFixture {
	return []stampFixture{
		{"a moving stamp", rolelease.StampKey, rolelease.MovingStamp(7, "1735030800123456", testStreams)},
		{"a serving stamp", rolelease.StampKey, rolelease.ServingStamp(7, "1735030800123456", leaseNonce, testStreams)},
		{"the largest stamp", rolelease.StampKey, rolelease.ServingStamp(rolelease.MaxGeneration, strings.Repeat("t", rolelease.MaxStampTokenBytes), leaseNonce, testStreams)},
		{"a complete key of a move with no source", "complete.7", rolelease.Complete{Generation: 7, From: 0, StreamID: leaseStream, MailboxStreamID: s3MailboxStream}},
		{"a complete key of a move from generation 6", "complete.7", rolelease.Complete{Generation: 7, From: 6, StreamID: leaseStream, MailboxStreamID: s3MailboxStream}},
		{"the largest complete value", "complete.67108863", rolelease.Complete{Generation: rolelease.MaxGeneration, From: rolelease.MaxGeneration - 1, StreamID: leaseStream, MailboxStreamID: s3MailboxStream}},
	}
}

func encodeStampFixture(t testing.TB, f stampFixture) []byte {
	t.Helper()
	var value []byte
	var err error
	switch v := f.value.(type) {
	case rolelease.Stamp:
		value, err = rolelease.EncodeStamp(v)
	case rolelease.Complete:
		value, err = rolelease.EncodeComplete(v)
	}
	if err != nil {
		t.Fatalf("%s does not encode: %v", f.name, err)
	}
	return value
}

func decodeStampFixture(key string, value []byte) (any, error) {
	if key == rolelease.StampKey {
		return rolelease.DecodeStamp(key, value)
	}
	return rolelease.DecodeComplete(key, value)
}

func generatedStampVectors(t testing.TB) leaseVectorFile {
	t.Helper()
	var file leaseVectorFile
	const (
		bucket  = `,"stream_id":"` + leaseStream + `"`
		mailbox = `,"mailbox_stream_id":"` + s3MailboxStream + `"`
		stream  = bucket + mailbox + `}`
		ids     = `:` + leaseStream + `:` + s3MailboxStream + `"`
	)
	for _, f := range stampFixtures() {
		file.Valid = append(file.Valid, leaseVector{Name: f.name, Key: f.key, Value: string(encodeStampFixture(t, f))})
	}
	for _, m := range []leaseVector{
		{"an empty stamp value", rolelease.StampKey, ""},
		{"a stamp value that is not JSON", rolelease.StampKey, rolelease.MovingStamp(7, "12", testStreams).String()},
		{"a stamp value that is an object", rolelease.StampKey, `{"stamp":"moving:7:12` + ids + `}`},
		{"a stamp value with an unknown member", rolelease.StampKey, `{"x_unknown":1}`},
		{"an empty stamp", rolelease.StampKey, `""`},
		{"a stamp with text after it", rolelease.StampKey, `"moving:7:12` + ids + ` "x"`},
		{"a stamp of no state", rolelease.StampKey, `"paused:7:12` + ids},
		{"a stamp with no generation", rolelease.StampKey, `"moving` + ids},
		{"a stamp with no token", rolelease.StampKey, `"moving:7` + ids},
		{"a stamp with an empty token", rolelease.StampKey, `"moving:7:` + ids},
		{"a stamp of generation 0", rolelease.StampKey, `"moving:0:12` + ids},
		{"a stamp whose generation has a leading zero", rolelease.StampKey, `"moving:07:12` + ids},
		{"a stamp whose generation is above 2^26-1", rolelease.StampKey, `"moving:67108864:12` + ids},
		{"a moving stamp with a nonce", rolelease.StampKey, `"moving:7:12:` + leaseNonce + ids},
		{"a serving stamp with no nonce", rolelease.StampKey, `"serving:7:12` + ids},
		{"a serving stamp with a short nonce", rolelease.StampKey, `"serving:7:12:0f1e` + ids},
		{"a serving stamp with an uppercase nonce", rolelease.StampKey, `"serving:7:12:` + strings.ToUpper(leaseNonce) + ids},
		{"a stamp whose token holds a space", rolelease.StampKey, `"moving:7:1 2` + ids},
		{"a stamp whose token is too long", rolelease.StampKey, `"moving:7:` + strings.Repeat("t", rolelease.MaxStampTokenBytes+1) + ids},
		{"a moving stamp with no stream identity", rolelease.StampKey, `"moving:7:12"`},
		{"a serving stamp with no stream identity", rolelease.StampKey, `"serving:7:12:` + leaseNonce + `"`},
		{"a stamp with one stream identity", rolelease.StampKey, `"serving:7:12:` + leaseNonce + `:` + leaseStream + `"`},
		{"a stamp with an empty bucket identity", rolelease.StampKey, `"moving:7:12::` + s3MailboxStream + `"`},
		{"a stamp with a short mailbox identity", rolelease.StampKey, `"moving:7:12:` + leaseStream + `:00"`},
		{"a stamp with an uppercase bucket identity", rolelease.StampKey, `"moving:7:12:` + strings.ToUpper(leaseStream) + `:` + s3MailboxStream + `"`},
		{"an empty complete value", "complete.7", ""},
		{"a null complete value", "complete.7", "null"},
		{"a complete value with a null member", "complete.7", `{"generation":7,"from":null` + stream},
		{"a complete value with no from", "complete.7", `{"generation":7` + stream},
		{"a complete value with no generation", "complete.7", `{"from":3` + stream},
		{"a complete value of another generation than its key", "complete.7", `{"generation":8,"from":3` + stream},
		{"a complete value whose from is its generation", "complete.7", `{"generation":7,"from":7` + stream},
		{"a complete value whose from is above its generation", "complete.7", `{"generation":7,"from":9` + stream},
		{"a complete value whose from is above 2^26-1", "complete.7", `{"generation":7,"from":67108864` + stream},
		{"a complete value whose generation is above 2^26-1", "complete.7", `{"generation":67108864,"from":3` + stream},
		{"a complete value with a negative from", "complete.7", `{"generation":7,"from":-1` + stream},
		{"a complete value with an unknown member", "complete.7", `{"generation":7,"from":3,"x_unknown":1` + stream},
		{"a complete value with a repeated member", "complete.7", `{"generation":7,"from":3,"from":3` + stream},
		{"a complete value with text after it", "complete.7", `{"generation":7,"from":3` + stream + ` {}`},
		{"a complete value with no bucket identity", "complete.7", `{"generation":7,"from":3` + mailbox + `}`},
		{"a complete value with a short bucket identity", "complete.7", `{"generation":7,"from":3,"stream_id":"00"` + mailbox + `}`},
		{"a complete value with an uppercase bucket identity", "complete.7", `{"generation":7,"from":3,"stream_id":"` + strings.ToUpper(leaseStream) + `"` + mailbox + `}`},
		{"a complete value with no mailbox identity", "complete.7", `{"generation":7,"from":3` + bucket + `}`},
		{"a complete value with a short mailbox identity", "complete.7", `{"generation":7,"from":3` + bucket + `,"mailbox_stream_id":"00"}`},
		{"a complete value with an uppercase mailbox identity", "complete.7", `{"generation":7,"from":3` + bucket + `,"mailbox_stream_id":"` + strings.ToUpper(s3MailboxStream) + `"}`},
	} {
		file.Malformed = append(file.Malformed, m)
	}
	largestStamp := encodeStampFixture(t, stampFixtures()[2])
	largestComplete := encodeStampFixture(t, stampFixtures()[5])
	file.Sizes = []leaseSize{{Name: "the largest stamp", Bytes: len(largestStamp)}, {Name: "the largest complete value", Bytes: len(largestComplete)}}
	file.LongestKeys = []leaseVector{{Name: "stamp", Key: rolelease.StampKey}, {Name: "longest complete key", Key: "complete.67108863"}}
	return file
}

func TestStampAndCompleteValuesRoundTripAndRefuseMalformedValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := checkLeaseVectorFile(t, "stamp_vectors.json", generatedStampVectors(t))
		fixtures := map[string]stampFixture{}
		for _, f := range stampFixtures() {
			fixtures[f.name] = f
		}
		for _, v := range file.Valid {
			decoded, err := decodeStampFixture(v.Key, []byte(v.Value))
			if err != nil || !reflect.DeepEqual(decoded, fixtures[v.Name].value) {
				t.Errorf("%s decodes to %+v, %v; want its fixture", v.Name, decoded, err)
				continue
			}
			if again := encodeStampFixture(t, fixtures[v.Name]); string(again) != v.Value {
				t.Errorf("%s does not encode back to its own bytes", v.Name)
			}
			if stamp, ok := decoded.(rolelease.Stamp); ok {
				if parsed, err := rolelease.ParseStamp(stamp.String()); err != nil || parsed != stamp {
					t.Errorf("%s's text %q reads back as %+v, %v", v.Name, stamp.String(), parsed, err)
				}
			}
		}
		for _, v := range file.Malformed {
			kind := rolelease.KindComplete
			if v.Key == rolelease.StampKey {
				kind = rolelease.KindStamp
			}
			decoded, err := decodeStampFixture(v.Key, []byte(v.Value))
			var refused *rolelease.DecodeError
			if !errors.As(err, &refused) || refused.Kind != kind || !errors.Is(err, rolelease.ErrMalformed) {
				t.Errorf("%s: decodes to %+v, %v; want a refusal of kind %s", v.Name, decoded, err, kind)
			}
		}
		if got := rolelease.ServingStamp(7, "1735030800123456", leaseNonce, testStreams).String(); got != "serving:7:1735030800123456:"+leaseNonce+":"+leaseStream+":"+s3MailboxStream {
			t.Errorf("a serving stamp's text is %q", got)
		}
		if got := rolelease.MovingStamp(7, "12", testStreams).String(); got != "moving:7:12:"+leaseStream+":"+s3MailboxStream {
			t.Errorf("a moving stamp's text is %q", got)
		}
		longest := "lease-bucket:" + stampFixtures()[2].value.(rolelease.Stamp).String() + ":" + strings.Repeat("t", rolelease.MaxStampTokenBytes)
		if len(longest) != 258 || len(longest) > rolelease.MaxRecoveryIDBytes {
			t.Errorf("the longest recovery id of a start's raise is %d bytes, and a lease names at most %d", len(longest), rolelease.MaxRecoveryIDBytes)
		}
		if _, err := rolelease.DecodeStamp("complete.7", encodeStampFixture(t, stampFixtures()[0])); !errors.Is(err, rolelease.ErrMalformed) {
			t.Errorf("a stamp value under another key than stamp decodes: %v", err)
		}
		if _, err := rolelease.DecodeComplete(rolelease.StampKey, []byte(`{"generation":7,"from":3}`)); !errors.Is(err, rolelease.ErrMalformed) {
			t.Errorf("a complete value under the stamp key decodes: %v", err)
		}
	})
}
