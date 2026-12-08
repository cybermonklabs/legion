package model

import (
	"encoding/json"
	"fmt"
	"slices"
)

// A stored event names the issues above its own issue twice over: issue_list.parent and
// issue_list.ancestors on every event an issue owns (EventIssueList), and the payload's top-level
// parent and ancestors on issue.created, issue.updated and issue.closed (IssueEventPayload). Both
// are stored whole, whoever may read them, and every read that hands a stored event to a reader
// hands it a copy cut for that reader (Event.CutAncestryFor): a parent the reader may not read is
// left out (null), so the issue reads as a root for that reader, and the chain ends before the
// first entry the reader may not read, so that entry and every entry above it are left out too
// (dispatch://INFRA-6722/comment/eaadede5-4653-442f-ba16-405c128b20b9). Public g2 under private c3
// under public p reads, for a reader outside c3's project, with parent null and ancestors [], and
// for a reader of it with parent c3 and ancestors [c3, p]. A parent or a chain the event does not
// know (absent) stays absent for every reader: the cut never makes an unknown parent a root.

// IssueProjects is the project of each issue key a read of stored events names, read by key from
// issues in one statement for the read. A key whose row is gone is absent, and no reader may read
// it.
type IssueProjects map[string]string

// issueAncestryPayloadTypes are the events whose payload is an IssueEventPayload, whose top-level
// parent and ancestors a cut reads (Event.CutAncestryFor).
var issueAncestryPayloadTypes = map[string]bool{"issue.created": true, "issue.updated": true, "issue.closed": true}

// SeesProject reports whether the viewer sees project: the server's own viewer (All) sees every
// project, any other viewer the projects of its Sees, and a nil viewer, a reader that resolved to
// none, sees none.
func (v *Viewer) SeesProject(project string) bool {
	return v != nil && (v.All || slices.Contains(v.Sees, project))
}

// ReadsIssue reports whether the viewer may read the issue key: one whose row projects holds, in a
// project the viewer sees (SeesProject).
func (v *Viewer) ReadsIssue(projects IssueProjects, key string) bool {
	project, held := projects[key]
	return held && v.SeesProject(project)
}

// CutAncestry is chain, issue keys nearest first, as a reader for whom reads says which keys it may
// read is given it: the entries before the first one it may not read. An unknown chain (nil) stays
// unknown, and a chain whose first entry the reader may not read is the known empty one ([]). The
// answer shares chain's array and writes nothing to it.
func CutAncestry(chain []string, reads func(key string) bool) []string {
	for index, key := range chain {
		if !reads(key) {
			return chain[:index]
		}
	}
	return chain
}

// CutFor is the list fields as a reader of viewer is given them, over the projects of the keys
// they name (ReadsIssue; a nil viewer reads none): a parent the reader may not read null, an
// unknown parent still absent, and the ancestors cut (CutAncestry). changed is false where the cut
// leaves both as they are. l itself is never written.
func (l EventIssueList) CutFor(viewer *Viewer, projects IssueProjects) (cut EventIssueList, changed bool) {
	return l.cutFor(func(key string) bool { return viewer.ReadsIssue(projects, key) })
}

func (l EventIssueList) cutFor(reads func(key string) bool) (cut EventIssueList, changed bool) {
	switch key, known, err := l.ParentKey(); {
	case err != nil:
		// A member that is neither a key nor null tells a reader nothing it may rely on, so it
		// reads as no member at all: unknown, never a root.
		l.Parent, changed = nil, true
	case known && key != nil && !reads(*key):
		l.Parent, changed = json.RawMessage("null"), true
	}
	if ancestors := CutAncestry(l.Ancestors, reads); len(ancestors) != len(l.Ancestors) {
		l.Ancestors, changed = ancestors, true
	}
	return l, changed
}

// issuePayloadAncestry is what a cut reads of an issue event's payload: its top-level parent and
// ancestors, the ancestors nil where the payload holds none.
type issuePayloadAncestry struct {
	Parent    *string  `json:"parent"`
	Ancestors []string `json:"ancestors"`
}

// payloadJSON is payload as JSON: the raw JSON a read of the log holds as it is, and any other
// value encoded.
func payloadJSON(payload any) (json.RawMessage, error) {
	if raw, ok := payload.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(payload)
}

// issuePayloadAncestryOf is the parent and ancestors payload states, for an event whose type
// carries them (issueAncestryPayloadTypes); held is false for any other.
func issuePayloadAncestryOf(event Event) (stated issuePayloadAncestry, held bool, err error) {
	if !issueAncestryPayloadTypes[event.Type] || event.Payload == nil {
		return issuePayloadAncestry{}, false, nil
	}
	raw, err := payloadJSON(event.Payload)
	if err != nil {
		return issuePayloadAncestry{}, false, fmt.Errorf("encode the %s payload: %w", event.Type, err)
	}
	if err := json.Unmarshal(raw, &stated); err != nil {
		return issuePayloadAncestry{}, false, fmt.Errorf("decode the %s payload's parent and ancestors: %w", event.Type, err)
	}
	return stated, true, nil
}

// IssueKeysNamedBy is every issue key events name that a cut reads (Event.CutAncestryFor), once
// each: the parent and the ancestors of each event's issue_list, and of each issue.created,
// issue.updated and issue.closed payload.
func IssueKeysNamedBy(events []Event) ([]string, error) {
	named := map[string]struct{}{}
	add := func(parent *string, ancestors []string) {
		if parent != nil {
			named[*parent] = struct{}{}
		}
		for _, key := range ancestors {
			named[key] = struct{}{}
		}
	}
	for _, event := range events {
		if event.IssueList != nil {
			// A parent member that names no key is cut whole (cutFor), so it needs no project.
			parent, _, _ := event.IssueList.ParentKey()
			add(parent, event.IssueList.Ancestors)
		}
		stated, held, err := issuePayloadAncestryOf(event)
		if err != nil {
			return nil, err
		}
		if held {
			add(stated.Parent, stated.Ancestors)
		}
	}
	keys := make([]string, 0, len(named))
	for key := range named {
		keys = append(keys, key)
	}
	return keys, nil
}

// CutAncestryFor is the event as a reader of viewer is given it: its issue_list's parent and
// ancestors, and the top-level parent and ancestors of an issue.created, issue.updated or
// issue.closed payload, each cut to what the reader may read of the issues projects places
// (ReadsIssue; a nil viewer reads none). changed is false where the cut leaves the event as it is,
// and the answer is then the event itself. The event is never written: a cut issue_list is a copy,
// and a cut payload a new encoding of the stored one with those two members replaced, absent
// ancestors staying absent.
func (e Event) CutAncestryFor(viewer *Viewer, projects IssueProjects) (cut Event, changed bool, err error) {
	reads := func(key string) bool { return viewer.ReadsIssue(projects, key) }
	if e.IssueList != nil {
		if list, listCut := e.IssueList.cutFor(reads); listCut {
			e.IssueList, changed = &list, true
		}
	}
	stated, held, err := issuePayloadAncestryOf(e)
	if err != nil || !held {
		return e, changed, err
	}
	parentCut := stated.Parent != nil && !reads(*stated.Parent)
	ancestors := CutAncestry(stated.Ancestors, reads)
	ancestorsCut := len(ancestors) != len(stated.Ancestors)
	if !parentCut && !ancestorsCut {
		return e, changed, nil
	}
	raw, err := payloadJSON(e.Payload)
	if err != nil {
		return Event{}, false, fmt.Errorf("encode the %s payload: %w", e.Type, err)
	}
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &members); err != nil {
		return Event{}, false, fmt.Errorf("decode the %s payload: %w", e.Type, err)
	}
	if parentCut {
		members["parent"] = json.RawMessage("null")
	}
	if ancestorsCut {
		encoded, err := json.Marshal(ancestors)
		if err != nil {
			return Event{}, false, fmt.Errorf("encode the %s payload's ancestors: %w", e.Type, err)
		}
		members["ancestors"] = encoded
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		return Event{}, false, fmt.Errorf("encode the %s payload: %w", e.Type, err)
	}
	e.Payload = json.RawMessage(encoded)
	return e, true, nil
}
