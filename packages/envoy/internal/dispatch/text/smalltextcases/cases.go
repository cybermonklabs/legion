// Package smalltextcases reads the texts that the readers of comments, questions and messages are held to.
package smalltextcases

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

// Reading is what the readers of a small text answer: each top-level block as its type and its text, the
// issue keys that stand in code, each link, each question as its id and the question that it was copied
// from, each value of an answer attribute, and the place and the type of the first block that holds an ask.
type Reading struct {
	Blocks    [][2]string `json:"blocks"`
	Code      []string    `json:"code"`
	Links     []string    `json:"links"`
	Questions [][2]string `json:"questions"`
	Answers   []string    `json:"answers"`
	Decision  [2]string   `json:"decision"`
}

// Case is a text and the editor's reading of it. Refused says that the server takes no document of the
// text, so that the text splits into blocks at its blank lines. The editor itself reads most of these
// texts, so only the readers written in Go are held to Refused and to the blocks of a refused text.
// GoCopy and GoRefuses are what those readers answer, which is the editor's reading but for the fields
// that the row's `go` names.
type Case struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Refused bool   `json:"refused"`
	Reading
	Go        json.RawMessage `json:"go"`
	GoCopy    Reading         `json:"-"`
	GoRefuses bool            `json:"-"`
}

// Read decodes the cases of the table at path.
func Read(t testing.TB, path string) []Case {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the small texts: %v", err)
	}
	var cases, goCopies []Case
	if err := errors.Join(decode(raw, &cases), decode(raw, &goCopies)); err != nil || len(cases) == 0 {
		t.Fatalf("decode %d small texts from %s: %v", len(cases), path, err)
	}
	for index := range cases {
		c := &cases[index]
		differing := struct {
			Why     string `json:"why"`
			Refused bool   `json:"refused"`
			Reading
		}{Refused: c.Refused, Reading: goCopies[index].Reading}
		if c.Go != nil {
			if err := decode(c.Go, &differing); err != nil || differing.Why == "" {
				t.Fatalf("%s: decode what the Go copy answers, for the reason %q: %v", c.Name, differing.Why, err)
			}
		}
		c.GoCopy, c.GoRefuses = differing.Reading, differing.Refused
	}
	return cases
}

func decode(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}
