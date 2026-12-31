package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// question is something that can be looked up today, as tools/incremental/engine/src/message.rs has it.
// The kinds output and own name two things, and every other one names one.
type question struct {
	kind string
	of   string
	name string
}

func own(kind, of string) question { return question{"own", kind, of} }

func (q question) pair() bool { return q.kind == "own" || q.kind == "output" }

// MarshalJSON writes the form {"kind": of} or {"kind": [of, name]}.
func (q question) MarshalJSON() ([]byte, error) {
	switch {
	case q.pair():
		return json.Marshal(map[string][2]string{q.kind: {q.of, q.name}})
	case q.kind == "units" && q.of == "":
		return []byte(`{"units":null}`), nil
	}
	return json.Marshal(map[string]string{q.kind: q.of})
}

// UnmarshalJSON reads what MarshalJSON writes.
func (q *question) UnmarshalJSON(data []byte) error {
	var held map[string]json.RawMessage
	if err := json.Unmarshal(data, &held); err != nil {
		return err
	}
	if len(held) != 1 {
		return fmt.Errorf("a question names one kind, and this one names %d", len(held))
	}
	for kind, of := range held {
		q.kind = kind
		if q.pair() {
			var two [2]string
			if err := json.Unmarshal(of, &two); err != nil {
				return err
			}
			q.of, q.name = two[0], two[1]
			return nil
		}
		var one *string
		if err := json.Unmarshal(of, &one); err != nil {
			return err
		}
		if one != nil {
			q.of = *one
		}
	}
	return nil
}

// full is an answer with more than its text. Answer is a text, false where nothing is there, or nil
// where it is not known.
type full struct {
	Answer   any        `json:"answer,omitempty"`
	Value    any        `json:"value,omitempty"`
	ByAsker  bool       `json:"by_asker,omitempty"`
	RestsOn  []question `json:"rests_on,omitempty"`
	Complete any        `json:"complete,omitempty"`
}

type unit struct {
	Unit  string `json:"unit"`
	Asker string `json:"asker,omitempty"`
	// Older is how many of its last runs the test rests on besides the newest.
	Older int `json:"older,omitempty"`
}

type asks struct {
	Asks     []question `json:"asks"`
	Complete any        `json:"complete"`
}

// fact is a question with the answer that a run got.
type fact struct {
	question question
	answer   any
}

// MarshalJSON writes the form [question, answer].
func (f fact) MarshalJSON() ([]byte, error) { return json.Marshal([]any{f.question, f.answer}) }

// part names files that a process used only in part, and the questions that stand for them. With Start they stand for what
// was used before the look at "ready" (marked.go). With After the engine takes these questions too where a file was used later, if it
// was the same file each time. Else a later use counts as it does for each other file.
type part struct {
	Files []string `json:"files"`
	Asked []any    `json:"asked"`
	Start bool     `json:"start,omitempty"`
	After []any    `json:"after,omitempty"`
	// By names the programs whose own memory the files are. What another one uses of them counts. Where the test, or a program
	// below it, looked at one of the files in Unless, all of them count.
	By     []string `json:"by,omitempty"`
	Unless []string `json:"unless,omitempty"`
}

// ran is how a unit ended. Nobody but the engine that watched says what else its process used, so without that its record
// is never used.
type ran struct {
	Unit     string   `json:"unit"`
	Ended    string   `json:"ended"`
	Word     string   `json:"word,omitempty"`
	Asked    []any    `json:"asked,omitempty"`
	Parts    []part   `json:"parts,omitempty"`
	Shared   []string `json:"shared,omitempty"`
	Complete any      `json:"complete"`
	// Outputs has the word of a test that skipped itself, so that the engine can say it where it keeps the test.
	Outputs map[string]any `json:"outputs,omitempty"`
	TookMS  int64          `json:"took_ms"`
}

type sharedLine struct {
	Name  string `json:"name"`
	Asked []any  `json:"asked"`
}

// handed is a value that an earlier answer gave and that is still good.
type handed struct {
	Question question        `json:"question"`
	Value    json.RawMessage `json:"value"`
}

type request struct {
	Answer *struct {
		Asker     *string    `json:"asker"`
		Questions []question `json:"questions"`
		Values    []handed   `json:"values"`
	} `json:"answer"`
	Run *struct {
		ID    uint64 `json:"id"`
		Units []struct {
			Unit string `json:"unit"`
		} `json:"units"`
	} `json:"run"`
	// Taken is the number of a run request that ended, and of whose tests the engine asks nothing any more.
	Taken *uint64 `json:"taken"`
}

// speaker writes one line of JSON for each message, from any goroutine.
type speaker struct {
	mu sync.Mutex
	to *bufio.Writer
}

func (s *speaker) say(what any) error {
	data, err := json.Marshal(what)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.to.Write(append(data, '\n')); err != nil {
		return err
	}
	return s.to.Flush()
}

// pass writes a whole line that somebody else made.
func (s *speaker) pass(line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.to.Write(line); err != nil {
		return err
	}
	return s.to.Flush()
}

func (s *speaker) tell(kind string, what any) error { return s.say(map[string]any{kind: what}) }

// requests calls each for every line of from, until there is none.
func requests(from io.Reader, each func(request) error) error {
	in := json.NewDecoder(bufio.NewReader(from))
	for {
		var r request
		if err := in.Decode(&r); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if err := each(r); err != nil {
			return err
		}
	}
}
