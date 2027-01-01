package logging

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog/dispatchlogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type resolved struct{ text string }

func (r resolved) LogValue() slog.Value {
	return slog.GroupValue(slog.String("text", r.text), slog.Any("error", errors.New(r.text)))
}

type stringer struct{ Text string }

func (s stringer) String() string { return "the text " + s.Text }

type textMarshaler struct{ text string }

func (m textMarshaler) MarshalText() ([]byte, error) { return []byte(m.text), nil }

type jsonMarshaler struct{ text string }

func (m jsonMarshaler) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"query": "a=<b>&" + m.text + "&c", "n": 1.5, "none": nil})
}

type everyByteEscaped struct{ text string }

func (m everyByteEscaped) MarshalJSON() ([]byte, error) {
	var out strings.Builder
	for i := range len(m.text) {
		fmt.Fprintf(&out, `\u%04x`, m.text[i])
	}
	return []byte(`"` + out.String() + `"`), nil
}

type slashEscapedBytes struct{ text string }

func (m slashEscapedBytes) MarshalJSON() ([]byte, error) {
	encoded := base64.StdEncoding.EncodeToString([]byte(m.text))
	return []byte(`"` + strings.ReplaceAll(encoded, "/", `\/`) + `"`), nil
}

type nested struct {
	Name  string
	Body  []byte
	Inner []map[string]any
}

var linePlaces = []struct {
	name string
	log  func(l *slog.Logger, text string)
}{
	{"the message", func(l *slog.Logger, text string) { l.Error(text) }},
	{"a string", func(l *slog.Logger, text string) { l.Error("a line", "text", text) }},
	{"an error", func(l *slog.Logger, text string) { l.Error("a line", "error", errors.New(text)) }},
	{"a wrapped error", func(l *slog.Logger, text string) {
		l.Error("a line", "error", fmt.Errorf("ask %q: %w", "a/b", errors.Join(errors.New(text), errors.New("second"))))
	}},
	{"a LogValuer", func(l *slog.Logger, text string) { l.Error("a line", "value", resolved{text}) }},
	{"a Stringer", func(l *slog.Logger, text string) { l.Error("a line", "value", stringer{text}) }},
	{"a TextMarshaler", func(l *slog.Logger, text string) { l.Error("a line", "value", textMarshaler{text}) }},
	{"a json.Marshaler that escapes HTML", func(l *slog.Logger, text string) { l.Error("a line", "value", jsonMarshaler{text}) }},
	{"a json.Marshaler that escapes every byte", func(l *slog.Logger, text string) { l.Error("a line", "value", everyByteEscaped{text}) }},
	{"bytes", func(l *slog.Logger, text string) { l.Error("a line", "value", []byte(text)) }},
	{"bytes whose base64 escapes its slash", func(l *slog.Logger, text string) { l.Error("a line", "value", slashEscapedBytes{"???" + text}) }},
	{"bytes whose base64 ends in a line break", func(l *slog.Logger, text string) {
		l.Error("a line", "value", base64.StdEncoding.EncodeToString([]byte(text))+"\r\n")
	}},
	{"bytes whose base64 is wrapped at 64 characters", func(l *slog.Logger, text string) {
		lines := slices.Chunk([]byte(base64.StdEncoding.EncodeToString([]byte(text))), 64)
		l.Error("a line", "value", string(bytes.Join(slices.Collect(lines), []byte("\n"))))
	}},
	{"a slice", func(l *slog.Logger, text string) { l.Error("a line", "value", []string{"first", text, "last"}) }},
	{"a map's value", func(l *slog.Logger, text string) {
		l.Error("a line", "value", map[string]string{"k": text, "z": "last"})
	}},
	{"a map's key", func(l *slog.Logger, text string) { l.Error("a line", "value", map[string]int{text: 1}) }},
	{"a struct", func(l *slog.Logger, text string) {
		l.Error("a line", "value", nested{Name: text, Body: []byte(text), Inner: []map[string]any{{"k": []any{text, 1, true}}}})
	}},
	{"a pointer to a struct", func(l *slog.Logger, text string) { l.Error("a line", "value", &nested{Name: text}) }},
	{"a group", func(l *slog.Logger, text string) {
		l.Error("a line", slog.Group("outer", slog.Group("inner", "text", text, "error", errors.New(text)), "n", 1))
	}},
	{"a group with no name", func(l *slog.Logger, text string) { l.Error("a line", slog.Group("", "text", text)) }},
	{"With", func(l *slog.Logger, text string) {
		l.With("text", text, "value", []string{text}).Error("a line", "n", 1)
	}},
	{"WithGroup", func(l *slog.Logger, text string) {
		l.WithGroup("outer").With("text", text).Error("a line", "error", errors.New(text))
	}},
}

func lineOf(t *testing.T, log func(*slog.Logger)) (raw string, members map[string]any) {
	t.Helper()
	var buf logtest.Buffer
	log(slog.New(NewCloudHandler(&buf)))
	raw = buf.String()
	if lines := dispatchlogtest.CloudLines(t, raw); len(lines) != 1 {
		t.Fatalf("the handler wrote %d lines, want one: %q", len(lines), raw)
	}
	if err := json.Unmarshal([]byte(raw), &members); err != nil {
		t.Fatalf("read the line %q: %v", raw, err)
	}
	delete(members, slog.TimeKey)
	return raw, members
}

func TestTheCloudHandlerMasksACredentialOfEveryFormInEveryPlaceOfALine(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		for _, place := range linePlaces {
			t.Run(planted.Name+" in "+place.name, func(t *testing.T) {
				t.Parallel()
				const before, after = `asked "x" with `, " and\nwas refused"
				raw, got := lineOf(t, func(l *slog.Logger) { place.log(l, before+planted.Text+after) })
				_, want := lineOf(t, func(l *slog.Logger) { place.log(l, before+credentialform.Mark+after) })
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the line holds %v\nwant %v, the same members with the credential masked", got, want)
				}
				if strings.Contains(raw, planted.Text) || strings.Contains(raw, base64.StdEncoding.EncodeToString([]byte(before+planted.Text+after))) {
					t.Errorf("the line holds the credential: %s", raw)
				}
			})
		}
	}
}

func TestALoggerOfAWriterMasksACredentialOfEveryForm(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		t.Run(planted.Name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			logger := NewWithWriter("test-machine", &output)
			for name, log := range map[string]func(text string){
				"Warn":        func(text string) { logger.Warn(text, slog.String("text", text)) },
				"DeliveryLog": func(text string) { logger.DeliveryLog(slog.LevelInfo, text, "session", text, "event", "delivered") },
				"Slog":        func(text string) { logger.Slog().Error(text, "error", errors.New(text)) },
			} {
				entry := func(text string) map[string]any {
					output.Reset()
					log(text)
					members := loggerEntry(t, &output)
					delete(members, slog.TimeKey)
					delete(members, "ts")
					return members
				}
				got, want := entry("asked with "+planted.Text+" once"), entry("asked with "+credentialform.Mark+" once")
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s writes %v\nwant %v, the same members with the credential masked", name, got, want)
				}
			}
		})
	}
}

func TestATextLineIsMaskedWhateverItsQuotationMarks(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		for _, line := range []string{
			"asked with %s once\n",
			"asked \"with %s once\n",
			"a \"quoted\" word, one \" alone and %s\n",
			"no newline behind %s",
			"%s\nand a second line\n",
		} {
			var output bytes.Buffer
			written := strings.Replace(line, "%s", planted.Text, 1)
			n, err := MaskText(&output).Write([]byte(written))
			if err != nil || n != len(written) {
				t.Errorf("%s in %q: Write answers %d, %v, want %d and no error", planted.Name, line, n, err, len(written))
			}
			if want := strings.Replace(line, "%s", credentialform.Mark, 1); output.String() != want {
				t.Errorf("%s in %q is written as %q, want %q", planted.Name, line, output.String(), want)
			}
		}
	}
	for _, ordinary := range append(slices.Clone(credentialformtest.Ordinary), "", "\n", `one " alone`) {
		var output bytes.Buffer
		if _, err := MaskText(&output).Write([]byte(ordinary)); err != nil || output.String() != ordinary {
			t.Errorf("%q holds no credential and is written as %q (%v)", ordinary, output.String(), err)
		}
	}
}

func TestATextLineOfAKeyThatIsCutKeepsItsNewline(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	logger := log.New(MaskText(&output), "", 0)
	logger.Print("the key is " + "-----BEGIN " + "RSA PRIVATE KEY-----\nNotASecret")
	logger.Print("the next line")
	if want := "the key is " + credentialform.Mark + "\nthe next line\n"; output.String() != want {
		t.Errorf("the log holds %q, want %q", output.String(), want)
	}
}

func TestTheCloudHandlerMasksACredentialInBytesWhoseBase64OpensAsAnotherDoes(t *testing.T) {
	t.Parallel()
	accessKeyID := strings.Join([]string{"AK", "IA", "NOTASECRET000000"}, "")
	opening, err := base64.StdEncoding.DecodeString(accessKeyID)
	if err != nil {
		t.Fatalf("the access key id is no base64, so no bytes are written as it: %v", err)
	}
	for _, planted := range credentialformtest.Planteds(t) {
		_, got := lineOf(t, func(l *slog.Logger) { l.Error("a line", "value", slices.Concat(opening, []byte(planted.Text))) })
		want, _ := credentialform.Mask(base64.StdEncoding.EncodeToString(slices.Concat(opening, []byte(credentialform.Mark))))
		if got["value"] != want {
			t.Errorf("bytes that open as an access key id in base64 and hold %s are written as %q, want %q", planted.Name, got["value"], want)
		}
	}
}

// A PEM block with no END line runs to the end of its own text, not of the line.
func TestAKeyThatItsTextCutsEndsWithItsText(t *testing.T) {
	t.Parallel()
	cut := strings.Join([]string{"-----BEGIN ", "PRIVATE KEY-----\n", "NotASecret"}, "")
	_, got := lineOf(t, func(l *slog.Logger) { l.Error("a line", "first", "key: "+cut, "second", "kept", "n", 1) })
	want := map[string]any{"severity": "ERROR", "message": "a line", "first": "key: " + credentialform.Mark, "second": "kept", "n": 1.0}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the line holds %v, want %v", got, want)
	}
}

var unmaskedTexts = append([]string{
	"", " ", `"quoted" and \ and /`, `C:\`, `ends in two \\`, "a<b>&c", "line\u2028separator\u2029", "\x00\x01\x1f\x7f", "bad utf-8 \xff\xfe end", "héllo 🙂", "tab\tnewline\nreturn\r",
	credentialform.Mark, "aGVsbG8gd29ybGQ=", "aGVsbG8gd29ybGQ", "database", `{"nested":"{\"json\":\"text\"}"}`,
}, credentialformtest.Ordinary...)

func TestTheCloudHandlerWritesALineWithNoCredentialAsSlogEncodesIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 9, 30, 15, 123456789, time.UTC)
	for _, text := range unmaskedTexts {
		for _, place := range linePlaces {
			var got, want logtest.Buffer
			place.log(slog.New(stamped{NewCloudHandler(&got), at}), text)
			place.log(slog.New(stamped{cloudHandler{Handler: slog.NewJSONHandler(&want, cloudOptions)}, at}), text)
			if got.String() != want.String() || got.Len() == 0 {
				t.Errorf("with %q in %s the handler wrote\n%s, want\n%s", text, place.name, got.String(), want.String())
			}
		}
	}
}

func TestACredentialChangesNoOtherByteOfItsLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 9, 30, 15, 0, time.UTC)
	log := func(l *slog.Logger, planted string) {
		attrs := []any{"error", errors.New("refused " + planted)}
		for i, text := range unmaskedTexts {
			attrs = append(attrs, fmt.Sprintf("s%d", i), text, fmt.Sprintf("v%d", i), jsonMarshaler{text})
		}
		l.Error("a line", attrs...)
	}
	for _, planted := range credentialformtest.Planteds(t) {
		var got, want logtest.Buffer
		log(slog.New(stamped{NewCloudHandler(&got), at}), planted.Text)
		log(slog.New(stamped{cloudHandler{Handler: slog.NewJSONHandler(&want, cloudOptions)}, at}), credentialform.Mark)
		if got.String() != want.String() {
			t.Errorf("with %s in it the line is\n%s, want\n%s", planted.Name, got.String(), want.String())
		}
	}
}
