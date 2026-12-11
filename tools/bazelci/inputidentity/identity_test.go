package inputidentity

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// These canonical bytes and digests were produced by the Python encoder, before its removal,
// from exactly the JSON text in value. Decode with UseNumber, as the command does.
func TestPythonFixtures(t *testing.T) {
	for _, c := range []struct {
		name, value, canonical, identity string
	}{
		{"null", `null`, `null`, "v1:sha256:74234e98afe7498fb5daf1f36ac2d78acc339464f950703b8c019892f982b90b"},
		{"empty object", `{}`, `{}`, "v1:sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
		{"empty list", `[]`, `[]`, "v1:sha256:4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945"},
		{
			"booleans null and exact integer", `{"z":true,"a":[false,null,-1,9007199254740993]}`,
			`{"a":[false,null,-1,9007199254740993],"z":true}`,
			"v1:sha256:c4ddedcc30f7fe128176322e3652c7498de4fe8e2c72db3940a0d230bd2d2886",
		},
		{
			"ASCII controls DEL Unicode and non-HTML escaping",
			`{"strings":"<>&/\b\f\n\r\t\u0000\u001f\u007f caf\u00e9 \u03a9 \ud83d\ude00 \\ \"","\ud83d\ude00":"astral","\ue000":"bmp"}`,
			`{"strings":"<>&/\b\f\n\r\t\u0000\u001f\u007f caf\u00e9 \u03a9 \ud83d\ude00 \\ \"","\ue000":"bmp","\ud83d\ude00":"astral"}`,
			"v1:sha256:aacd96311ab7a2a9783ce55933cb9edea1096712cf13c46cea3896af91c920fd",
		},
		{
			"float boundaries", `{"numbers":[0,1.0,-0.0,1e-07,1e-06,1e+16,1e+20,1e+21,1.2345678901234567]}`,
			`{"numbers":[0,1.0,-0.0,1e-07,1e-06,1e+16,1e+20,1e+21,1.2345678901234567]}`,
			"v1:sha256:285cd7547cccf4cd92e328e07f49fbe258b21f4165d872ee6b9e42e108571f95",
		},
		{
			"integer float range precision and normalization",
			`[0.0001,1e-05,0.00001234,1e15,1E15,9999999999999998.0,1e16,123456789012345680000,5e-324,1.7976931348623157e308,1e400,-1e400,-1e-400,-0,1E2,2.5e-05,0.1,100,-100,12345678901234567890123,1.5e300,-2.5E-7,0e0]`,
			`[0.0001,1e-05,1.234e-05,1000000000000000.0,1000000000000000.0,9999999999999998.0,1e+16,123456789012345680000,5e-324,1.7976931348623157e+308,Infinity,-Infinity,-0.0,0,100.0,2.5e-05,0.1,100,-100,12345678901234567890123,1.5e+300,-2.5e-07,0.0]`,
			"v1:sha256:0b94b6eaa6f11d3b5230b8aeef88cd83305e8ff708f700400f7bd399a25e94fe",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			decoder := json.NewDecoder(strings.NewReader(c.value))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err != nil {
				t.Fatal(err)
			}
			assertEncoding(t, value, c.canonical, c.identity)
		})
	}
}

func assertEncoding(t *testing.T, value any, canonical, identity string) {
	t.Helper()
	got, err := Canonical(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != canonical {
		t.Errorf("canonical:\n got %s\nwant %s", got, canonical)
	}
	key, err := Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	if key != identity {
		t.Errorf("identity %s, want %s", key, identity)
	}
}

func TestNativeValuesAndSortedNestedMaps(t *testing.T) {
	value := map[string]any{
		"z": map[string]string{"b": "<&>", "a": "\u2028\u2029"},
		"a": []any{int64(9007199254740993), []string{"café", "😀"}, map[string]any{}, []any{}, nil, false, true, 1, 1.0, math.Copysign(0, -1)},
	}
	got, err := Canonical(value)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":[9007199254740993,["caf\u00e9","\ud83d\ude00"],{},[],null,false,true,1,1.0,-0.0],"z":{"a":"\u2028\u2029","b":"<&>"}}`
	if string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestEveryASCIICharacter(t *testing.T) {
	var value strings.Builder
	for c := range 128 {
		value.WriteByte(byte(c))
	}
	got, err := Canonical(value.String())
	if err != nil {
		t.Fatal(err)
	}
	want := `"\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\b\t\n\u000b\f\r\u000e\u000f\u0010\u0011\u0012\u0013\u0014\u0015\u0016\u0017\u0018\u0019\u001a\u001b\u001c\u001d\u001e\u001f !\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_` + "`" + `abcdefghijklmnopqrstuvwxyz{|}~\u007f"`
	if string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestFileNamesWithSurrogateescape(t *testing.T) {
	// The Python fixture used os.fsdecode on these bytes, then canonical and identity.
	value := map[string]any{
		"a\xff": "\xed\xa0\x80", "a\ue000": 2, "aé": 3, "a😀": 4, "a\x80": 5, "a\ufffd": 6,
	}
	assertEncoding(t, value,
		`{"a\u00e9":3,"a\udc80":5,"a\udcff":"\udced\udca0\udc80","a\ue000":2,"a\ufffd":6,"a\ud83d\ude00":4}`,
		"v1:sha256:01f9d75a25934e2679fe5fa68b5c17c4a9dde552da06bfbd557aa7cea0ebbdac")
}

func TestNilAndEmptyValuesStayDistinct(t *testing.T) {
	for _, c := range []struct {
		value any
		want  string
	}{
		{([]any)(nil), "null"}, {[]any{}, "[]"}, {([]string)(nil), "null"}, {[]string{}, "[]"},
		{(map[string]any)(nil), "null"}, {map[string]any{}, "{}"},
		{(map[string]string)(nil), "null"}, {map[string]string{}, "{}"},
	} {
		got, err := Canonical(c.value)
		if err != nil || string(got) != c.want {
			t.Errorf("Canonical(%#v) = %s, %v; want %s", c.value, got, err, c.want)
		}
	}
}

func TestNonFiniteNativeFloats(t *testing.T) {
	got, err := Canonical([]any{math.NaN(), math.Inf(1), math.Inf(-1)})
	if err != nil || string(got) != "[NaN,Infinity,-Infinity]" {
		t.Errorf("got %s, %v", got, err)
	}
}

func TestUnsupportedValuesAndInvalidNumbersFail(t *testing.T) {
	for _, value := range []any{struct{}{}, make(chan int), json.Number(""), json.Number("+1"), json.Number("01"), json.Number("-"), json.Number("1."), json.Number("1e"), json.Number("1e+"), json.Number("1x"), json.Number("1 "), json.Number("[]")} {
		if _, err := Canonical(value); err == nil {
			t.Errorf("Canonical(%#v) accepted invalid input", value)
		}
		if _, err := Identity(value); err == nil {
			t.Errorf("Identity(%#v) accepted invalid input", value)
		}
	}
}
