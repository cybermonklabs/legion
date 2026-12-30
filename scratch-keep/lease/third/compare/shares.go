package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// saved is the tally of one share, as it goes to a file.
type saved struct {
	Settings, State string
	Answers         int
	Restores        bool
	Share, Of       int
	Prefixes, Tries uint64
	Sequences       [mostAnswers + 1][2]uint64
	Differing, Open [pairs][mostAnswers + 1][2]uint64
	Kinds           [mostAnswers + 1][2][]uint64
	Differences     map[string]*difference
}

func (s *search) save(file string) error {
	whole := s.settings
	whole.share, whole.of = 0, 0
	text, err := json.Marshal(saved{
		fmt.Sprintf("%+v", whole), state, s.answers, s.restores, s.share, s.of, s.prefixes, s.tries, s.sequences, s.differing, s.open, s.kinds, s.differences,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(file, text, 0o644)
}

// merged adds up the shares of one search. All have to be of the same files and with the same settings, and none may be
// there twice. If some are not there, the report says so in its last line.
func merged(files []string) (*search, string, error) {
	s, has := &search{tally: newTally()}, map[int]bool{}
	var first saved
	for i, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, "", err
		}
		var one saved
		if err := json.Unmarshal(text, &one); err != nil {
			return nil, "", fmt.Errorf("%s: %w", file, err)
		}
		if i == 0 {
			first = one
		}
		if one.Settings != first.Settings || one.State != first.State || one.Of != first.Of || one.State != state || has[one.Share] {
			return nil, "", fmt.Errorf("%s: share %d of %d does not belong to the others", file, one.Share, one.Of)
		}
		has[one.Share] = true
		s.add(&one)
	}
	if len(files) == 0 {
		return nil, "", errors.New("-merge needs the files of the shares")
	}
	if len(has) != max(first.Of, 1) {
		s.lacking = fmt.Sprintf("NOT WHOLE, only %d of %d shares", len(has), first.Of)
	}
	s.answers, s.restores = first.Answers, first.Restores
	return s, first.Settings, nil
}

func (t *tally) add(one *saved) {
	t.prefixes += one.Prefixes
	t.tries += one.Tries
	for n := range t.sequences {
		for class := range t.sequences[n] {
			t.sequences[n][class] += one.Sequences[n][class]
			for i, count := range one.Kinds[n][class] {
				t.kinds[n][class][i] += count
			}
			for pair := range pairs {
				t.differing[pair][n][class] += one.Differing[pair][n][class]
				t.open[pair][n][class] += one.Open[pair][n][class]
			}
		}
	}
	for key, d := range one.Differences {
		had := t.differences[key]
		if had == nil {
			t.differences[key] = d
			continue
		}
		had.First += d.First
		if len(d.Events) < len(had.Events) || len(d.Events) == len(had.Events) && d.Branch < had.Branch {
			d.First = had.First
			t.differences[key] = d
		}
	}
}
