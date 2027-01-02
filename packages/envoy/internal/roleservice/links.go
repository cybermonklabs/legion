package roleservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Chain names every session that a session replaced, directly or through another, or with
// native.RoleChainKindReplacedBy every one that replaced it. A page goes on after the row that names the
// session of the continuation. If that row is gone, the caller starts again.
func (e *Engine) Chain(ctx context.Context, ask native.RoleChainRequest) native.RoleChainAnswer {
	rows, sizes, err := e.chain(ctx, ask)
	if err != nil {
		return native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: e.later(ctx, "successors", "", err)}
	}
	first := 0
	if ask.Continuation != "" {
		first = 1 + slices.IndexFunc(rows, func(row native.RoleChainRow) bool { return rowName(row, ask.Kind) == ask.Continuation })
		if first == 0 {
			return native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}
		}
	}
	end := first + native.RoleChainPageTake(sizes[first:])
	answer := native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: rows[first:end]}
	if end < len(rows) {
		answer.Continuation = rowName(rows[end-1], ask.Kind)
	}
	return answer
}

func rowName(row native.RoleChainRow, kind string) string {
	_, named := row.Ends(kind)
	sum := sha256.Sum256([]byte(named))
	return hex.EncodeToString(sum[:])
}

func (e *Engine) chain(ctx context.Context, ask native.RoleChainRequest) (rows []native.RoleChainRow, sizes []int, err error) {
	walk, filter := rolelease.Chain, rolelease.LinksOf
	if ask.Kind == native.RoleChainKindReplacedBy {
		walk, filter = rolelease.ReplacedBy, rolelease.LinksTo
	}
	links, err := walk(ask.Session, e.now(), func(session string) ([]rolelease.Link, error) { return e.links(ctx, filter(session)) })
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
	for _, link := range links {
		row := native.RoleChainRow{Successor: link.Session, Predecessor: link.Replaced}
		_, named := row.Ends(ask.Kind)
		state, err := e.stateOf(ctx, named, processes[named])
		if err != nil {
			return nil, nil, err
		}
		row.State = string(state)
		size, err := native.RoleChainRowBytes(row)
		if err != nil {
			return nil, nil, err
		}
		rows, sizes = append(rows, row), append(sizes, size)
	}
	return rows, sizes, nil
}

func (e *Engine) links(ctx context.Context, filter string) ([]rolelease.Link, error) {
	keys, err := e.stores.Links.Keys(ctx, filter)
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
		return nil, 0, err
	}
	link, err := rolelease.DecodeLink(key, record.Value)
	return &link, record.Revision, e.decoded(err)
}

func (e *Engine) stateOf(ctx context.Context, session string, processes []string) (native.HolderState, error) {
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
	state := last.State(e.now())
	if state == "" {
		return "", fmt.Errorf("nobody can say whether session %s runs", session)
	}
	return state, nil
}
