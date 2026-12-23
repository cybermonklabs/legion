package transform

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type parseOnlyBridge struct {
	specBridge
	parse func([]tsbridge.File) ([]tsbridge.Parsed, error)
}

func (b parseOnlyBridge) Parse(_ context.Context, files []tsbridge.File) ([]tsbridge.Parsed, error) {
	return b.parse(files)
}

func WithTestParser(ctx context.Context, parse func([]tsbridge.File) ([]tsbridge.Parsed, error)) context.Context {
	return context.WithValue(ctx, specBridgeKey{}, parseOnlyBridge{parse: parse})
}

// The tests of the specifier pass that need its unexported names. They are in package transform,
// and so use nothing of internal/testrepo, which imports this package.

// The depth at which TypeScript's parser runs out of stack goes down within one Bun process, so a
// later parse of a file can answer TooDeep where the read step's parse read the file to its end.
// parseAgain then refuses the file as the read step refuses one it finds too deep, returns no
// error, and gives back the files that go on without it: the files before and after it in the
// call keep their answers. No file gets that answer on every run, so the test answers the later
// parse in the bridge's place, as the bridge answers a file too deep.
func TestParseAgainRefusesAFileALaterParseFindsTooDeep(t *testing.T) {
	const src, deep = `import "./d";` + "\n", "src/b.ts"
	spec := tsbridge.Specifier{Start: 7, End: 12, Form: tsbridge.FormImport, Text: `"./d"`, Quote: `"`, Value: "./d", Modes: []tsbridge.Mode{}}
	files := []gitx.Entry{{Path: "src/a.ts", OID: "1"}, {Path: deep, OID: "1"}, {Path: "src/c.ts", OID: "1"}}
	// read is what the read step gives three files whose parse, at no place, read the specifier.
	read := readFiles(files, map[string][]byte{"1": []byte(src)})
	for i, f := range files {
		var err error
		if read[i].cases, read[i].refusal, err = specCases(f.Path, read[i].src, []tsbridge.Specifier{spec}); err != nil || read[i].refusal != nil {
			t.Fatalf("the read step of %s gave the refusal %v and the error %v, want its specifier", f.Path, read[i].refusal, err)
		}
	}
	places := func(i int) []tsbridge.Place {
		return []tsbridge.Place{inTree: {Root: "/skeleton", Importer: files[i].Path}}
	}
	parse := func(_ context.Context, asked []tsbridge.File) ([]tsbridge.Parsed, error) {
		parsed := make([]tsbridge.Parsed, len(asked))
		for k, f := range asked {
			if f.Path == deep {
				parsed[k] = tsbridge.Parsed{Specifiers: []tsbridge.Specifier{}, Diagnostics: []tsbridge.Diagnostic{}, TooDeep: true}
				continue
			}
			again := spec
			again.Modes = []tsbridge.Mode{tsbridge.ModeESNext}
			parsed[k] = tsbridge.Parsed{Specifiers: []tsbridge.Specifier{again}, Diagnostics: []tsbridge.Diagnostic{}}
		}
		return parsed, nil
	}

	kept, err := parseAgain(t.Context(), parse, files, read, []int{0, 1, 2}, places)
	if err != nil {
		t.Fatalf("parseAgain = %v, want no error and the refusal of %s, which the later parse found too deep", err, deep)
	}
	if got := read[1].refusal; got == nil || got.Kind != "unscanned-module" || got.Subject != refuse.Path(deep) ||
		!strings.Contains(got.Reason, "TypeScript's parser ran out of stack") || strings.TrimSpace(got.Next) == "" {
		t.Errorf("%s got the refusal %+v, want unscanned-module naming it, for the parser running out of stack, with a next step", deep, got)
	}
	if !slices.Equal(kept, []int{0, 2}) {
		t.Fatalf("parseAgain kept the files %v, want 0 and 2: the file it refuses goes to no later batch", kept)
	}
	for _, i := range []int{0, 2} {
		if read[i].refusal != nil {
			t.Errorf("%s, which the later parse read whole, got the refusal %+v, want none", files[i].Path, read[i].refusal)
			continue
		}
		// The query the first batch sends for the specifier: from the place of the later parse, in
		// the mode that parse gave it there.
		want := tsbridge.Query{Place: places(i)[inTree], Specifier: "./d", Form: tsbridge.FormImport, Mode: tsbridge.ModeESNext}
		if got := read[i].cases[0].query(inTree, spec.Value); got != want {
			t.Errorf("%s's specifier resolves as %+v, want %+v", files[i].Path, got, want)
		}
	}
}
