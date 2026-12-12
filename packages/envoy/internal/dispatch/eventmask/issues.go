// Package eventmask masks event payloads for API readers and bus readers.
package eventmask

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Hidden lists references the reader cannot see. Its zero value hides nothing.
type Hidden struct {
	Issues, Asks, Artifacts map[string]bool
	// Priorities hides priority-node entries. Their policy passes only open viewers.
	Priorities bool
	// AdvancesAt holds the inherited ids each event's walk reached at its time, under present sight.
	// An event whose payload's NeedsAdvancesWalk holds needs an entry, and Mask fails without one.
	// An empty slice means that the walk reached no inherited id.
	AdvancesAt map[int64][]string
}

// issueKey reports whether key names an issue the reader cannot see.
func (h Hidden) issueKey(key string) bool { return h.Issues[key] }

// issue reports whether key, an issue key or nil, names an issue the reader cannot see.
func (h Hidden) issue(key *string) bool { return key != nil && h.issueKey(*key) }

// reference reports whether the reader cannot see the referenced issue, ask or document.
// A block uses its document. Unknown kinds stay unchanged.
func (h Hidden) reference(reference model.ChangedReference) bool {
	switch reference.Kind {
	case "issue":
		return h.Issues[reference.ID]
	case "ask":
		return h.Asks[reference.ID]
	case "artifact":
		return h.Artifacts[reference.ID]
	case "block":
		return reference.ArtifactID != nil && h.Artifacts[*reference.ArtifactID]
	}
	return false
}

// IssuePayload holds the reference names and decoded fields of one event payload.
// ReadIssues reads it once. Mask uses it without changing it.
type IssuePayload struct {
	Issues, Asks, Artifacts     []string
	HasAdvances                 bool
	members                     map[string]json.RawMessage
	references                  []model.ChangedReference
	referencesRaw               []json.RawMessage
	parent, priorityFrom        *string
	ancestors, blockedBy, needs []string
	hasAncestors                bool
	advances                    []model.IssueAdvance
	advancesRaw                 []json.RawMessage
	hasInherited                bool
	reasonIssues                []string
}

func issueState(eventType string) bool {
	return eventType == "issue.created" || eventType == "issue.updated" || eventType == "issue.closed"
}

// Claims and releases carry the same parent chain as state writes, including a close's release.
// Keep their stored chain whole and apply the same visible-prefix mask to each reader's copy.
func issueAncestryEvent(eventType string) bool {
	return issueState(eventType) || eventType == "issue.claimed" || eventType == "issue.released"
}

func child(eventType string) bool {
	return eventType == "child.added" || eventType == "child.removed" || eventType == "child.status"
}

func result(eventType string) bool {
	return eventType == "result.recorded" || eventType == "result.retracted"
}

var quotedReferencesChanged = []byte(`"` + model.ReferencesChangedKey + `"`)

// ReadIssues reads fields that can name another issue, ask or document.
// A block reference names its document. Other event payloads need no decode.
func ReadIssues(eventType string, payload []byte) (IssuePayload, error) {
	named := issueAncestryEvent(eventType) || child(eventType) || result(eventType) || eventType == delivery.AttributionEventType
	if !named && !bytes.Contains(payload, quotedReferencesChanged) {
		return IssuePayload{}, nil
	}
	if trimmed := bytes.TrimSpace(payload); len(trimmed) == 0 || trimmed[0] != '{' {
		return IssuePayload{}, nil
	}
	read := IssuePayload{}
	if err := json.Unmarshal(payload, &read.members); err != nil {
		return IssuePayload{}, err
	}
	key := func(member string) (*string, error) {
		raw, held := read.members[member]
		if !held {
			return nil, nil
		}
		var value *string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("read %s: %w", member, err)
		}
		if value != nil {
			read.Issues = append(read.Issues, *value)
		}
		return value, nil
	}
	keys := func(member string) ([]string, bool, error) {
		raw, held := read.members[member]
		if !held {
			return nil, false, nil
		}
		var values []string
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, false, fmt.Errorf("read %s: %w", member, err)
		}
		read.Issues = append(read.Issues, values...)
		return values, true, nil
	}
	var err error
	switch {
	case issueAncestryEvent(eventType):
		if read.parent, err = key("parent"); err != nil {
			return IssuePayload{}, err
		}
		if read.priorityFrom, err = key("priority_from"); err != nil {
			return IssuePayload{}, err
		}
		if read.ancestors, read.hasAncestors, err = keys("ancestors"); err != nil {
			return IssuePayload{}, err
		}
		if read.blockedBy, _, err = keys("blocked_by"); err != nil {
			return IssuePayload{}, err
		}
		if read.needs, _, err = keys("needs"); err != nil {
			return IssuePayload{}, err
		}
		if raw, held := read.members["advances"]; held {
			if err := json.Unmarshal(raw, &read.advancesRaw); err != nil {
				return IssuePayload{}, fmt.Errorf("read advances: %w", err)
			}
			read.advances = make([]model.IssueAdvance, len(read.advancesRaw))
			for index, raw := range read.advancesRaw {
				if err := json.Unmarshal(raw, &read.advances[index]); err != nil {
					return IssuePayload{}, fmt.Errorf("read advances: %w", err)
				}
				read.hasInherited = read.hasInherited || read.advances[index].Inherited
			}
			read.HasAdvances = len(read.advances) > 0
		}
	case child(eventType):
		_, err = key("child_key")
	case result(eventType):
		_, err = key("issue")
	case eventType == delivery.AttributionEventType:
		if _, err = key("from"); err == nil {
			_, err = key("to")
		}
		if raw, held := read.members["reason"]; held {
			var reason string
			if err := json.Unmarshal(raw, &reason); err != nil {
				return IssuePayload{}, fmt.Errorf("read attribution reason: %w", err)
			}
			read.reasonIssues = delivery.AttributionReasonIssueKeys(reason)
			read.Issues = append(read.Issues, read.reasonIssues...)
		}
	}
	if err != nil {
		return IssuePayload{}, err
	}
	if raw, held := read.members[model.ReferencesChangedKey]; held {
		if err := json.Unmarshal(raw, &read.referencesRaw); err != nil {
			return IssuePayload{}, fmt.Errorf("read %s: %w", model.ReferencesChangedKey, err)
		}
		read.references = make([]model.ChangedReference, len(read.referencesRaw))
		for index, entry := range read.referencesRaw {
			if err := json.Unmarshal(entry, &read.references[index]); err != nil {
				return IssuePayload{}, fmt.Errorf("read %s: %w", model.ReferencesChangedKey, err)
			}
			reference := read.references[index]
			switch reference.Kind {
			case "issue":
				read.Issues = append(read.Issues, reference.ID)
			case "ask":
				read.Asks = append(read.Asks, reference.ID)
			case "artifact":
				read.Artifacts = append(read.Artifacts, reference.ID)
			case "block":
				if reference.ArtifactID != nil {
					read.Artifacts = append(read.Artifacts, *reference.ArtifactID)
				}
			}
		}
	}
	return read, nil
}

// Mask answers the same issue fields as the reader's API read.
// A hidden parent reads null. The ancestor chain ends before its first hidden issue.
// The priority source and value read null when the source is outside that chain.
// Hidden blockers and changed references are absent. Hidden child and result events are absent too.
// Only open readers keep advances. Where an inherited entry may cross a hidden issue (NeedsAdvancesWalk),
// each one stays only where the walk of event eventID reached it (hidden.AdvancesAt); a missing walk fails Mask.
// components.inherited_from and forced.past name issues in the event's own project.
// Every reader of the event sees that project, so Mask leaves these fields unchanged.
// A shared bus copy names each shortened or removed field in withheld.
// Existing withheld entries stay, including when a kept copy reaches a known holder.
// A rewritten payload uses jsonb's key order (deliverymask.CanonicalObject), as a stored payload does.
// An unchanged payload returns nil and rewritten false. A stored payload is never changed.
func (read IssuePayload) Mask(eventType string, eventID int64, hidden Hidden, withhold bool) (payload json.RawMessage, rewritten, drop bool, err error) {
	if read.NeedsAdvancesWalk(hidden) {
		if _, held := hidden.AdvancesAt[eventID]; !held {
			return nil, false, false, fmt.Errorf("no event-time advances walk for event %d", eventID)
		}
	}
	if read.members == nil || (len(hidden.Issues)+len(hidden.Asks)+len(hidden.Artifacts) == 0 && (!hidden.Priorities || !read.HasAdvances) && hidden.AdvancesAt[eventID] == nil) {
		return nil, false, false, nil
	}
	set := map[string]json.RawMessage{}
	removed := map[string]bool{}
	null := json.RawMessage("null")
	hides := func(member string) bool {
		raw, held := read.members[member]
		if !held {
			return false
		}
		var value *string
		return json.Unmarshal(raw, &value) == nil && hidden.issue(value)
	}
	switch {
	case child(eventType):
		if hides("child_key") {
			return nil, false, true, nil
		}
	case result(eventType):
		if hides("issue") {
			return nil, false, true, nil
		}
	case eventType == delivery.AttributionEventType:
		for _, member := range []string{"from", "to"} {
			if hides(member) {
				set[member] = null
				if _, held := read.members["reason"]; held {
					removed["reason"] = true
				}
			}
		}
		if slices.ContainsFunc(read.reasonIssues, hidden.issueKey) {
			removed["reason"] = true
		}
	case issueAncestryEvent(eventType):
		if hidden.Priorities && read.HasAdvances {
			set["advances"] = json.RawMessage("[]")
		} else if reached := hidden.AdvancesAt[eventID]; reached != nil {
			first := slices.IndexFunc(read.advances, func(entry model.IssueAdvance) bool {
				return entry.Inherited && !slices.Contains(reached, entry.ID)
			})
			if first >= 0 {
				kept := append(make([]json.RawMessage, 0, len(read.advancesRaw)-1), read.advancesRaw[:first]...)
				for index := first + 1; index < len(read.advances); index++ {
					entry := read.advances[index]
					if !entry.Inherited || slices.Contains(reached, entry.ID) {
						kept = append(kept, read.advancesRaw[index])
					}
				}
				if set["advances"], err = json.Marshal(kept); err != nil {
					return nil, false, false, err
				}
			}
		}
		if hidden.issue(read.parent) {
			set["parent"] = null
		}
		var chain []string
		if read.hasAncestors {
			seen := slices.IndexFunc(read.ancestors, hidden.issueKey)
			if seen >= 0 {
				chain = read.ancestors[:seen]
				if set["ancestors"], err = json.Marshal(chain); err != nil {
					return nil, false, false, err
				}
			} else {
				chain = read.ancestors
			}
		} else if read.parent != nil && !hidden.issueKey(*read.parent) {
			chain = []string{*read.parent}
		}
		if read.priorityFrom != nil && !slices.Contains(chain, *read.priorityFrom) {
			set["priority_from"] = null
			if _, held := read.members["resolved_priority"]; held {
				set["resolved_priority"] = null
			}
		}
		for _, dependencies := range []struct {
			field string
			keys  []string
		}{
			{"blocked_by", read.blockedBy},
			{"needs", read.needs},
		} {
			if slices.ContainsFunc(dependencies.keys, hidden.issueKey) {
				// The clone of a list that holds a hidden key is not nil, so an emptied list reads [].
				if set[dependencies.field], err = json.Marshal(slices.DeleteFunc(slices.Clone(dependencies.keys), hidden.issueKey)); err != nil {
					return nil, false, false, err
				}
			}
		}
	}
	if read.references != nil {
		first := slices.IndexFunc(read.references, hidden.reference)
		if first >= 0 {
			kept := slices.Clone(read.referencesRaw[:first])
			for index := first + 1; index < len(read.references); index++ {
				if !hidden.reference(read.references[index]) {
					kept = append(kept, read.referencesRaw[index])
				}
			}
			if len(kept) == 0 {
				removed[model.ReferencesChangedKey] = true
			} else if set[model.ReferencesChangedKey], err = json.Marshal(kept); err != nil {
				return nil, false, false, err
			}
		}
	}
	if len(set) == 0 && len(removed) == 0 {
		return nil, false, false, nil
	}
	members := maps.Clone(read.members)
	for member := range removed {
		delete(members, member)
	}
	maps.Copy(members, set)
	if withhold {
		var fields []string
		if raw, held := members["withheld"]; held {
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, false, false, fmt.Errorf("read withheld: %w", err)
			}
		}
		for member := range set {
			fields = append(fields, member)
		}
		for member := range removed {
			fields = append(fields, member)
		}
		slices.Sort(fields)
		fields = slices.Compact(fields)
		members["withheld"], err = json.Marshal(fields)
		if err != nil {
			return nil, false, false, err
		}
	}
	ordered, err := deliverymask.CanonicalObject(members)
	if err != nil {
		return nil, false, false, err
	}
	return ordered, true, false, nil
}
