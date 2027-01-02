import os,re,shutil
S="/legion/scratch/tmp/impl/login-log/m8/"
T="/legion/scratch/tmp/impl/login-log/p8/"
A="packages/envoy/internal/cipher/api/"
R="packages/envoy/internal/cipher/loginroutes/"
def rd(p): return open((T if os.path.exists(T+p) else S)+p).read()
def wr(p,s):
    os.makedirs(os.path.dirname(T+p),exist_ok=True); open(T+p,"w").write(s)
def sub(p,*pairs):
    s=rd(p)
    for o,n in pairs:
        assert s.count(o)==1,(p,s.count(o),o[:120]); s=s.replace(o,n)
    wr(p,s)
def cut(s,start,end):
    i=s.index(start); j=s.index(end,i); return s[i:j], s[:i]+s[j:]

paths=rd(A+"handlers_session_path.go")
store,paths=cut(paths,"// SessionPathStore is the store","// SessionPaths is what the routes")
bodies,paths=cut(paths,"// pathChange is one change of a session's path.","func writePathRefusal(")
body,paths=cut(paths,"// sessionPathBody is PUT","func readPathBody(")
ends=rd(A+"handlers_nats_ends.go")
end,ends=cut(ends,"// natsEndBody is POST","const natsEndsRoute")

names={"pathChange":"PathChange","pathAnswer":"PathAnswer","pathRefusal":"PathRefusal","recordedPathChange":"RecordedPathChange","pathState":"PathState","changedSession":"ChangedSession","changedSessions":"ChangedSessions","sessionPathBody":"SessionPathBody","natsEndBody":"EndBody","natsEnd":"End","pathTime":"Time","answeredChange":"AnsweredChange","pathChangeOf":"PathChangeOf"}
def exported(s):
    for old,new in names.items():
        s=re.sub(r"(?<![\w./])%s\b(?!\.go)"%old,new,s)
    return s
wire=exported(store+bodies+body+end)
wire=wire.replace("func Time(at time.Time) string","// Time is how the routes write a time: RFC 3339 in UTC.\nfunc Time(at time.Time) string")
wire=wire.replace("func AnsweredChange(","// AnsweredChange is a stored change as the routes answer it.\nfunc AnsweredChange(")
wire=wire.replace("func PathChangeOf(","// PathChangeOf is the newest change of a session, the time at which its former path ends and whether it has,\n// each of them empty where the session has no change.\nfunc PathChangeOf(")
o='func (b SessionPathBody) request(session string, who pathCaller) sessionpath.ChangeRequest {\n	asked := sessionpath.ChangeRequest{Session: session, From: b.From, To: b.To, By: who.account, Operator: who.operator}'
assert o in wire
wire=wire.replace(o,'// Request is what b asks of the store for session, by the account of its caller and whether that is the operator.\nfunc (b SessionPathBody) Request(session, account string, operator bool) sessionpath.ChangeRequest {\n	asked := sessionpath.ChangeRequest{Session: session, From: b.From, To: b.To, By: account, Operator: operator}')
wr(R+"loginroutes.go",'''// Package loginroutes is what the routes for a session's mail path and for the end of a pod or an account say and
// take, in one form for each program that answers them.
package loginroutes

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

'''+wire.rstrip()+"\n")
wr(A+"handlers_session_path.go",paths); wr(A+"handlers_nats_ends.go",ends)

# loginroutes: what of a caller's check does not touch the request, and the two refusals of an end
s=rd(R+"loginroutes.go")
s=s.replace('''import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)
''','''import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
)

const longestToken = machine.MaxTokenLoginLifetime + ciphertoken.ProofClockSkew

// TokenFault is why the age of a caller's verified platform token refuses it at now, and nil where it does not.
// Such a token may live as long as a token login from its issue, beside the proof clock skew, which is the bound
// of every service's token at the hub. The operator's commands mint ten minutes.
func TokenFault(verified identity.Caller, now time.Time) error {
	switch {
	case verified.IssuedAt.IsZero() || verified.Expiry.Sub(verified.IssuedAt) > longestToken:
		return errors.New("the caller's token names no issue time or lives longer than an hour from it")
	case !verified.Expiry.After(now):
		return errors.New("the caller's token has expired")
	}
	return nil
}

// EntryNames says whether an entry of BROKER_NATS_SERVICES, with its account and the names of the issuers that it
// takes a token from, names the caller. An entry without an account names nobody.
func EntryNames(account identity.Account, issuers []string, verified identity.Caller) bool {
	return account.Address != "" && verified.Account == account && oidc.NamesIssuer(issuers, verified.Issuer)
}
''')
pairs=[
('	// The number of this end among the connections to cut, which the log names with each one.\n	Cut int64 `json:"cut"`\n	// How many live machine logins this call ended.\n	MachineLoginsEnded int `json:"machine_logins_ended"`\n',
 '	// The halves of the end that stand: broker, by which the broker\'s own routes refuse the ended one, and hub, by\n	// which the NATS hub refuses it and its connections are cut.\n	Confirms []string `json:"confirms"`\n	// The number of this end among the connections to cut, which the log names with each one; absent in an answer\n	// that does not confirm hub.\n	Cut *int64 `json:"cut,omitempty"`\n	// How many live machine logins this call ended; absent in an answer that does not confirm broker.\n	MachineLoginsEnded *int `json:"machine_logins_ended,omitempty"`\n'),
('	// logins enrolled.\n	EnrollmentsEnded int `json:"enrollments_ended"`\n',
 '	// logins enrolled. Absent in an answer that does not confirm broker.\n	EnrollmentsEnded *int `json:"enrollments_ended,omitempty"`\n'),
('	// hours, and an empty list where there is none; absent for a pod.\n','	// hours, and an empty list where there is none; absent for a pod, and in an answer that does not confirm broker.\n'),
]
for o,n in pairs:
    assert s.count(o)==1,o; s=s.replace(o,n)
s=s.rstrip()+'''

// The halves of an end, as an answer and the log line of the end name them in confirms.
const (
	HalfBroker = "broker"
	HalfHub    = "hub"
)

// EndInPart is the refusal of POST /v1/nats/ends for an end of which one half or both could not be stored.
type EndInPart struct {
	// The refusal's code, DATABASE_UNAVAILABLE.
	Code string `json:"code"`
	// What is not confirmed.
	Error string `json:"error"`
	// The halves of the end that stand all the same: broker, hub, or an empty list where neither is confirmed.
	// A 503 that came before the end was tried has no confirms.
	Confirms []string `json:"confirms"`
}

// EndCutOff is the refusal of POST /v1/nats/ends where no connection is cut, so that the end cannot stand at the hub.
type EndCutOff struct {
	// The refusal's code, cut_off.
	Error string `json:"error"`
	// What stands, and which settings switch the cut on.
	Message string `json:"message"`
	// The halves of the end that stand: broker, or an empty list where none does.
	Confirms []string `json:"confirms"`
}
'''
wr(R+"loginroutes.go",s)
wr(R+"BUILD.bazel",'''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "loginroutes",
    srcs = ["loginroutes.go"],
    importpath = "github.com/sjawhar/envoy/internal/cipher/loginroutes",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/internal/cipher/identity",
        "//packages/envoy/internal/cipher/machine",
        "//packages/envoy/internal/cipher/sessionpath",
        "//packages/envoy/internal/ciphertoken",
        "//packages/envoy/internal/oidc",
    ],
)
''')
sub(A+"BUILD.bazel",('        "//packages/envoy/internal/cipher/identity",\n        "//packages/envoy/internal/cipher/machine",\n        "//packages/envoy/internal/cipher/natshold",\n        "//packages/envoy/internal/cipher/netaddr",\n',
 '        "//packages/envoy/internal/cipher/identity",\n        "//packages/envoy/internal/cipher/loginroutes",\n        "//packages/envoy/internal/cipher/machine",\n        "//packages/envoy/internal/cipher/natshold",\n        "//packages/envoy/internal/cipher/netaddr",\n'))

# api: the paths' handlers
LR='	"github.com/sjawhar/envoy/internal/cipher/loginroutes"\n'
sub(A+"handlers_session_path.go",
 ('	"github.com/sjawhar/envoy/internal/cipher/identity"\n	"github.com/sjawhar/envoy/internal/cipher/sessionpath"\n	"github.com/sjawhar/envoy/internal/oidc"\n)\n',
  '	"github.com/sjawhar/envoy/internal/cipher/identity"\n'+LR+'''	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// SessionPathStore is the store that the routes of a session's mail path ask.
type SessionPathStore = loginroutes.SessionPathStore

// SessionMover is an entry of BROKER_NATS_SERVICES that may move sessions.
type SessionMover = loginroutes.SessionMover

type (
	sessionPathBody    = loginroutes.SessionPathBody
	pathAnswer         = loginroutes.PathAnswer
	pathRefusal        = loginroutes.PathRefusal
	pathState          = loginroutes.PathState
	recordedPathChange = loginroutes.RecordedPathChange
	changedSession     = loginroutes.ChangedSession
	changedSessions    = loginroutes.ChangedSessions
)
'''),
 ('		return m.Account == verified.Account && oidc.NamesIssuer(m.Issuers, verified.Issuer)\n','		return loginroutes.EntryNames(m.Account, m.Issuers, verified)\n'),
 ('	body.Change, body.FromPathEnds, body.FromPathEnded = pathChangeOf(state)\n','	body.Change, body.FromPathEnds, body.FromPathEnded = loginroutes.PathChangeOf(state)\n'),
 ('body.request(session, who))','body.Request(session, who.account, who.operator))'),
 ('		answer.Change, answer.FromPathEnds, answer.FromPathEnded = pathChangeOf(changed)\n','		answer.Change, answer.FromPathEnds, answer.FromPathEnded = loginroutes.PathChangeOf(changed)\n'),
 ('			pathChange: answeredChange(c.Change), FromPathEnds: pathTime(c.FromPathEnds), FromPathEnded: c.FromPathEnded,\n',
  '			PathChange: loginroutes.AnsweredChange(c.Change), FromPathEnds: loginroutes.Time(c.FromPathEnds), FromPathEnded: c.FromPathEnded,\n'),
 ('		row.Change, row.FromPathEnds, row.FromPathEnded = pathChangeOf(changed.Changed)\n','		row.Change, row.FromPathEnds, row.FromPathEnded = loginroutes.PathChangeOf(changed.Changed)\n'))

# api: the end
sub(A+"handlers_nats_ends.go",
 ('	"github.com/sjawhar/envoy/internal/cipher/identity"\n	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"\n)\n',
  '	"github.com/sjawhar/envoy/internal/cipher/identity"\n'+LR+'''	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

type (
	natsEndBody = loginroutes.EndBody
	natsEnd     = loginroutes.End
	endInPart   = loginroutes.EndInPart
	endCutOff   = loginroutes.EndCutOff
)
'''),
 ('func writeEndUnconfirmed(w http.ResponseWriter, end serviceends.End, atBroker, atLogin error) {\n',
  '''func writeEndInPart(w http.ResponseWriter, status int, code, message string, confirms []string) {
	writeJSON(w, status, endInPart{Code: code, Error: message, Confirms: confirms})
}

func writeEndCutOff(w http.ResponseWriter, status int, code, message string, confirms []string) {
	writeJSON(w, status, endCutOff{Error: code, Message: message, Confirms: confirms})
}

func writeEndUnconfirmed(w http.ResponseWriter, end serviceends.End, confirms []string, atBroker, atLogin error) {
'''),
 ('			writeHoldRefusal(w, http.StatusConflict, "cut_off", "The routes refuse it already.','			writeEndCutOff(w, http.StatusConflict, "cut_off", "The routes refuse it already.'),
 ('for an account only within two hours.", nil)\n			return\n','for an account only within two hours.", confirms)\n			return\n'),
 ('	writeError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", told)\n','	writeEndInPart(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", told, confirms)\n'),
 ('''	if atBroker != nil || atLogin != nil {
		writeEndUnconfirmed(w, end, atBroker, atLogin)
		return
	}
	at := pathTime(stored.At)
	slog.Info(operatorActMessage, "act", act, field, end.Record, "by", operator, "at", at)
	answer := natsEnd{EndedAt: at, Cut: stored.Number, MachineLoginsEnded: done.Logins, EnrollmentsEnded: done.Enrollments, PanesThatGoOn: done.PanesThatGoOn}
''','''	confirms, at := []string{}, loginroutes.Time(done.At)
	if atBroker == nil {
		confirms = append(confirms, loginroutes.HalfBroker)
	}
	if atLogin == nil {
		confirms, at = append(confirms, loginroutes.HalfHub), loginroutes.Time(stored.At)
	}
	if len(confirms) > 0 {
		slog.Info(operatorActMessage, "act", act, field, end.Record, "by", operator, "at", at, "confirms", confirms)
	}
	if len(confirms) < 2 {
		writeEndUnconfirmed(w, end, confirms, atBroker, atLogin)
		return
	}
	answer := natsEnd{EndedAt: at, Confirms: confirms, Cut: &stored.Number, MachineLoginsEnded: &done.Logins, EnrollmentsEnded: &done.Enrollments, PanesThatGoOn: done.PanesThatGoOn}
'''))

# api: the callers' check
H=A+"handlers_nats_hold.go"
t=rd(H); i=t.index("// longestOperatorToken is"); j=t.index("func (s *server) operatorCaller("); wr(H,t[:i]+t[j:])
sub(H,
 ('	"github.com/sjawhar/envoy/internal/cipher/machine"\n',LR),
 ('	"github.com/sjawhar/envoy/internal/ciphertoken"\n',''),
 ('	return h.OperatorAccount.Address != "" && c.Account == h.OperatorAccount && oidc.NamesIssuer(h.OperatorIssuers, c.Issuer)\n','	return loginroutes.EntryNames(h.OperatorAccount, h.OperatorIssuers, c)\n'),
 ('''	case verified.IssuedAt.IsZero() || verified.Expiry.Sub(verified.IssuedAt) > longestOperatorToken:
		return identity.Caller{}, errors.New("the caller's token names no issue time or lives longer than an hour from it")
	case !verified.Expiry.After(time.Now()):
		return identity.Caller{}, errors.New("the caller's token has expired")
	}
	return verified, nil
''','''	}
	if err := loginroutes.TokenFault(verified, time.Now()); err != nil {
		return identity.Caller{}, err
	}
	return verified, nil
'''))
sub(A+"nats_hold_reader.go",
 ('''	if err == nil && (verified.IssuedAt.IsZero() || verified.Expiry.Sub(verified.IssuedAt) > longestOperatorToken ||
		!verified.Expiry.After(time.Now()) || !slices.Contains(hold.Readers, verified.Account)) {
''','''	if err == nil && (loginroutes.TokenFault(verified, time.Now()) != nil || !slices.Contains(hold.Readers, verified.Account)) {
'''))

# enroll: the time of the broker's row
sub("packages/envoy/internal/cipher/enroll/service_end.go",
 ('type Ended struct {\n','type Ended struct {\n	// At is from when the end counts, by the database\'s clock.\n	At time.Time\n'),
 ('	var done Ended\n	ids, err :=','	done := Ended{At: at}\n	ids, err :='))

# refgen: the two writers
G="packages/envoy/cmd/cipher-refgen/"
sub(G+"routes.go",('"writePathRefusal": "pathRefusal", ','"writePathRefusal": "pathRefusal", "writeEndInPart": "endInPart", "writeEndCutOff": "endCutOff", '))
sub(G+"recorder.go",('{"", "writePathRefusal"}, ','{"", "writePathRefusal"}, {"", "writeEndInPart"}, {"", "writeEndCutOff"}, '))
sub(G+"recorder_test.go",('func writePathRefusal(w http.ResponseWriter, status int, code, msg string, state any) { writeJSON(w, status) }\n',
 'func writePathRefusal(w http.ResponseWriter, status int, code, msg string, state any) { writeJSON(w, status) }\n\nfunc writeEndInPart(w http.ResponseWriter, status int, code, msg string, confirms []string) { writeJSON(w, status) }\n\nfunc writeEndCutOff(w http.ResponseWriter, status int, code, msg string, confirms []string) { writeJSON(w, status) }\n'))
sub(A+"nats_hold_reader.go",('	"github.com/sjawhar/envoy/internal/bus/signedrecord"\n','	"github.com/sjawhar/envoy/internal/bus/signedrecord"\n'+LR))

# the route's comment
sub(A+"routes_table.go",
 ('''		// cut within 10 seconds. The answer is 200 only when both databases have confirmed the end. Otherwise it
		// is 503 DATABASE_UNAVAILABLE, which says what is not confirmed, and the operator sends the request
		// again. The answer counts the machine logins and the enrollments that the request ended, and names the
		// panes that an ended account registered, which go on. The other pods of the service go on. The same
''','''		// cut within 10 seconds. The answer is 200 only when both databases have confirmed the end. Otherwise it
		// is 503 DATABASE_UNAVAILABLE, which says what is not confirmed, and the operator sends the request
		// again. Each of these answers names in confirms the halves of the end that stand, broker and hub, and an
		// empty list where neither does. The 200 counts the machine logins and the enrollments that the request
		// ended, and names the panes that an ended account registered, which go on. The row of the cut is absent
		// in an answer that does not confirm hub, and the two counts and the panes in one that does not confirm
		// broker. The other pods of the service go on. The same
'''),
 ('		// broker that cuts no connection stores the end for its routes alone and answers 409 cut_off, and the\n','		// broker that cuts no connection stores the end for its routes alone and answers 409 cut_off, whose confirms is broker, and the\n'))
sub(A+"routes_table.go",
 ('''		// broker that cuts no connection stores the end for its routes alone and answers 409 cut_off, whose confirms is broker, and the
		// operator sends the request again once it cuts them, for an account only within two hours.
''','''		// broker that cuts no connection stores the end for its routes alone and answers 409 cut_off, whose
		// confirms has broker alone, and the operator sends the request again once it cuts them, for an account
		// only within two hours.
'''))

# tests
E=A+"nats_ends_test.go"
sub(E,
 ('import (\n	"context"\n	"errors"\n	"net/http"\n	"strings"\n','import (\n	"context"\n	"encoding/json"\n	"errors"\n	"net/http"\n	"slices"\n	"strings"\n'),
 ('func TestTheOperatorEndsAPodOrAnAccount(t *testing.T) {\n','''func (a holdAnswer) requireConfirms(t *testing.T, what string, halves ...string) {
	t.Helper()
	var confirms []string
	if err := json.Unmarshal(a.fields["confirms"], &confirms); err != nil || confirms == nil || !slices.Equal(confirms, halves) {
		t.Errorf("%s = %d %s, want it to confirm %q", what, a.status, a.body, halves)
	}
}

func TestTheOperatorEndsAPodOrAnAccount(t *testing.T) {
'''),
 ('"pod", endedPodUID, "", 5},','"pod", endedPodUID, "", 6},'),
 ('"service", endedMachine, `["example-pane"]`, 6},','"service", endedMachine, `["example-pane"]`, 7},'),
 ('`[]`, 6},\n','`[]`, 7},\n'),
 ('				require(t, "the end of "+row.name, http.StatusOK, "")\n			at, err :=','				require(t, "the end of "+row.name, http.StatusOK, "")\n			got.requireConfirms(t, "the end of "+row.name, "broker", "hub")\n			at, err :='),
 ('		t.Errorf("an end that the routes\' database refuses = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)\n	}\n',
  '		t.Errorf("an end that the routes\' database refuses = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)\n	} else {\n		got.requireConfirms(t, "an end that stands nowhere")\n	}\n'),
 ('	end().require(t, "an end where nothing is cut", http.StatusConflict, "cut_off")\n','	end().require(t, "an end where nothing is cut", http.StatusConflict, "cut_off").requireConfirms(t, "an end where nothing is cut", "broker")\n'),
 ('	end().require(t, "the same end once the cut is on", http.StatusOK, "")\n','	end().require(t, "the same end once the cut is on", http.StatusOK, "").requireConfirms(t, "the same end once the cut is on", "broker", "hub")\n'),
 ('		t.Errorf("the end while its pod keeps each connection waiting = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)\n	}\n',
  '		t.Errorf("the end while its pod keeps each connection waiting = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)\n	} else {\n		got.requireConfirms(t, "the end while its pod keeps each connection waiting", "hub")\n	}\n'),
 ('''	answer := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "example"})
	if answer.status != http.StatusServiceUnavailable || answer.str("code") != "DATABASE_UNAVAILABLE" {
		t.Fatalf("the end = %d %s, want 503 DATABASE_UNAVAILABLE", answer.status, answer.body)
	}
''','''	refused := func(what string, halves ...string) {
		answer := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "example"})
		if answer.status != http.StatusServiceUnavailable || answer.str("code") != "DATABASE_UNAVAILABLE" {
			t.Fatalf("%s = %d %s, want 503 DATABASE_UNAVAILABLE", what, answer.status, answer.body)
		}
		answer.requireConfirms(t, what, halves...)
	}
	refused("an end that the login cannot store", "broker")
	if _, err := rig.pool.Exec(context.Background(), `alter table service_ends add constraint takes_no_end check (record = '') not valid`); err != nil {
		t.Fatal(err)
	}
	refused("an end that neither can store")
'''))
V="packages/envoy/cmd/cipherd/service_end_route_live_test.go"
sub(V,
 ('''	acts := func(pod string) int {
		return len(recordsWith(s.brokers[0].Log(), "login: an operator's act was stored", map[string]any{"act": "pod_ended", "pod_uid": pod}))
	}
''','''	logged := func(pod string) (lines [][2]any) {
		for _, line := range recordsWith(s.brokers[0].Log(), "login: an operator's act was stored", map[string]any{"act": "pod_ended", "pod_uid": pod}) {
			lines = append(lines, [2]any{line["confirms"], line["at"]})
		}
		return lines
	}
	lineOf := func(t *testing.T, pod string, confirms []any) [2]any {
		t.Helper()
		conn, ends := broker, "service_ends"
		if slices.Contains(confirms, any("hub")) {
			conn, ends = login, "nats_ended"
		}
		var at time.Time
		if err := conn.QueryRow(t.Context(), `select ended_at from `+ends+` where record = $1`, pod).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return [2]any{confirms, at.UTC().Format(time.RFC3339Nano)}
	}
'''),
 ('		told                    string\n		stored                  [2]int\n	}{\n','		told                    string\n		confirms                []any\n		stored                  [2]int\n	}{\n'),
 ('The routes are not confirmed. Send the call again.", [2]int{0, 1}},','The routes are not confirmed. Send the call again.", []any{"hub"}, [2]int{0, 1}},'),
 ('The hub is not confirmed. Send the call again.", [2]int{1, 0}},','The hub is not confirmed. Send the call again.", []any{"broker"}, [2]int{1, 0}},'),
 ('"Neither is confirmed. Send the call again.", [2]int{0, 0}},','"Neither is confirmed. Send the call again.", []any{}, [2]int{0, 0}},'),
 ('answer["error"] != row.told || took >= cutBound {\n				t.Errorf("the end = %d %v after %s, want 503 %q within %s", status, answer, took, row.told, cutBound)\n',
  'answer["error"] != row.told || !reflect.DeepEqual(answer["confirms"], row.confirms) || took >= cutBound {\n				t.Errorf("the end = %d %v after %s, want 503 %q that confirms %q within %s", status, answer, took, row.told, row.confirms, cutBound)\n'),
 ('''			if got := acts(pod); got != 0 {
				t.Errorf("the log has %d lines for an end that is not confirmed, want none", got)
			}
			if status, answer, _ := s.endPod(t, pod); status != http.StatusOK || answer["pod_uid"] != pod || stored(pod) != [2]int{1, 1} {
				t.Errorf("the same end again = %d %v, stored %v times, want 200 and once in each database", status, answer, stored(pod))
			}
			testwait.Eventually(t, fmt.Sprintf("the log's line for the end of %s", pod), func() bool { return acts(pod) == 1 })
''','''			both := []any{"broker", "hub"}
			if status, answer, _ := s.endPod(t, pod); status != http.StatusOK || answer["pod_uid"] != pod || !reflect.DeepEqual(answer["confirms"], both) || stored(pod) != [2]int{1, 1} {
				t.Errorf("the same end again = %d %v, stored %v times, want 200 that confirms both and once in each database", status, answer, stored(pod))
			}
			var want [][2]any
			if len(row.confirms) > 0 {
				want = append(want, lineOf(t, pod, row.confirms))
			}
			want = append(want, lineOf(t, pod, both))
			testwait.Eventually(t, fmt.Sprintf("the log to name the halves and the time of each end of %s that stands, %v", pod, want), func() bool {
				return reflect.DeepEqual(logged(pod), want)
			})
'''))
sub(V,('	"net/http"\n	"slices"\n','	"net/http"\n	"reflect"\n	"slices"\n'))

# the stored fault of a mover of any issuer
P=A+"testdata/mutants/nats-session-path-mover-of-any-issuer.patch"
sub(P,
 ('-		return m.Account == verified.Account && oidc.NamesIssuer(m.Issuers, verified.Issuer)\n+		return m.Account == verified.Account && (verified.Issuer != "" || oidc.NamesIssuer(m.Issuers, verified.Issuer))\n',
  '-		return loginroutes.EntryNames(m.Account, m.Issuers, verified)\n+		return m.Account == verified.Account || loginroutes.EntryNames(m.Account, m.Issuers, verified)\n'))

# the guide
D="docs/site/src/content/docs/broker/operate.md"
sub(D,
 ('| `ended_at` | The time from which the end counts |\n','| `ended_at` | The time from which the end counts |\n| `confirms` | The halves of the end that stand: `broker`, by which the broker\'s own routes refuse the ended one, and `hub`, by which the hub refuses it and its connections are cut. A 200 has both |\n'),
 ('**A 409 `cut_off` means that the end counts on the routes alone.** The broker cuts no connection, so the\nhub goes on letting the ended one in.','**A 409 `cut_off` means that the end counts on the routes alone**, and its `confirms` has `broker` and\nnothing else. The broker cuts no connection, so the hub goes on letting the ended one in.'),
 (' Switch the cut on, as above, and send the call again, for an account\nonly within two hours of its end.\n',' Switch the cut\non, as above, and send the call again, for an account only within two hours of its end.\n'),
 ('not confirmed: the routes, the hub, or neither of the two. Where','not confirmed: the routes, the hub, or neither of the two. Its `confirms` has the half that stands all the\nsame, and is an empty list where neither does. Where'),
 ('and the text names neither the routes nor the hub. Before you','the text names neither the routes nor the hub, and there is no\n`confirms`. Before you'),
 ('two hours ago: the log has them, `login: an operator\'s act was stored` with `act`, `pod_uid` or `account`,\nand `at`.','two hours ago: the log has them, `login: an operator\'s act was stored` with `act`, `pod_uid` or `account`,\n`at`, and in `confirms` the halves that stood then.'),
 (' The end of an account then counts from the new request, so each of its machines needs a token\nfrom after it.',' The end of an account then counts from the new request,\nso each of its machines needs a token from after it.'),
 ('   An end that was answered with 503 or 409 has no such line, so whoever sent it sends it again.\n',
  '   A line whose `confirms` has one half alone is of an end that was answered with 503 or 409, and that end is sent again too.\n   An end of which neither half was confirmed has no such line, so whoever sent it sends it again.\n'))

sub("packages/envoy/ARCHITECTURE.md",
 ('  No transaction spans both and no queue brings a missing half: the call answers 503 and says what is not confirmed, and the operator sends it again.\n  Where the broker cuts no connection, nobody reads the login\'s half, so the call stores the broker\'s alone and answers 409.\n',
  '  No transaction spans both and no queue brings a missing half: the call answers 503 and says what is not confirmed, and the operator sends it again.\n  Where the broker cuts no connection, nobody reads the login\'s half, so the call stores the broker\'s alone and answers 409.\n  Each of these answers names the halves that stand in `confirms`, and so does the log line of the end, which comes for one half alone too, so that after a restore the log has every end that stood anywhere.\n'
  '  What the routes of an end and of a session\'s path take and answer stands in `internal/cipher/loginroutes`, and `api` names it by aliases, which is how `cmd/cipher-refgen` finds the fields and their comments.\n  That package imports neither `api` nor `config`, so that another program can answer the same routes in the same form.\n'))
wr("packages/envoy/.changes/unreleased/INFRA-9351-Changed-20270102-052000.yaml",'''kind: Changed
body: |-
  The answer of `POST /v1/nats/ends` has the member `confirms`: the halves of the end that stand, `broker` for the broker's own routes and `hub` for the sign-ins at the NATS hub and the cut. A 200 has both, a 409 `cut_off` has `broker`, and a 503 after a try has the half that stands or an empty list. The log line `login: an operator's act was stored` names the same halves and now also comes for an end of which one half stands, so a restore finds each of those in the log. All other members and each status stay as they were.
time: 2027-01-02T05:20:00Z
custom:
    Issue: INFRA-9351
''')

lines=rd(A+"handlers_session_path.go").split("\n")
first=[i for i,l in enumerate(lines,1) if l.startswith("	mover := slices.ContainsFunc(")][0]-2
sub(P,("@@ -58,7 +58,7 @@","@@ -%d,7 +%d,7 @@"%(first,first)))
