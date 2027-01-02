package natsgrant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/strictjson"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/program"
)

// DispatchRecordMachineID is the machine id under which Dispatch's record and dispatch-grant.json name
// Dispatch's own subjects, so that one record can stand on every stack.
const DispatchRecordMachineID = "dispatch"

// ErrNoDispatchRecord says that the records name no rights for Dispatch.
var ErrNoDispatchRecord = errors.New("natsgrant: the program records hold no record for Dispatch")

const (
	recordPartFollow    = "follow"
	recordPartPublish   = "publish"
	recordPartConsumers = "consumers"

	dispatchConsumerPrefix = "dispatch-"
	consumerTopicHashBytes = 16
)

var otherTeamsKinds = []string{
	KindProofFrontier, KindOSSVFind, KindOSSVFindConsumers, KindSessionWatch, KindConsumerAge, KindConsumerDrill,
}

// Service is an entry of BROKER_NATS_SERVICES as ParseProgramRecords reads it: its kind, its machine id, and
// the address of the account that it admits.
type Service struct {
	Kind, MachineID, Account string
}

// ProgramRights are what a program may do with topics, beside the calls that Program grants to each one.
// Follow are the patterns that the read service lets it follow. Publish are the topics that it may publish.
// Consumers are the topics that it may read from the notification stream with a consumer of its own, one
// consumer for each (ProgramConsumerName).
type ProgramRights struct {
	Follow, Publish, Consumers []string
}

// PublishEntries are what these rights add to the publish allow of the program name. They are a list and no
// Permissions, because NATS takes an empty allow for every subject. The create names the topic in its
// subject, since the server then refuses a consumer on any other topic.
func (r ProgramRights) PublishEntries(name string) []string {
	entries := slices.Clone(r.Publish)
	for _, topic := range r.Consumers {
		consumer := bus.Stream + "." + ProgramConsumerName(name, topic)
		entries = append(entries,
			jsAPI+"CONSUMER.CREATE."+consumer+"."+topic,
			jsAPI+"CONSUMER.INFO."+consumer,
			jsAPI+"CONSUMER.MSG.NEXT."+consumer,
			jsAck+consumer+".>",
		)
	}
	return entries
}

// ProgramConsumerName is the name of the consumer with which the program name reads topic itself. It holds
// both, so no program can take another one's consumer, and a changed record ends the right to the old one.
func ProgramConsumerName(name, topic string) string {
	sum := sha256.Sum256([]byte(topic))
	return name + "_" + hex.EncodeToString(sum[:consumerTopicHashBytes])
}

// ProgramRecords are the rights that one stack's file gives to programs and to Dispatch.
type ProgramRecords struct {
	everyone   []string
	programs   map[string]ProgramRights
	dispatch   *Permissions
	storeWords []string
}

// Program is the rights of the program name (program.Name). Each part that its record lacks is everyone's.
func (r *ProgramRecords) Program(name string) ProgramRights {
	rights, recorded := r.programs[name]
	if !recorded {
		rights.Follow = r.everyone
	}
	return ProgramRights{Follow: slices.Clone(rights.Follow), Publish: slices.Clone(rights.Publish), Consumers: slices.Clone(rights.Consumers)}
}

// Dispatch is the grant that the record gives to the Dispatch of machineID, in place of ListenerEntry's. Like
// that grant it lacks the calls to the role service where that service takes none of machineID, and the denies
// that the auth service adds as it issues the grant. It keeps every deny of ListenerEntry, whatever the record
// says. It returns ErrNoDispatchRecord where the file has no such record.
func (r *ProgramRecords) Dispatch(machineID string) (Permissions, error) {
	if r.dispatch == nil {
		return Permissions{}, ErrNoDispatchRecord
	}
	named, err := dispatchEntry(DispatchRecordMachineID, r.storeWords)
	if err != nil {
		return Permissions{}, err
	}
	own, err := dispatchEntry(machineID, r.storeWords)
	if err != nil {
		return Permissions{}, err
	}
	grant := Permissions{
		Publish:       respelled(r.dispatch.Publish, named.Publish, own.Publish),
		Subscribe:     respelled(r.dispatch.Subscribe, named.Subscribe, own.Subscribe),
		PublishDeny:   slices.Concat(own.PublishDeny, outside(r.dispatch.PublishDeny, named.PublishDeny)),
		SubscribeDeny: slices.Concat(own.SubscribeDeny, outside(r.dispatch.SubscribeDeny, named.SubscribeDeny)),
	}
	if len(grant.Publish) == 0 || len(grant.Subscribe) == 0 {
		return Permissions{}, fmt.Errorf("it leaves the machine id %q an empty allow, which NATS takes for every subject, since the role service takes no call of that id", machineID)
	}
	return grant, nil
}

// DispatchRight is a right that a release gives Dispatch and Dispatch's record does not. Direction is
// publish or subscribe. Where DeniedBy is empty, the record's allow lacks Subject. Else the record's own deny
// DeniedBy takes Subject away, and no further allow gives it back, since NATS applies a deny first. TakenOut
// are the parts of Subject that the earlier release gave too and that somebody took out of the record: an
// allow of Subject brings them back unless the record denies them.
type DispatchRight struct {
	Direction string   `json:"direction"`
	Subject   string   `json:"subject"`
	DeniedBy  string   `json:"denied_by,omitempty"`
	TakenOut  []string `json:"taken_out,omitempty"`
}

// NewDispatchRights are the rights that this release gives Dispatch and that neither older, the content of an
// earlier release's dispatch-grant.json, nor Dispatch's record gives. A right that both releases give and the
// record lacks is none of them, because somebody took it out on purpose and a new release must not bring it back.
func (r *ProgramRecords) NewDispatchRights(older []byte) ([]DispatchRight, error) {
	if r.dispatch == nil {
		return nil, ErrNoDispatchRecord
	}
	was, err := olderGrant(older)
	if err != nil {
		return nil, err
	}
	is, err := dispatchEntry(DispatchRecordMachineID, r.storeWords)
	if err != nil {
		return nil, err
	}
	return r.newDispatchRights(was, is), nil
}

func (r *ProgramRecords) newDispatchRights(was, is Permissions) []DispatchRight {
	return slices.Concat(
		newRights("publish", grantRules{is.Publish, is.PublishDeny}, grantRules{was.Publish, was.PublishDeny}, grantRules{r.dispatch.Publish, r.dispatch.PublishDeny}),
		newRights("subscribe", grantRules{is.Subscribe, is.SubscribeDeny}, grantRules{was.Subscribe, was.SubscribeDeny}, grantRules{r.dispatch.Subscribe, r.dispatch.SubscribeDeny}),
	)
}

func olderGrant(raw []byte) (Permissions, error) {
	const record = "the older grant"
	if err := strictjson.Unique(raw); err != nil {
		return Permissions{}, fmt.Errorf("%s: %w", record, err)
	}
	reader := &recordReader{}
	grant, _ := reader.grant(record, raw)
	return grant, errors.Join(reader.refusals...)
}

type grantRules struct {
	allow, deny []string
}

func newRights(direction string, newer, older, recorded grantRules) []DispatchRight {
	var rights []DispatchRight
	add := func(subject, deniedBy string, takenOut []string) {
		if !slices.ContainsFunc(rights, func(right DispatchRight) bool { return right.Subject == subject && right.DeniedBy == deniedBy }) {
			rights = append(rights, DispatchRight{Direction: direction, Subject: subject, DeniedBy: deniedBy, TakenOut: takenOut})
		}
	}
	addMissing := func(subject string, given ...[]string) {
		if someSubjectOutside(subject, subject, append(given, recorded.allow)...) {
			var takenOut []string
			for _, entry := range older.allow {
				part, meet := SubjectsMeet(subject, entry)
				if meet && someSubjectOutside(part, part, older.deny, newer.deny, recorded.allow, recorded.deny) && !slices.Contains(takenOut, part) {
					takenOut = append(takenOut, part)
				}
			}
			add(subject, "", takenOut)
		}
		for _, deny := range recorded.deny {
			if someSubjectOutside(subject, deny, given...) {
				denied, _ := SubjectsMeet(subject, deny)
				add(denied, deny, nil)
			}
		}
	}
	for _, entry := range newer.allow {
		addMissing(entry, newer.deny, older.allow)
		for _, deny := range older.deny {
			if opened, meet := SubjectsMeet(entry, deny); meet {
				addMissing(opened, newer.deny)
			}
		}
	}
	return rights
}

func someSubjectOutside(a, b string, lists ...[]string) bool {
	var patterns []subjectPattern
	for _, pattern := range slices.Concat(lists...) {
		patterns = append(patterns, patternOf(pattern))
	}
	return admitsSubject(patternOf(a), patternOf(b), patterns)
}

func dispatchEntry(machineID string, storeWords []string) (Permissions, error) {
	return ListenerEntry(KindDispatch, machineID, storeWords, true, nil)
}

func respelled(record, named, own []string) []string {
	var entries []string
	for i, entry := range own {
		if slices.Contains(record, named[i]) {
			entries = append(entries, entry)
		}
	}
	return append(entries, outside(record, named)...)
}

func outside(entries, known []string) []string {
	return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool { return slices.Contains(known, entry) })
}

// ParseProgramRecords reads the file of one stack's rights, and refuses it with each record and entry that
// may not stand and the reason. services are the stack's BROKER_NATS_SERVICES entries, and storeWords are
// what ListenerEntry takes. The deployment's test and the auth service both judge a file by it, so that no
// file passes the one and stops the other.
//
// The file is an object with these keys:
//
//   - everyone: an object with follow, the topics that each program may follow.
//   - programs: a list of objects, each with the issuer and the account of a program's token, and any of
//     follow, publish and consumers. A part that is there replaces everyone's, also where it is empty.
//   - dispatch: the content of dispatch-grant.json. It can leave entries out, and add the allows of
//     DispatchStaged (dispatch-grant-staged.json), topics under native.ProgramTopicPrefix and calls on
//     consumers of the notification stream whose names begin dispatch-.
//     A deny that it adds takes the same away on every stack: it meets no entry that holds the machine id, or
//     takes the whole entry away under each id.
//
// It reads keys as they are written, since encoding/json alone would take Follow for follow.
func ParseProgramRecords(raw []byte, services []Service, storeWords []string) (*ProgramRecords, error) {
	if err := strictjson.Unique(raw); err != nil {
		return nil, fmt.Errorf("the file: %w", err)
	}
	reader := &recordReader{services: services}
	records := &ProgramRecords{programs: map[string]ProgramRights{}, storeWords: slices.Clone(storeWords)}
	file, ok := reader.object("the file", raw, "everyone", "programs", "dispatch")
	if !ok {
		return nil, errors.Join(reader.refusals...)
	}
	records.everyone = reader.everyone(file["everyone"])
	if listed, named := file["programs"]; named {
		reader.programs(records, listed)
	}
	if recorded, named := file["dispatch"]; named {
		grant, err := reader.dispatch(recorded, storeWords)
		if err != nil {
			return nil, err
		}
		records.dispatch = grant
	} else if slices.ContainsFunc(services, func(service Service) bool { return service.Kind == KindDispatch }) {
		reader.refuse("dispatch", "it is missing, and the services list a Dispatch, which would lose every right")
	}
	for _, service := range services {
		if records.dispatch == nil || service.Kind != KindDispatch {
			continue
		}
		if _, err := records.Dispatch(service.MachineID); err != nil {
			reader.refuse("dispatch", "%w", err)
		}
	}
	if len(reader.refusals) > 0 {
		return nil, errors.Join(reader.refusals...)
	}
	return records, nil
}

type recordReader struct {
	services []Service
	refusals []error
}

func (r *recordReader) refuse(record, format string, args ...any) {
	r.refusals = append(r.refusals, fmt.Errorf("%s: "+format, append([]any{record}, args...)...))
}

func (r *recordReader) object(record string, raw json.RawMessage, keys ...string) (map[string]json.RawMessage, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		r.refuse(record, "it is no JSON object")
		return nil, false
	}
	for _, key := range slices.Sorted(maps.Keys(members)) {
		if !slices.Contains(keys, key) {
			r.refuse(record, "%q is no part of it; its parts are %s", key, strings.Join(keys, ", "))
		}
	}
	return members, true
}

func (r *recordReader) list(record, part string, members map[string]json.RawMessage) ([]string, bool) {
	raw, named := members[part]
	if !named {
		r.refuse(record, "it has no %s", part)
		return nil, false
	}
	var entries []*string
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil || slices.Contains(entries, nil) {
		r.refuse(record, "%s is no list of texts", part)
		return nil, false
	}
	texts := make([]string, len(entries))
	for i, entry := range entries {
		texts[i] = *entry
	}
	return texts, true
}

func (r *recordReader) topics(record, part string, members map[string]json.RawMessage, refusal func(topic string) string) ([]string, bool) {
	topics, ok := r.list(record, part, members)
	for i, topic := range topics {
		reason := refusal(topic)
		if reason == "" && slices.Contains(topics[:i], topic) {
			reason = "it stands there twice"
		}
		if reason != "" {
			r.refuse(record, "%s %q: %s", part, topic, reason)
		}
	}
	return topics, ok
}

func (r *recordReader) text(record, part string, members map[string]json.RawMessage) (string, bool) {
	var text *string
	if err := json.Unmarshal(members[part], &text); err != nil || text == nil || *text == "" {
		r.refuse(record, "it has no %s, which is a text", part)
		return "", false
	}
	return *text, true
}

func (r *recordReader) everyone(raw json.RawMessage) []string {
	const record = "everyone"
	if raw == nil {
		r.refuse(record, "it is missing")
		return nil
	}
	members, ok := r.object(record, raw, recordPartFollow, recordPartPublish, recordPartConsumers)
	if !ok {
		return nil
	}
	for _, part := range []string{recordPartPublish, recordPartConsumers} {
		if _, named := members[part]; named {
			r.refuse(record, "%s: only the record of one program gives this right", part)
		}
	}
	follow, _ := r.topics(record, recordPartFollow, members, func(topic string) string { return followRightRefusal("", topic) })
	return follow
}

func (r *recordReader) programs(records *ProgramRecords, raw json.RawMessage) {
	var listed []json.RawMessage
	if err := json.Unmarshal(raw, &listed); err != nil || listed == nil {
		r.refuse("programs", "it is no list of records")
		return
	}
	for i, one := range listed {
		record := fmt.Sprintf("programs[%d]", i)
		members, ok := r.object(record, one, "issuer", "account", recordPartFollow, recordPartPublish, recordPartConsumers)
		if !ok {
			continue
		}
		issuer, hasIssuer := r.text(record, "issuer", members)
		account, hasAccount := r.text(record, "account", members)
		if !hasIssuer || !hasAccount {
			continue
		}
		record = fmt.Sprintf("programs[%d] (%s)", i, account)
		name, err := recordedName(issuer, account)
		if err != nil {
			r.refuse(record, "%w", err)
			continue
		}
		for _, service := range r.services {
			if service.Account == account && !slices.Contains(otherTeamsKinds, service.Kind) {
				r.refuse(record, "the services give this account to a %s, whose rights come from Envoy's code", service.Kind)
			}
		}
		if _, twice := records.programs[name]; twice {
			r.refuse(record, "an earlier record is for the same program")
		}
		rights := ProgramRights{Follow: records.everyone}
		for _, part := range []struct {
			name    string
			into    *[]string
			refusal func(topic string) string
		}{
			{recordPartFollow, &rights.Follow, func(topic string) string { return followRightRefusal(name, topic) }},
			{recordPartPublish, &rights.Publish, publishRightRefusal},
			{recordPartConsumers, &rights.Consumers, consumerRightRefusal},
		} {
			if _, named := members[part.name]; !named {
				continue
			}
			if topics, ok := r.topics(record, part.name, members, part.refusal); ok {
				*part.into = topics
			}
		}
		records.programs[name] = rights
	}
}

func recordedName(issuer, account string) (string, error) {
	if err := oidc.IssuerRefusal("the issuer", issuer); err != nil {
		return "", err
	}
	name, err := program.Name(issuer, account)
	if err != nil {
		return "", err
	}
	ofKubernetes := strings.HasPrefix(account, oauthwire.AccountSubjectPrefix)
	if ofKubernetes == (oidc.CanonicalIssuer(issuer) == oidc.GoogleIssuer) {
		return "", fmt.Errorf("the issuer %q signs no token of this account", issuer)
	}
	if parsed, err := url.Parse(issuer); ofKubernetes && (err != nil || parsed.Scheme == "" || parsed.Host == "") {
		return "", fmt.Errorf("the issuer %q is no URL", issuer)
	}
	return name, nil
}

func topicRefusal(topic string) string {
	switch {
	case strings.HasPrefix(topic, contracts.PrivatePrefix):
		return "it belongs to a private project, and no record opens one"
	case !native.ValidFollowedSubject(topic):
		return "it is no topic"
	}
	return ""
}

func followRightRefusal(name, topic string) string {
	if reason := topicRefusal(topic); reason != "" {
		return reason
	}
	switch refusal := native.FollowRefusal(name, topic); refusal.Kind {
	case native.Taken:
		return ""
	case native.Direct:
		return "what is sent to the program's own name reaches it without a right"
	default:
		return fmt.Sprintf("the read service lets no program follow it (%s)", refusal.Reason)
	}
}

func publishRightRefusal(topic string) string {
	if reason := topicRefusal(topic); reason != "" {
		return reason
	}
	if !strings.HasPrefix(topic, native.ProgramTopicPrefix) {
		return "a program publishes only under " + native.ProgramTopicPrefix
	}
	return ""
}

func consumerRightRefusal(topic string) string {
	if reason := topicRefusal(topic); reason != "" {
		return reason
	}
	switch {
	case strings.Contains(topic, "*"):
		return "a consumer's topic has no *, since NATS lets a right with one make a consumer on all topics below it"
	case !bus.OpenToPrograms(topic):
		return "it is not whole in a part of the notification stream that is open to a program's own consumer"
	}
	return ""
}

func (r *recordReader) grant(record string, raw json.RawMessage) (Permissions, bool) {
	members, ok := r.object(record, raw, "publish", "subscribe")
	if !ok {
		return Permissions{}, false
	}
	var grant Permissions
	for _, direction := range []struct {
		name        string
		allow, deny *[]string
	}{
		{"publish", &grant.Publish, &grant.PublishDeny},
		{"subscribe", &grant.Subscribe, &grant.SubscribeDeny},
	} {
		part, named := members[direction.name]
		if !named {
			r.refuse(record, "it has no %s", direction.name)
			continue
		}
		where := record + " " + direction.name
		lists, ok := r.object(where, part, "allow", "deny")
		if !ok {
			continue
		}
		if *direction.allow, ok = r.list(where, "allow", lists); ok && len(*direction.allow) == 0 {
			r.refuse(where, "allow is empty, which NATS takes for every subject")
		}
		*direction.deny, _ = r.list(where, "deny", lists)
	}
	return grant, true
}

func (r *recordReader) dispatch(raw json.RawMessage, storeWords []string) (*Permissions, error) {
	code, err := dispatchEntry(DispatchRecordMachineID, storeWords)
	if err != nil {
		return nil, err
	}
	elsewhere, err := dispatchEntry(DispatchRecordMachineID+"-elsewhere", storeWords)
	if err != nil {
		return nil, err
	}
	grant, ok := r.grant("dispatch", raw)
	if !ok {
		return nil, nil
	}
	const notDispatchs = "allow %q: Dispatch's own grant for the machine id " + DispatchRecordMachineID + " has no such entry, and a record may not add it"
	protected := LevelExample()
	for _, entry := range outside(grant.Publish, code.Publish) {
		switch {
		case publishRightRefusal(entry) == "":
		case !callsDispatchConsumer(entry):
			r.refuse("dispatch publish", notDispatchs, entry)
		case protected.holds(entry):
			r.refuse("dispatch publish", "allow %q: the consumer is one of Envoy's own, on which a record adds no call", entry)
		}
	}
	for _, entry := range outside(grant.Subscribe, code.Subscribe) {
		r.refuse("dispatch subscribe", notDispatchs, entry)
	}
	for _, denied := range []struct {
		where                     string
		entries, allow, elsewhere []string
	}{
		{"dispatch publish", outside(grant.PublishDeny, code.PublishDeny), code.Publish, elsewhere.Publish},
		{"dispatch subscribe", outside(grant.SubscribeDeny, code.SubscribeDeny), code.Subscribe, elsewhere.Subscribe},
	} {
		for _, entry := range denied.entries {
			if bus.CheckFilterSubject(entry) != nil {
				r.refuse(denied.where, "deny %q: it is no subject", entry)
				continue
			}
			for i, allowed := range denied.allow {
				here, there := withoutQueue(allowed), withoutQueue(denied.elsewhere[i])
				if here != there && SubjectsOverlap(entry, here) && !takesAll(entry, here, there) {
					r.refuse(denied.where, "deny %q: it does not take all of %q away on a stack whose Dispatch has another machine id; leave that entry out of allow instead", entry, allowed)
				}
			}
		}
	}
	return &grant, nil
}

func takesAll(deny string, subjects ...string) bool {
	return !slices.ContainsFunc(subjects, func(subject string) bool { return someSubjectOutside(subject, subject, []string{deny}) })
}

func withoutQueue(entry string) string {
	subject, _, _ := strings.Cut(entry, " ")
	return subject
}

func callsDispatchConsumer(entry string) bool {
	if bus.CheckFilterSubject(entry) != nil {
		return false
	}
	const create = jsAPI + "CONSUMER.CREATE."
	for _, call := range []string{create, jsAPI + "CONSUMER.INFO.", jsAPI + "CONSUMER.DELETE.", jsAPI + "CONSUMER.MSG.NEXT.", jsAck} {
		rest, called := strings.CutPrefix(entry, call+bus.Stream+".")
		if !called {
			continue
		}
		consumer, tail, more := strings.Cut(rest, ".")
		if !strings.HasPrefix(consumer, dispatchConsumerPrefix) || consumer == dispatchConsumerPrefix || strings.ContainsAny(consumer, `*>/\`) {
			return false
		}
		switch call {
		case create:
			return true
		case jsAck:
			return tail == ">"
		}
		return !more
	}
	return false
}
