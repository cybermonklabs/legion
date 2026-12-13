package deliverymask

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A reader reads a session it does not see as a session id that does not exist:
// a stored actor of such a session reads as its kind and its id alone, {"kind":"session","id":...},
// with no origin (its title, host, machine, directory, tmux and pane), owner, service, project,
// act or proven mark; an act that names such a session names it and nothing more,
// {"session":...}; and a list of an issue's role holders leaves such a session out. The object,
// the event or the claim that carries the actor stays readable, and its id stays, since an id
// alone tells a reader nothing a session id that does not exist would not. A reader who sees the
// session reads every field, and so does every reader of a session actor that carries no more
// than its kind and id, or of an act that carries no more than its session: the reduction leaves
// those as they are, so no sight is read for them (AppendActorSessions).
//
// ReduceActor and ReduceAct read a typed actor, as an answer of the api holds one. The rest of this
// file reads a stored event payload, whose actors the event contracts place (EventActorSites):
// PayloadActorSessions names the sessions a payload's reading turns on, and MaskPayloadActors
// rewrites it for a reader, in jsonb's key order (Canonical) and with every other byte of the
// payload kept, so a payload that names a hidden session lists its keys as one that names a
// session id that does not exist does. Nothing here rewrites a stored row or event.

// sessionKind is the kind of an actor that is a session.
const sessionKind = "session"

// ReduceActor is actor as a reader reads it for whom hidden holds the sessions it does not see,
// and whether that differs from actor: a session actor of a hidden session as a new actor of its
// kind and id alone, a person's actor whose act names a hidden session with that act reduced
// (ReduceAct), and every other actor as it is. It writes nothing actor points to.
func ReduceActor(hidden map[string]bool, actor model.Actor) (model.Actor, bool) {
	if actor.Kind == sessionKind && hidden[actor.ID] {
		if !actorCarriesMore(actor) {
			return actor, false
		}
		return model.Actor{Kind: actor.Kind, ID: actor.ID}, true
	}
	act, reduced := ReduceAct(hidden, actor.Act)
	if !reduced {
		return actor, false
	}
	actor.Act = act
	return actor, true
}

// ReduceAct is act as a reader reads it for whom hidden holds the sessions it does not see, and
// whether that differs from act: an act that names a hidden session as a new act naming that
// session alone, and every other act, nil included, as it is.
func ReduceAct(hidden map[string]bool, act *model.ActorAct) (*model.ActorAct, bool) {
	if act == nil || act.Session == "" || !hidden[act.Session] || !actCarriesMore(*act) {
		return act, false
	}
	return &model.ActorAct{Session: act.Session}, true
}

// AppendActorSessions is sessions with each session appended whose sight decides how actor reads
// (ReduceActor): its id, for a session actor that carries more than its kind and id, and its
// act's session, for an act that carries more than its session.
func AppendActorSessions(sessions []string, actor model.Actor) []string {
	if actor.Kind == sessionKind && actorCarriesMore(actor) {
		sessions = append(sessions, actor.ID)
	}
	return AppendActSession(sessions, actor.Act)
}

// AppendActSession is sessions with act's session appended where its sight decides how act reads
// (ReduceAct).
func AppendActSession(sessions []string, act *model.ActorAct) []string {
	if act != nil && act.Session != "" && actCarriesMore(*act) {
		sessions = append(sessions, act.Session)
	}
	return sessions
}

// actorCarriesMore reports whether actor carries a field of its record beyond its kind and id,
// one a reader that does not see its session does not read.
func actorCarriesMore(actor model.Actor) bool {
	return actor.Origin != nil || actor.Owner != nil || actor.Service != nil || actor.Project != nil ||
		actor.Act != nil || actor.Proven
}

// actCarriesMore reports whether act carries a field beyond its session.
func actCarriesMore(act model.ActorAct) bool {
	return act.SessionProven || act.TokenID != "" || act.TokenName != "" || len(act.Scopes) > 0
}

// SiteKind is what a site of an event payload holds (Site).
type SiteKind string

const (
	// SiteActor is an actor (the contracts' ActorSchema): ReduceActor reads it.
	SiteActor SiteKind = "actor"
	// SiteAct is an act outside an actor (ActorActSchema): ReduceAct reads it.
	SiteAct SiteKind = "act"
	// SiteRoleHolder is an entry of a list of an issue's role holders (IssueRoleHolderRecordSchema),
	// which a reader that does not see its session reads with the entry left out.
	SiteRoleHolder SiteKind = "role_holder"
)

// Site is one place a stored event payload holds a session: its path, each member from the
// payload's root joined by ".", with "[]" after a member for each element of the array it holds,
// and what it holds there.
type Site struct {
	Path string   `json:"path"`
	Kind SiteKind `json:"kind"`
}

var (
	issueStateSites = []Site{{"claim.actor", SiteActor}, {"created_by", SiteActor}}
	issueClaimSites = []Site{{"claim.actor", SiteActor}, {"previous_claim.actor", SiteActor}}
	artifactSites   = []Site{
		{"artifact.approval.by", SiteActor}, {"artifact.approval.requested_by", SiteActor},
		{"artifact.created_by", SiteActor}, {"artifact.deleted_by", SiteActor}, {"artifact.versions[].authors[]", SiteActor},
	}
	askSites = []Site{
		{"answer.act", SiteAct}, {"approval.approved.by", SiteActor}, {"author", SiteActor},
		{"last_reply.author", SiteActor}, {"resolution.actor", SiteActor},
	}
	commentSites = []Site{
		{"author", SiteActor}, {"deleted_by", SiteActor}, {"reply_block.deleted_by", SiteActor}, {"resolved_by", SiteActor},
	}
	messageSites = []Site{
		{"author", SiteActor}, {"deleted_by", SiteActor}, {"deliveries[].requested_by", SiteActor},
		{"reply_block.deleted_by", SiteActor},
	}
	bySites       = []Site{{"by", SiteActor}}
	reviewSites   = []Site{{"actor", SiteActor}}
	blockSites    = []Site{{"disturbed_by", SiteActor}}
	sourceSites   = []Site{{"source.created_by", SiteActor}}
	holderSites   = []Site{{"holders[]", SiteRoleHolder}, {"previous_holders[]", SiteRoleHolder}}
	askEditSites  = append(slices.Clone(askSites), Site{"edited_by", SiteActor}, Site{"rewrite.asked_by", SiteActor})
	askAnswerSite = append(slices.Clone(askSites), Site{"previous_answer.act", SiteAct})
)

// EventActorSites is every site of each event type's payload as the event contracts write it:
// packages/contracts/fixtures/dispatch-event-actors.json, which the contracts' own test derives
// from the written payload schemas of the DispatchEvent union and TestTheEventActorSitesAreTheContracts
// holds this table to. An event type that holds none is absent. Its header actor is no site of
// its payload: the api reads it as a typed actor (ReduceActor).
var EventActorSites = map[string][]Site{
	"artifact.approved":                    reviewSites,
	"artifact.changes_requested":           reviewSites,
	"artifact.created":                     artifactSites,
	"artifact.removed":                     artifactSites,
	"artifact.renamed":                     artifactSites,
	"artifact.restored":                    artifactSites,
	"artifact.version":                     {{"version.authors[]", SiteActor}},
	"ask.anchor_refreshed":                 askSites,
	"ask.answered":                         askAnswerSite,
	"ask.asked_of":                         askSites,
	"ask.edited":                           askEditSites,
	"ask.follower_added":                   bySites,
	"ask.follower_removed":                 bySites,
	"ask.handed_back":                      askSites,
	"ask.opened":                           askSites,
	"ask.resolved":                         askSites,
	"block.invalid":                        blockSites,
	"block.repaired":                       blockSites,
	"comment.anchor_refreshed":             commentSites,
	"comment.answered":                     commentSites,
	"comment.created":                      commentSites,
	"comment.deleted":                      commentSites,
	"comment.edited":                       commentSites,
	"comment.reopened":                     commentSites,
	"comment.resolved":                     commentSites,
	"document.retired":                     {{"superseded_approval.approved_by", SiteActor}},
	"issue.claimed":                        issueClaimSites,
	"issue.closed":                         issueStateSites,
	"issue.created":                        issueStateSites,
	"issue.released":                       issueClaimSites,
	"issue.role_holders_changed":           holderSites,
	"issue.updated":                        issueStateSites,
	"message.answered":                     messageSites,
	"message.created":                      messageSites,
	"message.deleted":                      messageSites,
	"message.edited":                       messageSites,
	"settings.architecture_source.updated": sourceSites,
	"settings.repo_project.updated":        {{"mapping.created_by", SiteActor}},
	"settings.spec_source.updated":         sourceSites,
	"subscription.remove_requested":        bySites,
	"subscription.removed":                 bySites,
	"suggestion.accepted":                  commentSites,
	"suggestion.rejected":                  commentSites,
	"thread.follower_added":                bySites,
	"thread.follower_removed":              bySites,
}

// elementStep is the step of a site's path into each element of an array.
const elementStep = "[]"

// siteSteps is a site's path as the steps a walk takes: each member, and elementStep for each
// element of an array.
type siteSteps struct {
	path  string
	steps []string
	kind  SiteKind
}

// eventSiteSteps is EventActorSites with each path split into its steps, once.
var eventSiteSteps = func() map[string][]siteSteps {
	split := make(map[string][]siteSteps, len(EventActorSites))
	for eventType, sites := range EventActorSites {
		for _, site := range sites {
			var steps []string
			for _, member := range strings.Split(site.Path, ".") {
				name, elements := member, 0
				for strings.HasSuffix(name, elementStep) {
					name, elements = strings.TrimSuffix(name, elementStep), elements+1
				}
				steps = append(steps, name)
				for range elements {
					steps = append(steps, elementStep)
				}
			}
			split[eventType] = append(split[eventType], siteSteps{path: site.Path, steps: steps, kind: site.Kind})
		}
	}
	return split
}()

// PayloadActorSessions is every session whose sight decides how payload, the stored payload of an
// event of eventType, reads (MaskPayloadActors): each actor's and act's (AppendActorSessions) and
// each role holder's. A site whose value is no object of its kind names none.
func PayloadActorSessions(eventType string, payload []byte) ([]string, error) {
	var sessions []string
	for _, site := range eventSiteSteps[eventType] {
		err := eachSiteValue(payload, site.steps, func(value []byte) {
			switch site.kind {
			case SiteActor:
				if actor, ok := decodeActor(value); ok {
					sessions = AppendActorSessions(sessions, actor)
				}
			case SiteAct:
				if act, ok := decodeAct(value); ok {
					sessions = AppendActSession(sessions, &act)
				}
			case SiteRoleHolder:
				if session := holderSession(value); session != "" {
					sessions = append(sessions, session)
				}
			}
		})
		if err != nil {
			return nil, fmt.Errorf("read %s of %s: %w", site.path, eventType, err)
		}
	}
	return sessions, nil
}

// MaskPayloadActors is payload, the stored payload of an event of eventType, as a reader reads it
// for whom hidden holds the sessions it does not see: each actor and act of its sites reduced
// (ReduceActor, ReduceAct) and each role holder of a hidden session left out of its list, with
// every other byte as stored, in Canonical form. rewritten is false, and the payload nil, where
// nothing it names is hidden.
func MaskPayloadActors(eventType string, payload []byte, hidden map[string]bool) (json.RawMessage, bool, error) {
	return maskPayloadActors(eventType, payload, hidden, false)
}

// MaskPayloadActorCopy applies the same reductions as MaskPayloadActors to a bus copy.
// A shared copy names each reduced site's top-level payload field in withheld.
// Existing markers stay even when the next reader is a known session.
func MaskPayloadActorCopy(eventType string, payload []byte, hidden map[string]bool, shared bool) (json.RawMessage, bool, error) {
	return maskPayloadActors(eventType, payload, hidden, shared)
}

func maskPayloadActors(eventType string, payload []byte, hidden map[string]bool, shared bool) (json.RawMessage, bool, error) {
	sites := eventSiteSteps[eventType]
	if len(sites) == 0 || len(hidden) == 0 {
		return nil, false, nil
	}
	masked, rewritten := payload, false
	var fields []string
	for _, site := range sites {
		next, changed, err := maskSite(masked, site.steps, site.kind, hidden)
		if err != nil {
			return nil, false, fmt.Errorf("mask %s of %s: %w", site.path, eventType, err)
		}
		if changed {
			masked, rewritten = next, true
			if shared {
				fields = append(fields, site.steps[0])
			}
		}
	}
	if !rewritten {
		return nil, false, nil
	}
	if shared {
		var err error
		if masked, err = MarkWithheld(masked, fields...); err != nil {
			return nil, false, err
		}
	}
	ordered, err := Canonical(masked)
	if err != nil {
		return nil, false, fmt.Errorf("order the masked payload of %s: %w", eventType, err)
	}
	return ordered, true, nil
}

// MarkWithheld merges fields into object's top-level withheld list, in name order.
// Every other member keeps its bytes and its position. An existing marker is never removed.
func MarkWithheld(object []byte, fields ...string) (json.RawMessage, error) {
	found, err := members(object)
	if err != nil {
		return nil, err
	}
	var names []string
	at := lastMember(found, "withheld")
	if at >= 0 {
		if err := json.Unmarshal(found[at].value, &names); err != nil {
			return nil, fmt.Errorf("read withheld: %w", err)
		}
	}
	names = append(names, fields...)
	slices.Sort(names)
	encoded, err := json.Marshal(slices.Compact(names))
	if err != nil {
		return nil, err
	}
	if at >= 0 {
		return ReplaceMember(object, "withheld", encoded)
	}
	value := bytes.TrimSpace(object)
	member := []byte(`"withheld":`)
	if len(found) > 0 {
		member = append([]byte{','}, member...)
	}
	return slices.Concat(value[:len(value)-1], member, encoded, []byte{'}'}), nil
}

// eachSiteValue calls visit with each value raw holds at steps: a member that is absent, and a
// value that is no object where a member is read or no array where its elements are, hold none.
func eachSiteValue(raw []byte, steps []string, visit func([]byte)) error {
	value := bytes.TrimSpace(raw)
	if len(steps) == 0 {
		visit(value)
		return nil
	}
	if steps[0] == elementStep {
		if len(value) == 0 || value[0] != '[' {
			return nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return err
		}
		for _, item := range items {
			if err := eachSiteValue(item, steps[1:], visit); err != nil {
				return err
			}
		}
		return nil
	}
	if len(value) == 0 || value[0] != '{' {
		return nil
	}
	found, err := members(value)
	if err != nil {
		return err
	}
	if at := lastMember(found, steps[0]); at >= 0 {
		return eachSiteValue(found[at].value, steps[1:], visit)
	}
	return nil
}

// maskSite is raw with the value it holds at steps masked as a site of kind (reduceSite), and a
// role holder of a hidden session left out of the list that holds it, every other byte kept, and
// whether that changed anything.
func maskSite(raw []byte, steps []string, kind SiteKind, hidden map[string]bool) ([]byte, bool, error) {
	value := bytes.TrimSpace(raw)
	if len(steps) == 0 {
		return reduceSite(value, kind, hidden)
	}
	if steps[0] == elementStep {
		if len(value) == 0 || value[0] != '[' {
			return raw, false, nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return nil, false, err
		}
		kept := make([]json.RawMessage, 0, len(items))
		changed := false
		for _, item := range items {
			if len(steps) == 1 && kind == SiteRoleHolder {
				if hidden[holderSession(item)] {
					changed = true
					continue
				}
				kept = append(kept, item)
				continue
			}
			next, itemChanged, err := maskSite(item, steps[1:], kind, hidden)
			if err != nil {
				return nil, false, err
			}
			changed = changed || itemChanged
			kept = append(kept, next)
		}
		if !changed {
			return raw, false, nil
		}
		return JoinArray(kept), true, nil
	}
	if len(value) == 0 || value[0] != '{' {
		return raw, false, nil
	}
	found, err := members(value)
	if err != nil {
		return nil, false, err
	}
	at := lastMember(found, steps[0])
	if at < 0 {
		return raw, false, nil
	}
	next, changed, err := maskSite(found[at].value, steps[1:], kind, hidden)
	if err != nil || !changed {
		return raw, false, err
	}
	return slices.Concat(value[:found[at].start], next, value[found[at].end:]), true, nil
}

// reduceSite is value, the value of a site of kind, as the reader for whom hidden holds the
// sessions it does not see reads it, and whether it changed. A hidden session actor reads as an
// object of its kind and id alone, an act of a hidden session as one of its session alone, and a
// person's actor whose act names a hidden session with that act so reduced and every other
// member kept; each member that stays keeps its stored bytes, and a reduced object is in
// Canonical form. A value that is no object of its kind, null included, is left as it is.
func reduceSite(value []byte, kind SiteKind, hidden map[string]bool) ([]byte, bool, error) {
	switch kind {
	case SiteActor:
		actor, ok := decodeActor(value)
		if !ok {
			return value, false, nil
		}
		if _, changed := ReduceActor(hidden, actor); !changed {
			return value, false, nil
		}
		found, err := members(value)
		if err != nil {
			return nil, false, err
		}
		if actor.Kind == sessionKind && hidden[actor.ID] {
			object, err := keptMembers(found, "id", "kind")
			return object, err == nil, err
		}
		// ReduceActor changed nothing but the act, which a person's actor that names a hidden
		// session in it holds.
		act, err := members(found[lastMember(found, "act")].value)
		if err != nil {
			return nil, false, err
		}
		reduced, err := keptMembers(act, "session")
		if err != nil {
			return nil, false, err
		}
		replaced, err := ReplaceMember(value, "act", reduced)
		return replaced, err == nil, err
	case SiteAct:
		act, ok := decodeAct(value)
		if !ok {
			return value, false, nil
		}
		if _, changed := ReduceAct(hidden, &act); !changed {
			return value, false, nil
		}
		found, err := members(value)
		if err != nil {
			return nil, false, err
		}
		reduced, err := keptMembers(found, "session")
		return reduced, err == nil, err
	}
	return value, false, nil
}

// keptMembers is the object of the last of found's members of each of names, with the bytes it was
// stored with, in Canonical form.
func keptMembers(found []member, names ...string) ([]byte, error) {
	kept := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		if at := lastMember(found, name); at >= 0 {
			kept[name] = found[at].value
		}
	}
	return CanonicalObject(kept)
}

// decodeActor is value read as an actor, and false for a value that is no object or does not read
// as one.
func decodeActor(value []byte) (model.Actor, bool) {
	var actor model.Actor
	if len(value) == 0 || value[0] != '{' || json.Unmarshal(value, &actor) != nil {
		return model.Actor{}, false
	}
	return actor, true
}

// decodeAct is value read as an act, and false for a value that is no object or does not read as
// one.
func decodeAct(value []byte) (model.ActorAct, bool) {
	var act model.ActorAct
	if len(value) == 0 || value[0] != '{' || json.Unmarshal(value, &act) != nil {
		return model.ActorAct{}, false
	}
	return act, true
}

// holderSession is the session a role holder's entry names, "" for an entry that names none or
// does not read as one.
func holderSession(value []byte) string {
	var holder struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(value, &holder) != nil {
		return ""
	}
	return holder.Session
}

// lastMember is the index of the last of found's members named key, -1 for none: the member a
// decoder reads and jsonb keeps.
func lastMember(found []member, key string) int {
	for index := len(found) - 1; index >= 0; index-- {
		if found[index].key == key {
			return index
		}
	}
	return -1
}

// JoinArray is the JSON array of items, each one JSON value, in their order and with their bytes.
func JoinArray(items []json.RawMessage) []byte {
	joined := []byte{'['}
	for index, item := range items {
		if index > 0 {
			joined = append(joined, ',')
		}
		joined = append(joined, item...)
	}
	return append(joined, ']')
}
