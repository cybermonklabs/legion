package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	model "thirdcomparison/compare/model"
	part "thirdcomparison/compare/part"
)

// A stage of the search for a wrong change: the sequences that are played, from the few to the many.
var stages = []struct {
	name string
	settings
}{
	{"1 answer", settings{answers: 1, allAnswers: true}},
	{"2 answers", settings{answers: 2, allAnswers: true}},
	{"2 answers and an unsent call", settings{answers: 2, unsent: true}},
	{"3 answers", settings{answers: 3, allAnswers: true}},
	{"3 answers and a restore", settings{answers: 3, allAnswers: true, restores: true}},
	{"3 answers and an unsent call", settings{answers: 3, unsent: true}},
}

// unchanged is what each stage shows with the right part: its kinds of difference, which count for nothing here, and for
// each change whether it would have given another value at its own place.
type unchanged struct {
	State    string
	Changes  int
	Expected []map[string]bool
	Matters  []map[int]bool
}

func playUnchanged() *unchanged {
	u := &unchanged{State: state, Changes: len(part.Mutants) - 1}
	playing = -1
	part.SetMutant(playing)
	for _, stage := range stages {
		base := search{settings: stage.settings, tally: newTally(), alone: true}
		base.run()
		expected := map[string]bool{}
		for key, d := range base.differences {
			if !d.Open {
				expected[key] = true
			}
		}
		u.Expected, u.Matters = append(u.Expected, expected), append(u.Matters, part.Matters())
	}
	return u
}

func loadUnchanged(file string) (*unchanged, error) {
	if text, err := os.ReadFile(file); err == nil {
		u := &unchanged{}
		if err := json.Unmarshal(text, u); err != nil || u.State != state || u.Changes != len(part.Mutants)-1 {
			return nil, fmt.Errorf("%s is not of these files: %v", file, err)
		}
		return u, nil
	}
	u := playUnchanged()
	if file == "" {
		return u, nil
	}
	text, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	return u, os.WriteFile(file, text, 0o644)
}

// playMutants plays each wrong change that mutate has put into the part, until a sequence shows it. from and to pick some,
// and from 0 plays none and only writes the file of what the right part does. A change that never gives another value at
// its own place is not played: no sequence can show it.
func playMutants(w io.Writer, file string, from, to int) error {
	u, err := loadUnchanged(file)
	if err != nil || from == 0 {
		fmt.Fprintf(w, "COMPLETE: %d wrong changes to play. Of: %s.\n", len(part.Mutants)-1, state)
		return err
	}
	expected, matters := u.Expected, u.Matters
	fmt.Fprintf(w, "Without a wrong change the part has %d kinds of difference with %s. They count for nothing here.\n", len(expected[4]), stages[4].name)
	seen, functions := map[string]map[string]int{}, []string{}
	var unseen []string
	total, missed := 0, 0
	for n := max(from, 1); n < len(part.Mutants) && (to == 0 || n <= to); n++ {
		m := part.Mutants[n]
		if seen[m[0]] == nil {
			seen[m[0]] = map[string]int{}
			functions = append(functions, m[0])
		}
		total++
		playing = n
		part.SetMutant(playing)
		how, order, apart, isReached, changed := "", "", "", false, map[string]bool{}
		for i, stage := range stages {
			// The largest one is only for what nothing before it has reached.
			if !matters[i][n] || i == len(stages)-1 && isReached {
				continue
			}
			isReached = true
			var also string
			if order, also = showsIn(stage.settings, expected[i], changed); apart == "" {
				apart = also
			}
			if order != "" {
				how = stage.name
				break
			}
		}
		if how != "" {
			seen[m[0]][how]++
			fmt.Fprintf(w, "\n%d. %s, %s: %s\n    Seen with %s: %s\n", n, m[0], m[1], m[2], how, order)
			continue
		}
		missed++
		what := "in no sequence does it change anything at its own place"
		if fields := slices.Sorted(maps.Keys(changed)); isReached && len(fields) == 0 {
			what = "it changes something at its own place, and never the part's value"
		} else if isReached {
			what = "in the part's value it changes " + strings.Join(fields, ", ")
		}
		if apart != "" {
			what += ". RIGHT AS WELL: " + apart
		}
		seen[m[0]]["not seen"]++
		text := fmt.Sprintf("%d. %s, %s: %s\n    NOT SEEN: %s.", n, m[0], m[1], m[2], what)
		unseen = append(unseen, text)
		fmt.Fprintf(w, "\n%s\n", text)
	}
	fmt.Fprint(w, "\n# Not seen\n")
	for _, text := range unseen {
		fmt.Fprintf(w, "\n%s\n", text)
	}
	fmt.Fprint(w, "\n# By function\n\n| Function |")
	for _, stage := range stages {
		fmt.Fprintf(w, " %s |", stage.name)
	}
	fmt.Fprint(w, " Not seen |\n| --- |"+strings.Repeat(" ---: |", len(stages)+1)+"\n")
	for _, f := range functions {
		fmt.Fprintf(w, "| `%s` |", f)
		for _, stage := range stages {
			fmt.Fprintf(w, " %d |", seen[f][stage.name])
		}
		fmt.Fprintf(w, " %d |\n", seen[f]["not seen"])
	}
	fmt.Fprintf(w, "\nCOMPLETE: %d wrong changes in %d functions, %d seen, %d not seen. Of: %s.\n", total, len(functions), total-missed, missed, state)
	return nil
}

// showsIn plays the sequences until one shows the wrong change, and gives that one. The part without the change goes beside
// it, and changed gets each field of the value in which the two ever differ.
func showsIn(what settings, expected map[string]bool, changed map[string]bool) (order, apart string) {
	s := search{settings: what, tally: newTally(), alone: true, expected: expected, beside: true, changed: changed}
	defer func() {
		if p := recover(); p != nil {
			order = fmt.Sprintf("the part panics: %v", p)
		}
	}()
	s.run()
	if s.found == nil {
		return "", s.apart
	}
	ranks := ranksOf(s.found.Events)
	restored := map[bool]string{true: "after a restore, "}[s.found.Restored]
	return fmt.Sprintf("%s%s. List: %s; part: %s", restored, orderText(s.found.Events), s.found.Third.text(ranks), s.found.Judge.text(ranks)), ""
}

func orderText(events []model.Event) string {
	ranks := ranksOf(events)
	var steps []string
	for _, e := range events {
		steps = append(steps, eventText(e, ranks))
	}
	return strings.Join(steps, "; ")
}
