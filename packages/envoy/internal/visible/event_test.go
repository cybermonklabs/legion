package visible

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	person      = `{"kind":"user","id":"alice"}`
	agentOfPriv = `{"kind":"session","id":"ses_writer","project":"PRIV"}`
	quoteOfNone = `"reply_block":{"node":"comment/1#b2","block_id":"b2","text":"a quoted secret"}`
)

var (
	privListed  = PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	noneListed  = PrivateList{State: ListWhole}
	listNotRead = PrivateList{}
)

func eventBy(t *testing.T, actor, kind, payload string) Copy {
	t.Helper()
	copied := issueCopy(t, "INFRA", kind, payload)
	return on(copied.frame.Subject(), envelope(t, copied.frame.Subject(), "dispatch", strings.Replace(issueEvent("INFRA", kind, payload), person, actor, 1)))
}

func readable(data []byte) string {
	return strings.ReplaceAll(string(data), `\"`, `"`)
}

func requireShown(t *testing.T, got Verdict, want Answer, wantErr error, keeps, lacks []string) {
	t.Helper()
	if got.Answer != want || !errors.Is(got.Err, wantErr) || (got.Err == nil) != (wantErr == nil) {
		t.Fatalf("answer %d, error %v, want %d, %v; the text is %s", got.Answer, got.Err, want, wantErr, got.Data)
	}
	if shows := want == Whole || want == Cut; (got.Data != nil) != shows {
		t.Fatalf("the verdict holds the text %s, want one: %t", got.Data, shows)
	}
	text := readable(got.Data)
	for _, part := range keeps {
		if !strings.Contains(text, part) {
			t.Errorf("the text lacks %s: %s", part, text)
		}
	}
	for _, part := range lacks {
		if strings.Contains(text, part) {
			t.Errorf("the text holds %s: %s", part, text)
		}
	}
}

func TestASessionLearnsNoOtherSessionsID(t *testing.T) {
	t.Parallel()
	event := func(kind, payload string) func(*testing.T, string) Copy {
		return func(t *testing.T, named string) Copy {
			return issueCopy(t, "INFRA", kind, strings.ReplaceAll(payload, "NAMED", named))
		}
	}
	places := []struct {
		name  string
		named func(t *testing.T, session string) Copy
	}{
		{"follower-of-a-question", event("comment.created", `{"id":"c1","body":"one","ask_sessions":["NAMED"]}`)},
		{"follower-of-a-thread", event("thread.follower_added", `{"comment_id":"c1","session_id":"NAMED"}`)},
		{"recipient-of-a-comment", event("comment.created", `{"id":"c1","body":"one","deliveries":[{"target":"role:reviewer","session_id":"NAMED"}]}`)},
		{"recipient-of-a-message", event("message.delivery", `{"message_id":"m1","session_id":"NAMED"}`)},
		{"holder-of-a-mentioned-role", event("comment.created", `{"id":"c1","body":"one","mentions":[{"target":"role:reviewer","session_id":"NAMED"}]}`)},
		{"suppressed-route", event("comment.created", `{"id":"c1","body":"one","suppressed_route_session_id":"NAMED"}`)},
		{"suppressed-author", event("comment.created", `{"id":"c1","body":"one","suppressed_authors":["NAMED"]}`)},
		{"controller", event("project.controller_changed", `{"previous_session":null,"session":"NAMED"}`)},
		{"step", event("step.recorded", `{"role":"tester","session":"NAMED"}`)},
		{"role-holder", event("issue.role_holders_changed", `{"holders":[{"role":"tester","session":"NAMED"}],"previous_holders":[]}`)},
		{"agent-of-a-person", event("comment.resolved", `{"id":"c1","body":"one","resolved_by":{"kind":"user","id":"alice","act":{"session":"NAMED"}}}`)},
		{"mention-key", func(t *testing.T, named string) Copy {
			plain := issueCopy(t, "INFRA", "comment.created", `{"id":"c1","body":"one"}`)
			return on(plain.frame.Subject(), append(bytes.TrimSuffix(bytes.Clone(plain.text.Data), []byte("}")), `,"mention_dedupe_keys":{"`+named+`":"a key"}}`...))
		}},
	}
	for _, place := range places {
		for _, row := range []struct {
			name   string
			reader Reader
			list   PrivateList
			named  string
			want   Answer
		}{
			{"own", full("INFRA"), privListed, reads, Whole},
			{"own-list-unread", full("INFRA"), listNotRead, reads, Whole},
			{"own-limited", limited("INFRA"), noneListed, reads, Whole},
			{"another", full("INFRA"), privListed, other, Cut},
			{"another-every-private-project-in-the-rights", full("INFRA", "PRIV"), privListed, other, Cut},
			{"another-list-unread", full("INFRA"), listNotRead, other, NotNow},
			{"another-rights-unread", rightsUnread(), privListed, other, Cut},
			{"another-no-project-private", full("INFRA"), noneListed, other, Whole},
			{"another-limited", limited("INFRA"), noneListed, other, Cut},
			{"another-limited-list-unread", limited("INFRA"), listNotRead, other, Cut},
			{"replaced", successor("INFRA"), privListed, replaced, Whole},
			{"replaced-list-unread", successor("INFRA"), listNotRead, replaced, Whole},
			{"replaced-by-somebody-else", full("INFRA"), privListed, replaced, Cut},
			{"another-to-a-successor", successor("INFRA"), privListed, other, Cut},
		} {
			t.Run(place.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				copied := place.named(t, row.named)
				got := Judge(row.reader, row.list, copied)
				if row.want == Whole {
					requireShown(t, got, Whole, nil, []string{row.named}, nil)
					if !bytes.Equal(got.Data, copied.text.Data) {
						t.Errorf("the text is %s, want the stored one %s", got.Data, copied.text.Data)
					}
					return
				}
				requireShown(t, got, row.want, nil, nil, []string{row.named})
			})
		}
	}
}

func TestAFailureOfTheCutShowsNoText(t *testing.T) {
	t.Parallel()
	copied := issueCopy(t, "INFRA", "issue.updated", `{"blocked_by":["PRIV-2"]}`)
	for _, row := range []struct {
		name string
		list PrivateList
		want Answer
	}{
		{"list-read", privListed, Withheld},
		{"list-unread", listNotRead, NotNow},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := judge(full("INFRA"), row.list, seen, []string{"INFRA"}, nil, &eventFacts{owner: "INFRA", cut: func(by frameprojects.Reader) ([]byte, bool, error) {
				by.Sees = func(string) bool { panic("planted") }
				shown, err := copied.text.Cut(by)
				return shown, true, err
			}})
			failure, failed := errors.AsType[*frameprojects.Failure](got.Err)
			if got.Answer != row.want || got.Data != nil || !failed || failure.Kind != "issue.updated" {
				t.Fatalf("answer %d, error %v, text %s, want %d with the failure and no text", got.Answer, got.Err, got.Data, row.want)
			}
		})
	}
}

func TestALimitedMemberGetsTheMailOfItsOwnSubagents(t *testing.T) {
	t.Parallel()
	limitedSuccessor := limited("INFRA")
	limitedSuccessor.Addressed = []string{replaced}
	for _, row := range []struct {
		name, address string
		reader        Reader
		want          Answer
	}{
		{"own", "subagent~c2VzX2M~child", limited("INFRA"), Whole},
		{"own-under-a-project", "PUB.subagent~c2VzX2M~child", limited("INFRA"), Whole},
		{"own-in-the-plain-form", "subagent~ses_c~child", limited("INFRA"), Withheld},
		{"of-another-session", "subagent~c2VzX3g~child", limited("INFRA"), Withheld},
		{"of-the-replaced-session", "subagent~c2VzX2E~child", limitedSuccessor, Whole},
		{"of-a-session-that-somebody-else-replaced", "subagent~c2VzX2E~child", limited("INFRA"), Withheld},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := Judge(row.reader, privListed, plain(t, contracts.AgentTopicPrefix+row.address, "agent")); got.Answer != row.want {
				t.Fatalf("answer %d, error %v, want %d", got.Answer, got.Err, row.want)
			}
		})
	}
}

func tokenNaming(projects ...string) Reader {
	reader := full("INFRA")
	reader.TokenProjects = projects
	return reader
}

func checkTooOld(tokenProjects ...string) Reader {
	reader := rightsUnread()
	reader.CheckTooOld, reader.TokenProjects = true, tokenProjects
	return reader
}

func withoutToken() Reader {
	reader := full()
	reader.NoToken = true
	return reader
}

var callers = []struct {
	name   string
	copyOf func(subject string, published Copy) Copy
}{
	{"read-service", func(subject string, published Copy) Copy { return on(subject, published.text.Data) }},
	{"fan-out", func(subject string, published Copy) Copy {
		return from(published.frame.Subject(), on(subject, published.text.Data))
	}},
}

func signInOf(member string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, Member: member}
}

func TestASuccessorSeesWhomItReplacedAndNoMoreProjects(t *testing.T) {
	t.Parallel()
	comment := func(project, members string) Copy {
		return issueCopy(t, project, "comment.created", `{"id":"c1","body":"a plain reply",`+members+`}`)
	}
	naming := comment("INFRA", `"ask_sessions":["`+replaced+`","`+other+`"],"references_changed":[{"kind":"ask","id":"ask-of-priv","project":"PRIV"}]`)
	quoting := comment("INFRA", `"ask_sessions":["`+replaced+`"],`+quoteOfNone)
	ofPriv := comment("PRIV", `"ask_sessions":["`+replaced+`"]`)
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			judged := func(member string, list PrivateList, published Copy, proved ...string) Verdict {
				reader := ReaderOf(reads, signInOf(member))
				reader.Addressed, reader.Replaced = []string{replaced}, proved
				return Judge(reader, list, caller.copyOf(contracts.LegacyAgentSubject(replaced), published))
			}
			for _, member := range []string{native.TokenMemberLimited, native.TokenMemberFull} {
				requireShown(t, judged(member, privListed, naming, replaced), Cut, nil, []string{replaced, "a plain reply"}, []string{other, "ask-of-priv", "PRIV"})
				requireShown(t, judged(member, privListed, naming), Cut, nil, []string{"a plain reply"}, []string{replaced, other, "ask-of-priv", "PRIV"})
				requireShown(t, judged(member, privListed, ofPriv, replaced), Withheld, nil, nil, nil)
			}
			requireShown(t, judged(native.TokenMemberFull, listNotRead, naming, replaced), NotNow, nil, nil, nil)
			requireShown(t, judged(native.TokenMemberFull, listNotRead, quoting, replaced), NotNow, nil, nil, nil)
		})
	}
}

func TestAResultOrANoticeOfAnotherProjectWaitsForTheList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, payload string
		hidden              Answer
		err                 error
	}{
		{"result-of-another-project", "check.state_changed", `{"state":"yes","roles":["tester"],"results":["r-one"],"result_sources":[{"project":"PUB","role":"tester"}]}`, Cut, nil},
		{"undelivered-event-of-another-project", "role.undelivered", `{"event_id":7,"event_projects":["INFRA","PUB"]}`, Withheld, frameprojects.ErrDispatchProjectUnread},
		{"delivery-to-a-role-of-another-project", "message.delivery", `{"target":"role:legion-pub-tester","session_id":"` + other + `"}`, Withheld, frameprojects.ErrDispatchProjectUnread},
		{"undelivered-event-of-another-and-an-untold-project", "role.undelivered", `{"event_id":7,"event_projects":["PUB",""]}`, Withheld, frameprojects.ErrDispatchProjectUnread},
	} {
		published := issueCopy(t, "INFRA", row.kind, row.payload)
		for _, caller := range callers {
			t.Run(caller.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				copied := caller.copyOf(ownSubject, published)
				requireShown(t, Judge(ReaderOf(reads, signInOf(native.TokenMemberFull)), listNotRead, copied), NotNow, nil, nil, nil)
				requireShown(t, Judge(ReaderOf(reads, signInOf(native.TokenMemberFull)), privListed, copied), row.hidden, row.err, nil, []string{"r-one"})
				requireShown(t, Judge(ReaderOf(reads, signInOf(native.TokenMemberLimited)), listNotRead, copied), row.hidden, row.err, nil, []string{"r-one"})
			})
		}
	}
}

func TestJudgeShowsOfAnEventWhatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const refused = `"INFRA-1"`
	comment := func(members string) Copy {
		return issueCopy(t, "INFRA", "comment.created", `{"id":"c1","body":"a plain reply",`+members+`}`)
	}
	references := func(entries string) Copy { return comment(`"references_changed":[` + entries + `]`) }
	result := func(issue string) Copy { return issueCopy(t, "INFRA", "result.recorded", `{"issue":"`+issue+`"}`) }
	state := func(sources string) Copy {
		return issueCopy(t, "INFRA", "check.state_changed", `{"state":"yes","roles":["tester","reviewer"],"results":["r-one","r-two"]`+sources+`}`)
	}
	decidedBy := func(project string) Copy {
		return state(`,"result_sources":[{"project":"INFRA","role":"tester"},{"project":"` + project + `","role":"reviewer"}]`)
	}
	undelivered := func(members string) Copy {
		return issueCopy(t, "INFRA", "role.undelivered", `{"event_id":7`+members+`}`)
	}
	receipt := func(project string) Copy {
		return issueCopy(t, "INFRA", "message.delivery", `{"target":"role:legion-`+project+`-tester","state":"failed"}`)
	}
	receiptOfPriv := func(session string) Copy {
		return issueCopy(t, "INFRA", "message.delivery", `{"target":"role:legion-priv-tester","state":"sent","session_id":"`+session+`"}`)
	}
	sentToRoleOfPriv := func(session string) Copy {
		return comment(`"deliveries":[{"comment_id":"c1","target":"role:legion-priv-tester","attempt":1,"state":"sent","session_id":"` + session + `","envelope_id":"env-7"}]`)
	}
	written := directMessageEvent(t, reads)
	direct := func(author string) Copy {
		return on(ownSubject, directDelivery(t, reads, json.RawMessage(strings.ReplaceAll(written, `{"kind":"user","id":"alice"}`, author))))
	}
	doubled := func(copied Copy) Copy {
		return on(copied.frame.Subject(), append(bytes.TrimSuffix(bytes.Clone(copied.text.Data), []byte("}")), `,"x":1,"X":2}`...))
	}
	shortened := comment(`"references_changed_truncated":true,"references_changed_truncated_kinds":["ask"]`)
	const itemOfPriv, itemOfInfra, itemOfNone = `{"kind":"ask","id":"ask-of-priv","project":"PRIV"}`, `{"kind":"ask","id":"ask-of-infra","project":"INFRA"}`, `{"kind":"ask","id":"ask-of-none"}`
	unread := frameprojects.ErrDispatchProjectUnread

	for _, row := range []struct {
		name         string
		reader       Reader
		list         PrivateList
		copied       Copy
		want         Answer
		err          error
		keeps, lacks []string
	}{
		{"agent-of-a-hidden-project", full("INFRA"), privListed, eventBy(t, agentOfPriv, "comment.created", `{"id":"c1","body":"a plain reply","author":`+agentOfPriv+`}`),
			Cut, nil, []string{"a plain reply", `"actor":{"kind":"system","id":"dispatch"}`, `"author":{"kind":"system","id":"dispatch"}`}, []string{"ses_writer", "PRIV"}},
		{"agent-of-a-hidden-project-in-an-event-of-any-kind", full("INFRA"), privListed, issueCopy(t, "INFRA", "block.repaired", `{"repairs":[{"by":`+agentOfPriv+`}]}`),
			Cut, nil, []string{`"by":{"kind":"system","id":"dispatch"}`}, []string{"ses_writer", "PRIV"}},
		{"agent-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, eventBy(t, agentOfPriv, "comment.created", `{"id":"c1"}`), Whole, nil, []string{"ses_writer"}, nil},
		{"agent-of-an-unnamed-project-limited", limited("INFRA"), noneListed, eventBy(t, agentOfPriv, "comment.created", `{"id":"c1"}`), Cut, nil, nil, []string{"ses_writer", "PRIV"}},
		{"agent-of-an-unjudged-project", full("INFRA"), listNotRead, eventBy(t, agentOfPriv, "comment.created", `{"id":"c1"}`), NotNow, nil, nil, nil},

		{"direct-message-by-a-hidden-agent", full("INFRA"), privListed, direct(agentOfPriv), Cut, nil, []string{"Look at the build."}, []string{"ses_writer", "PRIV"}},
		{"direct-message-by-a-hidden-agent-list-unread", full("INFRA"), listNotRead, direct(agentOfPriv), NotNow, nil, nil, nil},
		{"direct-message-through-another-session", full("INFRA"), privListed, direct(`{"kind":"user","id":"alice","act":{"session":"` + other + `"}}`), Cut, nil, []string{"Look at the build."}, []string{other}},
		{"direct-message-by-a-hidden-agent-that-cannot-be-cut", full("INFRA"), privListed, doubled(direct(agentOfPriv)), Withheld, roleframe.ErrAmbiguousKey, nil, nil},

		{"item-of-a-hidden-project", full("INFRA"), privListed, references(itemOfPriv + "," + itemOfInfra), Cut, nil, []string{"ask-of-infra"}, []string{"ask-of-priv", "PRIV", `"project"`}},
		{"item-of-no-readable-project", full("INFRA", "PRIV"), privListed, references(itemOfNone + "," + itemOfInfra), Cut, nil, []string{"ask-of-infra"}, []string{"ask-of-none", `"project"`}},
		{"item-of-no-readable-project-list-unread", full("INFRA"), listNotRead, references(itemOfNone), NotNow, nil, nil, nil},
		{"item-of-no-readable-project-limited", limited("INFRA"), listNotRead, references(itemOfNone), Cut, nil, []string{"a plain reply"}, []string{"ask-of-none"}},
		{"shortened-list-of-items", full("INFRA"), privListed, shortened, Cut, nil, []string{"a plain reply"}, []string{"truncated"}},
		{"shortened-list-of-items-every-private-project-in-the-rights", full("INFRA", "PRIV"), privListed, shortened, Whole, nil, []string{`"references_changed_truncated":true`}, nil},
		{"shortened-list-of-items-list-unread", full("INFRA"), listNotRead, shortened, NotNow, nil, nil, nil},
		{"shortened-list-of-items-rights-unread", rightsUnread(), privListed, shortened, Cut, nil, []string{"a plain reply"}, []string{"truncated"}},
		{"shortened-list-of-items-while-a-project-awaits", awaiting("PRIV", full("INFRA")), privListed, shortened, Cut, nil, []string{"a plain reply"}, []string{"truncated"}},
		{"shortened-list-of-items-limited", limited("INFRA"), noneListed, shortened, Cut, nil, []string{"a plain reply"}, []string{"truncated"}},

		{"quote-that-names-an-empty-project", full("INFRA"), privListed, comment(`"reply_block_projects":[""],` + quoteOfNone), Cut, nil, []string{"a plain reply"}, []string{"a quoted secret"}},
		{"quote-of-an-unnamed-project-rights-unread", rightsUnread(), privListed, comment(quoteOfNone), NotNow, nil, nil, nil},
		{"quote-beside-another-session-list-unread", full("INFRA"), listNotRead, comment(`"ask_sessions":["` + other + `"],` + quoteOfNone), NotNow, nil, nil, nil},

		{"result-of-a-hidden-project", full("INFRA"), privListed, result("PRIV-2"), Withheld, nil, nil, nil},
		{"result-of-a-hidden-project-in-the-rights", full("INFRA", "PRIV"), privListed, result("PRIV-2"), Whole, nil, nil, nil},
		{"result-of-an-unjudged-project", full("INFRA"), listNotRead, result("PUB-2"), NotNow, nil, nil, nil},
		{"result-of-a-public-project-limited", limited("INFRA"), noneListed, result("PUB-2"), Withheld, nil, nil, nil},

		{"check-decided-by-a-hidden-project", full("INFRA"), privListed, decidedBy("PRIV"), Cut, nil, []string{`"roles":["tester"]`, `"results":["r-one"]`}, []string{"r-two", "PRIV", "result_sources"}},
		{"check-decided-by-an-unnamed-public-project", full("INFRA"), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "PUB", "result_sources"}},
		{"check-decided-by-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, decidedBy("PRIV"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-its-own-project-that-the-rights-do-not-name", full("PUB"), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-its-own-project-rights-unread", rightsUnread(), privListed, decidedBy("INFRA"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-another-project-rights-unread", rightsUnread(), privListed, decidedBy("PUB"), NotNow, nil, nil, nil},
		{"check-decided-by-another-project-list-unread", full("INFRA"), listNotRead, decidedBy("PUB"), NotNow, nil, nil, nil},
		{"check-decided-by-another-project-no-project-private", full("INFRA"), noneListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-another-project-limited", limited("INFRA"), noneListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "result_sources"}},
		{"check-decided-by-an-untold-project", full("INFRA", "PRIV"), privListed, state(""), Cut, nil, []string{`"roles":[]`, `"results":[]`}, []string{"r-one", "r-two"}},
		{"check-decided-by-an-untold-project-list-unread", full("INFRA"), listNotRead, state(""), NotNow, nil, nil, nil},
		{"check-decided-by-an-untold-project-limited", limited("INFRA"), listNotRead, state(""), Cut, nil, []string{`"results":[]`}, []string{"r-one", "r-two"}},
		{"check-decided-by-an-untold-project-no-project-private", full("INFRA"), noneListed, state(""), Whole, nil, []string{"r-one", "r-two"}, nil},

		{"check-decided-by-a-public-project-that-the-token-names", tokenNaming("PUB"), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-a-private-project-that-only-the-token-names", tokenNaming("PRIV"), privListed, decidedBy("PRIV"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "PRIV"}},
		{"event-of-a-private-project-that-only-the-token-names", tokenNaming("PRIV"), privListed, issueCopy(t, "PRIV", "issue.updated", `{}`), Withheld, nil, nil, nil},
		{"mention-of-a-private-project-that-only-the-token-names", tokenNaming("PRIV"), privListed, references(itemOfPriv), Cut, nil, []string{"a plain reply"}, []string{"ask-of-priv"}},
		{"check-decided-by-a-public-project-that-the-token-names-list-unread", tokenNaming("PUB"), listNotRead, decidedBy("PUB"), NotNow, nil, nil, nil},
		{"check-decided-by-a-public-project-check-too-old", checkTooOld("INFRA"), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "result_sources"}},
		{"check-decided-by-a-public-project-that-the-token-names-check-too-old", checkTooOld("PUB"), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-a-private-project-check-too-old", checkTooOld("PRIV"), privListed, decidedBy("PRIV"), NotNow, nil, nil, nil},
		{"check-decided-by-an-awaiting-project", awaiting("PRIV", full("INFRA")), privListed, decidedBy("PRIV"), NotNow, nil, nil, nil},
		{"check-decided-by-a-public-project-while-another-awaits", awaiting("PRIV", full("INFRA")), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "result_sources"}},
		{"check-decided-by-an-untold-project-check-too-old", checkTooOld("INFRA"), privListed, state(""), Cut, nil, []string{`"results":[]`}, []string{"r-one", "r-two"}},
		{"check-decided-by-a-public-project-check-too-old-list-unread", checkTooOld("PUB"), listNotRead, decidedBy("PUB"), NotNow, nil, nil, nil},
		{"check-decided-by-a-public-project-without-a-token", withoutToken(), privListed, decidedBy("PUB"), Cut, nil, []string{`"results":["r-one","r-two"]`}, []string{"result_sources"}},
		{"check-decided-by-a-private-project-without-a-token", withoutToken(), privListed, decidedBy("PRIV"), Cut, nil, []string{`"results":["r-one"]`}, []string{"r-two", "PRIV"}},
		{"check-decided-by-an-untold-project-without-a-token", withoutToken(), privListed, state(""), Cut, nil, []string{`"results":[]`}, []string{"r-one", "r-two"}},

		{"receipt-of-a-role-of-the-event's-own-project", full("INFRA"), privListed, receipt("infra"), Whole, nil, []string{"failed"}, nil},
		{"receipt-of-a-role-of-a-hidden-project", full("INFRA"), privListed, receipt("priv"), Withheld, unread, nil, nil},
		{"receipt-of-a-role-of-a-hidden-project-that-reached-another", full("INFRA"), privListed, receiptOfPriv(other), Withheld, unread, nil, nil},
		{"receipt-of-a-role-of-a-hidden-project-that-reached-the-reader", full("INFRA"), privListed, receiptOfPriv(reads), Whole, nil, []string{reads, `"state":"sent"`}, nil},
		{"receipt-of-a-role-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, receipt("priv"), Whole, nil, []string{"failed"}, nil},
		{"receipt-of-a-role-of-another-project-no-project-private", full("INFRA"), noneListed, receipt("pub"), Whole, nil, []string{"failed"}, nil},
		{"delivery-to-a-role-of-a-hidden-project", full("INFRA"), privListed, sentToRoleOfPriv(other), Cut, nil,
			[]string{"a plain reply", "role:legion-priv-tester", `"state":"queued"`, `"session_id":null`, `"envelope_id":null`}, []string{other, "env-7", "sent"}},
		{"delivery-to-a-role-of-a-hidden-project-that-reached-the-reader", full("INFRA"), privListed, sentToRoleOfPriv(reads), Whole, nil, []string{reads, "env-7", `"state":"sent"`}, nil},

		{"undelivered-event-of-a-public-project-that-the-token-names", tokenNaming("PUB"), privListed, undelivered(`,"event_projects":["PUB"]`), Cut, nil, []string{refused}, []string{"event_projects"}},
		{"undelivered-event-of-a-public-project-check-too-old", checkTooOld("INFRA"), privListed, undelivered(`,"event_projects":["PUB"]`), Withheld, unread, nil, nil},
		{"undelivered-event-of-a-hidden-project", full("INFRA"), privListed, undelivered(`,"event_projects":["INFRA","PRIV"]`), Withheld, unread, nil, nil},
		{"undelivered-event-of-an-awaiting-project", awaiting("PRIV", full("INFRA")), privListed, undelivered(`,"event_projects":["INFRA","PRIV"]`), NotNow, nil, nil, nil},
		{"undelivered-event-of-an-unnamed-public-project", full("INFRA"), privListed, undelivered(`,"event_projects":["PUB"]`), Withheld, unread, nil, nil},
		{"undelivered-event-of-the-notices-own-project", full("PUB"), privListed, undelivered(`,"event_projects":["INFRA"]`), Cut, nil, []string{refused}, []string{"event_projects"}},
		{"undelivered-event-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, undelivered(`,"event_projects":["PRIV"]`), Cut, nil, []string{refused}, []string{"event_projects", "PRIV"}},
		{"undelivered-event-of-another-project-list-unread", full("INFRA"), listNotRead, undelivered(`,"event_projects":["PUB",""]`), NotNow, nil, nil, nil},
		{"undelivered-event-of-another-project-rights-unread", rightsUnread(), privListed, undelivered(`,"event_projects":["PUB"]`), NotNow, nil, nil, nil},
		{"undelivered-event-of-an-untold-project", full("INFRA", "PRIV"), privListed, undelivered(""), Withheld, unread, nil, nil},
		{"undelivered-event-of-an-untold-project-list-unread", full("INFRA"), listNotRead, undelivered(""), NotNow, nil, nil, nil},
		{"undelivered-event-of-an-untold-project-limited", limited("INFRA"), noneListed, undelivered(""), Withheld, unread, nil, nil},
		{"undelivered-event-of-an-untold-project-no-project-private", full("INFRA"), noneListed, undelivered(""), Whole, nil, []string{refused}, nil},
		{"undelivered-event-of-another-project-no-project-private", full("INFRA"), noneListed, undelivered(`,"event_projects":["PUB"]`), Cut, nil, []string{refused}, []string{"event_projects", "PUB"}},

		{"fields-for-the-servers-no-project-private", full("INFRA"), noneListed, comment(`"references_changed":[` + itemOfInfra + `],"references_changed_truncated_projects":{"ask":{"PRIV":101}}`),
			Cut, nil, []string{"ask-of-infra"}, []string{`"project"`, "PRIV"}},
		{"fields-for-the-servers-that-cannot-be-taken-out", full("INFRA"), noneListed, issueCopy(t, "INFRA", "comment.created", `{"references_changed":[],"x":1,"X":2}`),
			Withheld, roleframe.ErrAmbiguousKey, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireShown(t, Judge(row.reader, row.list, row.copied), row.want, row.err, row.keeps, row.lacks)
		})
	}
}

func TestRecordedAsksOfAnEvent(t *testing.T) {
	t.Parallel()
	uncuttable := roleframe.ErrAmbiguousKey
	refused := frameprojects.ErrDispatchProjectUnread
	results := func(err error, projects ...string) RecordedFacts {
		return RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, Results: projects, ResultErr: err}
	}
	undelivered := func(projects ...string) RecordedFacts {
		return RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, Undelivered: projects}
	}
	unplaced := RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, Unplaced: true}
	quote := RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, Unplaced: true, Quote: true}
	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		facts  RecordedFacts
		want   Answer
		err    error
	}{
		{"result-of-a-private-project", full("INFRA"), privListed, results(nil, "PRIV"), Cut, nil},
		{"result-of-an-unnamed-public-project", full("INFRA"), privListed, results(nil, "PUB"), Cut, nil},
		{"result-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, results(nil, "PRIV"), Whole, nil},
		{"result-of-another-project-rights-unread", rightsUnread(), privListed, results(nil, "PUB"), NotNow, nil},
		{"result-of-another-project-list-unread", full("INFRA"), listNotRead, results(nil, "PUB"), NotNow, nil},
		{"result-of-an-awaiting-project", awaiting("PRIV", full("INFRA")), privListed, results(nil, "PRIV"), NotNow, nil},
		{"undelivered-event-of-an-awaiting-project", awaiting("PRIV", full("INFRA")), privListed, undelivered("PRIV"), NotNow, nil},
		{"result-of-an-untold-project", full("INFRA"), privListed, results(nil, ""), Cut, nil},
		{"result-of-an-untold-project-list-unread", full("INFRA"), listNotRead, results(nil, ""), NotNow, nil},
		{"result-of-an-untold-project-no-project-private", full("INFRA"), noneListed, results(nil, ""), Whole, nil},
		{"uncuttable-result-of-a-private-project", full("INFRA"), privListed, results(uncuttable, "PRIV"), Withheld, uncuttable},
		{"uncuttable-result-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, results(uncuttable, "PRIV"), Whole, nil},
		{"uncuttable-result-list-unread", full("INFRA"), listNotRead, results(uncuttable, "PUB"), NotNow, uncuttable},

		{"undelivered-event-of-a-private-project", full("INFRA"), privListed, undelivered("PRIV"), Withheld, refused},
		{"undelivered-event-of-a-project-in-the-rights", full("INFRA", "PRIV"), privListed, undelivered("PRIV"), Whole, nil},
		{"undelivered-event-of-an-untold-project-list-unread", full("INFRA"), listNotRead, undelivered(""), NotNow, nil},
		{"undelivered-event-of-another-project-rights-unread", rightsUnread(), privListed, undelivered("PUB"), NotNow, nil},
		{"undelivered-event-of-another-project-list-unread", full("INFRA"), listNotRead, undelivered("PUB"), NotNow, nil},
		{"undelivered-event-of-an-untold-project-no-project-private", full("INFRA"), noneListed, undelivered(""), Whole, nil},
		{"undelivered-event-of-an-untold-project-limited", limited("INFRA"), noneListed, undelivered(""), Withheld, refused},

		{"result-of-a-public-project-that-the-token-names", tokenNaming("PUB"), privListed, results(nil, "PUB"), Whole, nil},
		{"result-of-a-public-project-check-too-old", checkTooOld("INFRA"), privListed, results(nil, "PUB"), Cut, nil},
		{"result-of-a-public-project-without-a-token", withoutToken(), privListed, results(nil, "PUB"), Whole, nil},

		{"quote", full("INFRA"), privListed, quote, Cut, nil},
		{"quote-every-private-project-in-the-rights", full("INFRA", "PRIV"), privListed, quote, Whole, nil},
		{"quote-rights-unread", rightsUnread(), privListed, quote, NotNow, nil},
		{"quote-list-unread", full("INFRA"), listNotRead, quote, NotNow, nil},
		{"another-session", full("INFRA"), privListed, unplaced, Cut, nil},
		{"another-session-list-unread", full("INFRA"), listNotRead, unplaced, NotNow, nil},
		{"another-session-rights-unread", rightsUnread(), privListed, unplaced, Cut, nil},
		{"another-session-no-project-private", full("INFRA"), noneListed, unplaced, Whole, nil},
		{"another-session-limited", limited("INFRA"), noneListed, unplaced, Cut, nil},
		{"another-session-in-an-event-of-no-project-list-unread", full("INFRA"), listNotRead, RecordedFacts{OriginFamily: OtherOrigin, Unplaced: true}, NotNow, nil},
		{"mention-in-an-event-of-no-project", full("INFRA"), privListed, RecordedFacts{OriginFamily: OtherOrigin, MentionedProjects: []string{"PRIV"}}, Cut, nil},
		{"uncuttable-event-of-no-project", full("INFRA"), privListed, RecordedFacts{OriginFamily: OtherOrigin, MentionErr: uncuttable}, Withheld, uncuttable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer, err := JudgeRecorded(row.reader, row.list, row.facts)
			if answer != row.want || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
				t.Fatalf("answer %d, error %v, want %d, %v", answer, err, row.want, row.err)
			}
		})
	}
}
