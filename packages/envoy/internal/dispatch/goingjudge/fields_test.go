package goingjudge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

const (
	fieldUpdate    = "dispatch_issue_update"
	statusQuestion = "operation:dispatch_issue_update:status"
	prioQuestion   = "operation:dispatch_issue_update:priority"
	assignQuestion = "operation:dispatch_issue_update:assignee"
	assigneeChoice = "argument:assignee"
	literalWords   = "reopen this as todo and make it P0, it paged nobody last night"
	compoundWords  = "Assign DEMO-17 to eli and set it to todo."
	compoundRows   = `{"DEMO-17":{"assignee":"eli@example.com","status":"todo"}}`
	eli            = "eli@example.com"
	otherEli       = "z-eli@example.com"
	sameLocalEli   = "eli@example.net"
	nearbyEli      = "elina@example.com"

	// The directory adapter returns substring hits, not eligible assignments.
	oneEli  = `[{"name":"Elina","email":"elina@example.com"},{"name":"Eli","email":"eli@example.com"}]`
	twoElis = `[{"name":"Eli","email":"z-eli@example.com"},{"name":"Elina","email":"elina@example.com"},{"name":"Eli","email":"eli@example.com"}]`
)

func TestJ1InstalledFieldLiterals(t *testing.T) {
	for _, tc := range []struct {
		name, words, page, unavailable, want string
		issues, operations                   []string
		declinePriority                      bool
	}{
		{"status and numeric zero", literalWords, "OPS-7", "", `{"OPS-7":{"status":"todo","priority":0}}`, []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, false},
		{"only status on named issues", "Move OPS-21 and OPS-31 to backlog.", "", "", `{"OPS-21":{"status":"backlog"},"OPS-31":{"status":"backlog"}}`, []string{"OPS-21", "OPS-31"}, []string{statusQuestion}, false},
		{"priority mentioned only as context", "Move OPS-7 to backlog because yesterday's P0 page was mistaken.", "", "", `{"OPS-7":{"status":"backlog"}}`, []string{"OPS-7"}, []string{statusQuestion}, false},
		{"out of range", strings.Replace(literalWords, "P0", "P4", 1), "OPS-7", "", "", []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, false},
		{"fractional priority", strings.Replace(literalWords, "P0", "P1.5", 1), "OPS-7", "", "", []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, false},
		{"unknown status", strings.Replace(literalWords, "todo", "not-a-status", 1), "OPS-7", "", "", []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, false},
		{"priority missing from schema", literalWords, "OPS-7", "priority", "", []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, false},
		{"priority explicitly rejected", literalWords, "OPS-7", "", "", []string{"OPS-7"}, []string{statusQuestion, prioQuestion}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := fieldRig{t: t, input: Input{Words: tc.words, PageIssue: tc.page}, issues: tc.issues, operations: tc.operations, omitField: tc.unavailable}
			if tc.declinePriority {
				rig.declineOperation = prioQuestion
			}
			plan, ask, err := rig.run(.8)
			if tc.want != "" {
				rig.assertDraft(plan, ask, err, tc.want)
				return
			}
			if plan != nil || (ask == nil) == (err == nil) || !rig.schemaRead || (tc.unavailable == "" && !rig.fieldBatch) {
				t.Fatalf("invalid or rejected field must suppress the whole draft: plan=%+v ask=%+v err=%v field questions=%v", plan, ask, err, rig.fieldBatch)
			}
			if tc.declinePriority && !rig.completed {
				t.Fatal("the typed completeness judgment must evaluate the remaining status change")
			}
			if tc.unavailable != "" && err == nil {
				t.Fatalf("missing installed priority needs a technical refusal, got %+v", ask)
			}
		})
	}
}

func TestJ1FieldTargetResolution(t *testing.T) {
	t.Run("confident no-match excludes only the contextual lead", func(t *testing.T) {
		rig := fieldRig{
			t: t, input: Input{Words: "Move OPS-7 to backlog; it duplicates OPS-8."},
			issues: []string{"OPS-7", "OPS-8"}, operations: []string{statusQuestion},
			targetChoices: map[string]agentloop.Decision{
				"OPS-8": choice("no-match", map[string]float64{"OPS-8": .01, "no-match": .99}),
			},
			completeTargets: []string{"OPS-7"},
		}
		plan, ask, err := rig.run(.8)
		rig.assertDraft(plan, ask, err, `{"OPS-7":{"status":"backlog"}}`)
	})
	t.Run("uncertain no-match cannot silently drop a lead", func(t *testing.T) {
		rig := fieldRig{
			t: t, input: Input{Words: "Move OPS-7 to backlog; check OPS-8 too."},
			issues: []string{"OPS-7", "OPS-8"}, operations: []string{statusQuestion},
			targetChoices: map[string]agentloop.Decision{
				"OPS-8": choice("no-match", map[string]float64{"OPS-8": .45, "no-match": .55}),
			},
		}
		plan, ask, err := rig.run(.8)
		if plan != nil || ask == nil || err != nil || rig.completed {
			t.Fatalf("an uncertain target must ask before completeness: plan=%+v ask=%+v err=%v", plan, ask, err)
		}
	})
	t.Run("the confirmed subset does not cover a requested target", func(t *testing.T) {
		rig := fieldRig{
			t: t, input: Input{Words: "Move OPS-7 and OPS-8 to backlog."},
			issues: []string{"OPS-7", "OPS-8"}, operations: []string{statusQuestion},
			targetChoices: map[string]agentloop.Decision{
				"OPS-8": choice("no-match", map[string]float64{"OPS-8": .01, "no-match": .99}),
			},
			completeTargets: []string{"OPS-7"}, unresolvedScope: true,
		}
		plan, ask, err := rig.run(.8)
		if plan != nil || ask == nil || err != nil || !rig.scopeAsked || rig.completed {
			t.Fatalf("a rejected target cannot leave a partial draft: plan=%+v ask=%+v err=%v", plan, ask, err)
		}
	})
}

const privateIssueTitle = "PRIVATE: embargoed UTF migration"

func TestJ1UnreadableFieldLead(t *testing.T) {
	for _, answer := range []struct {
		name string
		read agentwire.CallAnswer
	}{
		{"not readable as the person", agentwire.CallAnswer{
			Status: http.StatusNotFound, ContentType: "application/json", Body: []byte(`{"key":"UTF-8","project":"UTF","title":"` + privateIssueTitle + `"}`),
		}},
		{"not valid UTF-8 JSON evidence", jsonAnswer(`{"key":"UTF-8","project":"UTF","title":"` + privateIssueTitle + "\xff\"}")},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Run("context does not prevent an authorized draft", func(t *testing.T) {
				rig := fieldRig{
					t: t, input: Input{Words: "Move OPS-7 to backlog; it breaks UTF-8 output."},
					issues: []string{"OPS-7", "UTF-8"}, operations: []string{statusQuestion},
					issueAnswers: map[string]agentwire.CallAnswer{"UTF-8": answer.read}, completeTargets: []string{"OPS-7"},
				}
				plan, ask, err := rig.run(.8)
				rig.assertDraft(plan, ask, err, `{"OPS-7":{"status":"backlog"}}`)
			})
			t.Run("requested unreadable target refuses the entire draft", func(t *testing.T) {
				rig := fieldRig{
					t: t, input: Input{Words: "Move OPS-7 and UTF-8 to backlog."},
					issues: []string{"OPS-7", "UTF-8"}, operations: []string{statusQuestion},
					issueAnswers: map[string]agentwire.CallAnswer{"UTF-8": answer.read}, completeTargets: []string{"OPS-7"}, unresolvedScope: true,
				}
				plan, ask, err := rig.run(.8)
				if plan != nil || ask == nil || err != nil || !rig.issueReads["UTF-8"] || !rig.scopeAsked || rig.completed {
					t.Fatalf("missing requested target must ask, not draft a subset or return a read error: plan=%+v ask=%+v err=%v", plan, ask, err)
				}
				if strings.Contains(ask.Question, privateIssueTitle) || slices.Contains(ask.Choices, "UTF-8") || strings.Contains(strings.Join(ask.Choices, "\n"), privateIssueTitle) {
					t.Fatalf("clarification disclosed an unreadable record: %+v", ask)
				}
			})
		})
	}
}

func TestJ1IssueCandidateInternalFailureIsTechnicalAndRedacted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer agentwire.CallAnswer
		err    error
	}{
		{"canonical server error", agentwire.CallAnswer{Status: http.StatusInternalServerError, Body: []byte(privateIssueTitle)}, nil},
		{"adapter failure", agentwire.CallAnswer{Status: http.StatusNotFound}, errors.New(privateIssueTitle)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := fieldRig{
				t: t, input: Input{Words: "Move OPS-7 to backlog; it duplicates OPS-8."},
				issues: []string{"OPS-7", "OPS-8"}, operations: []string{statusQuestion},
				issueAnswers: map[string]agentwire.CallAnswer{"OPS-8": tc.answer}, issueReadErr: tc.err,
			}
			plan, ask, err := rig.run(.8)
			if plan != nil || ask != nil || err == nil || !rig.issueReads["OPS-8"] || rig.scopeAsked || rig.completed {
				t.Fatalf("adapter failure must not be treated as an unavailable lead: plan=%+v ask=%+v err=%v", plan, ask, err)
			}
			if strings.Contains(err.Error(), privateIssueTitle) {
				t.Fatalf("technical refusal exposed raw issue data: %v", err)
			}
		})
	}
}

func TestJ1FieldScopeUsesTypedCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name, words, want string
		issues            []string
	}{
		{"all describes the context", "Set OPS-7 to todo; all checks pass now.", `{"OPS-7":{"status":"todo"}}`, []string{"OPS-7"}},
		{"each refers to a complete named set", "Move each of OPS-21 and OPS-31 to backlog.", `{"OPS-21":{"status":"backlog"},"OPS-31":{"status":"backlog"}}`, []string{"OPS-21", "OPS-31"}},
		{"named issues keep request order", "Move OPS-31 and OPS-21 to backlog.", `{"OPS-21":{"status":"backlog"},"OPS-31":{"status":"backlog"}}`, []string{"OPS-31", "OPS-21"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := fieldRig{
				t: t, input: Input{Words: tc.words}, issues: tc.issues, operations: []string{statusQuestion}, completeTargets: tc.issues,
			}
			plan, ask, err := rig.run(.8)
			rig.assertDraft(plan, ask, err, tc.want)
		})
	}
}

func TestJ1UnresolvedFieldScopeBuildsNoRows(t *testing.T) {
	for _, tc := range []struct {
		name, words, page string
		issues            []string
	}{
		{"named example is not a complete set", "Move every issue like OPS-21 to backlog.", "", []string{"OPS-21"}},
		{"current page is not an implicit field target", "Move the export issues to backlog.", "OPS-21", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := fieldRig{
				t: t, input: Input{Words: tc.words, PageIssue: tc.page}, issues: tc.issues,
				operations: []string{statusQuestion}, unresolvedScope: true,
			}
			plan, ask, err := rig.run(.8)
			if plan != nil || ask == nil || err != nil || !rig.schemaRead || !rig.fieldBatch || rig.completed {
				t.Fatalf("unresolved scope must ask without drafting a subset: plan=%+v ask=%+v err=%v", plan, ask, err)
			}
		})
	}
	t.Run("named lead is not proof of a filtered set", func(t *testing.T) {
		rig := fieldRig{
			t: t, input: Input{Words: "Move the export issues like OPS-21 to backlog."},
			issues: []string{"OPS-21"}, operations: []string{statusQuestion}, unresolvedScope: true,
		}
		plan, ask, err := rig.run(.8)
		if plan != nil || ask == nil || err != nil || !rig.scopeAsked || rig.completed {
			t.Fatalf("a negative scope judgment must refuse the whole draft: plan=%+v ask=%+v err=%v", plan, ask, err)
		}
	})
}

func TestJ1AssigneeUsesPersonCandidates(t *testing.T) {
	t.Run("only assignment on named issues", func(t *testing.T) {
		rig := fieldRig{
			t: t, input: Input{Words: "Assign DEMO-16, DEMO-17, DEMO-24 and DEMO-33 to eli."},
			issues: []string{"DEMO-16", "DEMO-17", "DEMO-24", "DEMO-33"}, operations: []string{assignQuestion},
			mention: "eli", people: jsonAnswer(oneEli), eligible: []string{eli}, selected: eli,
		}
		plan, ask, err := rig.run(.8)
		rig.assertDraft(plan, ask, err, `{"DEMO-16":{"assignee":"eli@example.com"},"DEMO-17":{"assignee":"eli@example.com"},"DEMO-24":{"assignee":"eli@example.com"},"DEMO-33":{"assignee":"eli@example.com"}}`)
	})

	for _, tc := range []struct {
		name, mention string
		people        agentwire.CallAnswer
		eligible      []string
		selected      string
		technical     bool
	}{
		{"ambiguous despite a confident winner", "eli", jsonAnswer(twoElis), []string{eli, otherEli}, otherEli, false},
		{"exact email disambiguates", eli, jsonAnswer(`[{"name":"Eli","email":"z-eli@example.com"},{"name":"Eli","email":"eli@example.net"},{"name":"Eli","email":"eli@example.com"}]`), []string{eli}, eli, false},
		{"valid empty directory result", "eli", jsonAnswer(`[]`), nil, "", false},
		{"substring alone is unresolved", "eli", jsonAnswer(`[{"name":"Elina","email":"elina@example.com"}]`), nil, "", false},
		{"duplicate identity is one choice", eli, jsonAnswer(`[{"name":"Eli","email":"eli@example.com"},{"name":"Elijah","email":"eli@example.com"}]`), []string{eli}, eli, false},
		{"null is not a directory list", "eli", jsonAnswer(`null`), nil, "", true},
		{"malformed identity invalidates the list", "eli", jsonAnswer(`[{"name":"Eli","email":"eli@example.com"},{"name":"Other","email":"other"}]`), nil, "", true},
		{"no authorized source", "eli", agentwire.CallAnswer{Status: http.StatusUnauthorized}, nil, "", true},
		{"cut source", "eli", agentwire.CallAnswer{Status: http.StatusOK, Cut: true, ContentType: "application/json", Body: []byte(oneEli)}, nil, "", true},
		{"bodyless replay", "eli", agentwire.CallAnswer{Status: http.StatusOK, Replayed: true, ContentType: "application/json"}, nil, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := compoundFieldRig(t)
			rig.input.Words = strings.Replace(compoundWords, "to eli ", "to "+tc.mention+" ", 1)
			rig.mention, rig.people, rig.eligible, rig.selected = tc.mention, tc.people, tc.eligible, tc.selected
			plan, ask, err := rig.run(.8)
			if tc.mention == eli {
				rig.assertDraft(plan, ask, err, compoundRows)
				return
			}
			rig.assertAssignmentRefusal(plan, ask, err, tc.technical)
			if !tc.technical && !slices.Equal(ask.Choices, tc.eligible) {
				t.Fatalf("clarification choices %v, want exact eligible choices in canonical email order %v", ask.Choices, tc.eligible)
			}
		})
	}
}

func TestJ1SelfAssignmentDoesNotGuessADirectoryAlias(t *testing.T) {
	const me = "me@example.com"
	rig := fieldRig{
		t: t, input: Input{Words: "Assign OPS-7 and OPS-8 to me."},
		issues: []string{"OPS-7", "OPS-8"}, operations: []string{assignQuestion},
		mention: "me", people: jsonAnswer(`[{"name":"Me","email":"me@example.com"}]`), eligible: []string{me}, selected: me,
	}
	plan, ask, err := rig.run(.8)
	if plan != nil || ask == nil || err != nil || !rig.scopeAsked || rig.peopleRead || rig.completed {
		t.Fatalf("self-assignment without a vetted actor must ask without searching an alias: plan=%+v ask=%+v err=%v", plan, ask, err)
	}
}

func TestJ1SelfAssignmentUsesCanonicalActor(t *testing.T) {
	for _, pronoun := range []string{"me", "myself"} {
		t.Run(pronoun, func(t *testing.T) {
			for _, tc := range []struct{ name, login, want string }{
				{name: "without_actor"},
				{name: "authorized_actor", login: "actor@example.com", want: `{"OPS-7":{"assignee":"actor@example.com"}}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rig := fieldRig{
						t: t, input: Input{Words: "Assign OPS-7 to " + pronoun + "."},
						issues: []string{"OPS-7"}, operations: []string{assignQuestion},
						actingLogin: tc.login,
					}
					plan, ask, err := rig.run(.8)
					if rig.peopleRead || len(rig.offeredKeys) != 0 {
						t.Fatal("self-assignment must not search or ask the model to choose a login")
					}
					if tc.want != "" {
						rig.assertDraft(plan, ask, err, tc.want)
						return
					}
					if plan != nil || ask == nil || ask.Question == "" || len(ask.Choices) != 0 || err != nil || !rig.scopeAsked || rig.completed {
						t.Fatalf("self-assignment without an actor must ask without proposing a login: plan=%+v ask=%+v err=%v", plan, ask, err)
					}
				})
			}
		})
	}
}

func TestJ1InvalidFieldJudgmentsBuildNoRows(t *testing.T) {
	low := func(a agentloop.Decision) agentloop.Decision {
		a.Probabilities[a.Choice], a.Probabilities["no-match"] = .55, .45
		return a // Generic confidence stays high.
	}
	for _, tc := range []struct {
		name      string
		threshold float64
		edit      func(agentloop.Decision) agentloop.Decision
		wantDraft bool
	}{
		{"valid status and assignment", .8, nil, true},
		{"missing answer", 0, func(agentloop.Decision) agentloop.Decision { return agentloop.Decision{} }, false},
		{"out of set at zero threshold", 0, func(agentloop.Decision) agentloop.Decision {
			return choice("unreturned@example.com", map[string]float64{"unreturned@example.com": 1, "no-match": 0})
		}, false},
		{"missing selected probability", 0, func(a agentloop.Decision) agentloop.Decision {
			delete(a.Probabilities, a.Choice)
			return a
		}, false},
		{"selected probability below threshold", .8, low, false},
		{"same low selection at zero threshold", 0, low, true},
		{"explicit no match", .8, func(a agentloop.Decision) agentloop.Decision {
			return choice("no-match", map[string]float64{a.Choice: .01, "no-match": .99})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := compoundFieldRig(t)
			rig.editChoice = tc.edit
			plan, ask, err := rig.run(tc.threshold)
			if tc.wantDraft {
				rig.assertDraft(plan, ask, err, compoundRows)
				return
			}
			rig.assertAssignmentRefusal(plan, ask, err, false)
			if !slices.Equal(ask.Choices, []string{eli}) {
				t.Fatalf("invalid judgment exposed choices %v, want only %s", ask.Choices, eli)
			}
		})
	}
}

func compoundFieldRig(t *testing.T) fieldRig {
	return fieldRig{
		t: t, input: Input{Words: compoundWords}, issues: []string{"DEMO-17"}, operations: []string{assignQuestion, statusQuestion},
		mention: "eli", people: jsonAnswer(oneEli), eligible: []string{eli}, selected: eli,
	}
}

var fieldIssueReads = map[string]string{
	"OPS-7":   `{"key":"OPS-7","project":"OPS","title":"Follow-up: page on-call when the queue backs up","status":"done","priority":1,"assignee":"eli@example.com"}`,
	"OPS-8":   `{"key":"OPS-8","project":"OPS","title":"Duplicate alert","status":"triage"}`,
	"OPS-21":  `{"key":"OPS-21","project":"OPS","title":"Alert: noisy CPU alert at night","status":"triage"}`,
	"OPS-31":  `{"key":"OPS-31","project":"OPS","title":"Queue: dead letters are not shown on the dashboard","status":"triage"}`,
	"DEMO-16": `{"key":"DEMO-16","project":"DEMO","title":"CSV export: times out on boards over 500 cards","status":"todo","priority":1}`,
	"DEMO-17": `{"key":"DEMO-17","project":"DEMO","title":"PDF export: fonts missing on mobile","status":"backlog","priority":2}`,
	"DEMO-24": `{"key":"DEMO-24","project":"DEMO","title":"Upload: flaky test of resuming after a dropped connection","status":"todo","priority":2}`,
	"DEMO-33": `{"key":"DEMO-33","project":"DEMO","title":"Board: flaky screenshot test of the column menu","status":"todo","priority":3}`,
}

type fieldRig struct {
	t                     *testing.T
	input                 Input
	actingLogin           string
	issues, operations    []string
	omitField             string
	issueAnswers          map[string]agentwire.CallAnswer
	issueReadErr          error
	targetChoices         map[string]agentloop.Decision
	completeTargets       []string
	declineOperation      string
	mention, selected     string
	people                agentwire.CallAnswer
	eligible, offeredKeys []string
	editChoice            func(agentloop.Decision) agentloop.Decision
	unresolvedScope       bool
	scopeAsked            bool

	kindAsked, schemaRead, fieldBatch, peopleRead, completed bool
	issueReads                                            map[string]bool
}

func (r *fieldRig) run(threshold float64) (*agentwire.PlanProposal, *Clarification, error) {
	r.t.Helper()
	r.issueReads = make(map[string]bool)
	ports := Ports{
		ReadType: r.readType, ReadCandidates: r.readIssue, Decide: r.decide, ReadPeopleCandidates: r.readPeople,
		ReadCompleteChildren: func(context.Context, string, json.RawMessage) (agentwire.CallAnswer, bool, error) {
			r.t.Fatal("field instruction requested split-only child evidence")
			return agentwire.CallAnswer{}, false, nil
		},
		Prose: func(context.Context, agentloop.Request) (agentloop.Result, error) {
			r.t.Fatal("field instruction must not ask prose to select a change")
			return agentloop.Result{}, nil
		},
	}
	if r.actingLogin != "" {
		// Keep the red test buildable before the planner has an actor port.
		// Once bound, replace this with the typed port in the fixture.
		login := reflect.ValueOf(&ports).Elem().FieldByName("ActingLogin")
		if login.IsValid() {
			login.SetString(r.actingLogin)
		}
	}
	return Plan(r.t.Context(), r.input, ports, threshold)
}

func (r *fieldRig) readType(_ context.Context, kind string) (agentwire.CallAnswer, error) {
	r.t.Helper()
	if kind != "issue" || !r.kindAsked || r.schemaRead {
		r.t.Fatalf("unexpected schema read %q; kind judged=%v, already read=%v", kind, r.kindAsked, r.schemaRead)
	}
	r.schemaRead = true
	tool, ok := goingtools.Lookup(fieldUpdate)
	if !ok || tool.Class != goingtools.Field || tool.Undo != goingtools.WriteBack || !slices.ContainsFunc(tool.Routes, func(route goingtools.Route) bool {
		return route.Method == http.MethodPatch && route.Pattern == "/api/v2/issues/{key}" && route.Path["key"] == "issue"
	}) {
		r.t.Fatalf("%s lacks the installed field-write binding: %+v", fieldUpdate, tool)
	}
	// The read_type response projects the installed fields, not their enums or bounds.
	// Remove a field only from this response; leave the registry and row oracle intact.
	type schemaField struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
	}
	var fields []schemaField
	for _, f := range tool.Spec.Arguments {
		if f.Name != r.omitField {
			fields = append(fields, schemaField{f.Name, string(f.Kind), f.Required})
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	return jsonAnswer(`{"type":"issue","fields":` + string(body) + `,"relations":[{"kind":"child_of","to":"issue"},{"kind":"affects","to":"component"}]}`), nil
}

func (r *fieldRig) readIssue(_ context.Context, tool string, args json.RawMessage) (agentwire.CallAnswer, error) {
	r.t.Helper()
	var selector map[string]string
	if err := json.Unmarshal(args, &selector); err != nil {
		r.t.Fatalf("invalid issue selector %s: %v", args, err)
	}
	key := selector["issue"]
	if tool != "dispatch_read" || len(selector) != 1 || !slices.Contains(r.issues, key) || !r.fieldBatch {
		r.t.Fatalf("unexpected candidate read %s %s after field questions=%v", tool, args, r.fieldBatch)
	}
	r.issueReads[key] = true
	if answer, ok := r.issueAnswers[key]; ok {
		return answer, r.issueReadErr
	}
	return jsonAnswer(fieldIssueReads[key]), nil
}

func (r *fieldRig) readPeople(_ context.Context, mention string, limit int) (agentwire.CallAnswer, error) {
	r.t.Helper()
	if !strings.EqualFold(strings.TrimSpace(mention), r.mention) || limit < 1 || limit > 50 || !r.fieldBatch || r.peopleRead {
		r.t.Fatalf("unexpected assignee lookup %q, limit %d after field questions=%v (repeated=%v)", mention, limit, r.fieldBatch, r.peopleRead)
	}
	r.peopleRead = true
	return r.people, nil
}

func (r *fieldRig) decide(_ context.Context, req agentloop.DecideRequest) (agentloop.DecideResult, error) {
	r.t.Helper()
	var state struct {
		Words   string
		Fields  map[string]json.RawMessage `json:"selected_fields"`
		Targets []struct{ Key string }    `json:"targets"`
	}
	if err := json.Unmarshal(req.State, &state); err != nil || state.Words != r.input.Words {
		r.t.Fatalf("typed request lost the person's words: %s (%v)", req.State, err)
	}
	r.assertNoIneligiblePeople(string(req.State))
	assertTargets := func() {
		if r.completeTargets == nil {
			return
		}
		keys := make([]string, 0, len(state.Targets))
		for _, target := range state.Targets {
			keys = append(keys, target.Key)
		}
		if !slices.Equal(keys, r.completeTargets) {
			r.t.Fatalf("completeness received targets %v, want only confirmed targets %v", keys, r.completeTargets)
		}
	}
	if strings.Contains(string(req.State), privateIssueTitle) {
		r.t.Fatalf("judgment received evidence from an unreadable issue: %s", req.State)
	}
	answers := make(map[string]agentloop.Decision, len(req.Questions))
	selected := 0
	for name, q := range req.Questions {
		r.assertNoIneligiblePeople(name, string(q.Criteria), q.Instructions)
		if strings.Contains(string(q.Criteria), privateIssueTitle) || strings.Contains(q.Instructions, privateIssueTitle) {
			r.t.Fatalf("judgment question disclosed an unreadable issue: %+v", q)
		}
		if name == assigneeChoice {
			if !r.peopleRead || len(r.issueReads) != len(r.issues) || len(r.eligible) == 0 || r.offeredKeys != nil {
				r.t.Fatalf("asked for an assignee without current exact candidates and issue evidence: %+v", q)
			}
			if a := r.choosePerson(q); a.Type != "" {
				answers[name] = a
			}
			continue
		}
		if key, target := strings.CutPrefix(name, "target:"); target {
			if !r.issueReads[key] {
				r.t.Fatalf("asked about unread target %s", key)
			}
			if _, unreadable := r.issueAnswers[key]; unreadable {
				r.t.Fatalf("asked for a target choice on unreadable lead %s", key)
			}
			var options map[string]string
			if err := json.Unmarshal(q.Criteria, &options); err != nil || q.Type != "choice" || len(options) != 2 || options[key] == "" || options["no-match"] == "" {
				r.t.Fatalf("invalid candidate options for %s: %+v", key, q)
			}
			if answer, ok := r.targetChoices[key]; ok {
				answers[name] = answer
				continue
			}
			answers[name] = choice(key, map[string]float64{key: .99, "no-match": .01})
			continue
		}
		if q.Type != "noul" {
			r.t.Fatalf("unexpected non-Noul question %q: %+v", name, q)
		}
		switch name {
		case "kind:issue":
			if r.kindAsked || len(req.Questions) != 1 {
				r.t.Fatalf("unexpected kind judgment: %+v", req.Questions)
			}
			r.kindAsked = true
			answers[name] = noul(.99)
		case "scope:named":
			r.scopeAsked = true
			assertTargets()
			if r.unresolvedScope {
				answers[name] = noul(0)
				continue
			}
			answers[name] = noul(.99)
		case "complete":
			r.completed = true
			assertTargets()
			if r.declineOperation == prioQuestion {
				if _, included := state.Fields["priority"]; included || len(state.Fields) != 1 || len(state.Fields["status"]) == 0 {
					r.t.Fatalf("the completeness judgment must receive the partial status-only draft: %s", req.State)
				}
				answers[name] = noul(0)
				continue
			}
			answers[name] = noul(.99)
		case "operation:dispatch_issue", "operation:dispatch_issue_update", statusQuestion, prioQuestion, assignQuestion:
			if !r.schemaRead {
				r.t.Fatal("asked about operations before reading the installed issue schema")
			}
			// The old questions ask about split creation and parent movement.
			// Neither is requested. An explicit probability of zero is not
			// a missing answer, and is unrelated to the numeric priority value.
			answers[name] = noul(0)
			if slices.Contains(r.operations, name) {
				if name != r.declineOperation {
					answers[name] = noul(.99)
				}
				selected++
			}
		default:
			r.t.Fatalf("unexpected decision %q: %+v", name, q)
		}
	}
	if selected == len(r.operations) {
		r.fieldBatch = true
	}
	return agentloop.DecideResult{Answers: answers}, nil
}

func (r *fieldRig) assertNoIneligiblePeople(texts ...string) {
	r.t.Helper()
	for _, text := range texts {
		if strings.Contains(text, nearbyEli) || strings.Contains(text, "Elina") || strings.Contains(text, sameLocalEli) ||
			(r.mention != "" && !slices.Contains(r.eligible, otherEli) && strings.Contains(text, otherEli)) ||
			(r.mention != "" && len(r.eligible) == 0 && strings.Contains(text, eli)) {
			r.t.Fatalf("ineligible assignee in %q", text)
		}
	}
}

func (r *fieldRig) choosePerson(q agentloop.Question) agentloop.Decision {
	r.t.Helper()
	var options map[string]string
	if err := json.Unmarshal(q.Criteria, &options); err != nil || q.Type != "choice" || len(options) != len(r.eligible)+1 || options["no-match"] == "" {
		r.t.Fatalf("wrong assignee choices: %s, want exactly %v and no match", q.Criteria, r.eligible)
	}
	var selected string
	for _, email := range r.eligible {
		var keys []string
		for key, label := range options {
			tokens := strings.FieldsFunc(label, func(ch rune) bool { return unicode.IsSpace(ch) || strings.ContainsRune("()<>[],", ch) })
			if key != "no-match" && slices.Contains(tokens, email) {
				keys = append(keys, key)
			}
		}
		if len(keys) != 1 || keys[0] == "" || slices.Contains(r.offeredKeys, keys[0]) {
			r.t.Fatalf("no distinct offered choice for %q: %s", email, q.Criteria)
		}
		r.offeredKeys = append(r.offeredKeys, keys[0])
		if email == r.selected {
			selected = keys[0]
		}
	}
	if selected == "" {
		r.t.Fatal("fixture selected no eligible assignee")
	}
	probabilities := make(map[string]float64, len(options))
	for key := range options {
		probabilities[key] = .01 / float64(len(options)-1)
	}
	probabilities[selected] = .99
	a := choice(selected, probabilities)
	if r.editChoice != nil {
		a = r.editChoice(a)
	}
	return a
}

func (r *fieldRig) assertDraft(plan *agentwire.PlanProposal, ask *Clarification, err error, want string) {
	r.t.Helper()
	if plan == nil || ask != nil || err != nil {
		r.t.Fatalf("Plan did not draft %s: plan=%+v ask=%+v err=%v", want, plan, ask, err)
	}
	if !r.schemaRead || !r.fieldBatch || !r.scopeAsked || !r.completed || len(r.issueReads) != len(r.issues) ||
		(r.mention != "" && (!r.peopleRead || len(r.offeredKeys) != len(r.eligible))) {
		r.t.Fatalf("draft bypassed typed evidence: schema=%v fields=%v scope=%v complete=%v issues=%v people=%v choices=%v", r.schemaRead, r.fieldBatch, r.scopeAsked, r.completed, r.issueReads, r.peopleRead, r.offeredKeys)
	}
	// Compare effective fields regardless of whether the adapter groups
	// independent updates on one issue; duplicate, extra or dependent rows fail.
	changes := make(map[string]map[string]json.RawMessage)
	var order []string
	for _, row := range plan.Changes {
		var args map[string]json.RawMessage
		if err := json.Unmarshal(row.Arguments, &args); err != nil || row.Tool != fieldUpdate || len(row.Needs) != 0 || len(args) < 2 {
			r.t.Fatalf("invalid independent %s row: %+v (%v)", fieldUpdate, row, err)
		}
		var key string
		if err := json.Unmarshal(args["issue"], &key); err != nil || !slices.Contains(r.issues, key) {
			r.t.Fatalf("row target is not a requested issue: %s (%v)", row.Arguments, err)
		}
		if changes[key] == nil {
			order = append(order, key)
			changes[key] = make(map[string]json.RawMessage)
		}
		delete(args, "issue")
		for field, value := range args {
			if _, duplicate := changes[key][field]; duplicate {
				r.t.Fatalf("duplicate change of %s on %s", field, key)
			}
			changes[key][field] = value
		}
	}
	wantOrder := r.completeTargets
	if wantOrder == nil {
		wantOrder = r.issues
	}
	if !slices.Equal(order, wantOrder) {
		r.t.Fatalf("draft target order %v, want %v", order, wantOrder)
	}
	got, err := json.Marshal(changes)
	if err != nil {
		r.t.Fatal(err)
	}
	assertJSON(r.t, got, json.RawMessage(want))
}

func (r *fieldRig) assertAssignmentRefusal(plan *agentwire.PlanProposal, ask *Clarification, err error, technical bool) {
	r.t.Helper()
	if !r.fieldBatch || len(r.issueReads) != len(r.issues) || !r.peopleRead || len(r.offeredKeys) != len(r.eligible) {
		r.t.Fatalf("Plan stopped before the assignment control: fields=%v issues=%v people=%v choices=%v; plan=%+v ask=%+v err=%v", r.fieldBatch, r.issueReads, r.peopleRead, r.offeredKeys, plan, ask, err)
	}
	if plan != nil || (technical && (err == nil || ask != nil)) || (!technical && (ask == nil || ask.Question == "" || err != nil)) {
		r.t.Fatalf("unresolved assignment must suppress all rows, including status: plan=%+v ask=%+v err=%v", plan, ask, err)
	}
	if ask != nil {
		r.assertNoIneligiblePeople(ask.Question)
		r.assertNoIneligiblePeople(ask.Choices...)
	}
}
