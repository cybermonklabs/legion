package mergestate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	pushKeyPrefix    = "merge_push."
	pushKeys         = 64
	pushNoteAttempts = 64
	lastPushWork     = 5 * time.Second
)

type pushNote struct {
	ID     string `json:"id"`
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

func (n pushNote) key() string {
	sum := sha256.Sum256([]byte(n.Owner + "/" + n.Repo + "/" + n.Branch))
	return fmt.Sprintf("%s%02d", pushKeyPrefix, sum[0]%pushKeys)
}

func (n pushNote) replaces(earlier pushNote) bool {
	return n.Owner == earlier.Owner && n.Repo == earlier.Repo && n.Branch == earlier.Branch
}

func isPushKey(key string) bool { return strings.HasPrefix(key, pushKeyPrefix) }

func decodePushes(key string, value []byte) ([]pushNote, error) {
	var notes []pushNote
	if err := json.Unmarshal(value, &notes); err != nil {
		return nil, fmt.Errorf("decode the push notes %s: %w", key, err)
	}
	return notes, nil
}

type notedPushes struct {
	mu    sync.Mutex
	notes []pushNote
	added Writes
}

func (n *notedPushes) add(note pushNote) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notes = append(n.notes, note)
}

func (n *notedPushes) putBack(notes []pushNote) {
	n.mu.Lock()
	defer n.mu.Unlock()
	later := n.notes
	n.notes = nil
	for _, note := range slices.Concat(notes, later) {
		n.notes = append(slices.DeleteFunc(n.notes, note.replaces), note)
	}
}

func (n *notedPushes) take() []pushNote {
	n.mu.Lock()
	defer n.mu.Unlock()
	notes := n.notes
	n.notes = nil
	return notes
}

// notePush stores the note of a base push and answers the note and the notes it replaced; the
// caller adds it to the notes that this process works (notedPush). It waits for the note at most
// until ctx ends.
func (l *Listener) notePush(ctx context.Context, owner, repo, branch string) (pushNote, []pushNote, error) {
	note := pushNote{ID: id.New(), Owner: owner, Repo: repo, Branch: branch}
	type noteWrite struct {
		replaced []pushNote
		err      error
	}
	written := make(chan noteWrite, 1)
	go func() {
		var replaced []pushNote
		err := l.rewritePushes(ctx, note.key(), l.Bucket.Get, func(kept []pushNote) []pushNote {
			replaced = slices.DeleteFunc(slices.Clone(kept), func(k pushNote) bool { return !note.replaces(k) })
			return append(slices.DeleteFunc(kept, note.replaces), note)
		})
		written <- noteWrite{replaced: replaced, err: err}
	}()
	var w noteWrite
	select {
	case w = <-written:
	case <-ctx.Done():
		w.err = ctx.Err()
	}
	if w.err != nil {
		return note, nil, fmt.Errorf("note the push to %s of %s/%s: %w", branch, owner, repo, w.err)
	}
	return note, w.replaced, nil
}

// notedPush adds a stored note to the notes that this process works (WorkPushes).
func (l *Listener) notedPush(note pushNote) {
	l.noted.add(note)
	l.noted.added.Wrote()
}

// unnotePush takes a stored note out again and puts back the notes it replaced, where no later
// note replaced it first. Its bucket calls run within ctx (within).
func (l *Listener) unnotePush(ctx context.Context, note pushNote, replaced []pushNote) error {
	_, err := within(ctx, func() (struct{}, error) {
		return struct{}{}, l.rewritePushes(ctx, note.key(), l.Bucket.GetFromLeader, func(kept []pushNote) []pushNote {
			if !slices.Contains(kept, note) {
				return kept
			}
			return append(slices.DeleteFunc(kept, func(k pushNote) bool { return k == note }), replaced...)
		})
	})
	return err
}

func (l *Listener) endPushes(ctx context.Context, ended []pushNote) error {
	byKey := map[string][]pushNote{}
	for _, note := range ended {
		byKey[note.key()] = append(byKey[note.key()], note)
	}
	var errs []error
	for key, ended := range byKey {
		errs = append(errs, l.rewritePushes(ctx, key, l.Bucket.GetFromLeader, func(kept []pushNote) []pushNote {
			return slices.DeleteFunc(kept, func(note pushNote) bool { return slices.Contains(ended, note) })
		}))
	}
	return errors.Join(errs...)
}

func (l *Listener) rewritePushes(ctx context.Context, key string, read func(string) ([]byte, uint64, error), change func([]pushNote) []pushNote) error {
	for range pushNoteAttempts {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("write the push notes %s: %w", key, err)
		}
		value, revision, err := read(key)
		read = l.Bucket.GetFromLeader
		var notes []pushNote
		if err == nil {
			if notes, err = decodePushes(key, value); err != nil {
				l.log().Warn("merge state drops push notes it cannot read", slog.String("key", key), slog.String("error", err.Error()))
			}
		} else if !errors.Is(err, nats.ErrKeyNotFound) {
			return fmt.Errorf("read the push notes %s: %w", key, err)
		}
		changed := change(slices.Clone(notes))
		if slices.Equal(changed, notes) {
			return nil
		}
		value, err = json.Marshal(changed)
		if err != nil {
			return err
		}
		if revision == 0 {
			_, err = l.Bucket.Create(key, value)
		} else {
			_, err = l.Bucket.Update(key, value, revision)
		}
		if err == nil {
			return nil
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			return fmt.Errorf("write the push notes %s: %w", key, err)
		}
	}
	return fmt.Errorf("write the push notes %s: %d writers moved them first", key, pushNoteAttempts)
}

// RunPushes calls WorkPushes for each base push that Observe notes, until ctx ends, and then once
// more with a context of 5 seconds. Each process whose Listener observes deliveries runs it, whether
// or not it runs Run, and ends ctx after its last delivery is answered. A push whose process ends
// before its work does is left to the next Scan of any Listener on the bucket.
func (l *Listener) RunPushes(ctx context.Context) {
	defer func() {
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastPushWork)
		defer cancel()
		if err := l.WorkPushes(last); err != nil {
			l.log().Warn("merge state leaves pushes to the next scan", slog.String("error", err.Error()))
		}
	}()
	for ctx.Err() == nil {
		added := l.noted.added.Changed()
		if err := l.WorkPushes(ctx); err != nil {
			if ctx.Err() == nil {
				l.log().Warn("merge state pushes not worked off", slog.String("error", err.Error()))
			}
			pause(ctx, PublishInterval)
			continue
		}
		select {
		case <-ctx.Done():
		case <-added:
		}
	}
}

// WorkPushes makes each open pull request on the branch of each base push that this Listener noted
// owe a read, and then takes the push out of the notes. It keeps the pushes that it could not finish
// for its next call.
func (l *Listener) WorkPushes(ctx context.Context) error {
	left, err := l.workPushes(ctx, l.noted.take())
	l.noted.putBack(left)
	return err
}

func (l *Listener) workPushes(ctx context.Context, notes []pushNote) (left []pushNote, err error) {
	type repository struct{ owner, repo string }
	pushed := map[repository][]pushNote{}
	for _, note := range notes {
		of := repository{note.Owner, note.Repo}
		pushed[of] = append(pushed[of], note)
	}
	var errs []error
	for of, notes := range pushed {
		var branches []string
		for _, note := range notes {
			if !slices.Contains(branches, note.Branch) {
				branches = append(branches, note.Branch)
			}
		}
		err := l.basePushed(ctx, of.owner, of.repo, branches...)
		if err == nil {
			err = l.endPushes(ctx, notes)
		}
		if err != nil {
			errs = append(errs, err)
			left = append(left, notes...)
		}
	}
	return left, errors.Join(errs...)
}
