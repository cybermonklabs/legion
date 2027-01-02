import sys, re
root=sys.argv[1]+'/'
E='packages/envoy/internal/dispatch/'
def sub(path, pairs):
    p=root+path; s=open(p).read()
    for old,new,n in pairs:
        assert s.count(old)==n,(path,old[:60],s.count(old))
        s=s.replace(old,new)
    open(p,'w').write(s)
CONST='''// RetiredDecisionsStep is a removed design-gate step, a root issue's decisions document. No row
// holds it. The writes that admit and drop it name it, so it goes with the last of those.
//
// kept for one release: steps-write-admits
const RetiredDecisionsStep = "decisions"

'''
IMP='\t"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"\n'
sub(E+'inbox/inboxsql/gates.go',[(CONST,'',1)])
sub(E+'api/core/project_gated_steps.go',[(IMP,'',1),('inboxsql.RetiredDecisionsStep','RetiredDecisionsStep',2),('// kept for one release: steps-write-admits\nfunc Gated',CONST+'// kept for one release: steps-write-admits\nfunc Gated',1)])
for f in ('api/access/project_gated_steps.go','api/issues/issue_design_gates.go'):
    sub(E+f,[(IMP,'',1),('inboxsql.RetiredDecisionsStep','core.RetiredDecisionsStep',1 if 'access' in f else 2)])
sub(E+'reviewer/record.go',[('''	record.IssueKey = key
	var document Document
''','''	record.IssueKey = key
	if record.Document != nil {
		return projectKey, nil
	}
	var document Document
''',1),('''	case record.Document == nil:
		record.Document = &document
	}
''','''	default:
		record.Document = &document
	}
''',1)])
sub(E+'displaymodel/advice.go',[('''	// kept for one release: steps-write-admits
	Step string `json:"step" enum:"decisions,criteria,spec"`
''','''	Step  string `json:"step" enum:"criteria,spec"`
''',1)])
sub(E+'api/core/issue_design_gates.go',[('''	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec"`
''','''	Step       string `json:"step" enum:"criteria,spec"`
''',1)])
S='packages/contracts/schemas/'
for f in ('dispatch-openapi-internal/components/schemas/SupersededApprovalGate.json','dispatch-openapi-v2/components/schemas/SupersededApprovalGate.json','dispatch-openapi/components/schemas/SupersededApprovalGate.json','dispatch-openapi-v2/components/schemas/IssueDesignGate.json','dispatch-openapi/components/schemas/IssueDesignGate.json'):
    sub(S+f,[('        "decisions",\n','',1)])
sub('packages/contracts/src/dispatch-api-documents.ts',[('''export const DocumentRoleSchema = /* @__PURE__ */ lazySchema("DocumentRoleSchema", () =>
  z.enum(["verification", "plan"])
);

export type DocumentRole = z.output<typeof DocumentRoleSchema>;
''','''export type DocumentRole = "verification" | "plan";
''',1)])
sub('packages/contracts/src/legion-api.ts',[('    step: z.enum(DESIGN_GATE_STEPS).optional(),\n','    step: legionDesignStep.optional(),\n',1)])
sub(E+'api/tests/issuestate/issue_design_gate_publish_test.go',[('"Gated before the release"','"Gated by its spec"',1)])
sub(E+'api/tests/projects/project_gated_steps_test.go',[('''// The `decisions` step is gone, and a page of the release
// before still publishes it, so the gated-steps write takes it and stores the list without it: a
// list of that step and others stores the others, and a list of that step alone stores [spec],
// never the empty list, which would gate nothing.
''','''// A page can still publish the retired `decisions` step, so the gated-steps write takes it and
// stores the list without it: a list of that step and others stores the others, and a list of that
// step alone stores [spec], never the empty list, which would gate nothing.
''',1),('''func TestNoProjectReadOrEventCarriesARankOrder(''','''func TestAPatchOfAnotherProjectSettingKeepsTheGatedSteps(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAdviceProject(t, handler, "KEPT")
	gated := []string{"spec", "criteria"}
	apitest.PublishGatedSteps(t, handler, "KEPT", gated)
	for _, patch := range []map[string]any{
		{"proven_sessions": true},
		{"proven_sessions": false},
		{"default_repository": "acme/widgets"},
	} {
		updates := apitest.ProjectUpdates(t, database, "KEPT")
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/KEPT", patch, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch %v: status=%d body=%s", patch, response.Code, response.Body.String())
		}
		if after := apitest.ProjectUpdates(t, database, "KEPT"); after != updates+1 {
			t.Fatalf("patch %v appended %d project events, want one", patch, after-updates)
		}
		answered := apitest.DecodeBody[model.Project](t, response).GatedSteps
		carried := apitest.LatestProjectUpdate(t, database, "KEPT").GatedSteps
		if listed := apitest.ListedGatedSteps(t, handler, "KEPT"); !slices.Equal(answered, gated) ||
			!slices.Equal(carried, gated) || !slices.Equal(listed, gated) {
			t.Fatalf("patch %v answered the gated steps %v, its event carries %v and the project list shows %v, want %v in each",
				patch, answered, carried, listed, gated)
		}
	}
}

func TestNoProjectReadOrEventCarriesARankOrder(''',1)])
