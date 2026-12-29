package roleservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Chain names every session that a session replaced, directly or through another. A page goes on after
// the row whose replaced session the continuation names. If that row is gone, the caller starts again.
//
// A suspend mark on a replaced session counts under whatever owner, since a link names none.
func (e *Engine) Chain(ctx context.Context, ask native.RoleChainRequest) native.RoleChainAnswer {
	rows, sizes, err := e.chain(ctx, ask.Session)
	if err != nil {
		return native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: e.later(ctx, "successors", "", err)}
	}
	first := 0
	if ask.Continuation != "" {
		first = 1 + slices.IndexFunc(rows, func(row native.RoleChainRow) bool { return rowName(row) == ask.Continuation })
		if first == 0 {
			return native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}
		}
	}
	end := first + native.RoleChainPageTake(sizes[first:])
	answer := native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: rows[first:end]}
	if end < len(rows) {
		answer.Continuation = rowName(rows[end-1])
	}
	return answer
}

func rowName(row native.RoleChainRow) string {
	sum := sha256.Sum256([]byte(row.Predecessor))
	return hex.EncodeToString(sum[:])
}

func (e *Engine) chain(ctx context.Context, session string) (rows []native.RoleChainRow, sizes []int, err error) {
	links, err := rolelease.Chain(session, e.now(), func(session string) ([]rolelease.Link, error) { return e.linksOf(ctx, session) })
	if err != nil || len(links) == 0 {
		return nil, nil, err
	}
	known, err := e.stores.Presence.Known(ctx)
	if err != nil {
		return nil, nil, err
	}
	processes := map[string][]string{}
	for process := range known {
		processes[process.Session] = append(processes[process.Session], process.ID)
	}
	marks := sync.OnceValues(func() (AllMarks, error) { return e.stores.Marks.All(ctx) })
	answers := sync.OnceValues(func() (allAnswers, error) { return e.allAnswers(ctx) })
	for _, link := range links {
		state, err := e.stateOf(ctx, link.Replaced, processes[link.Replaced], marks, answers)
		if err != nil {
			return nil, nil, err
		}
		row := native.RoleChainRow{Successor: link.Session, Predecessor: link.Replaced, State: string(state)}
		size, err := native.RoleChainRowBytes(row)
		if err != nil {
			return nil, nil, err
		}
		rows, sizes = append(rows, row), append(sizes, size)
	}
	return rows, sizes, nil
}

func (e *Engine) linksOf(ctx context.Context, session string) ([]rolelease.Link, error) {
	keys, err := e.stores.Links.Keys(ctx, rolelease.LinksOf(session))
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	var links []rolelease.Link
	for _, key := range keys {
		link, _, err := e.link(ctx, key)
		if err != nil {
			return nil, err
		}
		if link != nil {
			links = append(links, *link)
		}
	}
	return links, nil
}

func (e *Engine) link(ctx context.Context, key string) (*rolelease.Link, uint64, error) {
	record, err := e.stores.Links.Read(ctx, key)
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	link, err := rolelease.DecodeLink(key, record.Value)
	return &link, record.Revision, e.decoded(err)
}

func (a AllMarks) on(session string) rolelease.Mark {
	found := rolelease.Mark{Stands: rolelease.No}
	for name, mark := range a.Marks {
		switch {
		case name.Session != session:
		case mark.Stands == rolelease.Yes:
			return mark
		case mark.Stands == rolelease.Unknown, found.Stands == rolelease.No && mark.EndedAt.After(found.EndedAt):
			found = mark
		}
	}
	return found
}

// allAnswers names the answers to the suspend marks by their session. Each says that each mark had one there.
type allAnswers struct {
	of   map[string][]rolelease.MarkName
	each bool
}

// allAnswers reads the note first and the store's identity last: if they fit, the answers were listed in the store in
// which each mark had its answer.
func (e *Engine) allAnswers(ctx context.Context) (allAnswers, error) {
	all := allAnswers{of: map[string][]rolelease.MarkName{}}
	noted, _, err := e.answered(ctx)
	if err != nil {
		return all, err
	}
	names, err := e.answerNames(ctx)
	if err != nil {
		return all, err
	}
	for name := range names.of {
		all.of[name.Session] = append(all.of[name.Session], name)
	}
	groups, err := e.stores.Groups.Read(ctx)
	if err != nil {
		return all, err
	}
	links, err := e.stores.Links.Identity(ctx)
	if err != nil {
		return all, err
	}
	now, known := groups.answeredIn(links)
	all.each = known && noted != nil && noted.Is(now)
	return all, nil
}

// markOn is the mark that counts for a session. A lost store of marks says nothing of whose mark it held, but the
// answers lie in another store, and no agent sleeps before its owner has one. So while an owner has not completed
// its marks, the mark is unknown if that owner has an answer for the session and the mark is not known to be over, and
// also if nobody knows whether each mark had its answer.
func (e *Engine) markOn(ctx context.Context, all AllMarks, answers func() (allAnswers, error), session string) (rolelease.Mark, error) {
	unknown, found := rolelease.Mark{Stands: rolelease.Unknown}, all.on(session)
	if found.Stands == rolelease.Yes || len(all.Incomplete) == 0 {
		return found, nil
	}
	known, err := answers()
	if err != nil {
		return unknown, err
	}
	for _, name := range known.of[session] {
		if !slices.Contains(all.Incomplete, name.Owner) {
			continue
		}
		mark, listed := all.Marks[name]
		if !listed {
			return unknown, nil
		}
		key, err := native.RolesKey(name.Owner, name.Session)
		if err != nil {
			return unknown, err
		}
		answer, _, err := e.answer(ctx, key)
		if err != nil || answer != nil && !mark.Ends(answer.ID) {
			return unknown, err
		}
	}
	if !known.each {
		return unknown, nil
	}
	return found, nil
}

func (e *Engine) stateOf(ctx context.Context, session string, processes []string, marks func() (AllMarks, error), answers func() (allAnswers, error)) (native.HolderState, error) {
	if len(processes) == 0 {
		processes = []string{""}
	}
	slices.Sort(processes)
	var last rolelease.Presence
	for _, process := range processes {
		presence, err := e.stores.Presence.Read(ctx, session, process)
		if err != nil {
			return "", err
		}
		if !last.Read || presence.Seen.After(last.Seen) {
			last = presence
		}
	}
	now := e.now()
	state := last.State(now)
	if state != "" && state != native.HolderLive {
		all, err := marks()
		if err != nil {
			return "", fmt.Errorf("read the suspend marks: %w", err)
		}
		mark, err := e.markOn(ctx, all, answers, session)
		if err != nil {
			return "", fmt.Errorf("say whose the missing marks of session %s are: %w", session, err)
		}
		state = rolelease.Shown(last, mark, now)
	}
	if state == "" {
		return "", fmt.Errorf("nobody can say whether session %s runs", session)
	}
	return state, nil
}
