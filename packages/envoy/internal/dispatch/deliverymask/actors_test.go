package deliverymask

//ci:reads packages/contracts/fixtures/dispatch-event-actors.json TestTheEventActorSitesAreTheContracts holds EventActorSites to the sites the contracts' test derives from the written payload schemas

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheEventActorSitesAreTheContracts: EventActorSites is the list the event contracts derive
// from every written payload schema of the DispatchEvent union
// (packages/contracts/src/dispatch-api-event-actors.test.ts), so a payload field the contracts add
// that carries an actor, an act or a role holder fails here until the mask reads it. A
// session_title outside an actor would be a site of a kind no mask reads, and fails too.
func TestTheEventActorSitesAreTheContracts(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-event-actors.json"))
	if err != nil {
		t.Fatalf("read the contracts' event actor sites: %v", err)
	}
	var contracts map[string][]Site
	if err := json.Unmarshal(data, &contracts); err != nil {
		t.Fatalf("decode the contracts' event actor sites: %v", err)
	}
	ordered := func(sites []Site) []Site {
		sorted := slices.Clone(sites)
		slices.SortFunc(sorted, func(a, b Site) int {
			return strings.Compare(string(a.Kind)+" "+a.Path, string(b.Kind)+" "+b.Path)
		})
		return sorted
	}
	for eventType, sites := range contracts {
		for _, site := range sites {
			if site.Kind != SiteActor && site.Kind != SiteAct && site.Kind != SiteRoleHolder {
				t.Errorf("the contracts place a %s at %s of %s, which no mask reads", site.Kind, site.Path, eventType)
			}
		}
		if got, want := ordered(EventActorSites[eventType]), ordered(sites); !reflect.DeepEqual(got, want) {
			t.Errorf("EventActorSites[%q] = %v, want the contracts' %v", eventType, got, want)
		}
	}
	for eventType := range EventActorSites {
		if _, listed := contracts[eventType]; !listed {
			t.Errorf("EventActorSites names %s, which the contracts place no site in", eventType)
		}
	}
}

const (
	hiddenSession  = "ses_hidden"
	visibleSession = "ses_visible"
)

func hiddenSet() map[string]bool { return map[string]bool{hiddenSession: true} }

// TestAHiddenSessionActorReadsAsItsKindAndIDAlone: an actor of a hidden session reads as a new
// actor of its kind and id, an act naming one as an act of that session alone, and every other
// actor as it is; what the actor in hand points to is never written.
func TestAHiddenSessionActorReadsAsItsKindAndIDAlone(t *testing.T) {
	t.Parallel()
	project, owner := "PRIV", "ada@example.com"
	titled := model.Actor{
		Kind: "session", ID: hiddenSession, Origin: &model.ActorOrigin{SessionTitle: "The hidden work", Host: "box"},
		Owner: &owner, Project: &project, Proven: true, Act: &model.ActorAct{Session: visibleSession},
	}
	if got, reduced := ReduceActor(hiddenSet(), titled); !reduced || !reflect.DeepEqual(got, model.Actor{Kind: "session", ID: hiddenSession}) {
		t.Errorf("ReduceActor(hidden titled session) = %+v, %t; want its kind and id alone", got, reduced)
	}
	if titled.Origin == nil || titled.Origin.SessionTitle != "The hidden work" || titled.Act == nil {
		t.Errorf("ReduceActor wrote the actor it read: %+v", titled)
	}
	visible := titled
	visible.ID = visibleSession
	if got, reduced := ReduceActor(hiddenSet(), visible); reduced || !reflect.DeepEqual(got, visible) {
		t.Errorf("ReduceActor(visible session) = %+v, %t; want it whole", got, reduced)
	}
	bare := model.Actor{Kind: "session", ID: hiddenSession}
	if got, reduced := ReduceActor(hiddenSet(), bare); reduced || !reflect.DeepEqual(got, bare) {
		t.Errorf("ReduceActor(bare hidden session) = %+v, %t; want it as it is, unchanged", got, reduced)
	}
	act := &model.ActorAct{Session: hiddenSession, SessionProven: true, TokenID: "tok", TokenName: "laptop", Scopes: []string{"person"}}
	person := model.Actor{Kind: "user", ID: owner, Act: act, Proven: true}
	got, reduced := ReduceActor(hiddenSet(), person)
	if want := (model.Actor{Kind: "user", ID: owner, Act: &model.ActorAct{Session: hiddenSession}, Proven: true}); !reduced || !reflect.DeepEqual(got, want) {
		t.Errorf("ReduceActor(person acting through a hidden session) = %+v, %t; want %+v", got, reduced, want)
	}
	if got.Act == act || act.TokenID != "tok" || len(act.Scopes) != 1 {
		t.Errorf("ReduceActor wrote the act it read: %+v", act)
	}
	if got := AppendActorSessions(nil, titled); !reflect.DeepEqual(got, []string{hiddenSession}) {
		t.Errorf("AppendActorSessions(titled) = %v, want the session alone: its act names a session and nothing more", got)
	}
	if got := AppendActorSessions(nil, person); !reflect.DeepEqual(got, []string{hiddenSession}) {
		t.Errorf("AppendActorSessions(person acting through a session) = %v, want the act's session", got)
	}
	if got := AppendActorSessions(nil, bare); len(got) != 0 {
		t.Errorf("AppendActorSessions(bare session) = %v, want none: nothing of it is reduced", got)
	}
	if got := AppendActSession(nil, &model.ActorAct{Session: hiddenSession}); len(got) != 0 {
		t.Errorf("AppendActSession(session alone) = %v, want none", got)
	}
}

// TestAPayloadNamesAHiddenSessionAsASessionIDThatDoesNotExist: a stored payload's actors, acts and
// role holders read for a reader that does not see a session as they would were the session's id
// one that does not exist: each actor its kind and id, each act its session, each holder gone,
// every other byte as stored, a field the mask does not know and a string's escapes included, in
// jsonb's key order; and with nothing hidden, or only visible sessions, no rewrite at all.
func TestAPayloadNamesAHiddenSessionAsASessionIDThatDoesNotExist(t *testing.T) {
	t.Parallel()
	type row struct {
		name, eventType, payload, want string
		sessions                       []string
	}
	rows := []row{{
		name:      "a comment whose author and quoted deleter are hidden",
		eventType: "comment.created",
		payload: `{"id": "c1", "body": "Tests pass \u003cnow\u003e", "author": {"id": "ses_hidden", "kind": "session", "proven": true, "origin": {"host": "box", "session_title": "The hidden work"}}, ` +
			`"later": {"z": 1, "aa": [3, 1]}, "deleted_by": null, "reply_block": {"text": "q", "deleted_by": {"id": "ses_hidden", "kind": "session", "owner": "ada"}}, ` +
			`"resolved_by": {"id": "ses_visible", "kind": "session", "origin": {"session_title": "Seen"}}}`,
		want: `{"id":"c1","body":"Tests pass \u003cnow\u003e","later":{"z":1,"aa":[3,1]},"author":{"id":"ses_hidden","kind":"session"},"deleted_by":null,` +
			`"reply_block":{"text":"q","deleted_by":{"id":"ses_hidden","kind":"session"}},"resolved_by":{"id":"ses_visible","kind":"session","origin":{"session_title":"Seen"}}}`,
		sessions: []string{hiddenSession, hiddenSession, visibleSession},
	}, {
		name:      "the role holders of an issue, one of them hidden",
		eventType: "issue.role_holders_changed",
		payload:   `{"key": "PUBA-1", "holders": [{"role": "tester", "session": "ses_hidden"}, {"role": "tester", "session": "ses_visible"}], "previous_holders": [{"role": "tester", "session": "ses_hidden"}]}`,
		want:      `{"key":"PUBA-1","holders":[{"role":"tester","session":"ses_visible"}],"previous_holders":[]}`,
		sessions:  []string{hiddenSession, visibleSession, hiddenSession},
	}, {
		name:      "an answer and its previous answer made through a hidden session",
		eventType: "ask.answered",
		payload:   `{"answer": {"act": {"scopes": ["person"], "session": "ses_hidden", "token_id": "t1"}, "selected": ["Yes"]}, "author": {"id": "ses_visible", "kind": "session"}, "previous_answer": {"act": {"session": "ses_hidden"}}}`,
		want:      `{"answer":{"act":{"session":"ses_hidden"},"selected":["Yes"]},"author":{"id":"ses_visible","kind":"session"},"previous_answer":{"act":{"session":"ses_hidden"}}}`,
		sessions:  []string{hiddenSession},
	}, {
		name:      "a person's withdrawal through a hidden session keeps the person",
		eventType: "message.created",
		payload:   `{"author": {"id": "ada", "act": {"session": "ses_hidden", "session_proven": true}, "kind": "user", "proven": true}, "deliveries": [{"requested_by": {"id": "ses_hidden", "kind": "session", "service": "sa"}, "attempt": 1}]}`,
		want:      `{"author":{"id":"ada","act":{"session":"ses_hidden"},"kind":"user","proven":true},"deliveries":[{"attempt":1,"requested_by":{"id":"ses_hidden","kind":"session"}}]}`,
		sessions:  []string{hiddenSession, hiddenSession},
	}, {
		name:      "the approval a document retirement superseded",
		eventType: "document.retired",
		payload:   `{"artifact_id":"a1","superseded_approval":{"approved_by":{"id":"ses_hidden","kind":"session","origin":{"session_title":"The hidden approval"}},"review_id":"r1","approved_version":1,"kind":"person"}}`,
		want:      `{"artifact_id":"a1","superseded_approval":{"kind":"person","review_id":"r1","approved_by":{"id":"ses_hidden","kind":"session"},"approved_version":1}}`,
		sessions:  []string{hiddenSession},
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessions, err := PayloadActorSessions(row.eventType, []byte(row.payload))
			if err != nil {
				t.Fatalf("PayloadActorSessions: %v", err)
			}
			if !reflect.DeepEqual(sessions, row.sessions) {
				t.Errorf("PayloadActorSessions = %v, want %v", sessions, row.sessions)
			}
			masked, rewritten, err := MaskPayloadActors(row.eventType, []byte(row.payload), hiddenSet())
			if err != nil || !rewritten {
				t.Fatalf("MaskPayloadActors = %s, %t, %v; want a rewrite", masked, rewritten, err)
			}
			if string(masked) != row.want {
				t.Errorf("MaskPayloadActors =\n%s\nwant\n%s", masked, row.want)
			}
			if again, rewritten, err := MaskPayloadActors(row.eventType, masked, hiddenSet()); err != nil || rewritten || again != nil {
				t.Errorf("MaskPayloadActors of the masked payload = %s, %t, %v; want no second rewrite", again, rewritten, err)
			}
			if same, rewritten, err := MaskPayloadActors(row.eventType, []byte(row.payload), map[string]bool{"ses_nobody_named": true}); err != nil || rewritten || same != nil {
				t.Errorf("MaskPayloadActors with no named session hidden = %s, %t, %v; want no rewrite", same, rewritten, err)
			}
		})
	}
	t.Run("an event type with no site", func(t *testing.T) {
		t.Parallel()
		payload := []byte(`{"session_id": "ses_hidden", "attempt": 1}`)
		if masked, rewritten, err := MaskPayloadActors("message.withdrawn", payload, hiddenSet()); err != nil || rewritten || masked != nil {
			t.Errorf("MaskPayloadActors(message.withdrawn) = %s, %t, %v; want no rewrite: its actor is the header's", masked, rewritten, err)
		}
	})
}

// TestAMaskedPayloadListsItsKeysAsOneOfASessionThatDoesNotExist: a payload that names a hidden
// session, masked, is byte for byte the payload that names a session id that does not exist, which
// Dispatch stores as its kind and id, so the order of its keys tells a reader nothing.
func TestAMaskedPayloadListsItsKeysAsOneOfASessionThatDoesNotExist(t *testing.T) {
	t.Parallel()
	hidden := `{"author": {"id": "ses_hidden", "kind": "session", "origin": {"session_title": "T"}}, "id": "m1", "unknown_later": [{"b": 1, "a": 2}]}`
	missing := `{"author": {"id": "ses_hidden", "kind": "session"}, "id": "m1", "unknown_later": [{"b": 1, "a": 2}]}`
	masked, rewritten, err := MaskPayloadActors("message.edited", []byte(hidden), hiddenSet())
	if err != nil || !rewritten {
		t.Fatalf("MaskPayloadActors = %s, %t, %v", masked, rewritten, err)
	}
	want, err := Canonical([]byte(missing))
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	if string(masked) != string(want) {
		t.Errorf("the masked payload\n%s\ndiffers from the one of a session id that does not exist\n%s", masked, want)
	}
}

// Red patch: remove document.retired from EventActorSites. Neither its feed nor shared copy
// then reduces the approval actor. Removing the contract's optional withheld field separately
// fails dispatch-api-withheld.test.ts's written-payload census.
func TestARetirementCopyMasksOnlyItsApprovalActor(t *testing.T) {
	t.Parallel()
	const original = `{"artifact_id":"a1","superseded_approval":{"review_id":"r1","approved_by":{"kind":"session","id":"ses_hidden","origin":{"session_title":"The hidden approval"}}}}`
	const bare = `{"artifact_id":"a1","superseded_approval":{"review_id":"r1","approved_by":{"kind":"session","id":"ses_hidden"}}}`
	for _, shared := range []bool{false, true} {
		masked, changed, err := MaskPayloadActorCopy("document.retired", []byte(original), hiddenSet(), shared)
		if err != nil || !changed {
			t.Fatalf("retirement copy shared=%t changed=%t: %v", shared, changed, err)
		}
		want := []byte(bare)
		if shared {
			want = []byte(strings.TrimSuffix(bare, "}") + `,"withheld":["superseded_approval"]}`)
		}
		want, err = Canonical(want)
		if err != nil {
			t.Fatal(err)
		}
		if string(masked) != string(want) {
			t.Errorf("retirement shared=%t = %s, want %s", shared, masked, want)
		}
		if masked, changed, err := MaskPayloadActorCopy("document.retired", []byte(original), nil, shared); err != nil || changed || masked != nil {
			t.Errorf("all-public retirement shared=%t changed=%t: %s (%v)", shared, changed, masked, err)
		}
	}
}
