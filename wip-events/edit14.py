"""edit14.py: on 804cef4b600f. The decided row for result_id, the two tour steps that send a row of a project, row 7a of the access
ledger back as it was before this branch, and the caller tables' entry for the 403 RESTRICTED_MEMBER that the handler gives."""
T='packages/envoy/internal/dispatch/api/tests/sight/'
STEPS=('	"GET /api/v2/events: the events of an issue after a seq",\n','	"GET /api/v2/events: the newest events of a document",\n')
def decided(s):
    a='item\tGET /api/v2/issues/{key}/events\titems[].payload.result_id\n'
    assert s.count(a)==1; return s.replace(a,'item\tGET /api/v2/events\titems[].payload.result_id\n'+a)
def platform(s):
    a='var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{\n'
    assert s.count(a)==1
    return s.replace(a,'var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{\n'+''.join(STEPS)+'})\n\n'+a)
def ledger(s):
    a="7a\tGET /api/v2/events?after= (the log's head, and one past it)\tbob\thidden\t-\n"
    assert s.count(a)==1; return s.replace(a,a.replace('hidden','residual'))
def refusal(s):
    a="""	case reply.Code == mount.CodeName(apicode.RestrictedMember):
		return "the sight gate, 403 " + reply.Code, false
"""
    assert s.count(a)==1
    return s.replace(a,"""	case reply.Code == mount.CodeName(apicode.RestrictedMember):
		if _, _, listed := callerMountHandlerCheck(mount, reply); listed {
			return "", false
		}
		return "the sight gate, 403 " + reply.Code, false
""")
def vary(s):
    a="""			return v.Send(t, built.Send, built.Target)
		}},
}

func admitAsIssueDaemon("""
    assert s.count(a)==1
    return s.replace(a,"""			return v.Send(t, built.Send, built.Target)
		}},
	{code: apicode.RestrictedMember, check: "the event list's hold of the whole log to full members (wholeLogRefusal)",
		why:     "the sight gate admits a restricted member, who may read the events of one issue or one document at this address, and only the handler reads whether the request names one",
		mounts:  []string{"GET /api/v2/events"},
		witness: callerMounted{mount: "GET /api/v2/events"},
		admit: func(t *testing.T, v callerVary) callerfixture.CallerReply {
			created := apitest.DispatchRequest(t, v.w.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": callerfixture.CallerOtherProject, "title": "An issue of the restricted member's project", "spec": "# Spec", "force": true,
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create an issue of %s: status=%d body=%s", callerfixture.CallerOtherProject, created.Code, apitest.CutBody(created.Body.String()))
			}
			send := v.built.Send
			send.Target = "/api/v2/events?issue=" + apitest.DecodeBody[apitest.TourIssue](t, created).Key
			return v.Send(t, send, v.built.Target)
		}},
}

func admitAsIssueDaemon(""")
R='packages/envoy/internal/dispatch/api/tests/routes/'
EDIT={T+'testdata/sight_decided.tsv':decided,T+'module_platform_test.go':platform,
 'packages/envoy/internal/dispatch/api/testdata/access_cases.tsv':ledger,
 R+'route_callers_db_test.go':refusal,R+'route_callers_vary_test.go':vary}
