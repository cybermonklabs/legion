package logging

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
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
	opening, tail := `[{"Topic":"`+credentialform.Mark, " "+strings.Repeat("b", long)
	for name, value := range map[string]struct{ logged, want any }{
		"a text":                {text, kept},
		"an error":              {errors.New(text), kept},
		"a value of a type":     {[]row{{planted + tail}}, opening + tail[:textBytes-len(opening)] + fmt.Sprintf("… (%d bytes)", len(planted+tail)+len(`[{"Topic":""}]`))},
		"a list of one text":    {[]string{text}, []any{kept}},
		"a list of short texts": {slices.Repeat([]string{short}, 10_000), append(slices.Repeat([]any{short}, listed), fmt.Sprintf("… and %d more", 10_000-listed))},
		"a list of long texts":  {slices.Repeat([]string{text}, 4), []any{kept, "… and 3 more"}},
		"a list of nothing":     {slices.Repeat([]string{""}, 1<<20), append(slices.Repeat([]any{""}, listBytes/len(`"",`)), fmt.Sprintf("… and %d more", 1<<20-listBytes/len(`"",`)))},
		"an empty list":         {[]string{}, []any{}},
		"no list":               {[]string(nil), nil},
		"no error":              {(*missingError)(nil), "<nil>"},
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
