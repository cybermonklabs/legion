package natsgrant

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// NotificationStreamMaxAge is how long the notification stream (bus.Stream) keeps a message: the
// window internal/bus compiles into the stream as its MaxAge, contracts.DeliveryDuplicateWindow.
// The Legion daemon gives up a failing message before the stream deletes it by this age, since
// neither daemon grant (WithinProjects, DaemonOfProject) holds a call that reads the stream's
// configuration.
const NotificationStreamMaxAge = contracts.DeliveryDuplicateWindow

// daemonConsumerPrefix begins the name of every consumer a Legion daemon opens on the notification
// stream, legion-go-<project>-<kind>, and of each of its probes.
const daemonConsumerPrefix = "legion-go-"

// projectKey matches a whole project key (contracts.ProjectKeyPattern).
var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// DaemonConsumer is one durable consumer of the notification stream that a Legion daemon opens for
// one project, a row of DaemonConsumers.
type DaemonConsumer struct {
	// Name is the consumer's durable name, one subject token.
	Name string
	// Filter is the consumer's one filter subject, which the subject of its create names after
	// Name.
	Filter string
	// Dispatch says the consumer reads Dispatch's events, so its position counts toward an
	// admission hold.
	Dispatch bool
	// Private says Filter is in the private form of the project (contracts.PrivateSubject).
	Private bool
	// Probe is the name of the consumer's probe: a short-lived consumer on the same Filter, whose
	// create alone a held grant holds, and from whose answer the daemon reads the last stored
	// message of Filter. Only a Dispatch consumer has one; it is empty for every other.
	Probe string
	// StartsAfter names the consumer whose acknowledgement floor a new consumer of this row starts
	// just after, where that consumer exists and this one does not: an earlier release delivered
	// this row's messages on it, so the messages it has not acknowledged are this row's to deliver.
	// It is empty for every other row.
	StartsAfter string
}

// Holds reports whether the consumer's Filter matches every subject subject matches
// (bus.SubjectContains): a message on subject is one this consumer is to handle.
func (c DaemonConsumer) Holds(subject string) bool {
	return bus.SubjectContains(c.Filter, subject)
}

// ProbeCreateSubject names the subject that the held grant allows and the daemon sends its probe's create on.
func (c DaemonConsumer) ProbeCreateSubject() string {
	return consumerCreate + c.Probe + "." + c.Filter
}

// DaemonConsumers is the one table of the durable consumers a Legion daemon opens on the
// notification stream for project, in the order it opens them. The daemon's grants
// (WithinProjects, DaemonOfProject) and its intake read it, so each grant holds exactly the
// consumers the daemon opens. Each has one filter, so a grant names it with its filter in the
// subject of its create:
//   - legion-go-<P>-dispatch: every issue's events (notifications.dispatch.issue.>), a Dispatch
//     consumer;
//   - legion-go-<P>-project: every project's project.updated
//     (notifications.dispatch.project.*.project.updated), a Dispatch consumer, whose updates of
//     projects that are neither P nor one its delivery rank reads the daemon drops in its own
//     process. An earlier release heard them on legion-go-<P>-dispatch, so a new one starts just
//     after that durable's acknowledgement floor (StartsAfter);
//   - legion-go-<P>-github: every repository's GitHub events (notifications.github.>), whose
//     events of repositories it does not hear the daemon drops in its own process;
//   - legion-go-<P>-wake: the listener's wakes (bus.LegionWakeTopic);
//   - legion-go-<P>-private-dispatch, legion-go-<P>-private-project and
//     legion-go-<P>-private-wake: the Dispatch issue filter, P's own project.updated and the wake
//     filter in the private form, under private.<P>. (contracts.PrivateSubject). A private project's
//     own update is stored in that form alone; another project's is never read in it.
//
// Each Dispatch consumer has a probe named for it, <name>-probe. A project that is no project key
// (contracts.ProjectKeyPattern) is refused naming it, since it would widen every name and filter
// it is part of.
func DaemonConsumers(project string) ([]DaemonConsumer, error) {
	if !projectKey.MatchString(project) {
		return nil, fmt.Errorf("natsgrant: project %q is not a project key", project)
	}
	name := func(kind string) string { return daemonConsumerPrefix + project + "-" + kind }
	issues := contracts.DispatchIssueTopicPrefix + ">"
	updated := func(of string) string { return bus.DispatchTopicPrefix + "project." + of + ".project.updated" }
	return []DaemonConsumer{
		{Name: name("dispatch"), Filter: issues, Dispatch: true, Probe: name("dispatch-probe")},
		{Name: name("project"), Filter: updated("*"), Dispatch: true, Probe: name("project-probe"), StartsAfter: name("dispatch")},
		{Name: name("github"), Filter: contracts.GithubTopicPrefix + ">"},
		{Name: name("wake"), Filter: bus.LegionWakeTopic},
		{Name: name("private-dispatch"), Filter: contracts.PrivateSubject(project, issues), Dispatch: true, Private: true, Probe: name("private-dispatch-probe")},
		{Name: name("private-project"), Filter: contracts.PrivateSubject(project, updated(project)), Dispatch: true, Private: true, Probe: name("private-project-probe")},
		{Name: name("private-wake"), Filter: contracts.PrivateSubject(project, bus.LegionWakeTopic), Private: true},
	}, nil
}

// DaemonEarlierConsumers lists the project's retired durable consumers of the notification
// stream by name. The daemon deletes each at every start (intake's deletePreviousConsumers)
// and deletes no other consumer, and the daemon's grants (DaemonOfProject, WithinProjects) grant
// each delete by name, so a daemon under either deletes its own projects' and no other's.
// legion-go-<project>-dispatch-server is the durable that earlier releases opened on Dispatch's
// server.started announcement. It is not in DaemonConsumers' table.
//
// A release that renames one of the table's consumers adds the old name here. The delete of each
// name here, $JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.<name>, must be in the grant of the
// daemon's NATS user before a release that lists the name reaches the daemon: otherwise NATS refuses
// the delete at every start, and the consumer stays on the stream. The hub's grant
// (DaemonOfProject) and the held answer (WithinProjects) both grant it, each built from this list.
// Daemon, the set an older hub renders, grants none: it names no project, and the one entry that
// would cover every project's name would delete every consumer of the stream.
func DaemonEarlierConsumers(project string) []string {
	return []string{daemonConsumerPrefix + project + "-dispatch-server"}
}

// InboxPrefix is the reply prefix of the client whose credential names account: nats.go's own
// prefix, "_INBOX.", then the account as one subject token (token). The Legion daemon sets it with
// nats.CustomInboxPrefix when it connects with its service token, and the auth service's answer
// for a daemon (WithinProjects) subscribes InboxPrefix(account)+".>" in place of _INBOX.>, so the
// daemon is delivered no other client's replies; both ends call this function with the account the
// credential names. The _INBOX.> that a hub's static user for the daemon (DaemonOfProject, Daemon)
// and an earlier auth service's answer subscribe still covers it. Distinct accounts give distinct
// prefixes. A Kubernetes service account holds ':' and a Google address '@', so the token of each
// holds '_', which no token of nats.go's own inboxes (a nuid of [0-9A-Za-z]) holds: no other
// client's _INBOX.<nuid>.… is under a daemon's prefix.
func InboxPrefix(account string) string {
	return nats.InboxPrefix + token(account)
}

// token is s with each byte outside [A-Za-z0-9-], '_' included, written '_' and its two lowercase
// hex digits: '_' always opens an escape, so distinct values give distinct tokens, and the result
// holds no '.', wildcard, whitespace or control character.
func token(s string) string {
	const digits = "0123456789abcdef"
	var out strings.Builder
	out.Grow(3 * len(s))
	for i := range len(s) {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' {
			out.WriteByte(c)
		} else {
			out.WriteByte('_')
			out.WriteByte(digits[c>>4])
			out.WriteByte(digits[c&15])
		}
	}
	return out.String()
}

// The entries of a grant WithinProjects holds, drops or refuses by their kind.
const (
	roleExceptions   = bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"
	everyTopic       = bus.NotificationTopicPrefix + ">"
	streamInfo       = jsAPI + "STREAM.INFO." + bus.Stream
	streamMsgGet     = jsAPI + "STREAM.MSG.GET." + bus.Stream
	consumerCreate   = jsAPI + "CONSUMER.CREATE." + bus.Stream + "."
	consumerInfo     = jsAPI + "CONSUMER.INFO." + bus.Stream + "."
	consumerNext     = jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + "."
	consumerDelete   = jsAPI + "CONSUMER.DELETE." + bus.Stream + "."
	consumerAck      = jsAck + bus.Stream + "."
	durableCreate    = jsAPI + "CONSUMER.DURABLE.CREATE."
	streamMsgGetCall = jsAPI + "STREAM.MSG.GET."
	directGetCall    = jsAPI + "DIRECT.GET."
)

// WithinProjects is grant, the daemon's (Daemon), held to projects for the daemon whose credential
// names account: the grant the auth service answers a daemon entry written with "-" with, for the
// projects its token exchange lists. The grant handed in is not changed, and a subscribe entry's
// queue group follows each subject that replaces it. Per entry:
//
//   - _INBOX.>, where every client's replies arrive, becomes InboxPrefix(account)+".>", under
//     which the daemon takes its JetStream replies and its probes' deliveries;
//   - a consumer call on the notification stream that reaches every consumer (its consumer token a
//     wildcard) becomes that call on each consumer of each project's table (DaemonConsumers), in
//     table order, and on no other: its info, its pull (CONSUMER.MSG.NEXT), its acknowledgements,
//     and its create, whose subject names the consumer and its one filter, which nats-server holds
//     the request's body to. After the creates comes the create of each Dispatch consumer's probe
//     on its consumer's filter, and no other call on a probe: the daemon reads the probe's answer
//     to the create. A wildcard in a consumer's place would reach every consumer of the stream,
//     other projects' among them, so the grant names each whole;
//   - the role lanes' delivery exceptions (notifications.envoy.exceptions.notifications.role.>)
//     are kept in the public form once, and added in the private form of each project
//     (contracts.PrivateSubject), and of no other project;
//   - the notification stream's info and stored-message get are dropped: the info lists every
//     stored subject with its count and the get reads any stored message, so the daemon reads its
//     consumers' infos and its probes' answers instead.
//
// The returned publish list also allows deletion of each project's obsolete durables
// (DaemonEarlierConsumers), by name. It grants no other delete. One function builds it
// (heldScope.publish), and DaemonOfProject calls it too, so the hub's grant for a project publishes
// exactly what this answer for that project publishes.
//
// So every entry that can reach a subject in the private form, and every filter a create names
// there, begins private.<P>. of one of projects. Refused, naming the entry: a KV bucket's call; a
// stored-message read of any other stream and a direct get of any stream; a consumer create whose
// subject cannot name a filter (CONSUMER.DURABLE.CREATE among them); notifications.>; an entry that
// reaches the private subjects of more than one project (private.>, private.*.…, *.>, >); a deny
// entry, since the held grant holds none and reaches only what its allow entries name, so no
// private project is reached through a wider entry a deny narrows; and every entry not named
// above, since an entry this function does not know is one it cannot vouch for. An empty account,
// which names no reply prefix, is refused before anything else, and so is a project that is no
// project key (DaemonConsumers). projects are read as a set: their order and a repeat change
// nothing.
//
// A grant that comes out with no publish or no subscribe entry is refused too, naming the
// direction (OpenDirection): nats-server holds a user to nothing in a direction whose allow list
// is empty. The daemon's grant held to no project keeps no publish entry, so it is refused rather
// than answered as a grant that may publish to every subject.
func WithinProjects(grant Permissions, projects []string, account string) (Permissions, error) {
	if account == "" {
		return Permissions{}, errors.New("natsgrant: the held grant's account is empty, and the account names its reply prefix (InboxPrefix)")
	}
	held, err := newHeldScope(projects, account)
	if err != nil {
		return Permissions{}, err
	}
	publish, err := held.publish(grant)
	if err != nil {
		return Permissions{}, err
	}
	subscribe, err := held.entries(grant.Subscribe)
	if err != nil {
		return Permissions{}, err
	}
	narrowed := Permissions{Publish: publish, Subscribe: subscribe}
	if direction, open := OpenDirection(narrowed); open {
		return Permissions{}, heldToNothing(direction)
	}
	return narrowed, nil
}

// DaemonOfProject is the grant a hub renders for the static user of project's Legion daemon, which
// connects with its seed: the publish list WithinProjects gives for project, built by the same
// function (heldScope.publish) from Daemon's, and Daemon's subscriptions. It allows the info, the
// create with the consumer's filter in its subject, the pull (CONSUMER.MSG.NEXT) and the
// acknowledgements of each consumer of project's table (DaemonConsumers), the create of each of
// that table's probes on its consumer's filter, and the delete of each of project's earlier names
// (DaemonEarlierConsumers). It holds no stream info, no stored-message get and no consumer call
// that reaches every consumer of the stream. It subscribes the role lanes' delivery exceptions in
// the public form and _INBOX.>, which a daemon that connects with its seed subscribes
// (natsauth.SubscribeRoleExceptions), since a hub of static users carries no private project;
// _INBOX.> still receives every reply any client gets. It denies nothing.
//
// nats-server refuses a create whose body names a filter other than the one in its subject
// (jsConsumerCreateRequest, server/jetstream_api.go), so the grant holds each consumer to its
// filter or to a narrower filter under it. nats-server does not compare the body's delivery mode,
// so a holder can create one of its own consumers as a push consumer while the stream does not
// hold it.
//
// It serves a daemon whose intake creates each consumer of DaemonConsumers' table on a subject that
// names its filter and reads no stream info, and no earlier one: an earlier release creates
// consumers on a subject that names no filter and reads the stream's info and stored messages, and
// this grant allows none of those. A project that is no project key is refused before any subject
// is built, as DaemonConsumers refuses it.
func DaemonOfProject(project string) (Permissions, error) {
	held, err := newHeldScope([]string{project}, "")
	if err != nil {
		return Permissions{}, err
	}
	grant := Daemon()
	publish, err := held.publish(grant)
	if err != nil {
		return Permissions{}, err
	}
	return Permissions{Publish: publish, Subscribe: grant.Subscribe}, nil
}

// heldScope is what a daemon's grant is held to (WithinProjects, DaemonOfProject): the account
// that names the reply prefix, empty for DaemonOfProject, whose grant keeps nats.go's _INBOX.>; the
// projects sorted with repeats taken out; and every consumer of their tables, project by project.
type heldScope struct {
	account   string
	projects  []string
	consumers []DaemonConsumer
}

// newHeldScope is the scope of projects for account, which may be empty: a scope with no account
// refuses an _INBOX.> entry (subjects). A project that is no project key is refused
// (DaemonConsumers).
func newHeldScope(projects []string, account string) (heldScope, error) {
	held := heldScope{account: account, projects: slices.Compact(slices.Sorted(slices.Values(projects)))}
	for _, project := range held.projects {
		consumers, err := DaemonConsumers(project)
		if err != nil {
			return heldScope{}, err
		}
		held.consumers = append(held.consumers, consumers...)
	}
	return held, nil
}

// publish is grant's publish list held to the scope: the one function that builds the publish list
// of both daemon grants (WithinProjects, DaemonOfProject), so the two cannot differ. In this order,
// it refuses a deny entry of grant, since a held grant holds none and reaches only what its allow
// entries name; holds each publish entry to the scope (entries); refuses a list that comes out
// empty (OpenDirection), since nats-server would hold its holder to nothing in that direction; and
// adds the delete of each project's earlier names (DaemonEarlierConsumers) after it.
func (h heldScope) publish(grant Permissions) ([]string, error) {
	if deny := slices.Concat(grant.PublishDeny, grant.SubscribeDeny); len(deny) > 0 {
		return nil, fmt.Errorf("natsgrant: grant deny entry %q cannot be held to projects: a held grant holds no deny entry", deny[0])
	}
	publish, err := h.entries(grant.Publish)
	if err != nil {
		return nil, err
	}
	if len(publish) == 0 {
		return nil, heldToNothing("publish")
	}
	for _, project := range h.projects {
		for _, name := range DaemonEarlierConsumers(project) {
			publish = append(publish, consumerDelete+name)
		}
	}
	return publish, nil
}

// heldToNothing is the refusal of a grant held to projects that keeps no entry in direction: a NATS
// user with no allow list in a direction may use every subject in it (OpenDirection).
func heldToNothing(direction string) error {
	return fmt.Errorf("natsgrant: grant held to projects keeps no %s entry, and a NATS user with no %s allow list may %s to every subject", direction, direction, direction)
}

// entries is each of entries held to the scope (WithinProjects, DaemonOfProject), in order, with no
// entry twice.
func (h heldScope) entries(entries []string) ([]string, error) {
	var out []string
	seen := make(map[string]struct{})
	for _, entry := range entries {
		subject, queue, _ := strings.Cut(strings.TrimSpace(entry), " ")
		subjects, err := h.subjects(entry, subject)
		if err != nil {
			return nil, err
		}
		for _, held := range subjects {
			if queue != "" {
				held += " " + queue
			}
			if _, repeat := seen[held]; !repeat {
				seen[held] = struct{}{}
				out = append(out, held)
			}
		}
	}
	return out, nil
}

// subjects is subject, the subject of entry, held to the scope: the subjects that replace it,
// none when it is dropped, or the refusal naming entry.
func (h heldScope) subjects(entry, subject string) ([]string, error) {
	refuse := func(why string) ([]string, error) {
		return nil, fmt.Errorf("natsgrant: grant entry %q %s", entry, why)
	}
	switch {
	case isKVCall(subject):
		return refuse("is a KV bucket's call, which no held grant holds")
	case subject == inboxes:
		if h.account == "" {
			return refuse("takes its account's reply prefix (InboxPrefix), and a grant held with no account has none")
		}
		return []string{InboxPrefix(h.account) + ".>"}, nil
	case subject == streamInfo, subject == streamMsgGet:
		return nil, nil
	case strings.HasPrefix(subject, streamMsgGetCall), strings.HasPrefix(subject, directGetCall):
		return refuse("reads any stored message of a stream")
	case strings.HasPrefix(subject, durableCreate):
		return refuse("creates a consumer whose subject names no filter")
	case strings.HasPrefix(subject, consumerCreate):
		switch rest := strings.TrimPrefix(subject, consumerCreate); {
		case rest == ">" || rest == "*.>":
			return h.creates(), nil
		case !strings.Contains(rest, "."):
			return refuse("creates a consumer whose subject names no filter")
		}
	case strings.HasPrefix(subject, consumerInfo), strings.HasPrefix(subject, consumerNext):
		call := consumerInfo
		if strings.HasPrefix(subject, consumerNext) {
			call = consumerNext
		}
		if rest := strings.TrimPrefix(subject, call); rest == ">" || rest == "*" {
			return h.consumerCalls(func(c DaemonConsumer) string { return call + c.Name }), nil
		}
	case strings.HasPrefix(subject, consumerAck):
		if rest := strings.TrimPrefix(subject, consumerAck); rest == ">" || rest == "*.>" {
			return h.consumerCalls(func(c DaemonConsumer) string { return consumerAck + c.Name + ".>" }), nil
		}
	case subject == roleExceptions:
		lanes := []string{roleExceptions}
		for _, project := range h.projects {
			lanes = append(lanes, contracts.PrivateSubject(project, roleExceptions))
		}
		return lanes, nil
	case subject == everyTopic:
		return refuse("reaches every project's notifications")
	case reachesManyPrivateProjects(subject):
		return refuse("reaches the private subjects of more than one project")
	}
	return refuse("cannot be held to projects")
}

// creates is the create of each consumer of the scope, its subject naming the consumer and its one
// filter, then the create of each probe on its consumer's filter.
func (h heldScope) creates() []string {
	creates := h.consumerCalls(func(c DaemonConsumer) string { return consumerCreate + c.Name + "." + c.Filter })
	for _, consumer := range h.consumers {
		if consumer.Probe != "" {
			creates = append(creates, consumer.ProbeCreateSubject())
		}
	}
	return creates
}

// consumerCalls is call(consumer) for each consumer of the scope.
func (h heldScope) consumerCalls(call func(DaemonConsumer) string) []string {
	out := make([]string, len(h.consumers))
	for i, consumer := range h.consumers {
		out[i] = call(consumer)
	}
	return out
}

// privateRoot is the first token of every subject in the private form (contracts.PrivateSubject).
var privateRoot, _, _ = strings.Cut(contracts.PrivateSubject("P", everyTopic), ".")

// reachesManyPrivateProjects reports whether subject, a grant entry's subject, can match subjects
// in the private form of more than one project: its first token is >, or it admits privateRoot
// and has a wildcard in the project's place.
func reachesManyPrivateProjects(subject string) bool {
	first, rest, _ := strings.Cut(subject, ".")
	project, _, _ := strings.Cut(rest, ".")
	return first == ">" || (first == privateRoot || first == "*") && (project == "*" || project == ">")
}

// isKVCall reports whether subject is a call on a KV bucket: a write or read of its keys, a
// JetStream API call on its stream (KV_<bucket>), or its watchers' flow control or
// acknowledgements.
func isKVCall(subject string) bool {
	if strings.HasPrefix(subject, kvSubjects) ||
		strings.HasPrefix(subject, jsFlow+kvStream) || strings.HasPrefix(subject, jsAck+kvStream) {
		return true
	}
	api, found := strings.CutPrefix(subject, jsAPI)
	if !found {
		return false
	}
	// The API names a call's stream as its third token (STREAM.INFO.<stream>) or, when its verb is
	// three tokens, its fourth (STREAM.MSG.GET.<stream>, CONSUMER.DURABLE.CREATE.<stream>.<consumer>),
	// so a call with any token naming a KV stream is a call on a bucket. No entry WithinProjects
	// holds has one.
	return slices.ContainsFunc(strings.Split(api, "."), func(token string) bool { return strings.HasPrefix(token, kvStream) })
}
