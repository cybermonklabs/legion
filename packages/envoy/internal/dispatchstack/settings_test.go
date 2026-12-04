package dispatchstack

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// switchRow is one row of testdata/switches.json (its "about" member says what each member is).
type switchRow struct {
	Name    string                     `json:"name"`
	Env     map[string]string          `json:"env"`
	Stacks  int                        `json:"stacks"`
	Want    map[string]json.RawMessage `json:"want"`
	Refusal string                     `json:"refusal"`
}

// TestSwitchesParseAsTheCorpusSays holds ParseSettings, and RefuseStacks after it, to each row of
// testdata/switches.json, the corpus the TypeScript switch modules are held to as well. A row
// naming a member the parse has none of fails, and so does a variable no row of the corpus has
// the parse read, so a misspelt name in the corpus cannot pass by being ignored.
func TestSwitchesParseAsTheCorpusSays(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/switches.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var corpus struct {
		About string      `json:"about"`
		Rows  []switchRow `json:"rows"`
	}
	if err := decoder.Decode(&corpus); err != nil {
		t.Fatalf("testdata/switches.json: %v", err)
	}
	if len(corpus.Rows) == 0 {
		t.Fatal("testdata/switches.json holds no row")
	}
	read := map[string]bool{}
	for _, row := range corpus.Rows {
		t.Run(row.Name, func(t *testing.T) {
			lookup := func(name string) (string, bool) {
				read[name] = true
				value, set := row.Env[name]
				return value, set
			}
			parsed, err := ParseSettings(lookup)
			if err == nil {
				stacks := row.Stacks
				if stacks == 0 {
					stacks = 1
				}
				err = parsed.RefuseStacks(stacks)
			}
			switch {
			case (row.Want == nil) == (row.Refusal == ""):
				t.Fatal("the row must have want or refusal, and not both")
			case row.Refusal != "":
				if err == nil {
					t.Fatalf("the environment was not refused; the refusal should say %q", row.Refusal)
				}
				if !strings.Contains(err.Error(), row.Refusal) {
					t.Fatalf("the refusal says %q, not %q", err, row.Refusal)
				}
			case err != nil:
				t.Fatalf("the environment was refused: %v", err)
			default:
				observed := switchesOf(t, parsed)
				for member, want := range row.Want {
					got, ok := observed[member]
					if !ok {
						t.Fatalf("the parse has no member %q", member)
					}
					var wanted any
					if err := json.Unmarshal(want, &wanted); err != nil {
						t.Fatalf("want.%s: %v", member, err)
					}
					if !reflect.DeepEqual(got, wanted) {
						t.Errorf("%s is %s, not %s", member, mustJSON(t, got), want)
					}
				}
			}
		})
	}
	var unread []string
	for _, row := range corpus.Rows {
		for name := range row.Env {
			if !read[name] && !slices.Contains(unread, name) {
				unread = append(unread, name)
			}
		}
	}
	if len(unread) > 0 {
		t.Errorf("the corpus sets variables the parse never reads: %s", strings.Join(unread, ", "))
	}
}

// switchesOf is s as the corpus's want names it: its members by their JSON names, decoded as a
// JSON value is, and the switches the TypeScript modules export.
func switchesOf(t *testing.T, s Settings) map[string]any {
	t.Helper()
	var observed map[string]any
	if err := json.Unmarshal(mustJSON(t, s), &observed); err != nil {
		t.Fatal(err)
	}
	observed["deployed"] = s.Deployed()
	observed["usesFakeBroker"] = s.UsesFakeBroker()
	observed["usesRealBroker"] = s.UsesRealBroker()
	observed["usesFakeEmbedder"] = s.UsesFakeEmbedder()
	return observed
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
