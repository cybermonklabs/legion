package onesource

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Answers is what people decide about the clones while a run goes on. Repairs are the files that repair
// rows of a clone, in their order. OneTime says for a table of what a build does once for its release
// whether its first measurement waits for the end of that or runs beside it.
type Answers struct {
	Repairs []string
	OneTime map[string]Word
}

// The two answers of OneTime.
const (
	WaitForIt Word = "wait"
	BesideIt  Word = "beside"
)

// unanswered is a fault that another answer can end.
type unanswered struct{ error }

func (u unanswered) Unwrap() error { return u.error }

var oneTimeLine = regexp.MustCompile(`\A([a-z0-9_]+` + onceTable + `)=(wait|beside)\z`)

// AnswersIn reads the answers from a directory, such as a mounted ConfigMap, whose changes reach a pod
// that runs. one-time has <table>=wait or <table>=beside in each line. repair-1.sql, repair-2.sql and so
// on are the files that repair rows, each with its SHA-256 in a file of that name with .sha256.
func AnswersIn(dir string) (Answers, error) {
	const step = "the answers of the run"
	said := Answers{OneTime: map[string]Word{}}
	lines, err := os.ReadFile(filepath.Join(dir, "one-time"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return said, Fail(step, err)
	}
	for _, line := range strings.Fields(string(lines)) {
		one := oneTimeLine.FindStringSubmatch(line)
		if one == nil {
			return said, Refuse("a line of one-time is not <table>_repair=wait or <table>_repair=beside")
		}
		said.OneTime[one[1]] = Word(one[2])
	}
	all, err := filepath.Glob(filepath.Join(dir, "repair-*.sql"))
	if err != nil {
		return said, Fail(step, err)
	}
	for n := range all {
		path := filepath.Join(dir, fmt.Sprintf("repair-%d", n+1))
		file, err := os.ReadFile(path + ".sql")
		if err != nil {
			return said, Refuse("the files that repair rows do not have the numbers from 1 on")
		}
		wanted, err := os.ReadFile(path + ".sha256")
		if err != nil {
			return said, Refuse("a file that repairs rows has no SHA-256 beside it")
		}
		sum := sha256.Sum256(file)
		if first, _, _ := strings.Cut(strings.TrimSpace(string(wanted)), " "); first != hex.EncodeToString(sum[:]) {
			return said, Refuse("a file that repairs rows is not the one of its SHA-256")
		}
		if _, err := rowsSaid(string(file)); err != nil {
			return said, err
		}
		said.Repairs = append(said.Repairs, string(file))
	}
	return said, nil
}

func (r *run) answers() (Answers, error) {
	if r.options.Answers == nil {
		return Answers{}, nil
	}
	return r.options.Answers()
}

// sound repairs the clone by the files of the answers, in their order, and then compares its rows with
// the graph, before the first server starts. Where a file stops itself, or rows still differ after one,
// it reads the answers again every ten minutes for two hours. Each clone of the copy has such a fault,
// so it ends the whole run.
func (r *run) sound(ctx context.Context, h *Half) error {
	if h.Served {
		return nil
	}
	for until := r.now().Add(troubleHours); ; {
		err := r.repaired(ctx, h)
		if err == nil {
			err = r.ofTheCopy(ctx, h)
		}
		var open unanswered
		if !errors.As(err, &open) {
			return err
		}
		r.log.Say("another file has to repair the rows of this clone", Failure("why", err))
		if !r.now().Add(lookAgain).Before(until) {
			return stop{err, true}
		}
		if err := r.wait(ctx, lookAgain); err != nil {
			return err
		}
	}
}

// repaired runs each file that has not run on this clone. A pod that dies between a file and its record
// runs it again, and then it finds nothing to repair.
func (r *run) repaired(ctx context.Context, h *Half) error {
	answers, err := r.answers()
	if err != nil {
		return unanswered{err}
	}
	for _, file := range answers.Repairs {
		sum := sumOf([]byte(file))
		if h.ran(sum) {
			continue
		}
		r.log.Say("a file repairs rows of the clone", ID("file", sum))
		changed, err := r.rig.Repair(ctx, file)
		var open unanswered
		switch {
		case errors.As(err, &open):
			return err
		case err != nil:
			return notBegun{err}
		}
		h.Repairs = append(h.Repairs, Repaired{sum, changed})
		delete(h.Faults, ofTheClone)
		r.log.Say("a file that repairs rows has run on the clone", ID("file", sum))
		if err := r.save(ctx); err != nil {
			return err
		}
	}
	return nil
}

const ofTheClone = "the copy"

// ofTheCopy counts what would stop our migrations, before the first server starts. Each clone of the
// copy has it, so a fault ends the whole run, or after a file that repairs rows needs another file.
func (r *run) ofTheCopy(ctx context.Context, h *Half) error {
	if h.Going == nil {
		going, err := r.rig.Going(ctx)
		if err != nil {
			return notBegun{err}
		}
		h.Going = &going
	}
	r.log.Say("the short answers that the copy held before our first server", Count("rows", *h.Going))
	if *h.Going != 0 {
		return stop{Refuse("the copy holds short answers, whose nodes the scrub did not change with them"), true}
	}
	if _, done := h.Faults[ofTheClone]; !done {
		faults, err := r.rig.Faults(ctx, h.percent())
		if err != nil {
			return notBegun{Fail("the comparison after the multiply", err)}
		}
		h.Faults[ofTheClone] = faults
	}
	switch {
	case h.Faults[ofTheClone] == 0 || r.options.FaultsGoOn:
	case len(h.Repairs) > 0:
		return unanswered{Refuse("the comparison is not 0 after the files that repair rows")}
	default:
		return stop{Refuse("the comparison after the multiply is not 0"), true}
	}
	return r.save(ctx)
}

// behind names the tables whose rows wait for a build's own work, before its first measurement. Only
// the tables of what it does once for its release hold that up: where nobody has answered for one, or
// where the answer is to wait for its end, it looks again every ten minutes for two hours. Then the
// build is measured beside that work, and the record says so.
func (r *run) behind(ctx context.Context, n int, h *Half, letter Word, build Build) error {
	return r.step(ctx, n, h, letter, "once "+string(build), func() error {
		if err := r.serving(ctx, h); err != nil {
			return err
		}
		for until := r.now().Add(troubleHours); ; {
			tables, err := r.rig.Behind(ctx)
			if err != nil {
				return err
			}
			answers, err := r.answers()
			if err != nil {
				r.log.Say("the answers of the run cannot be read", Failure("why", err))
			}
			var open []string
			holds := false
			for _, one := range tables {
				once, answer := strings.HasSuffix(one.Table, onceTable), answers.OneTime[one.Table]
				if once {
					open, holds = append(open, one.Table), holds || answer != BesideIt
				}
				r.log.Say("rows wait for a build's own work before its first measurement", Name("build", Word(build)), Name("table", Word(one.Table)), Count("rows", one.Rows), Yes("it_does_this_once", once), Name("answer", cmp.Or(answer, "none")))
			}
			if !holds || r.options.FaultsGoOn || !r.now().Add(lookAgain).Before(until) {
				for _, table := range open {
					r.log.Say("this build is measured beside what it does once for its release", Name("build", Word(build)), Name("table", Word(table)))
				}
				h.Beside[build] = open
				return nil
			}
			if err := r.wait(ctx, lookAgain); err != nil {
				return err
			}
		}
	})
}
