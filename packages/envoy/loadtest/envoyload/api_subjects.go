package envoyload

// api_subjects.go is the committed table of the `$JS.API.` subject forms of nats-server v2.15.3
// (H17): the subject constants of `server/jetstream_api.go`, each with the API operation the audit
// tally files its advisories under. A whole subject holds a stream's, a consumer's or a filter's
// name, so it has one key for each session at ten times; the operation cuts each name to `*`.

import (
	"errors"
	"fmt"
	"strings"
)

// apiSubjectPrefix opens every JetStream API subject (JSApiPrefix with its dot).
const apiSubjectPrefix = "$JS.API."

// consumerMsgNextPrefix opens a pull's subject (jsRequestNextPre). A pull makes no advisory
// (processNextMsgReq), so one in the tally fails it.
const consumerMsgNextPrefix = apiSubjectPrefix + "CONSUMER.MSG.NEXT."

// ErrUnknownAPISubject is the error of a subject that no committed form matches.
var ErrUnknownAPISubject = errors.New("no committed $JS.API. subject form of nats-server v2.15.3 matches it")

// APISubjectForm is one `$JS.API.` subject form of nats-server v2.15.3. Pattern is the server's
// subject with each name as `*` and a trailing filter or subject as `>`; Operation is the tally's
// key; ExcludedFromCount marks the pull, which the tally counts apart (next_pulls) and never
// compares with api.total.
type APISubjectForm struct {
	Pattern           string
	Operation         string
	ExcludedFromCount bool
}

// CommittedAPISubjectForms is every `$JS.API.` subject form of nats-server v2.15.3's
// server/jetstream_api.go, in the order of its constants (TestEveryAPISubjectFormHasItsOperationKey
// names the constant of each). Forms one handler serves share an operation: the consumer creates
// of JSApiConsumerCreate and JSApiConsumerCreateEx are both CONSUMER.CREATE. The pull and the reset
// (JSApiRequestNextT, JSApiConsumerResetT) are consumer subscriptions, not API handlers, and the
// direct gets (JSDirectMsgGet, JSDirectGetLastBySubject) stream subscriptions: none of them makes an
// advisory, and the pull's form is excluded from the count.
var CommittedAPISubjectForms = []APISubjectForm{
	{Pattern: "$JS.API.INFO", Operation: "INFO"},
	{Pattern: "$JS.API.STREAM.CREATE.*", Operation: "STREAM.CREATE"},
	{Pattern: "$JS.API.STREAM.UPDATE.*", Operation: "STREAM.UPDATE"},
	{Pattern: "$JS.API.STREAM.NAMES", Operation: "STREAM.NAMES"},
	{Pattern: "$JS.API.STREAM.LIST", Operation: "STREAM.LIST"},
	{Pattern: "$JS.API.STREAM.INFO.*", Operation: "STREAM.INFO"},
	{Pattern: "$JS.API.STREAM.DELETE.*", Operation: "STREAM.DELETE"},
	{Pattern: "$JS.API.STREAM.PURGE.*", Operation: "STREAM.PURGE"},
	{Pattern: "$JS.API.STREAM.SNAPSHOT.*", Operation: "STREAM.SNAPSHOT"},
	{Pattern: "$JS.API.STREAM.RESTORE.*", Operation: "STREAM.RESTORE"},
	{Pattern: "$JS.API.STREAM.MSG.DELETE.*", Operation: "STREAM.MSG.DELETE"},
	{Pattern: "$JS.API.STREAM.MSG.GET.*", Operation: "STREAM.MSG.GET"},
	{Pattern: "$JS.API.DIRECT.GET.*", Operation: "DIRECT.GET"},
	{Pattern: "$JS.API.DIRECT.GET.*.>", Operation: "DIRECT.GET.LAST"},
	{Pattern: "$JS.API.CONSUMER.CREATE.*", Operation: "CONSUMER.CREATE"},
	{Pattern: "$JS.API.CONSUMER.CREATE.*.>", Operation: "CONSUMER.CREATE"},
	{Pattern: "$JS.API.CONSUMER.DURABLE.CREATE.*.*", Operation: "CONSUMER.DURABLE.CREATE"},
	{Pattern: "$JS.API.CONSUMER.NAMES.*", Operation: "CONSUMER.NAMES"},
	{Pattern: "$JS.API.CONSUMER.LIST.*", Operation: "CONSUMER.LIST"},
	{Pattern: "$JS.API.CONSUMER.INFO.*.*", Operation: "CONSUMER.INFO"},
	{Pattern: "$JS.API.CONSUMER.DELETE.*.*", Operation: "CONSUMER.DELETE"},
	{Pattern: "$JS.API.CONSUMER.PAUSE.*.*", Operation: "CONSUMER.PAUSE"},
	{Pattern: "$JS.API.CONSUMER.MSG.NEXT.*.*", Operation: "CONSUMER.MSG.NEXT", ExcludedFromCount: true},
	{Pattern: "$JS.API.CONSUMER.RESET.*.*", Operation: "CONSUMER.RESET"},
	{Pattern: "$JS.API.CONSUMER.UNPIN.*.*", Operation: "CONSUMER.UNPIN"},
	{Pattern: "$JS.API.STREAM.PEER.REMOVE.*", Operation: "STREAM.PEER.REMOVE"},
	{Pattern: "$JS.API.STREAM.PEER.EVACUATE.*", Operation: "STREAM.PEER.EVACUATE"},
	{Pattern: "$JS.API.STREAM.CANCEL_MOVE.*", Operation: "STREAM.CANCEL_MOVE"},
	{Pattern: "$JS.API.STREAM.LEADER.STEPDOWN.*", Operation: "STREAM.LEADER.STEPDOWN"},
	{Pattern: "$JS.API.CONSUMER.LEADER.STEPDOWN.*.*", Operation: "CONSUMER.LEADER.STEPDOWN"},
	{Pattern: "$JS.API.CONSUMER.PEER.REMOVE.*.*", Operation: "CONSUMER.PEER.REMOVE"},
	{Pattern: "$JS.API.CONSUMER.PEER.EVACUATE.*.*", Operation: "CONSUMER.PEER.EVACUATE"},
	{Pattern: "$JS.API.META.LEADER.STEPDOWN", Operation: "META.LEADER.STEPDOWN"},
	{Pattern: "$JS.API.SERVER.REMOVE", Operation: "SERVER.REMOVE"},
	{Pattern: "$JS.API.SERVER.EVACUATE", Operation: "SERVER.EVACUATE"},
	{Pattern: "$JS.API.META.RESCUE", Operation: "META.RESCUE"},
	{Pattern: "$JS.API.ACCOUNT.PURGE.*", Operation: "ACCOUNT.PURGE"},
	{Pattern: "$JS.API.ACCOUNT.STREAM.MOVE.*.*", Operation: "ACCOUNT.STREAM.MOVE"},
	{Pattern: "$JS.API.ACCOUNT.STREAM.CANCEL_MOVE.*.*", Operation: "ACCOUNT.STREAM.CANCEL_MOVE"},
}

// committedAPIFormTokens is each committed form's pattern, split on its dots.
var committedAPIFormTokens = func() [][]string {
	out := make([][]string, len(CommittedAPISubjectForms))
	for i, form := range CommittedAPISubjectForms {
		out[i] = strings.Split(form.Pattern, ".")
	}
	return out
}()

// ClassifyAPISubject is the operation of an advisory's subject: the first committed form whose
// pattern matches it, a `*` taking one name and a `>` the rest of the subject. excluded is the
// form's ExcludedFromCount. A subject that no form matches returns an error naming it, wrapping
// ErrUnknownAPISubject: such an advisory fails the tally.
func ClassifyAPISubject(subject string) (operation string, excluded bool, err error) {
	if !strings.HasPrefix(subject, apiSubjectPrefix) {
		return "", false, fmt.Errorf("envoyload: the API subject %q is not under %s: %w", subject, apiSubjectPrefix, ErrUnknownAPISubject)
	}
	tokens := strings.Split(subject, ".")
	for i, form := range CommittedAPISubjectForms {
		if matchAPISubjectTokens(committedAPIFormTokens[i], tokens) {
			return form.Operation, form.ExcludedFromCount, nil
		}
	}
	return "", false, fmt.Errorf("envoyload: the API subject %q: %w", subject, ErrUnknownAPISubject)
}

// IsConsumerMsgNext is whether subject is a consumer's pull, $JS.API.CONSUMER.MSG.NEXT.<stream>.<consumer>.
func IsConsumerMsgNext(subject string) bool {
	return strings.HasPrefix(subject, consumerMsgNextPrefix)
}

// matchAPISubjectTokens is whether a subject's tokens match a form's: a literal token equal, a
// `*` one non-empty token, a `>` one or more non-empty tokens to the end.
func matchAPISubjectTokens(form, tokens []string) bool {
	for i, want := range form {
		if want == ">" {
			if len(tokens) <= i {
				return false
			}
			for _, token := range tokens[i:] {
				if token == "" {
					return false
				}
			}
			return true
		}
		if i >= len(tokens) || tokens[i] == "" {
			return false
		}
		if want != "*" && want != tokens[i] {
			return false
		}
	}
	return len(tokens) == len(form)
}
