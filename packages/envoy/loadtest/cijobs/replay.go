package cijobs

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// installationEvidence is what one installation's hash-verified parts prove, replayed through
// the collection's own cursor from an empty state. Nothing is taken from the saved cursor.
type installationEvidence struct {
	saved       State
	derived     State
	done        bool
	repos       []*repoCounts
	repository  []int
	first, last time.Time
	parts       []Part
	problems    []string
}

type replayer struct {
	w        ReadingWindow
	ev       *installationEvidence
	subjects map[string]bool
	repo     int
	phase    string
	evidence *repoEvidence
	run      int64
	part     Part
	at       replayFrom
}

// replayFrom is where a paused replay stands: the index of the saved part it was reading and the
// sequence of the last answer it applied there.
type replayFrom struct {
	Part int    `json:"part"`
	Seq  uint64 `json:"seq"`
}

var errReplayPaused = errors.New("replay paused at an answer boundary")

func runFamily(purpose string) bool {
	return purpose == "jobs" || purpose == "attempt-jobs" || purpose == "run-attempt" || purpose == "run"
}

func (r *replayer) answer(a Answer) error {
	if r.run != 0 && (!runFamily(a.Purpose) || a.RunID != r.run || a.Repo != r.evidence.name) {
		r.flushRun()
	}
	step, err := r.ev.derived.replayAnswer(a)
	if err != nil {
		return err
	}
	if r.evidence == nil || step.Repo != r.repo || step.Phase != r.phase {
		r.leave()
		r.repo, r.phase = step.Repo, step.Phase
		r.evidence = newRepoEvidence(r.ev.derived.Repositories[step.Repo].Name)
		r.evidence.repository = r.ev.repository[step.Repo]
	}
	if r.ev.first.IsZero() {
		r.ev.first = a.At
	}
	r.ev.last = a.At
	if runFamily(a.Purpose) {
		r.run = step.Request.RunID
	}
	if !step.Accepted {
		return nil
	}
	r.evidence.source = InputSource{Part: r.part.Name, SHA256: r.part.SHA256, Seq: a.Seq, Record: "answer"}
	return r.evidence.observe(r.w, step.Request, a, r.ev.repos[step.Repo])
}
func (r *replayer) flushRun() {
	repo := &r.ev.derived.Repositories[r.repo]
	r.evidence.flushRun(r.w, r.run, repo.run(r.run), len(repo.Environments) > 0, r.ev.repos[r.repo], r.subjects)
	r.run = 0
}

// leave finishes the repository and phase the cursor has moved past.
func (r *replayer) leave() {
	if r.evidence == nil {
		return
	}
	if r.run != 0 {
		r.flushRun()
	}
	repo := &r.ev.derived.Repositories[r.repo]
	counts := r.ev.repos[r.repo]
	if r.phase == "A" {
		r.evidence.finishWaiting(r.w, repo.Environments, counts, r.subjects)
		r.ev.repository[r.repo] = r.evidence.repository
	} else {
		r.evidence.finishChecks(r.w, repo, counts, r.subjects)
	}
	r.evidence = nil
}

// replayParts reads the saved state's parts in order and stops at the first one that is not
// uploaded (where required), does not match its recorded size and hash, or does not continue
// the cursor. A part past that point contributes nothing.
func replayParts(dir string, saved State, w ReadingWindow, discovery time.Time, uploadedOnly bool, subjects map[string]bool) *installationEvidence {
	r := newReplayer(saved, w, discovery, subjects)
	r.replay(dir, uploadedOnly, replayFrom{}, nil)
	r.finish()
	return r.ev
}

func newReplayer(saved State, w ReadingWindow, discovery time.Time, subjects map[string]bool) *replayer {
	ev := &installationEvidence{saved: saved}
	ev.derived = State{Version: 1, Installation: saved.Installation, Owner: saved.Owner, WindowStart: w.From, WindowEnd: w.To, DiscoveryStart: discovery, Phase: "A", Reread: saved.Reread}
	for _, repo := range saved.Repositories {
		ev.derived.Repositories = append(ev.derived.Repositories, RepoState{Repository: repo.Repository})
		ev.repos = append(ev.repos, newRepoCounts())
	}
	ev.repository = make([]int, len(saved.Repositories))
	return &replayer{w: w, ev: ev, subjects: subjects}
}

// replay applies the parts from `from` on, skipping the answers a paused replay already applied.
// pause, when set, is asked after each applied answer; a true answer stops the replay there, at
// r.at, and replay answers true. A pause never cuts an answer's own processing.
func (r *replayer) replay(dir string, uploadedOnly bool, from replayFrom, pause func() bool) bool {
	ev := r.ev
	for i := from.Part; i < len(ev.saved.Parts); i++ {
		part := ev.saved.Parts[i]
		if uploadedOnly && !part.Uploaded {
			ev.problems = append(ev.problems, fmt.Sprintf("part %d (answers %d to %d) is not uploaded; it and every later part contribute nothing", i+1, part.First, part.Last))
			break
		}
		if err := verifyPart(dir, part); err != nil {
			ev.problems = append(ev.problems, fmt.Sprintf("part %d (answers %d to %d): %v", i+1, part.First, part.Last, err))
			break
		}
		var first, last uint64
		r.part = part
		err := walkRawPart(filepath.Join(dir, part.Name), func(a Answer) error {
			if first == 0 {
				first = a.Seq
			}
			last = a.Seq
			if i == from.Part && a.Seq <= from.Seq {
				return nil
			}
			if err := r.answer(a); err != nil {
				return err
			}
			if pause != nil && pause() {
				r.at = replayFrom{Part: i, Seq: a.Seq}
				return errReplayPaused
			}
			return nil
		})
		if errors.Is(err, errReplayPaused) {
			return true
		}
		if err == nil && (first != part.First || last != part.Last) {
			err = fmt.Errorf("it holds answers %d to %d", first, last)
		}
		if err != nil {
			ev.problems = append(ev.problems, fmt.Sprintf("part %d (answers %d to %d): %s", i+1, part.First, part.Last, describeReplay(err)))
			break
		}
		ev.parts = append(ev.parts, part)
	}
	return false
}

// finish settles the cursor and finishes the repository and phase it stands in.
func (r *replayer) finish() {
	r.ev.done = !r.ev.derived.prepare()
	r.leave()
}

// cursorError is a saved answer that is not the read the collection's cursor requires next.
type cursorError struct {
	Seq     uint64
	Want    Request
	Call    string
	GotCall string
}

func (e *cursorError) Error() string {
	return fmt.Sprintf("raw answer %d is %s where the collection cursor requires %s", e.Seq, e.GotCall, e.Call)
}

// describeReplay names an attempt read the evidence lacks, since the cursor requires one for
// every attempt of a run and a state cannot claim one the parts do not hold.
func describeReplay(err error) string {
	var cursor *cursorError
	if !errors.As(err, &cursor) {
		return err.Error()
	}
	switch cursor.Want.Purpose {
	case "attempt-jobs", "run-attempt":
		return fmt.Sprintf("omitted attempt: the evidence holds no %s read of run %d attempt %d (%s)", cursor.Want.Purpose, cursor.Want.RunID, cursor.Want.Attempt, err)
	case "jobs":
		return fmt.Sprintf("omitted jobs read of run %d (%s)", cursor.Want.RunID, err)
	}
	return err.Error()
}
