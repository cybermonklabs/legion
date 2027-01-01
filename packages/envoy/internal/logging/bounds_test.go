package logging

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
)

func TestALineHoldsABoundedMaskedPartOfALongValue(t *testing.T) {
	t.Parallel()
	const long = 1 << 20
	planted := credentialformtest.Planteds(t)[0].Text
	head := strings.Repeat("a", textBytes-len(" "+credentialform.Mark))
	text := head + " " + planted + " " + strings.Repeat("b", long)
	kept := fmt.Sprintf("%s %s… (%d bytes)", head, credentialform.Mark, len(text))
	short := strings.Repeat("t", 97)
	listed := listBytes / (len(short) + len(`"",`))
	type row struct{ Topic string }
	tail := " " + strings.Repeat("b", long)
	longKey := strings.Replace(credentialformtest.Named(t, "a PEM private key").Text, "NotASecret\n", strings.Repeat("NotASecret\n", 1000), 1)
	hidden := []byte(planted + tail)
	encoded := fmt.Sprintf("… (%d bytes)", base64.StdEncoding.EncodedLen(len(hidden)))
	behind := base64.StdEncoding.EncodeToString([]byte(planted+"!!")) + "AKIA" + strings.Repeat("Z", textBytes)
	numbered := map[string]int{}
	for i := range 10_000 {
		numbered[fmt.Sprintf("key-%05d", i)] = i
	}
	manyBytes := map[string][]byte{}
	for i := range 48 {
		manyBytes[fmt.Sprintf("part-%02d", i)] = []byte(planted + tail[:1000])
	}
	typeAndLength := func(value any) string {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%T… (%d bytes)", value, len(encoded))
	}
	for name, value := range map[string]struct{ logged, want any }{
		"a text":                   {text, kept},
		"an error":                 {errors.New(text), kept},
		"a value of a type":        {[]row{{planted + tail}}, []any{map[string]any{"Topic": credentialform.Mark + tail[:textBytes-len(credentialform.Mark)] + fmt.Sprintf("… (%d bytes)", len(planted+tail))}}},
		"a list of numbers":        {slices.Repeat([]int{1234567}, 10_000), append(slices.Repeat([]any{1234567.0}, listBytes/len("1234567,")), fmt.Sprintf("… and %d more", 10_000-listBytes/len("1234567,")))},
		"base64 of a token":        {base64.StdEncoding.EncodeToString(hidden), encoded},
		"base64 with a key id":     {behind, fmt.Sprintf("… (%d bytes)", len(behind))},
		"bytes of a token":         {hidden, encoded},
		"a type's bytes":           {struct{ Body []byte }{hidden}, map[string]any{"Body": encoded}},
		"a long private key":       {longKey, credentialform.Mark},
		"a value of many keys":     {numbered, typeAndLength(numbered)},
		"many bytes of a token":    {manyBytes, typeAndLength(manyBytes)},
		"an error of JSON":         {jsonError{text}, map[string]any{"text": kept}},
		"JSON that panics":         {panickingJSON{}, "!PANIC: no JSON"},
		"a list of one text":       {[]string{text}, []any{kept}},
		"a list of short texts":    {slices.Repeat([]string{short}, 10_000), append(slices.Repeat([]any{short}, listed), fmt.Sprintf("… and %d more", 10_000-listed))},
		"a list of long texts":     {slices.Repeat([]string{text}, 4), []any{kept, kept, kept, "… and 1 more"}},
		"a list of one long entry": {[]string{strings.Repeat("\x00", textBytes), "b"}, []any{"… and 2 more"}},
		"a list of ampersands":     {[]string{strings.Repeat("&", 3000), "b"}, []any{strings.Repeat("&", 3000), "b"}},
		"a type of ampersands":     {[]row{{strings.Repeat("&", 3000)}, {strings.Repeat("<", 3000)}}, []any{map[string]any{"Topic": strings.Repeat("&", 3000)}, map[string]any{"Topic": strings.Repeat("<", 3000)}}},
		"a list of nothing":        {slices.Repeat([]string{""}, 1<<20), append(slices.Repeat([]any{""}, listBytes/len(`"",`)), fmt.Sprintf("… and %d more", 1<<20-listBytes/len(`"",`)))},
		"an empty list":            {[]string{}, []any{}},
		"no list":                  {[]string(nil), nil},
		"no error":                 {(*missingError)(nil), "<nil>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			NewWithWriter("test-machine", &output).Info("a line", slog.Any("value", value.logged))
			if got := loggerEntry(t, &output)["value"]; !reflect.DeepEqual(got, value.want) {
				t.Errorf("the line holds %.300q; want %.300q", fmt.Sprint(got), fmt.Sprint(value.want))
			}
		})
	}
}

type missingError struct{ text string }

func (e *missingError) Error() string { return e.text }

type jsonError struct{ text string }

func (e jsonError) Error() string { return e.text }

func (e jsonError) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"text": e.text})
}

type panickingJSON struct{}

func (panickingJSON) MarshalJSON() ([]byte, error) { panic("no JSON") }

func TestALineOfTextIsReadToItsBoundAlone(t *testing.T) {
	t.Parallel()
	planted := credentialformtest.Planteds(t)[0].Text
	head := strings.Repeat("a", listBytes-len(" "+credentialform.Mark))
	line := head + " " + planted + " " + strings.Repeat("b", 1<<20)
	var output bytes.Buffer
	written, err := io.WriteString(MaskText(&output), line+"\n")
	want := fmt.Sprintf("%s %s… (%d bytes)\n", head, credentialform.Mark, len(line))
	if output.String() != want || written != len(line)+1 || err != nil {
		t.Errorf("a line of %d bytes is written as %d bytes, %.200q; want %d bytes", len(line), output.Len(), output.String(), len(want))
	}
}
