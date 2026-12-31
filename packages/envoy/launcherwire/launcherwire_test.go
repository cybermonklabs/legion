package launcherwire_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/launcherwire"
)

type exampleLine struct {
	Name    string          `json:"name"`
	Reader  string          `json:"reader"`
	Is      string          `json:"is"`
	Line    json.RawMessage `json:"line"`
	Reads   json.RawMessage `json:"reads"`
	Version int             `json:"version"`
}

func readContracts(t *testing.T, file string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", file))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
}

func exampleLines(t *testing.T) (lines, refused []exampleLine) {
	t.Helper()
	var file struct {
		Lines   []exampleLine `json:"lines"`
		Refused []exampleLine `json:"refused"`
	}
	readContracts(t, "fixtures/launcher/lines.json", &file)
	if len(file.Lines) == 0 || len(file.Refused) == 0 {
		t.Fatalf("read %d lines and %d refused lines, want some of each", len(file.Lines), len(file.Refused))
	}
	return file.Lines, file.Refused
}

func reader[T any](decode func([]byte) (T, error)) func([]byte) (any, error) {
	return func(line []byte) (any, error) { return decode(line) }
}

func unmarshal[T any](line []byte) (T, error) {
	var value T
	err := json.Unmarshal(line, &value)
	return value, err
}

var readers = map[string]func([]byte) (any, error){
	"Request":            reader(launcherwire.DecodeRequest),
	"TurnAnswer":         reader(launcherwire.DecodeTurnAnswer),
	"ConversationAnswer": reader(launcherwire.DecodeConversationAnswer),
	"StopAnswer":         reader(launcherwire.DecodeStopAnswer),
	"AgentAnswer":        reader(launcherwire.DecodeAgentAnswer),
	"StartTaskAnswer":    reader(launcherwire.DecodeStartTaskAnswer),
	"DeclareWaitAnswer":  reader(launcherwire.DecodeDeclareWaitAnswer),
	"EndingAnswer":       reader(launcherwire.DecodeEndingAnswer),
	"SavedRequest":       reader(launcherwire.DecodeSavedRequest),
	"SavedAnswer":        reader(unmarshal[launcherwire.SavedAnswer]),
	"WaitBody":           reader(unmarshal[launcherwire.WaitBody]),
}

func readerOf(t *testing.T, name string) func([]byte) (any, error) {
	t.Helper()
	read, ok := readers[name]
	if !ok {
		t.Fatalf("no reader for %s", name)
	}
	return read
}

func jsonValue(t *testing.T, raw []byte) any {
	t.Helper()
	value, err := unmarshal[any](raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestEachExampleLineIsReadAndWrittenBack(t *testing.T) {
	t.Parallel()
	lines, _ := exampleLines(t)
	for _, example := range lines {
		t.Run(example.Reader+"/"+example.Name, func(t *testing.T) {
			t.Parallel()
			value, err := readerOf(t, example.Reader)(example.Line)
			if err != nil {
				t.Fatal(err)
			}
			if got := reflect.TypeOf(value).Name(); got != example.Is {
				t.Errorf("read a %s, want a %s", got, example.Is)
			}
			written, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			want := example.Line
			if example.Reads != nil {
				want = example.Reads
			}
			if !reflect.DeepEqual(jsonValue(t, written), jsonValue(t, want)) {
				t.Errorf("wrote %s\nwant  %s", written, want)
			}
		})
	}
}

func TestEachRefusedLineIsAnError(t *testing.T) {
	t.Parallel()
	_, refused := exampleLines(t)
	for _, example := range refused {
		t.Run(example.Reader+"/"+example.Name, func(t *testing.T) {
			t.Parallel()
			value, err := readerOf(t, example.Reader)(example.Line)
			if err == nil {
				t.Fatalf("read %#v, want an error", value)
			}
			var version *launcherwire.UnsupportedVersionError
			if got, want := errors.As(err, &version), example.Version != 0; got != want {
				t.Fatalf("an error of the version: %t, want %t: %v", got, want, err)
			}
			if version == nil {
				return
			}
			line, err := unmarshal[struct {
				ID string `json:"id"`
			}](example.Line)
			if err != nil {
				t.Fatal(err)
			}
			if version.Version != example.Version || version.ID != line.ID {
				t.Errorf("version %d of request %q, want %d of %q", version.Version, version.ID, example.Version, line.ID)
			}
		})
	}
}

func TestATimeInMillisecondsIsAsLongInGo(t *testing.T) {
	t.Parallel()
	var schema struct {
		Defs struct {
			RepeatAfterMs struct {
				Const int64 `json:"const"`
			} `json:"RepeatAfterMs"`
		} `json:"$defs"`
	}
	readContracts(t, "schemas/launcher.schema.json", &schema)
	if got, want := launcherwire.RepeatAfter.Milliseconds(), schema.Defs.RepeatAfterMs.Const; got != want {
		t.Errorf("RepeatAfter is %d ms, want %d", got, want)
	}
}

type definition struct {
	Ref        string                `json:"$ref"`
	OneOf      []definition          `json:"oneOf"`
	Items      *definition           `json:"items"`
	Properties map[string]definition `json:"properties"`
	Required   []string              `json:"required"`
}

func fieldsOf(at reflect.Type, into map[string][]string) {
	for at.Kind() == reflect.Pointer || at.Kind() == reflect.Slice {
		at = at.Elem()
	}
	if at.Kind() != reflect.Struct || into[at.Name()] != nil {
		return
	}
	fields := []string{}
	for field := range at.Fields() {
		key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if key != "-" {
			if strings.Contains(options, "omitempty") {
				key += "?"
			}
			fields = append(fields, key)
		}
		fieldsOf(field.Type, into)
	}
	slices.Sort(fields)
	into[at.Name()] = fields
}

// The schema's five blocks are a copy of ACP's, for TypeScript. Go uses the SDK's own types, so a
// new SDK that adds, removes or renames a field, or a block, needs the same change in the schema.
func TestTheBlocksOfTheSchemaAreThoseOfTheSDK(t *testing.T) {
	t.Parallel()
	sdk := map[string][]string{}
	fieldsOf(reflect.TypeFor[acp.ContentBlock](), sdk)

	var schema struct {
		Defs map[string]definition `json:"$defs"`
	}
	readContracts(t, "schemas/launcher.schema.json", &schema)
	copied := map[string][]string{}
	var copyOf func(ref string)
	copyOf = func(ref string) {
		name := strings.TrimPrefix(ref, "#/$defs/")
		def, ok := schema.Defs[name]
		if !ok || copied[name] != nil || def.Properties == nil && def.OneOf == nil {
			return
		}
		fields := []string{}
		for key := range def.Properties {
			if !slices.Contains(def.Required, key) {
				key += "?"
			}
			fields = append(fields, key)
		}
		slices.Sort(fields)
		copied[name] = fields
		for _, next := range slices.Concat(def.OneOf, slices.Collect(maps.Values(def.Properties))) {
			copyOf(next.Ref)
		}
	}
	copyOf("#/$defs/ContentBlock")

	if len(sdk) < 2 || len(copied) < 2 {
		t.Fatalf("found %d types in the SDK and %d in the schema, want the blocks of both", len(sdk), len(copied))
	}
	if !reflect.DeepEqual(copied, sdk) {
		t.Errorf("the schema has %s\nthe SDK has    %s", listed(copied), listed(sdk))
	}
}

func listed(types map[string][]string) string {
	var all []string
	for _, name := range slices.Sorted(maps.Keys(types)) {
		all = append(all, fmt.Sprintf("%s%v", name, types[name]))
	}
	return strings.Join(all, " ")
}
