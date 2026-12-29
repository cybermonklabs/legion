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
// A suspend mark on a replaced session counts under whatever owner. After a loss of the marks the missing mark
// of a session is unknown until the owner that its link names has completed its marks again.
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
	for _, link := range links {
		state, err := e.stateOf(ctx, rolelease.MarkName{Owner: link.Owner, Session: link.Replaced}, processes[link.Replaced], marks)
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

// ownLinks makes each link to the session of a mark name the owner of that mark. A session can get another owner
// after its role was taken, and its link would then ask the former one's marks.
func (e *Engine) ownLinks(ctx context.Context, name rolelease.MarkName) error {
	keys, err := e.stores.Links.Keys(ctx, rolelease.LinksTo(name.Session))
	if err != nil {
		return err
	}
	for _, key := range keys {
		link, revision, err := e.link(ctx, key)
		if err != nil {
			return err
		}
		if link == nil || link.Owner == name.Owner {
			continue
		}
		link.Owner = name.Owner
		value, err := rolelease.EncodeLink(*link)
		if err != nil {
			return err
		}
		landed, err := e.stores.Links.Write(ctx, key, value, revision)
		if err != nil {
			return err
		}
		if !landed {
			return errContended
		}
	}
	return nil
}

func (a AllMarks) of(want rolelease.MarkName) rolelease.Mark {
	found := rolelease.Mark{Stands: rolelease.No}
	if _, listed := a.Marks[want]; !listed && slices.Contains(a.Incomplete, want.Owner) {
		found.Stands = rolelease.Unknown
	}
	for name, mark := range a.Marks {
		switch {
		case name.Session != want.Session:
		case mark.Stands == rolelease.Yes:
			return mark
		case mark.Stands == rolelease.Unknown, found.Stands == rolelease.No && mark.EndedAt.After(found.EndedAt):
			found = mark
		}
	}
	return found
}

func (e *Engine) stateOf(ctx context.Context, name rolelease.MarkName, processes []string, marks func() (AllMarks, error)) (native.HolderState, error) {
	if len(processes) == 0 {
		processes = []string{""}
	}
	slices.Sort(processes)
	var last rolelease.Presence
	for _, process := range processes {
		presence, err := e.stores.Presence.Read(ctx, name.Session, process)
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
		state = rolelease.Shown(last, all.of(name), now)
	}
	if state == "" {
		return "", fmt.Errorf("nobody can say whether session %s runs", name.Session)
	}
	return state, nil
}
