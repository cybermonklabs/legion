package roleframe

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestTheRoleReadRefusesWhatJSONParseRefusesAtTheTopLevel(t *testing.T) {
	t.Parallel()
	const role = `"topic":"notifications.role.reader"`
	refused := []struct{ name, data string }{
		{"not an object", `["notifications.role.reader"]`},
		{"empty", ``},
		{"only whitespace", " \t\r\n"},
		{"a vertical tab before the object", "\v{" + role + "}"},
		{"a form feed before the object", "\f{" + role + "}"},
		{"null", `null`},
		{"a string with no end", `{"topic":"notifications.role.reader`},
		{"a key with no end", `{"top`},
		{"a key that is no string", `{topic:"notifications.role.reader"}`},
		{"a bad escape in a key", `{"top\qic":"notifications.role.reader"}`},
		{"a missing colon", `{"topic" "notifications.role.reader"}`},
		{"a missing comma", `{` + role + ` "role":"reader"}`},
		{"a missing value", `{"x":,` + role + `}`},
		{"a trailing comma", `{` + role + `,}`},
		{"an object with no end", `{` + role},
		{"an object cut after its brace", `{`},
		{"an object cut after a key", `{"topic"`},
		{"an object cut after a colon", `{"topic":`},
		{"an array with no end", `{` + role + `,"nested":[[1]}`},
		{"text after the object", `{` + role + `}x`},
		{"text after an empty object", `{}x`},
		{"a second object", `{` + role + `}{` + role + `}`},
	}
	for _, c := range refused {
		t.Run("refused: "+c.name, func(t *testing.T) {
			var parsed map[string]json.RawMessage
			if json.Unmarshal([]byte(c.data), &parsed) == nil && parsed != nil {
				t.Fatalf("encoding/json reads %q as an object; each case must be no JSON object, or an object JSON.parse refuses too", c.data)
			}
			if _, err := Read([]byte(c.data)); !errors.Is(err, ErrUnreadable) {
				t.Errorf("Read(%q) answers %v; want ErrUnreadable", c.data, err)
			}
		})
	}

	read := []struct{ name, data string }{
		{"whitespace around the object", " \t\r\n{" + role + "} \n"},
		{"one byte order mark", "\xef\xbb\xbf{" + role + "}"},
		{"brackets, commas and an escaped quote in a string before the topic", `{"payload":"]},{\"[","topic":"notifications.role.reader"}`},
		{"an escaped backslash ending a string before the topic", `{"payload":"a\\",` + role + `}`},
		{"a nested object that holds another topic", `{"meta":{"topic":"notifications.agent.ses_x"},` + role + `}`},
		{"a value nested 100,000 deep", `{"nested":` + strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000) + `,` + role + `}`},
		{"the last of a repeated key", `{"topic":"notifications.agent.ses_x",` + role + `}`},
		{"an escaped key", `{"top\u0069c":"notifications.role.reader"}`},
	}
	for _, c := range read {
		t.Run("read: "+c.name, func(t *testing.T) {
			frame, err := Read([]byte(c.data))
			if err != nil || frame.Role != "reader" {
				t.Errorf("Read answers role %q and %v; want role reader", frame.Role, err)
			}
		})
	}
}

func TestReadNamesTheRoleOfAFrameItRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, data, role string }{
		{"a role topic", `{"topic":"notifications.role.reader","original_copy":null}`, "reader"},
		{"an original copy before the role topic", `{"original_copy":{"sequence":17},"topic":"notifications.role.reader"}`, "reader"},
		{"a role mark under a direct topic", `{"topic":"notifications.agent.ses_x","role":"reader","original_copy":7}`, "reader"},
		{"a direct message", `{"topic":"notifications.agent.ses_x","original_copy":null}`, ""},
		{"a topic that is no string", `{"topic":7,"original_copy":null}`, ""},
		{"a role topic before a value with no end", `{"topic":"notifications.role.reader","payload":"cut`, "reader"},
		{"a role mark before a key with no value", `{"topic":"notifications.agent.ses_x","role":"reader","payload":`, "reader"},
		{"the last role topic before a value with no end", `{"topic":"notifications.role.former","topic":"notifications.role.reader","payload":"cut`, "reader"},
		{"a role topic before text after the object", `{"topic":"notifications.role.reader"}x`, "reader"},
		{"a direct topic before a value with no end", `{"topic":"notifications.agent.ses_x","payload":"cut`, ""},
		{"a role topic with no end", `{"topic":"notifications.role.reader`, ""},
		{"a missing comma before the role topic", `{"payload":"cut" "topic":"notifications.role.reader"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			frame, err := Read([]byte(c.data))
			if !errors.Is(err, ErrUnreadable) || frame.Role != c.role {
				t.Errorf("Read(%s) answers role %q and %v; want role %q and ErrUnreadable", c.data, frame.Role, err, c.role)
			}
		})
	}
}

func TestTheEnvelopeReadTakesAWholeNumberAndNoStringHoldingOne(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, data string) (int64, string) {
		t.Helper()
		frame, err := Read([]byte(data))
		if err != nil {
			t.Fatalf("Read(%q): %v", data, err)
		}
		item := frame.Envelope()
		expires := "none"
		if item.ExpiresAt != nil {
			expires = strconv.FormatInt(*item.ExpiresAt, 10)
		}
		return item.IssuedAt, expires
	}
	t.Run("a whole number, and one written with a zero fraction, is read", func(t *testing.T) {
		issued, expires := read(t, `{"topic":"notifications.role.reader","issued_at":1795191371979.0,"expires_at":7}`)
		if issued != 1795191371979 || expires != "7" {
			t.Errorf("envelope reads issued_at %d and expires_at %s; want 1795191371979 and 7", issued, expires)
		}
	})
	t.Run("a string that holds a number is left out", func(t *testing.T) {
		issued, expires := read(t, `{"topic":"notifications.role.reader","issued_at":"1795191371979","expires_at":"7"}`)
		if issued != 0 || expires != "none" {
			t.Errorf("envelope reads issued_at %d and expires_at %s; want 0 and none, as encoding/json reads neither", issued, expires)
		}
	})
}

func TestTheWholeEnvelopeReadRefusesWhatTheEnvelopeReadLeavesOut(t *testing.T) {
	t.Parallel()
	const role = `"topic":"notifications.role.reader","event_id":"evt-1"`
	for _, c := range []struct{ name, data, names string }{
		{"an event id that is a number", `{"topic":"notifications.role.reader","event_id":4626}`, "event_id"},
		{"a role mark that is no string under a role topic", `{` + role + `,"role":4626}`, "role"},
		{"an issue time with a fraction", `{` + role + `,"issued_at":4626.5}`, "issued_at"},
		{"an issue time past int64", `{` + role + `,"issued_at":46264626464626464626}`, "issued_at"},
		{"an expiry that is a string", `{` + role + `,"expires_at":"4626"}`, "expires_at"},
		{"an original copy that is null", `{` + role + `,"original_copy":null,"payload":"4626"}`, "original_copy"},
		{"an unknown field whose value is no JSON", `{` + role + `,"meta":{4626}}`, "JSON"},
		{"a payload that is not UTF-8", `{` + role + `,"payload":"4626` + "\xff" + `"}`, "JSON"},
	} {
		t.Run(c.name, func(t *testing.T) {
			frame, _ := Read([]byte(c.data))
			if frame.Role != "reader" {
				t.Fatalf("Read(%q) answers role %q; want role reader", c.data, frame.Role)
			}
			item, err := frame.WholeEnvelope()
			if !errors.Is(err, ErrUnreadable) || item.Topic != "" {
				t.Fatalf("WholeEnvelope of %q = %+v, %v; want no envelope and ErrUnreadable", c.data, item, err)
			}
			if text := err.Error(); !strings.Contains(text, c.names) || strings.Contains(text, "4626") {
				t.Errorf("WholeEnvelope's error is %q; want it to name %s and hold no value of the frame", text, c.names)
			}
		})
	}

	t.Run("a whole number written with a zero fraction, a null and an unknown field are read", func(t *testing.T) {
		frame, err := Read([]byte("\xef\xbb\xbf {" + role + `,"issued_at":1795191371979.0,"expires_at":null,"meta":{"event_id":7}} `))
		if err != nil {
			t.Fatal(err)
		}
		item, err := frame.WholeEnvelope()
		if err != nil || item.EventID != "evt-1" || item.IssuedAt != 1795191371979 || item.ExpiresAt != nil {
			t.Errorf("WholeEnvelope = %+v, %v; want event evt-1 issued at 1795191371979 with no expiry", item, err)
		}
	})
}

const roleFrameErrorBound = 256

func TestAnUnreadableRoleFrameIsNamedInAFewDozenBytes(t *testing.T) {
	t.Parallel()
	nested := strings.Repeat("[", 4<<20) + strings.Repeat("]", 4<<20)
	key := strings.Repeat("k", 1<<20)
	invalid32, invalid1M := strings.Repeat("\xff", 32), strings.Repeat("\xff", 1<<20)
	control32 := strings.Repeat("\x01\x1f", 16)
	for _, c := range []struct{ name, data, names string }{
		{"an 8 MiB nested topic", `{"topic":` + nested + `}`, "its topic is a JSON array, not a string"},
		{"an 8 MiB nested role mark under a topic that names no role", `{"topic":"notifications.agent.ses_x","role":` + nested + `}`, "its role is a JSON array, not a string"},
		{"a topic that is a 1 MiB number", `{"topic":` + strings.Repeat("7", 1<<20) + `}`, "its topic is a JSON number, not a string"},
		{"a topic that is a 1 MiB string with a bad escape", `{"topic":"` + key + `\q"}`, "its topic is a JSON string that does not decode"},
		{"a 1 MiB key with no colon", `{"` + key + `" 1}`, "has no colon after it"},
		{"a 1 MiB key with a bad escape", `{"` + key + `\q":1}`, "holds a bad escape"},
		{"a 1 MiB key with no value", `{"` + key + `":}`, "it is missing"},
		{"a key of 32 0xff bytes with no colon", `{"` + invalid32 + `" 1}`, "has no colon after it"},
		{"a key of 32 0xff bytes with a bad escape", `{"` + invalid32 + `\q":1}`, "holds a bad escape"},
		{"a key of 32 0xff bytes whose value has no end", `{"` + invalid32 + `":[`, "an object or array has no end"},
		{"a key of 1 MiB 0xff bytes with no colon", `{"` + invalid1M + `" 1}`, "has no colon after it"},
		{"a key of 1 MiB 0xff bytes whose value has no end", `{"` + invalid1M + `":[`, "an object or array has no end"},
		{"a key of 32 control bytes with no colon", `{"` + control32 + `" 1}`, "has no colon after it"},
		{"a key of 32 control bytes whose value has no end", `{"` + control32 + `":[`, "an object or array has no end"},
		{"a key of 32 0xff bytes whose value is a string with no end", `{"` + invalid32 + `":"abc`, "has no end"},
		{"a key of 1 MiB 0xff bytes whose value is a string with no end", `{"` + invalid1M + `":"abc`, "has no end"},
		{"a key of 1 MiB control bytes whose value is a string with no end", `{"` + strings.Repeat("\x01", 1<<20) + `":"abc`, "has no end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Read([]byte(c.data))
			if !errors.Is(err, ErrUnreadable) {
				t.Fatalf("Read answers %.200v; want ErrUnreadable", err)
			}
			if text := err.Error(); len(text) > roleFrameErrorBound || !strings.Contains(text, c.names) {
				t.Errorf("Read's error is %d bytes, starting %.200q; want at most %d bytes, naming %q", len(text), text, roleFrameErrorBound, c.names)
			}
		})
	}
}

func TestAKeyWithEscapesNamesAFieldAsEncodingJSONReadsIt(t *testing.T) {
	t.Parallel()
	tokens := []string{
		`"topic"`, `"top\u0069c"`, `"\u0074\u006f\u0070\u0069\u0063"`, `"\u0074OPIC"`, `"top\u0049c"`, `"topi\u0063 "`,
		`"topic\u0000"`, `"top\u0130c"`, `"\u0174opic"`, `"\ud835\udcc9opic"`, `"t\/opic"`, `"ro\u006ce"`, `"r\u006Fle"`,
		`"role\n"`, `"event\u005fid"`, `"event_\u0069d"`, `"event\\_id"`, `"\"role\""`, `"top\u0069c\u0069"`, `""`,
	}
	refused := []string{`"top\qic"`, `"top\u00g9c"`, `"top\u006"`, `"top\U0069c"`, "\"top\\u0069c\x01\"", "\"\x1f\\n\""}
	for _, token := range append(slices.Clone(tokens), refused...) {
		if got, want := jsonStringTextValid([]byte(token[1:len(token)-1])), json.Valid([]byte(token)); got != want {
			t.Errorf("jsonStringTextValid takes the key %q: %t; encoding/json takes it: %t", token, got, want)
		}
	}
	for _, token := range tokens {
		var decoded string
		if err := json.Unmarshal([]byte(token), &decoded); err != nil {
			t.Fatalf("encoding/json refuses the key %s: %v", token, err)
		}
		for _, name := range []string{"topic", "role", "event_id"} {
			if got := KeyNames([]byte(token), name); got != (decoded == name) {
				t.Errorf("KeyNames(%s, %q) = %t; encoding/json reads the key as %q", token, name, got, decoded)
			}
		}
	}
}
