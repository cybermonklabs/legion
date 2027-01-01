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
	// Needs are the units whose outputs it takes, and Sees what it uses a part of.
	Needs []string   `json:"needs,omitempty"`
	Sees  []question `json:"sees,omitempty"`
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

// used says which keys of what it sees a unit looked for. A key is a kind and a name, both as numbers.
type used struct {
	Keys [][2][]uint64 `json:"keys"`
}

// output has the "path" of a file from the root, or a short "text".
type output map[string]string

// ran is how a unit ended. Asked holds facts, and questions that the engine looks up after the run.
type ran struct {
	Unit       string            `json:"unit"`
	Ended      string            `json:"ended"`
	Word       string            `json:"word,omitempty"`
	Outputs    map[string]output `json:"outputs,omitempty"`
	Asked      []any             `json:"asked,omitempty"`
	Used       *used             `json:"used,omitempty"`
	Complete   any               `json:"complete"`
	ObservedBy string            `json:"observed_by"`
	TookMS     int64             `json:"took_ms"`
}

// side is one of two answers that the engine found to one question. File holds what the answer is the digest of.
type side struct {
	Answer any    `json:"answer"`
	File   string `json:"file"`
}

type request struct {
	Answer *struct {
		Questions []question `json:"questions"`
	} `json:"answer"`
	Run *struct {
		ID    uint64 `json:"id"`
		Units []struct {
			Unit string `json:"unit"`
		} `json:"units"`
	} `json:"run"`
	Differs []struct {
		Then side `json:"then"`
		Now  side `json:"now"`
	} `json:"differs"`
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
