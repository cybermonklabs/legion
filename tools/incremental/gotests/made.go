package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
)

// What a maker makes can be there already when its test runs, as on a server that lives on from one run to the next. Then its process
// does not say which code made it. So a run that makes something is noted here with what it ran, under the name that the command of
// -made gives the thing, and a later run that finds the thing there says the same of it.

// thing is something that a maker made, and what its run said of itself (saysOf).
type thing struct {
	Name string `json:"name"`
	Says string `json:"says"`
}

const (
	madeFile = "made.json"
	// madeThings and madeRecords are how many things and how many runs are kept, the newest ones. Nobody knows what made a thing that is
	// not among them.
	madeThings  = 1000
	madeRecords = 4
	nothingElse = "nothing else"
	nobodyKnows = "nobody knows what made "
)

// look is what the command of -made named at one time, or why it did not.
type look struct {
	things []string
	err    error
}

func (p *plugin) things(ctx context.Context) look {
	text, err := command(ctx, p.root, "sh", "-c", p.made)
	if err != nil {
		return look{err: fmt.Errorf("the command of -made does not say what is there: %w", err)}
	}
	var out []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	slices.Sort(out)
	return look{things: slices.Compact(out)}
}

// madeBy says what made these things: a line for each run of ours that made one, and one for each thing that no run of ours made. It leaves
// out the run that says but.
func (p *plugin) madeBy(things []string, but string) ([]string, error) {
	known, err := p.readMade()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range things {
		i := slices.IndexFunc(known, func(one thing) bool { return one.Name == name })
		if i < 0 {
			out = append(out, nobodyKnows+name)
		} else if known[i].Says != but {
			out = append(out, known[i].Says)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// madeAnswer is the answer to the plug-in's question for what made the things that are there.
func (p *plugin) madeAnswer(ctx context.Context, but string) (string, error) {
	now := p.things(ctx)
	if now.err != nil {
		return "", now.err
	}
	by, err := p.madeBy(now.things, but)
	return asAnswer(by), err
}

func asAnswer(by []string) string {
	if len(by) == 0 {
		return nothingElse
	}
	return strings.Join(by, "\n")
}

// whoMade gives what the processes rest on that copy what this one made or found there, and what its own record rests on for that.
func (p *plugin) whoMade(ctx context.Context, now *groups.Program, w work, record *groups.Record, before look) (says string, rests []any, err error) {
	makes, _ := p.makerIn(w.of.Path)
	made := makes.ran != "" && record.Ran[makes.ran] != ""
	says = saysOf(record)
	switch {
	case w.kind == aGroup && made && p.made != "":
		if err := p.noteFound(ctx, now, before); err != nil {
			fmt.Fprintf(os.Stderr, "gotests: %s %s ran %s, and a later run does not know it: %v\n", w.of.Name, w.tests[0], makes.ran, err)
		}
		return says, nil, nil
	case w.kind != aMaker || makes.ran == "":
		return says, nil, nil
	case p.made == "" && made:
		return says, nil, nil
	case p.made == "":
		return "", nil, fmt.Errorf("it did not run %s, so what the others copy was there already, and nobody knows what made it", makes.ran)
	}
	after := p.things(ctx)
	if err := errors.Join(before.err, after.err); err != nil {
		return "", nil, err
	}
	if made {
		if err := p.noteMade(came(before, after), says, record); err != nil {
			fmt.Fprintf(os.Stderr, "gotests: a later run does not know what %s made: %v\n", makes.test, err)
		}
		by, err := p.madeBy(after.things, says)
		return says, []any{fact{own(kindMade, says), asAnswer(by)}}, err
	}
	by, err := p.madeBy(slices.Concat(before.things, after.things), "")
	rests = []any{fact{own(kindMade, ""), asAnswer(by)}}
	switch {
	case err != nil:
	case len(by) == 0:
		err = fmt.Errorf("it did not run %s, and the command of -made names nothing that is there", makes.ran)
	case slices.ContainsFunc(by, func(one string) bool { return strings.HasPrefix(one, nobodyKnows) }):
		err = fmt.Errorf("it did not run %s, so what the others copy was there already: %s", makes.ran, strings.Join(by, ", "))
	case len(by) == 1:
		return by[0], rests, nil
	}
	// Nobody sees which of several things the tests copy, so each run that made one of them counts.
	return digest(by...), rests, err
}

// came is what one look names and the one before it does not.
func came(before, after look) []string {
	return slices.DeleteFunc(slices.Clone(after.things), func(name string) bool { return slices.Contains(before.things, name) })
}

// noteFound notes what a process of other tests made because the thing was gone and the maker did not run again. With the code as it is now the
// maker would have made the same, so the thing counts as made by the newest run of the maker that still holds.
func (p *plugin) noteFound(ctx context.Context, now *groups.Program, before look) error {
	after := p.things(ctx)
	all, err := p.readMade()
	if err := errors.Join(before.err, after.err, err); err != nil {
		return err
	}
	for _, says := range newestMade(all) {
		data, err := os.ReadFile(p.recordOf(says))
		if err != nil {
			return err
		}
		var was groups.Record
		if err := json.Unmarshal(data, &was); err != nil {
			return err
		}
		if holds, _ := was.Holds(now, groups.Rule{StartByUse: p.byUse}); holds {
			return p.noteMade(came(before, after), says, &was)
		}
	}
	return errors.New("no run of the maker that is kept holds for the program as it is")
}

// noteMade notes which run made the one thing that is new.
func (p *plugin) noteMade(names []string, says string, record *groups.Record) error {
	if len(names) != 1 {
		return fmt.Errorf("the command of -made names %d new things", len(names))
	}
	p.making.Lock()
	defer p.making.Unlock()
	all, err := p.readMade()
	if err != nil {
		return err
	}
	all = append(slices.DeleteFunc(all, func(one thing) bool { return one.Name == names[0] }), thing{names[0], says})
	all = all[max(0, len(all)-madeThings):]
	// The record comes first: a thing without one is no harm, and a list that names a record which is not there is.
	for _, one := range []struct {
		file string
		says any
	}{{p.recordOf(says), record}, {filepath.Join(p.keep, madeFile), all}} {
		data, err := json.Marshal(one.says)
		if err != nil {
			return err
		}
		if err := replace(one.file, data); err != nil {
			return err
		}
	}
	files, err := filepath.Glob(p.recordOf("*"))
	for _, file := range files {
		if !slices.ContainsFunc(newestMade(all), func(says string) bool { return p.recordOf(says) == file }) {
			err = errors.Join(err, os.Remove(file))
		}
	}
	return err
}

func (p *plugin) readMade() (all []thing, err error) {
	data, err := os.ReadFile(filepath.Join(p.keep, madeFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return all, json.Unmarshal(data, &all)
}

func (p *plugin) recordOf(says string) string { return filepath.Join(p.keep, "made-"+says+".json") }

// newestMade are the runs whose records are kept, the newest first.
func newestMade(all []thing) (out []string) {
	for _, one := range slices.Backward(all) {
		if len(out) < madeRecords && !slices.Contains(out, one.Says) {
			out = append(out, one.Says)
		}
	}
	return out
}
