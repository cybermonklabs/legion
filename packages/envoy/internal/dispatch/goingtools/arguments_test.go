package goingtools

import (
	"encoding/json"
	"strings"
	"testing"
)

func decoded(t *testing.T, raw string) Arguments {
	t.Helper()
	args, err := DecodeArguments([]byte(raw))
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return args
}

func TestAnArgumentPicksARouteOnlyByAValueThatItsGuardTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		call  string
		guard Guard
		want  bool
	}{
		{`{"pick":true}`, GuardTrue{}, true},
		{`{"pick":false}`, GuardTrue{}, false},
		{`{"pick":"true"}`, GuardTrue{}, false},
		{`{"pick":null}`, GuardTrue{}, false},
		{`{}`, GuardTrue{}, false},
		{`{"pick":"re\u0073olved"}`, GuardResolved{}, true},
		{`{"pick":"resolved","pick":"retracted"}`, GuardResolved{}, false},
		{`{"pick":"resolved","pick":"retracted"}`, GuardRetracted{}, true},
		{`{"pick":["resolved"]}`, GuardResolved{}, false},
		{`{"pick":null}`, GuardResolved{}, false},
		{`{"pick":""}`, nil, true},
		{`{"pick":false}`, nil, true},
		{`{"pick":null}`, nil, false},
		{`{"other":true}`, nil, false},
	} {
		if picks := decoded(t, tc.call).Picks("pick", tc.guard); picks != tc.want {
			t.Errorf("%s with the guard %v picks its route: %t; want %t", tc.call, tc.guard, picks, tc.want)
		}
	}
}

func TestACallIsReadAsEncodingJSONReadsItsFloat64s(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"n":1.0}`, `{"n":1e0}`, `{"n":-0}`, `{"n":9007199254740993}`, `{"n":1e-999}`, `{"n":1.7976931348623157e308}`,
		`{"n":"1"}`, `{"n":null}`, `{"n":[1]}`, `{"n":2,"n":1}`, `{"n":"1e999"}`,
		`{"n":1e999}`, `{"n":1e999,"n":1}`, `{"n":1,"m":{"list":[0,-1e400]}}`, `{"n":1e}`, `null`, `[1]`, `1e999`, `{"n":1} {}`, ``,
	} {
		var want map[string]any
		taken := json.Unmarshal([]byte(raw), &want) == nil && want != nil
		args, err := DecodeArguments([]byte(raw))
		if read := err == nil && json.Unmarshal([]byte(raw), new(any)) == nil; read != taken {
			t.Errorf("%s is read: %t; encoding/json reads it: %t", raw, read, taken)
			continue
		}
		wanted, named := want["n"].(float64)
		if number, held := args.Number("n"); taken && (held != named || number != wanted) {
			t.Errorf("the n of %s is %v, %t; want %v, %t", raw, number, held, wanted, named)
		}
	}
}

func TestThePartsOfAnArgumentKeepTheirSpelling(t *testing.T) {
	t.Parallel()
	args := decoded(t, ` {"list":[1e3, null, {"b":2, "a":"\u003c"}], "object":{"z":null,"n":1.00,"n":{"y":1,"x":[ ]}}, "text":"\/"} `)
	items, list := ArgumentList[json.RawMessage](args["list"])
	object, held := ArgumentObject(args["object"])
	if !list || !held {
		t.Fatalf("list %t and object %t of %s; want both", list, held, args.JSON())
	}
	if array := ArgumentArray(items...); len(items) != 3 || string(array) != string(args["list"]) || string(array) != `[1e3,null,{"a":"\u003c","b":2}]` {
		t.Errorf("the list %s is written %s", args["list"], array)
	}
	if _, named := object["z"]; !named || object.Given("z") || !object.Given("n") || string(object.JSON()) != `{"n":{"x":[],"y":1},"z":null}` {
		t.Errorf("the object %s is written %s", args["object"], object.JSON())
	}
	object["z"] = json.RawMessage(`"changed"`)
	want, err := json.Marshal(args)
	if err != nil || string(args.JSON()) != string(want) || args.Text("text") != "/" {
		t.Errorf("the call is written %s; want %s (%v)", args.JSON(), want, err)
	}
}

func TestANestedArgumentKeepsItsSpelling(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ input, want string }{
		{`{"z":{"x":1,"x":2,"a":[],"o":{}},"s":"<>&\u2028\u2029\b\f\n\r\t\ud800","n":[1E+03,-0,1.00,1e999]}`, `{"n":[1E+03,-0,1.00,1e999],"s":"\u003c\u003e\u0026\u2028\u2029\b\f\n\r\t�","z":{"a":[],"o":{},"x":2}}`},
		{`{"same":{"x":1},"same":{"y":2},"nested":{"same":{"x":1},"same":{"y":2}}}`, `{"nested":{"same":{"y":2}},"same":{"y":2}}`},
		{`{"names":{"𐀀":1,"` + "\ue000" + `":2,"<":3},"utf8":"` + string([]byte{0xff}) + `"}`, `{"names":{"\u003c":3,"` + "\ue000" + `":2,"𐀀":1},"utf8":"�"}`},
	} {
		args, err := DecodeArguments([]byte(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("arguments = %s; want %s", got, tc.want)
		}
	}
}

func TestAnArgumentNestedDeepIsRead(t *testing.T) {
	t.Parallel()
	input := `{"a":` + strings.Repeat("[", 9000) + "0" + strings.Repeat("]", 9000) + "}"
	args, err := DecodeArguments([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(args)
	if err != nil || string(got) != input {
		t.Fatalf("deep argument changed: length %d, %v", len(got), err)
	}
}
