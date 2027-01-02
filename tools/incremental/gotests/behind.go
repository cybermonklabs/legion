package main

import (
	"bufio"
	"bytes"
	"context"
	numbers "encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// A process is kept by what ran in it. Code that changed, that its tests could reach and that did not run in it decides nothing, and a
// person wants to know of it: the next run can take another way. So each process leaves a note of what it ran and at which commit, and
// each analysis of its program says what changed since then. Where there is no note, as for a record that another machine made, nobody
// can say, and that is said.

// gap is what changed behind one process since the run at Commit.
type gap struct {
	Commit string   `json:"commit"`
	Names  []string `json:"names,omitempty"`
	// Unknown says why nobody knows.
	Unknown string `json:"unknown,omitempty"`
}

// notes is the directory of the notes of one program.
func (p *plugin) notes(name string) string {
	return filepath.Join(p.keep, "notes", digest(p.root, name)[:16])
}

func noteOf(unit string) string { return "unit-" + digest(unit)[:16] }

// codeFile writes what each declaration of a program is, once, and gives the name of the file.
func (a *program) codeFile(dir string) (string, error) {
	a.coded.Do(func() {
		var text bytes.Buffer
		for _, id := range slices.Sorted(maps.Keys(a.code.Code)) {
			fmt.Fprintf(&text, "%s %.16s\n", id, a.code.Code[id])
		}
		a.codeName = "code-" + digest(text.String())[:16]
		if _, err := os.Stat(filepath.Join(dir, a.codeName)); err == nil {
			return
		}
		a.codeErr = errors.Join(os.MkdirAll(dir, 0o755), replace(filepath.Join(dir, a.codeName), text.Bytes()))
	})
	return a.codeName, a.codeErr
}

// replace writes a file so that a reader finds the old one or the new one.
func replace(file string, data []byte) error {
	beside, err := os.CreateTemp(filepath.Dir(file), "new-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(beside.Name()) }()
	_, err = beside.Write(data)
	if err := errors.Join(err, beside.Close()); err != nil {
		return err
	}
	return os.Rename(beside.Name(), file)
}

// note keeps what a process ran: a line with the commit and the file of the code, and then the numbers of the declarations.
func (p *plugin) note(a *program, name, unit string, ran map[string]string) error {
	dir := p.notes(name)
	code, err := a.codeFile(dir)
	if err != nil {
		return err
	}
	data := []byte(p.commit() + " " + code + "\n")
	for id := range ran {
		data = numbers.LittleEndian.AppendUint32(data, uint32(numberOf(id)))
	}
	return replace(filepath.Join(dir, noteOf(unit)), data)
}

// commitOf names the commit of a tree, with a word where the tree has edits.
func commitOf(ctx context.Context, root string) string {
	out, err := command(ctx, root, "git", "rev-parse", "--short=12", "HEAD")
	if err != nil || out == "" || strings.ContainsAny(out, " \n") {
		return "unknown-commit"
	}
	// Without the option git writes its index anew, on which an answer of this plug-in rests (standsIn).
	if edits, err := command(ctx, root, "git", "--no-optional-locks", "status", "--porcelain", "--untracked-files=no"); err != nil || edits != "" {
		out += "-with-edits"
	}
	return out
}

// head reads the first line of a note.
func head(from *bufio.Reader) (commit, code string, err error) {
	line, err := from.ReadString('\n')
	if err != nil {
		return "", "", err
	}
	commit, code, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
	if !ok || code != filepath.Base(code) {
		return "", "", errors.New("a note begins with another line")
	}
	return commit, code, nil
}

// behind says for each process of a program what changed since its note, and keeps that for the runs in which nothing changes.
func (p *plugin) behind(a *program, source *analysis.Binary, name string, of map[string][]string) error {
	dir := p.notes(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	r := newReach(source)
	since := map[string]map[int32][]string{}
	gaps := map[string]gap{}
	for unit, tests := range of {
		g, err := func() (g gap, err error) {
			f, err := os.Open(filepath.Join(dir, noteOf(unit)))
			if err != nil {
				return g, errors.New("no run of it left a note here")
			}
			defer f.Close()
			from := bufio.NewReader(f)
			var code string
			if g.Commit, code, err = head(from); err != nil {
				return g, err
			}
			reached, ok := since[code]
			if !ok {
				if reached, err = r.changedSince(filepath.Join(dir, code), a.code); err != nil {
					return g, err
				}
				since[code] = reached
			}
			var ran map[uint32]bool
			for i, by := range reached {
				if !slices.ContainsFunc(tests, func(test string) bool { _, ok := slices.BinarySearch(by, test); return ok }) {
					continue
				}
				if ran == nil {
					if ran, err = numbersIn(from); err != nil {
						return g, err
					}
				}
				if id := source.Uses[i].ID; !ran[uint32(numberOf(id))] {
					g.Names = append(g.Names, id)
				}
			}
			slices.Sort(g.Names)
			return g, nil
		}()
		if err != nil {
			g.Unknown = err.Error()
		}
		if g.Unknown != "" || len(g.Names) > 0 {
			gaps[unit] = g
		}
	}
	p.mu.Lock()
	p.gaps[name] = gaps
	p.mu.Unlock()
	return nil
}

func numbersIn(from io.Reader) (map[uint32]bool, error) {
	data, err := io.ReadAll(from)
	if err != nil || len(data)%4 != 0 {
		return nil, errors.Join(err, errors.New("a note is cut off"))
	}
	out := make(map[uint32]bool, len(data)/4)
	for ; len(data) > 0; data = data[4:] {
		out[numbers.LittleEndian.Uint32(data)] = true
	}
	return out, nil
}

// reach finds the tests that can reach a declaration by mention.
type reach struct {
	uses []analysis.Use
	// by are for each declaration those that mention it, and tests the name of each that is a test.
	by    [][]int32
	tests []string
	// seen holds for each declaration the last search that came by it, and queue is the memory of a search.
	seen   []int32
	search int32
	queue  []int32
}

func newReach(b *analysis.Binary) *reach {
	r := &reach{uses: b.Uses, by: make([][]int32, len(b.Uses)), tests: make([]string, len(b.Uses)), seen: make([]int32, len(b.Uses))}
	names := map[string]string{}
	for _, test := range b.Tests {
		names[b.Path+"."+test], names[b.Path+"_test."+test] = test, test
	}
	for i, u := range b.Uses {
		r.tests[i] = names[u.ID]
		for _, j := range u.Refs {
			r.by[j] = append(r.by[j], int32(i))
		}
	}
	return r
}

// changedSince gives each declaration that is another one than in a file of codeFile, or new, with the tests that reach it, in order. What
// went away nobody reaches, and who mentioned it is another one itself.
func (r *reach) changedSince(file string, now *groups.Program) (map[int32][]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	was := map[string]string{}
	for line := range strings.Lines(string(data)) {
		if id, code, ok := cutLast(strings.TrimSuffix(line, "\n"), " "); ok {
			was[id] = code
		}
	}
	out := map[int32][]string{}
	for i, u := range r.uses {
		if code := now.Code[u.ID]; was[u.ID] != code[:min(16, len(code))] {
			out[int32(i)] = r.reachedBy(int32(i))
		}
	}
	return out, nil
}

func cutLast(text, by string) (before, after string, ok bool) {
	at := strings.LastIndex(text, by)
	if at < 0 {
		return text, "", false
	}
	return text[:at], text[at+len(by):], true
}

func (r *reach) reachedBy(i int32) (tests []string) {
	r.search++
	r.seen[i], r.queue = r.search, append(r.queue[:0], i)
	for k := 0; k < len(r.queue); k++ {
		at := r.queue[k]
		if test := r.tests[at]; test != "" {
			tests = append(tests, test)
		}
		for _, j := range r.by[at] {
			if r.seen[j] != r.search {
				r.seen[j] = r.search
				r.queue = append(r.queue, j)
			}
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests)
}

// sayBehind tells of each process that was kept what changed behind it, and counts them. It also drops the notes that nothing needs.
func (p *plugin) sayBehind(to io.Writer) error {
	p.mu.Lock()
	units, gaps, ended := maps.Clone(p.units), maps.Clone(p.gaps), maps.Clone(p.ended)
	p.mu.Unlock()
	programs := map[string][]string{}
	for unit, w := range units {
		if w.kind == aGroup || w.kind == aMaker {
			programs[w.of.Name] = append(programs[w.of.Name], unit)
		}
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		dir := p.notes(name)
		last := filepath.Join(dir, "behind.json")
		found, analysed := gaps[name]
		if !analysed {
			if data, err := os.ReadFile(last); err != nil || json.Unmarshal(data, &found) != nil {
				continue
			}
		}
		kept, behind, unknown := 0, 0, 0
		for _, unit := range slices.Sorted(slices.Values(programs[name])) {
			if ended[unit] {
				delete(found, unit)
				continue
			}
			kept++
			g, ok := found[unit]
			switch {
			case !ok:
			case g.Unknown != "":
				unknown++
			default:
				behind++
				fmt.Fprintf(to, "gotests: kept %s from its run at %s, and since then this changed that its tests can reach and that did not run in it: %s\n", unit, g.Commit, strings.Join(g.Names, ", "))
			}
		}
		if behind+unknown > 0 {
			fmt.Fprintf(to, "gotests: %s: of %d kept processes, %d have changed code behind them that did not run in them, and of %d nobody here knows it\n", name, kept, behind, unknown)
		}
		maps.DeleteFunc(found, func(unit string, _ gap) bool { return !slices.Contains(programs[name], unit) })
		data, err := json.Marshal(found)
		if err == nil {
			err = errors.Join(os.MkdirAll(dir, 0o755), replace(last, data))
		}
		errs = append(errs, err, p.sweep(dir, programs[name]))
	}
	return errors.Join(errs...)
}

// said is what -says writes of one process: its tests, the commit of the run that its record is of, and what changed behind it since then.
type said struct {
	Tests   []string `json:"tests"`
	Commit  string   `json:"commit,omitempty"`
	Gap     []string `json:"gap,omitempty"`
	Unknown string   `json:"unknown,omitempty"`
}

// writeSaid writes for a program what sayBehind tells a person, and of each process. Whether it is kept, the engine says.
func (p *plugin) writeSaid(file string) error {
	p.mu.Lock()
	units := maps.Clone(p.units)
	p.mu.Unlock()
	out, behind := map[string]said{}, map[string]map[string]gap{}
	for unit, w := range units {
		if w.kind != aGroup && w.kind != aMaker {
			continue
		}
		dir := p.notes(w.of.Name)
		found, read := behind[dir]
		if !read {
			if data, err := os.ReadFile(filepath.Join(dir, "behind.json")); err != nil || json.Unmarshal(data, &found) != nil {
				found = nil
			}
			behind[dir] = found
		}
		s := said{Tests: w.tests}
		note, err := os.Open(filepath.Join(dir, noteOf(unit)))
		if err == nil {
			s.Commit, _, err = head(bufio.NewReader(note))
			_ = note.Close()
		}
		switch g, has := found[unit]; {
		case err != nil:
			s.Unknown = "no run of it left a note here"
		case found == nil:
			s.Unknown = "nobody compared its program with that of its run"
		case has:
			s.Gap, s.Unknown = g.Names, g.Unknown
		}
		out[unit] = s
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return replace(file, data)
}

// sweep removes the notes of processes that are no more, and the code that no note names.
func (p *plugin) sweep(dir string, units []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	names, codes := map[string]bool{}, map[string]bool{}
	for _, unit := range units {
		names[noteOf(unit)] = true
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "unit-") {
			continue
		}
		// With -shard, the others belong to another part.
		if !names[e.Name()] && p.shards < 2 {
			_ = os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if _, code, err := head(bufio.NewReader(f)); err == nil {
			codes[code] = true
		}
		_ = f.Close()
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "code-") && !codes[e.Name()] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// coding is what a program keeps of its own code for the notes.
type coding struct {
	coded    sync.Once
	codeName string
	codeErr  error
}
