package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// decodeComparison keeps the status and the merge base as encoding/json keeps them from the same
// answer, and fails where encoding/json fails: on GitHub's captured answers, with and without a long
// signed text, and on answers that test each part of JSON it reads past.
func TestDecodeComparisonKeepsWhatEncodingJSONKeeps(t *testing.T) {
	answers := map[string]string{
		"a nested answer":         `{"n":[-0.5e+10,0,1E3,12.25E-2,true,false,null,{"a":[]},[[]]],"s":"\"\\\/\b\f\n\r\t\u00e9","status":"diverged"}`,
		"spaces everywhere":       " \r\n\t{ \"status\" :\n\"behind\" , \"merge_base_commit\" : { \"sha\" : \"abc\" } } \n",
		"a null merge base":       `{"merge_base_commit":null,"status":"ahead"}`,
		"a null status":           `{"status":null}`,
		"escapes in the status":   `{"status":"a\u0062c\n"}`,
		"an escaped key":          `{"st\u0061tus":"behind","merge_base_commit":{"\u0073ha":"abc"}}`,
		"a repeated status":       `{"status":"ahead","status":"behind"}`,
		"a merge base read again": `{"merge_base_commit":{"sha":"abc"},"merge_base_commit":{"other":1}}`,
		"a merge base then null":  `{"merge_base_commit":{"sha":"abc"},"merge_base_commit":null}`,
		"a nested status":         `{"base_commit":{"status":"ahead","sha":"def"},"commits":[{"sha":"ghi"}],"status":"behind"}`,
		"a sha with no object":    `{"sha":"abc","status":"identical"}`,
		"an empty object":         `{}`,
		"invalid UTF-8":           "{\"x\":\"\xff\",\"status\":\"behind\"}",
	}
	for _, fixture := range []string{"compare-behind.json", "compare-identical.json", "compare-ahead.json", "compare-diverged.json"} {
		answer := githubtest.ReadFixture(t, fixture)
		answers[fixture] = string(answer)
		answers[fixture+" with a long signed text"] = string(withSignedText(t, answer, `"base_commit":{`, signedCommitText))
	}
	failures := map[string]string{
		"nothing":                 ``,
		"only space":              " \n",
		"an array":                `[]`,
		"an unclosed object":      `{"status":"behind"`,
		"an unclosed string":      `{"status":"behind`,
		"something after":         `{"status":"behind"}x`,
		"a second value":          `{"status":"behind"}{}`,
		"a number status":         `{"status":1}`,
		"an object status":        `{"status":{}}`,
		"a string merge base":     `{"merge_base_commit":"abc"}`,
		"an array merge base":     `{"merge_base_commit":[]}`,
		"a number sha":            `{"merge_base_commit":{"sha":1}}`,
		"a leading zero":          `{"a":01}`,
		"a bare fraction":         `{"a":1.}`,
		"a bare minus":            `{"a":-}`,
		"a bare exponent":         `{"a":1e}`,
		"a control character":     "{\"a\":\"\x01\"}",
		"an unknown escape":       `{"a":"\q"}`,
		"a short unicode escape":  `{"a":"\u12G4"}`,
		"a cut literal":           `{"a":tru}`,
		"a wrong literal":         `{"a":nul}`,
		"no colon":                `{"a" 1}`,
		"a trailing comma":        `{"a":1,}`,
		"a trailing array comma":  `{"a":[1,]}`,
		"a bare comma":            `{,}`,
		"a key that is no string": `{a:1}`,
		"a missing comma":         `{"a":1 "b":2}`,
	}
	type reference struct {
		Status    string `json:"status"`
		MergeBase *struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			var want reference
			if err := json.Unmarshal([]byte(answer), &want); err != nil {
				t.Fatalf("control: encoding/json refuses the answer: %v", err)
			}
			got, err := decodeComparison(strings.NewReader(answer))
			if err != nil {
				t.Fatalf("decodeComparison: %v", err)
			}
			if got.Status != want.Status || got.MergeBase != (want.MergeBase != nil) || want.MergeBase != nil && got.MergeBaseSHA != want.MergeBase.SHA {
				t.Fatalf("decodeComparison = %+v; want encoding/json's %+v (merge base %+v)", got, want, want.MergeBase)
			}
		})
	}
	for name, answer := range failures {
		t.Run(name, func(t *testing.T) {
			var want reference
			if err := json.Unmarshal([]byte(answer), &want); err == nil {
				t.Fatalf("control: encoding/json takes the answer: %+v", want)
			}
			if got, err := decodeComparison(strings.NewReader(answer)); err == nil {
				t.Fatalf("decodeComparison = %+v, nil; want a failure, as encoding/json fails", got)
			}
		})
	}
}

// decodeComparison keeps no more of an answer than the status and the merge base, and refuses to
// keep either where it is longer than comparisonKept, which no status or SHA is, and an answer
// nested deeper than comparisonDepth, which GitHub's is not.
func TestDecodeComparisonKeepsFewBytes(t *testing.T) {
	long := strings.Repeat("a", comparisonKept+1)
	for _, answer := range []string{
		`{"status":"` + long + `"}`,
		`{"merge_base_commit":{"sha":"` + long + `"}}`,
		`{"a":` + strings.Repeat("[", comparisonDepth+1) + strings.Repeat("]", comparisonDepth+1) + `,"status":"behind"}`,
	} {
		if got, err := decodeComparison(strings.NewReader(answer)); err == nil {
			t.Errorf("decodeComparison of %.60q... = %+v, nil; want a failure", answer, got)
		}
	}
	at := strings.Repeat("[", comparisonDepth-1) + strings.Repeat("]", comparisonDepth-1)
	if got, err := decodeComparison(strings.NewReader(`{"` + long + `":` + at + `,"status":"behind"}`)); err != nil || got.Status != "behind" {
		t.Errorf("decodeComparison of a long key and values %d deep = %+v, %v; want behind", comparisonDepth, got, err)
	}

	// An answer of 64 MiB, most of it one signed text, as GitHub sends a commit with a long
	// message, read as it arrives: the read allocates a small part of it.
	const size = 64 << 20
	line := `* a squashed pull request's message line\n`
	body := func() io.Reader {
		return io.MultiReader(
			strings.NewReader(`{"base_commit":{"sha":"abc","commit":{"verification":{"payload":"`),
			io.LimitReader(repeatReader(line), size),
			strings.NewReader(`"}}},"merge_base_commit":{"sha":"abc"},"status":"behind","commits":[]}`))
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := decodeComparison(body())
	runtime.ReadMemStats(&after)
	if err != nil || got != (comparisonAnswer{Status: "behind", MergeBase: true, MergeBaseSHA: "abc"}) {
		t.Fatalf("decodeComparison of a %d-byte signed text = %+v, %v; want behind at abc", size, got, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Errorf("decodeComparison allocated %d bytes to read a %d-byte answer; want at most 1 MiB", allocated, size)
	}
}

// repeatReader reads its text again and again.
type repeatReader string

func (r repeatReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		n += copy(p[n:], r)
	}
	return n, nil
}

// A compare read takes GitHub's answer only within comparisonResponseLimit, and a failure to read the
// answer stays the read's failure, as Read names it: past the bound, a *ResponseTooLargeError, and
// cut off, a read that got no answer (NoAnswer). Neither is a failure to decode.
func TestTheCompareReadKeepsItsBoundAndItsReadFailures(t *testing.T) {
	prefix := `{"merge_base_commit":{"sha":"` + mainCommit + `","commit":{"verification":{"payload":"`
	suffix := `"}}},"status":"behind"}`
	past := prefix + strings.Repeat("x", comparisonResponseLimit) + suffix
	for _, tc := range []struct {
		name  string
		serve func(http.ResponseWriter)
		check func(error) bool
	}{
		{"past the bound", func(w http.ResponseWriter) { _, _ = io.WriteString(w, past) }, func(err error) bool {
			var tooLarge *ResponseTooLargeError
			return errors.As(err, &tooLarge) && tooLarge.Limit == comparisonResponseLimit && !NoAnswer(err)
		}},
		{"cut off", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", fmt.Sprint(len(prefix)+100))
			_, _ = io.WriteString(w, prefix)
		}, NoAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) { tc.serve(w) })
			held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit)
			if held || !tc.check(err) || strings.Contains(fmt.Sprint(err), "decode the comparison") {
				t.Errorf("CommitOnBranch = %t, %v; want the read's own failure", held, err)
			}
			if _, err := client.MergeBase(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit); !tc.check(err) {
				t.Errorf("MergeBase = %v; want the read's own failure", err)
			}
		})
	}
}
