package rolegeneration_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
)

var validPairs = []string{
	"generation", "3",
	"recovery_id", `"A"`,
	"state", `"moving"`,
	"from", "null",
	"stamp", "null",
}

func bodyOf(pairs ...string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(pairs[i]) + ":" + pairs[i+1])
	}
	b.WriteByte('}')
	return b.String()
}

func with(key, value string) string {
	pairs := append([]string(nil), validPairs...)
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i] == key {
			pairs[i+1] = value
		}
	}
	return bodyOf(pairs...)
}

func without(key string) string {
	var pairs []string
	for i := 0; i < len(validPairs); i += 2 {
		if validPairs[i] != key {
			pairs = append(pairs, validPairs[i], validPairs[i+1])
		}
	}
	return bodyOf(pairs...)
}

func TestGenerationObjectRejectsUnreadableBody(t *testing.T) {
	t.Parallel()
	valid := bodyOf(validPairs...)
	if _, err := rolegeneration.Decode([]byte(valid)); err != nil {
		t.Fatalf("the readable body %s does not decode: %v", valid, err)
	}
	cases := []struct{ name, raw string }{
		{"truncated JSON", valid[:len(valid)/2]},
		{"not an object", `[3,"A","moving",null,null]`},
		{"unknown field", bodyOf(append(append([]string(nil), validPairs...), "holder", `"x"`)...)},
		{"missing generation", without("generation")},
		{"missing recovery_id", without("recovery_id")},
		{"missing state", without("state")},
		{"missing from", without("from")},
		{"missing stamp", without("stamp")},
		{"duplicate key", bodyOf(append([]string{"generation", "4"}, validPairs...)...)},
		{"generation as a string", with("generation", `"3"`)},
		{"generation 1.5", with("generation", "1.5")},
		{"generation 1e3", with("generation", "1e3")},
		{"generation -1", with("generation", "-1")},
		{"generation 0", with("generation", "0")},
		{"recovery_id empty", with("recovery_id", `""`)},
		{"recovery_id not a string", with("recovery_id", "7")},
		{"state neither moving nor serving", with("state", `"paused"`)},
		{"from as a string", with("from", `"6"`)},
		{"from negative", with("from", "-1")},
		{"stamp as a number", with("stamp", "5")},
		{"trailing data after the object", valid + ` x`},
		{"a second object after the object", valid + `{}`},
		{"over the read limit", with("recovery_id", `"`+strings.Repeat("x", rolegeneration.MaxBodyBytes)+`"`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if _, err := rolegeneration.Decode([]byte(tc.raw)); !errors.Is(err, rolegeneration.ErrUnreadable) {
				t.Errorf("Decode(%s) = %v, want ErrUnreadable", tc.raw, err)
			}
			r := newRig(t)
			generation := r.server.Put(testBucket, testName, []byte(tc.raw))

			if _, err := r.object.Read(ctx); !errors.Is(err, rolegeneration.ErrUnreadable) {
				t.Errorf("Read of %s = %v, want ErrUnreadable", tc.raw, err)
			}
			if got, err := r.object.Advance(ctx, "B"); !errors.Is(err, rolegeneration.ErrUnreadable) {
				t.Errorf("Advance(B) on %s = %d, %v; want ErrUnreadable", tc.raw, got, err)
			}
			if got, err := r.object.CreateAt(ctx, "B", 1); !errors.Is(err, rolegeneration.ErrUnreadable) {
				t.Errorf("CreateAt(B, 1) on %s = %d, %v; want ErrUnreadable", tc.raw, got, err)
			}
			if n := landedUploads(r.server.Requests()); n != 0 {
				t.Errorf("%d uploads landed over %s, want none: %v", n, tc.raw, requestLines(r.server.Requests()))
			}
			if raw, after := r.stored(t); string(raw) != tc.raw || after != generation {
				t.Errorf("the object changed from %s (object generation %d) to %s (%d)", tc.raw, generation, raw, after)
			}
		})
	}
}

func TestGenerationBounds(t *testing.T) {
	t.Parallel()
	const maxGeneration int64 = 67108863
	maxText := strconv.FormatInt(maxGeneration, 10)
	for _, generation := range []string{"1", maxText} {
		b, err := rolegeneration.Decode([]byte(with("generation", generation)))
		if err != nil || strconv.FormatInt(b.Generation, 10) != generation {
			t.Errorf("Decode of generation %s = %d, %v; want it read", generation, b.Generation, err)
		}
	}
	for _, generation := range []string{"0", "67108864"} {
		if _, err := rolegeneration.Decode([]byte(with("generation", generation))); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Decode of generation %s = %v, want ErrUnreadable", generation, err)
		}
	}
	if _, err := rolegeneration.Decode([]byte(with("from", "67108864"))); !errors.Is(err, rolegeneration.ErrUnreadable) {
		t.Errorf("Decode of from 67108864 = %v, want ErrUnreadable", err)
	}
	if b, err := rolegeneration.Decode([]byte(with("from", maxText))); err != nil || b.From == nil || *b.From != maxGeneration {
		t.Errorf("Decode of from %s = %+v, %v; want %d", maxText, b.From, err, maxGeneration)
	}

	t.Run("AdvanceToTheMaximum", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.put(t, moving(maxGeneration-1, "A"))
		if got, err := r.object.Advance(t.Context(), "B"); err != nil || got != maxGeneration {
			t.Fatalf("Advance(B) from 2^26-2 = %d, %v; want 2^26-1", got, err)
		}
		raw, _ := r.stored(t)
		checkMovingBody(t, raw, maxGeneration, "B")
	})
	t.Run("AdvancePastTheMaximum", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		from, stamp := maxGeneration-1, "serving:67108863:t:n"
		beforeVersion := r.put(t, rolegeneration.Body{Generation: maxGeneration, RecoveryID: "A", State: rolegeneration.Serving, From: &from, Stamp: &stamp})
		beforeRaw, _ := r.stored(t)
		if got, err := r.object.Advance(t.Context(), "B"); !errors.Is(err, rolegeneration.ErrMaxGeneration) {
			t.Fatalf("Advance(B) from serving 2^26-1 = %d, %v; want ErrMaxGeneration", got, err)
		}
		if n := uploads(r.server.Requests()); n != 0 {
			t.Fatalf("Advance(B) from serving 2^26-1 sent %d uploads, want none", n)
		}
		if afterRaw, afterVersion := r.stored(t); !bytes.Equal(afterRaw, beforeRaw) || afterVersion != beforeVersion {
			t.Fatalf("Advance(B) from serving 2^26-1 changed object from %s (v%d) to %s (v%d)", beforeRaw, beforeVersion, afterRaw, afterVersion)
		}
		if got, err := r.object.Advance(t.Context(), "A"); err != nil || got != maxGeneration {
			t.Fatalf("Advance(A) same id at 2^26-1 = %d, %v; want %d", got, err, maxGeneration)
		}
		if n := uploads(r.server.Requests()); n != 0 {
			t.Fatalf("Advance(A) same id at 2^26-1 sent %d uploads, want none", n)
		}
	})
	t.Run("CreateAtExistingAtMaximum", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		from, stamp := maxGeneration-1, "serving:67108863:t:n"
		beforeVersion := r.put(t, rolegeneration.Body{Generation: maxGeneration, RecoveryID: "A", State: rolegeneration.Serving, From: &from, Stamp: &stamp})
		beforeRaw, _ := r.stored(t)
		if got, err := r.object.CreateAt(t.Context(), "B", 1); err != nil || got != maxGeneration {
			t.Fatalf("CreateAt(B, 1) on existing serving 2^26-1 = %d, %v; want %d", got, err, maxGeneration)
		}
		if afterRaw, afterVersion := r.stored(t); !bytes.Equal(afterRaw, beforeRaw) || afterVersion != beforeVersion {
			t.Fatalf("CreateAt(B, 1) changed object from %s (v%d) to %s (v%d)", beforeRaw, beforeVersion, afterRaw, afterVersion)
		}
	})
	for _, at := range []int64{1, maxGeneration} {
		t.Run("CreateAt"+strconv.FormatInt(at, 10), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if got, err := r.object.CreateAt(t.Context(), "A", at); err != nil || got != at {
				t.Fatalf("CreateAt(A, %d) = %d, %v; want %d", at, got, err, at)
			}
			raw, _ := r.stored(t)
			checkMovingBody(t, raw, at, "A")
		})
	}
	for _, at := range []int64{0, maxGeneration + 1} {
		t.Run("CreateAt"+strconv.FormatInt(at, 10)+"Refused", func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if got, err := r.object.CreateAt(t.Context(), "A", at); err == nil {
				t.Fatalf("CreateAt(A, %d) = %d, want a refusal", at, got)
			}
			if requests := r.server.Requests(); len(requests) != 0 {
				t.Fatalf("CreateAt(A, %d) made %v, want no request", at, requestLines(requests))
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEncodeWritesWhatDecodeReads(t *testing.T) {
	t.Parallel()
	from, stamp := int64(0), "serving:2:t:n"
	maxFrom, maxStamp := int64(67108863), "serving:67108863:t:n"
	for _, tc := range []struct {
		body rolegeneration.Body
		want string
	}{
		{moving(1, "A"), `{"generation":1,"recovery_id":"A","state":"moving","from":null,"stamp":null}`},
		{rolegeneration.Body{Generation: 2, RecoveryID: "r", State: rolegeneration.Serving, From: &from, Stamp: &stamp}, `{"generation":2,"recovery_id":"r","state":"serving","from":0,"stamp":"serving:2:t:n"}`},
		{rolegeneration.Body{Generation: 67108863, RecoveryID: "r", State: rolegeneration.Serving, From: &maxFrom, Stamp: &maxStamp}, `{"generation":67108863,"recovery_id":"r","state":"serving","from":67108863,"stamp":"serving:67108863:t:n"}`},
	} {
		raw, err := tc.body.Encode()
		if err != nil || string(raw) != tc.want {
			t.Errorf("Encode(%+v) = %s, %v; want %s", tc.body, raw, err, tc.want)
			continue
		}
		back, err := rolegeneration.Decode(raw)
		if err != nil {
			t.Errorf("Decode(%s): %v", raw, err)
			continue
		}
		again, err := back.Encode()
		if err != nil || !bytes.Equal(again, raw) {
			t.Errorf("Decode(%s) encodes again as %s, %v", raw, again, err)
		}
	}

	negative, pastMax, notUTF8 := int64(-1), int64(67108864), "\xff"
	for name, b := range map[string]rolegeneration.Body{
		"generation 0":                         moving(0, "A"),
		"generation 67108864":                  moving(67108864, "A"),
		"empty recovery id":                    moving(1, ""),
		"another state":                        {Generation: 1, RecoveryID: "A", State: "paused"},
		"negative from":                        {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, From: &negative},
		"from 67108864":                        {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, From: &pastMax},
		"recovery id not UTF-8":                moving(1, "\xff"),
		"stamp not UTF-8":                      {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, Stamp: &notUTF8},
		"over the read limit":                  moving(1, strings.Repeat("x", rolegeneration.MaxBodyBytes)),
		"JSON escaping exceeds the read limit": moving(1, strings.Repeat("<", rolegeneration.MaxBodyBytes/6)),
	} {
		if raw, err := b.Encode(); !errors.Is(err, rolegeneration.ErrWriteRefused) || errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Encode of a body with %s = %s, %v; want ErrWriteRefused and not ErrUnreadable", name, raw, err)
		}
	}
}

func TestBodiesOverTheReadLimitAreNeverWritten(t *testing.T) {
	t.Parallel()
	fits := strings.Repeat("x", rolegeneration.MaxBodyBytes-len(encode(t, moving(1, "x")))+1)
	over := fits + "x"
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, r rig)
		write   func(t *testing.T, r rig, recoveryID string) (int64, error)
		want    int64
	}{
		{
			name:    "CreateAt",
			prepare: func(*testing.T, rig) {},
			write: func(t *testing.T, r rig, recoveryID string) (int64, error) {
				return r.object.CreateAt(t.Context(), recoveryID, 1)
			},
			want: 1,
		},
		{
			name:    "Advance",
			prepare: func(t *testing.T, r rig) { r.put(t, moving(1, "A")) },
			write: func(t *testing.T, r rig, recoveryID string) (int64, error) {
				return r.object.Advance(t.Context(), recoveryID)
			},
			want: 2,
		},
	} {
		t.Run(c.name+" of a body that fits", func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			c.prepare(t, r)
			if got, err := c.write(t, r, fits); err != nil || got != c.want {
				t.Fatalf("%s with a %d-byte recovery id = %d, %v; want %d", c.name, len(fits), got, err, c.want)
			}
			if raw, _ := r.stored(t); len(raw) != rolegeneration.MaxBodyBytes {
				t.Fatalf("%s stored %d bytes, want exactly %d", c.name, len(raw), rolegeneration.MaxBodyBytes)
			}
			read, err := r.object.Read(t.Context())
			if err != nil {
				t.Fatalf("Read after %s: %v", c.name, err)
			}
			if read.Body.Generation != c.want || read.Body.RecoveryID != fits {
				t.Fatalf("Read after %s holds generation %d and a %d-byte recovery id, want %d and %d bytes",
					c.name, read.Body.Generation, len(read.Body.RecoveryID), c.want, len(fits))
			}
		})
		t.Run(c.name+" of a body one byte over", func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			c.prepare(t, r)
			before, beforeGeneration, existed := r.server.Get(testBucket, testName)
			n := len(r.server.Requests())
			if got, err := c.write(t, r, over); !errors.Is(err, rolegeneration.ErrWriteRefused) || errors.Is(err, rolegeneration.ErrUnreadable) {
				t.Fatalf("%s with a %d-byte recovery id = %d, %v; want ErrWriteRefused and not ErrUnreadable", c.name, len(over), got, err)
			}
			if attempts := uploads(r.server.Requests()[n:]); attempts != 0 {
				t.Errorf("%s sent %d uploads, want none: %v", c.name, attempts, r.requestsSince(n))
			}
			after, afterGeneration, exists := r.server.Get(testBucket, testName)
			if exists != existed || !bytes.Equal(after, before) || afterGeneration != beforeGeneration {
				t.Errorf("%s changed the object from %d bytes at object generation %d (present %t) to %d bytes at %d (present %t)",
					c.name, len(before), beforeGeneration, existed, len(after), afterGeneration, exists)
			}
		})
	}
}
