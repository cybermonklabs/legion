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
// answer, and fails where encoding/json fails: a read of the status alone where encoding/json fails
// to decode the status (decodeComparison's error), and a read of the merge base where it fails to
// decode the status or the merge base (that error or mergeBaseErr). The answers are GitHub's
// captured ones, with and without a long signed text, and ones that test each part of JSON it reads
// or reads past.
func TestDecodeComparisonKeepsWhatEncodingJSONKeeps(t *testing.T) {
	answers := map[string]string{
		"a nested answer":              `{"n":[-0.5e+10,0,1E3,12.25E-2,true,false,null,{"a":[]},[[]]],"s":"\"\\\/\b\f\n\r\t\u00e9","status":"diverged"}`,
		"spaces everywhere":            " \r\n\t{ \"status\" :\n\"behind\" , \"merge_base_commit\" : { \"sha\" : \"abc\" } } \n",
		"a null merge base":            `{"merge_base_commit":null,"status":"ahead"}`,
		"a null status":                `{"status":null}`,
		"a null answer":                `null`,
		"escapes in the status":        `{"status":"a\u0062c\n"}`,
		"an escaped key":               `{"st\u0061tus":"behind","merge_base_commit":{"\u0073ha":"abc"}}`,
		"keys in other cases":          `{"STATUS":"behind","Merge_Base_Commit":{"SHA":"abc"}}`,
		"a key that folds":             `{"ſtatus":"behind"}`,
		"a repeated status":            `{"status":"ahead","status":"behind"}`,
		"a repeated status in a case":  `{"status":"behind","STATUS":"ahead"}`,
		"a merge base read again":      `{"merge_base_commit":{"sha":"abc"},"merge_base_commit":{"other":1}}`,
		"a merge base then null":       `{"merge_base_commit":{"sha":"abc"},"merge_base_commit":null}`,
		"a nested status":              `{"base_commit":{"status":"ahead","sha":"def"},"commits":[{"sha":"ghi"}],"status":"behind"}`,
		"a sha with no object":         `{"sha":"abc","status":"identical"}`,
		"an empty object":              `{}`,
		"invalid UTF-8":                "{\"x\":\"\xff\",\"status\":\"behind\"}",
		"an escaped whole SHA":         `{"merge_base_commit":{"sha":"` + strings.Repeat(`\u0061`, 40) + `"},"status":"behind"}`,
		"a long key":                   `{"` + strings.Repeat("k", 2*comparisonKept) + `":1,"status":"behind"}`,
		"a number status":              `{"status":1}`,
		"an object status":             `{"status":{}}`,
		"a string merge base":          `{"status":"behind","merge_base_commit":"abc"}`,
		"an array merge base":          `{"status":"behind","merge_base_commit":[]}`,
		"a number merge base":          `{"merge_base_commit":0,"status":"behind"}`,
		"a number sha":                 `{"merge_base_commit":{"sha":1},"status":"behind"}`,
		"a mistyped sha then a good":   `{"merge_base_commit":{"sha":1},"merge_base_commit":{"sha":"abc"}}`,
		"an array answer":              `[]`,
		"nothing":                      ``,
		"only space":                   " \n",
		"an unclosed object":           `{"status":"behind"`,
		"an unclosed string":           `{"status":"behind`,
		"something after":              `{"status":"behind"}x`,
		"a second value":               `{"status":"behind"}{}`,
		"a leading zero":               `{"a":01}`,
		"a bare fraction":              `{"a":1.}`,
		"a bare minus":                 `{"a":-}`,
		"a bare exponent":              `{"a":1e}`,
		"a control character":          "{\"a\":\"\x01\"}",
		"an unknown escape":            `{"a":"\q"}`,
		"a short unicode escape":       `{"a":"\u12G4"}`,
		"a cut literal":                `{"a":tru}`,
		"a wrong literal":              `{"a":nul}`,
		"no colon":                     `{"a" 1}`,
		"a trailing comma":             `{"a":1,}`,
		"a trailing array comma":       `{"a":[1,]}`,
		"a bare comma":                 `{,}`,
		"a key that is no string":      `{a:1}`,
		"a missing comma":              `{"a":1 "b":2}`,
		"a mistyped merge base, bad":   `{"merge_base_commit":0,"a":01}`,
		"a mistyped status in a case":  `{"Status":true,"status":"behind"}`,
		"a deep answer within the cap": `{"a":` + strings.Repeat("[", comparisonDepth-2) + strings.Repeat("]", comparisonDepth-2) + `,"status":"behind"}`,
	}
	for _, fixture := range []string{"compare-behind.json", "compare-identical.json", "compare-ahead.json", "compare-diverged.json"} {
		answer := githubtest.ReadFixture(t, fixture)
		answers[fixture] = string(answer)
		answers[fixture+" with a long signed text"] = string(withSignedText(t, answer, "base_commit", signedCommitText))
	}
	type statusOnly struct {
		Status string `json:"status"`
	}
	type both struct {
		Status    string `json:"status"`
		MergeBase *struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	kinds := map[string]int{}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			var status statusOnly
			var full both
			statusErr, fullErr := json.Unmarshal([]byte(answer), &status), json.Unmarshal([]byte(answer), &full)
			got, err := decodeComparison(strings.NewReader(answer))
			if (err != nil) != (statusErr != nil) {
				t.Fatalf("decodeComparison = %+v, %v; encoding/json decoding the status alone: %v", got, err, statusErr)
			}
			if (err != nil || got.mergeBaseErr != nil) != (fullErr != nil) {
				t.Fatalf("decodeComparison = %+v, %v; encoding/json decoding the status and the merge base: %v", got, err, fullErr)
			}
			if statusErr == nil && got.Status != status.Status {
				t.Fatalf("decodeComparison's status = %q; want encoding/json's %q", got.Status, status.Status)
			}
			if fullErr == nil && (got.MergeBase != (full.MergeBase != nil) || full.MergeBase != nil && got.MergeBaseSHA != full.MergeBase.SHA) {
				t.Fatalf("decodeComparison = %+v; want encoding/json's merge base %+v", got, full.MergeBase)
			}
			switch {
			case statusErr != nil:
				kinds["fails"]++
			case fullErr != nil:
				kinds["fails for the merge base"]++
			default:
				kinds["decodes"]++
			}
		})
	}
	if kinds["fails"] < 20 || kinds["fails for the merge base"] < 4 || kinds["decodes"] < 20 {
		t.Fatalf("control: the answers %v; want each kind tested", kinds)
	}
}

// decodeComparison keeps no more of a string than comparisonKept bytes of the answer: a longer
// status or SHA, which no caller takes, is kept as "", which no caller takes either, and a longer
// key matches no field. It fails an answer nested deeper than comparisonDepth, which GitHub's is
// not.
func TestDecodeComparisonKeepsFewBytes(t *testing.T) {
	long := strings.Repeat("a", comparisonKept+1)
	for _, tc := range []struct {
		answer string
		want   comparisonAnswer
	}{
		{`{"status":"behind","status":"` + long + `"}`, comparisonAnswer{}},
		{`{"merge_base_commit":{"sha":"` + long + `"},"status":"behind"}`, comparisonAnswer{Status: "behind", MergeBase: true}},
		{`{"` + long + `":"behind"}`, comparisonAnswer{}},
	} {
		if got, err := decodeComparison(strings.NewReader(tc.answer)); err != nil || got != tc.want {
			t.Errorf("decodeComparison of %.60q... = %+v, %v; want %+v", tc.answer, got, err, tc.want)
		}
	}
	deep := `{"a":` + strings.Repeat("[", comparisonDepth+1) + strings.Repeat("]", comparisonDepth+1) + `,"status":"behind"}`
	if got, err := decodeComparison(strings.NewReader(deep)); err == nil {
		t.Errorf("decodeComparison of an answer %d deep = %+v, nil; want a failure", comparisonDepth+1, got)
	}

	// An answer of 64 MiB, most of it one signed text, as GitHub sends a commit with a long
	// message, and 100,000 more members, read as it arrives: the read allocates a small part of it.
	const size = 64 << 20
	line := `* a squashed pull request's message line\n`
	body := io.MultiReader(
		strings.NewReader(`{"base_commit":{"sha":"abc","commit":{"verification":{"payload":"`),
		io.LimitReader(&repeatReader{text: line}, size),
		strings.NewReader(`"}}},`),
		io.LimitReader(&repeatReader{text: `"padding":0,`}, 100_000*int64(len(`"padding":0,`))),
		strings.NewReader(`"merge_base_commit":{"sha":"abc"},"status":"behind","commits":[]}`))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := decodeComparison(body)
	runtime.ReadMemStats(&after)
	if err != nil || got != (comparisonAnswer{Status: "behind", MergeBase: true, MergeBaseSHA: "abc"}) {
		t.Fatalf("decodeComparison of a %d-byte signed text = %+v, %v; want behind at abc", size, got, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Errorf("decodeComparison allocated %d bytes to read a %d-byte answer; want at most 1 MiB", allocated, size)
	}
}

// repeatReader reads its text again and again, each read going on where the last one stopped.
type repeatReader struct {
	text string
	at   int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		copied := copy(p[n:], r.text[r.at:])
		n += copied
		r.at = (r.at + copied) % len(r.text)
	}
	return n, nil
}

// A compare read takes a 200 only within comparisonResponseLimit, and any other answer only within
// responseLimit, as Read takes it. A failure to read the answer stays the read's failure, as Read
// names it, also where the answer failed to decode before it: past the bound, a
// *ResponseTooLargeError, and cut off, a read that got no answer (NoAnswer). Neither is a failure
// to decode. A 2xx other than a 200 is GitHub's status with its body, as Read gives it.
func TestTheCompareReadKeepsItsBoundsAndItsReadFailures(t *testing.T) {
	prefix := `{"merge_base_commit":{"sha":"` + mainCommit + `","commit":{"verification":{"payload":"`
	suffix := `"}}},"status":"behind"}`
	past := prefix + strings.Repeat("x", comparisonResponseLimit) + suffix
	unrelated := `{"message":"No common ancestor between main and ` + mainCommit + `.","pad":"` + strings.Repeat("x", responseLimit) + `"}`
	tooLarge := func(limit int64) func(error) bool {
		return func(err error) bool {
			var large *ResponseTooLargeError
			return errors.As(err, &large) && large.Limit == limit && !NoAnswer(err)
		}
	}
	for _, tc := range []struct {
		name  string
		serve func(http.ResponseWriter)
		check func(error) bool
	}{
		{"past the bound", func(w http.ResponseWriter) { _, _ = io.WriteString(w, past) }, tooLarge(comparisonResponseLimit)},
		{"cut off", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", fmt.Sprint(len(prefix)+100))
			_, _ = io.WriteString(w, prefix)
		}, NoAnswer},
		{"cut off after it failed to decode", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "!")
		}, NoAnswer},
		{"past the bound after it failed to decode", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, "!"+strings.Repeat(" ", comparisonResponseLimit))
		}, tooLarge(comparisonResponseLimit)},
		{"a 404 past responseLimit", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, unrelated)
		}, func(err error) bool {
			var read *ResponseReadError
			return errors.As(err, &read) && read.Status == http.StatusNotFound && tooLarge(responseLimit)(err)
		}},
		{"a 201", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"message":"Created","status":"behind"}`)
		}, func(err error) bool {
			var status *StatusError
			return errors.As(err, &status) && status.Status == http.StatusCreated && strings.Contains(status.Body, "Created")
		}},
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

// A read of the status alone takes an answer whose merge base encoding/json cannot decode, as it
// did when it decoded the status alone; a read of the merge base fails on it.
func TestOnlyAReadOfTheMergeBaseFailsOnAMistypedMergeBase(t *testing.T) {
	client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"behind","merge_base_commit":0}`)
	})
	if held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit); err != nil || !held {
		t.Errorf("CommitOnBranch = %t, %v; want held", held, err)
	}
	if got, err := client.MergeBase(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit); err == nil || !strings.Contains(err.Error(), "decode the comparison") {
		t.Errorf("MergeBase = %q, %v; want a failure to decode the merge base", got, err)
	}
}
