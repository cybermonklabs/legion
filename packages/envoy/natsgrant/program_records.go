package natsgrant

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"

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

	dispatchConsumerPrefix   = "dispatch-"
	consumerTopicHashBytes   = 16
	longestConsumerNameBytes = 255

	notDispatchs = "Dispatch's own grant for the machine id " + DispatchRecordMachineID + " has no such entry, and a record may not add it"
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
	spelled    []Permissions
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

// Programs are the names of the programs that have a record of their own.
func (r *ProgramRecords) Programs() []string { return slices.Sorted(maps.Keys(r.programs)) }

// Dispatch is the grant that the record gives to the Dispatch of machineID, in place of ListenerEntry's. Like
// that grant it lacks the calls to the role service where that service takes none of machineID, and the denies
// that the auth service adds as it issues the grant. It keeps every deny of ListenerEntry, whatever the record
// says. It returns ErrNoDispatchRecord where the file has no such record, and no grant for a machine id that
// DispatchMachineIDRefusal refuses.
func (r *ProgramRecords) Dispatch(machineID string) (Permissions, error) {
	if r.dispatch == nil {
		return Permissions{}, ErrNoDispatchRecord
	}
	if refusal := DispatchMachineIDRefusal(machineID); refusal != "" {
		return Permissions{}, fmt.Errorf("the machine id of a Dispatch %s", refusal)
	}
	named := r.spelled[0]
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
// publish or subscribe. Where DeniedBy is empty, the record's allow lacks Subject, which has the form of an
// allow entry. Else the record's own deny DeniedBy takes Subject away, and no further allow gives it back,
// since NATS applies a deny first.
//
// The change that gives the right is an allow of Subject, or the end of the deny DeniedBy. TakenOut are the
// denies to write with that change, which would else give back more that the record withholds. Where the file
// can hold no change that gives the new right alone, ManualReview is the reason, TakenOut is empty, and a
// person has to decide on the record.
type DispatchRight struct {
	Direction    string   `json:"direction"`
	Subject      string   `json:"subject"`
	DeniedBy     string   `json:"denied_by,omitempty"`
	TakenOut     []string `json:"taken_out,omitempty"`
	ManualReview string   `json:"manual_review,omitempty"`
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
	return r.newDispatchRights(was, r.spelled[0]), nil
}

func (r *ProgramRecords) newDispatchRights(was, is Permissions) []DispatchRight {
	publishes, subscribes := spelledAllows(r.spelled)
	publish := grantComparison{
		direction: "publish",
		newer:     grantRules{is.Publish, is.PublishDeny},
		older:     grantRules{was.Publish, was.PublishDeny},
		recorded:  grantRules{r.dispatch.Publish, r.dispatch.PublishDeny},
		spelled:   publishes,
		mayAdd:    func(entry string) bool { return dispatchAdditionRefusal(entry) == "" },
	}
	subscribe := grantComparison{
		direction: "subscribe",
		newer:     grantRules{is.Subscribe, is.SubscribeDeny},
		older:     grantRules{was.Subscribe, was.SubscribeDeny},
		recorded:  grantRules{r.dispatch.Subscribe, r.dispatch.SubscribeDeny},
		spelled:   subscribes,
		mayAdd:    func(string) bool { return false },
	}
	return slices.Concat(publish.rights(), subscribe.rights())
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

type openedSubjects struct {
	pattern string
	besides []string
}

type grantComparison struct {
	direction              string
	newer, older, recorded grantRules
	spelled                [][]string
	mayAdd                 func(entry string) bool
	opened                 []openedSubjects
}

func (c *grantComparison) rights() []DispatchRight {
	openedBy := make([][]openedSubjects, len(c.newer.allow))
	for i, entry := range c.newer.allow {
		openedBy[i] = c.openedBy(entry)
	}
	c.opened = slices.Concat(openedBy...)

	var rights []DispatchRight
	add := func(subject, deniedBy string, takenOut []string, review string) {
		if !slices.ContainsFunc(rights, func(right DispatchRight) bool { return right.Subject == subject && right.DeniedBy == deniedBy }) {
			rights = append(rights, DispatchRight{Direction: c.direction, Subject: subject, DeniedBy: deniedBy, TakenOut: takenOut, ManualReview: review})
		}
	}
	allowed := slices.Clone(c.recorded.allow)
	for i, entry := range c.newer.allow {
		for _, subject := range c.lacking(entry, openedBy[i]) {
			if slices.Contains(c.newer.allow, subject) || c.mayAdd(subject) {
				takenOut, review := c.takenOut([]string{subject}, c.recorded)
				add(subject, "", takenOut, review)
			} else {
				add(subject, "", nil, fmt.Sprintf("the record may hold the entry %q only whole, which gives more than this right", entry))
			}
			allowed = append(allowed, subject)
		}
	}
	standing := slices.DeleteFunc(slices.Clone(c.recorded.deny), c.takesNew)
	for _, deny := range outside(c.recorded.deny, standing) {
		var freed []string
		for _, entry := range allowed {
			subject := withoutQueue(entry)
			if part, meet := SubjectsMeet(subject, deny); meet {
				freed = append(freed, part+strings.TrimPrefix(entry, subject))
			}
		}
		takenOut, review := c.takenOut(freed, grantRules{deny: standing})
		for _, opened := range c.opened {
			if someSubjectOutside(opened.pattern, deny, opened.besides) {
				denied, _ := SubjectsMeet(opened.pattern, deny)
				add(denied, deny, takenOut, review)
			}
		}
	}
	return rights
}

func (c *grantComparison) openedBy(entry string) []openedSubjects {
	subject, queue, _ := strings.Cut(entry, " ")
	opened := []openedSubjects{{subject, slices.Concat(c.newer.deny, openTo(queue, c.older.allow))}}
	for _, deny := range c.older.deny {
		if part, meet := SubjectsMeet(subject, deny); meet {
			opened = append(opened, openedSubjects{part, c.newer.deny})
		}
	}
	return slices.DeleteFunc(opened, func(o openedSubjects) bool { return !someSubjectOutside(o.pattern, o.pattern, o.besides) })
}

func (c *grantComparison) lacking(entry string, opened []openedSubjects) []string {
	subject, queue, _ := strings.Cut(entry, " ")
	given := openTo(queue, c.recorded.allow)
	var lacking []string
	for _, o := range opened {
		if !someSubjectOutside(o.pattern, o.pattern, o.besides, given) {
			continue
		}
		if o.pattern == subject {
			return []string{entry}
		}
		lacking = append(lacking, o.pattern+strings.TrimPrefix(entry, subject))
	}
	return lacking
}

func (c *grantComparison) takenOut(entries []string, staying grantRules) ([]string, string) {
	var parts []string
	addPart := func(part string, given ...[]string) {
		if someSubjectOutside(part, part, slices.Concat(given...), c.newer.deny, staying.deny) && !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	everyNewer := subjectsOf(c.newer.allow)
	for _, entry := range entries {
		subject, queue, _ := strings.Cut(entry, " ")
		given := openTo(queue, staying.allow)
		addPart(subject, everyNewer, given)
		for _, old := range c.older.allow {
			oldSubject, oldQueue, _ := strings.Cut(old, " ")
			if part, meet := SubjectsMeet(subject, oldSubject); meet {
				addPart(part, c.older.deny, given, openTo(oldQueue, staying.allow))
			}
		}
	}
	for _, part := range parts {
		if refusal := c.partRefusal(part); refusal != "" {
			return nil, fmt.Sprintf("the change also gives back what the record leaves out of %q, and a deny of that %s", part, refusal)
		}
	}
	return parts, ""
}

func (c *grantComparison) partRefusal(part string) string {
	switch {
	case c.takesNew(part):
		return "takes a new right away too"
	case slices.ContainsFunc(subjectsOf(c.recorded.allow), func(subject string) bool {
		return someSubjectOutside(subject, part, c.recorded.deny, c.newer.deny)
	}):
		return "takes away a right that the record gives"
	case len(dispatchDenyRefusals(part, c.spelled)) > 0:
		return "may not stand in the record"
	}
	return ""
}

func (c *grantComparison) takesNew(pattern string) bool {
	return slices.ContainsFunc(c.opened, func(o openedSubjects) bool { return someSubjectOutside(o.pattern, pattern, o.besides) })
}

func openTo(queue string, entries []string) []string {
	var subjects []string
	for _, entry := range entries {
		if subject, only, _ := strings.Cut(entry, " "); only == "" || only == queue {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

func subjectsOf(entries []string) []string {
	subjects := make([]string, len(entries))
	for i, entry := range entries {
		subjects[i] = withoutQueue(entry)
	}
	return subjects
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

func dispatchSpellings(services []Service, storeWords []string) ([]Permissions, error) {
	machineIDs := []string{DispatchRecordMachineID}
	for _, service := range services {
		if service.Kind == KindDispatch && DispatchMachineIDRefusal(service.MachineID) == "" {
			machineIDs = append(machineIDs, service.MachineID)
		}
	}
	spelled := make([]Permissions, len(machineIDs))
	for i, machineID := range machineIDs {
		grant, err := dispatchEntry(machineID, storeWords)
		if err != nil {
			return nil, err
		}
		spelled[i] = grant
	}
	return spelled, nil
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
//   - dispatch: the content of dispatch-grant.json. It can leave entries out, and add topics under
//     native.ProgramTopicPrefix and calls on consumers of the notification stream whose names begin dispatch-.
//     A deny that it adds takes the same away from each Dispatch that the services list as from the one of
//     DispatchRecordMachineID: it meets no entry that holds the machine id, or takes the whole entry away
//     under each of these ids.
//
// It reads keys as they are written, since encoding/json alone would take Follow for follow.
func ParseProgramRecords(raw []byte, services []Service, storeWords []string, options ...RecordsOption) (*ProgramRecords, error) {
	reader := &recordReader{services: services, googleIssuers: []string{oidc.GoogleIssuer}}
	for _, option := range options {
		option(reader)
	}
	records, file, err := reader.file(raw)
	if err != nil {
		return nil, err
	}
	if recorded, named := file["dispatch"]; named {
		if records.spelled, err = dispatchSpellings(services, storeWords); err != nil {
			return nil, err
		}
		records.storeWords = slices.Clone(storeWords)
		records.dispatch = reader.dispatch(recorded, records.spelled)
	} else if slices.ContainsFunc(services, func(service Service) bool { return service.Kind == KindDispatch }) {
		reader.refuse("dispatch", "it is missing, and the services list a Dispatch, which would lose every right")
	}
	if grant := records.dispatch; grant != nil && len(grant.Publish) > 0 && len(grant.Subscribe) > 0 {
		for _, service := range services {
			if service.Kind != KindDispatch {
				continue
			}
			if _, err := records.Dispatch(service.MachineID); err != nil {
				reader.refuse("dispatch", "%w", err)
			}
		}
	}
	if len(reader.refusals) > 0 {
		return nil, errors.Join(reader.refusals...)
	}
	return records, nil
}

// RecordsOption changes how ParseProgramRecords judges a file.
type RecordsOption func(*recordReader)

// WithGoogleIssuer lets a record name issuer, the stack's BROKER_GOOGLE_OIDC_ISSUER, as the issuer of a Google
// account, beside Google's own. An empty issuer adds none.
func WithGoogleIssuer(issuer string) RecordsOption {
	return func(reader *recordReader) {
		if issuer != "" {
			reader.googleIssuers = append(reader.googleIssuers, oidc.CanonicalIssuer(issuer))
		}
	}
}

// ParseRecordsOfPrograms reads the same file for a service that gives Dispatch nothing, the read service. It
// judges the form, everyone and programs by the code of ParseProgramRecords, and not Dispatch's record: each
// release judges that one by its own grant of Dispatch, so a reader of the release before would refuse the file
// for a right that a newer Dispatch has.
//
// It needs no list of services, and so takes a record for an account of one of Envoy's own. That is safe, because
// the read service applies only the topics to follow, and the deployment's test and the auth service both refuse
// a file with such a record. It takes a Google account under any issuer as well: the stack's own is a setting of
// the auth service, and a program that signs in with another issuer has another name.
func ParseRecordsOfPrograms(raw []byte) (*ProgramRecords, error) {
	reader := &recordReader{}
	records, _, err := reader.file(raw)
	if err != nil {
		return nil, err
	}
	if len(reader.refusals) > 0 {
		return nil, errors.Join(reader.refusals...)
	}
	return records, nil
}

// GrantDocument is a grant in the form of dispatch-grant.json, and of Dispatch's record.
type GrantDocument struct {
	Publish   GrantLists `json:"publish"`
	Subscribe GrantLists `json:"subscribe"`
}

// GrantLists are what a grant allows and denies in one direction, each sorted.
type GrantLists struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// DocumentOf is p as a GrantDocument.
func DocumentOf(p Permissions) GrantDocument {
	return GrantDocument{
		Publish:   GrantLists{Allow: sorted(p.Publish), Deny: sorted(p.PublishDeny)},
		Subscribe: GrantLists{Allow: sorted(p.Subscribe), Deny: sorted(p.SubscribeDeny)},
	}
}

func sorted(list []string) []string {
	copied := append(make([]string, 0, len(list)), list...)
	slices.Sort(copied)
	return copied
}

// FirstProgramRecords is the file with which a stack starts: Dispatch has the rights that this release gives
// it, and each program may follow every topic that is open to it. storeWords are what ListenerEntry takes.
func FirstProgramRecords(storeWords []string) ([]byte, error) {
	grant, err := dispatchEntry(DispatchRecordMachineID, storeWords)
	if err != nil {
		return nil, err
	}
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(struct {
		Everyone map[string][]string `json:"everyone"`
		Dispatch GrantDocument       `json:"dispatch"`
	}{map[string][]string{recordPartFollow: {bus.NotificationTopicPrefix + ">"}}, DocumentOf(grant)})
	return written.Bytes(), err
}

type recordReader struct {
	services      []Service
	googleIssuers []string
	refusals      []error
}

func (r *recordReader) file(raw []byte) (*ProgramRecords, map[string]json.RawMessage, error) {
	if err := strictjson.Unique(raw); err != nil {
		return nil, nil, fmt.Errorf("the file: %w", err)
	}
	file, ok := r.object("the file", raw, "everyone", "programs", "dispatch")
	if !ok {
		return nil, nil, errors.Join(r.refusals...)
	}
	records := &ProgramRecords{programs: map[string]ProgramRights{}}
	records.everyone = r.everyone(file["everyone"])
	if listed, named := file["programs"]; named {
		r.programs(records, listed)
	}
	return records, file, nil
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
		name, err := r.recordedName(issuer, account)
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

func (r *recordReader) recordedName(issuer, account string) (string, error) {
	if err := oidc.IssuerRefusal("the issuer", issuer); err != nil {
		return "", err
	}
	name, err := program.Name(issuer, account)
	if err != nil {
		return "", err
	}
	canonical, ofKubernetes := oidc.CanonicalIssuer(issuer), strings.HasPrefix(account, oauthwire.AccountSubjectPrefix)
	signs := r.googleIssuers == nil || slices.Contains(r.googleIssuers, canonical)
	if ofKubernetes {
		signs = canonical != oidc.GoogleIssuer
	}
	if !signs {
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

func (r *recordReader) dispatch(raw json.RawMessage, spelled []Permissions) *Permissions {
	grant, ok := r.grant("dispatch", raw)
	if !ok {
		return nil
	}
	code := spelled[0]
	for _, entry := range outside(grant.Publish, code.Publish) {
		if refusal := dispatchAdditionRefusal(entry); refusal != "" {
			r.refuse("dispatch publish", "allow %q: %s", entry, refusal)
		}
	}
	for _, entry := range outside(grant.Subscribe, code.Subscribe) {
		r.refuse("dispatch subscribe", "allow %q: %s", entry, notDispatchs)
	}
	publishes, subscribes := spelledAllows(spelled)
	for _, denied := range []struct {
		where   string
		entries []string
		spelled [][]string
	}{
		{"dispatch publish", outside(grant.PublishDeny, code.PublishDeny), publishes},
		{"dispatch subscribe", outside(grant.SubscribeDeny, code.SubscribeDeny), subscribes},
	} {
		for _, entry := range denied.entries {
			for _, refusal := range dispatchDenyRefusals(entry, denied.spelled) {
				r.refuse(denied.where, "deny %q: %s", entry, refusal)
			}
		}
	}
	return &grant
}

func dispatchAdditionRefusal(entry string) string {
	if publishRightRefusal(entry) == "" {
		return ""
	}
	consumer, called := calledDispatchConsumer(entry)
	switch {
	case !called:
		return notDispatchs
	case slices.Contains(DispatchReservedDurables(), consumer):
		return "the consumer is one of Envoy's own, on which a record adds no call"
	case len(consumer) > longestConsumerNameBytes:
		return fmt.Sprintf("the consumer's name is %d bytes long, and NATS takes at most %d", len(consumer), longestConsumerNameBytes)
	}
	return ""
}

func dispatchDenyRefusals(deny string, spelled [][]string) []string {
	if !isSubject(deny) {
		return []string{"it is no subject"}
	}
	var refusals []string
	for i, entry := range spelled[0] {
		var spellings []string
		for _, allow := range spelled {
			if i < len(allow) {
				spellings = append(spellings, withoutQueue(allow[i]))
			}
		}
		differ := slices.ContainsFunc(spellings, func(subject string) bool { return subject != spellings[0] })
		taken := slices.ContainsFunc(spellings, func(subject string) bool { return SubjectsOverlap(deny, subject) })
		whole := !slices.ContainsFunc(spellings, func(subject string) bool { return someSubjectOutside(subject, subject, []string{deny}) })
		if differ && taken && !whole {
			refusals = append(refusals, fmt.Sprintf("it does not take all of %q away under each machine id of a Dispatch; leave that entry out of allow instead", entry))
		}
	}
	return refusals
}

func spelledAllows(spelled []Permissions) (publishes, subscribes [][]string) {
	for _, grant := range spelled {
		publishes, subscribes = append(publishes, grant.Publish), append(subscribes, grant.Subscribe)
	}
	return publishes, subscribes
}

func withoutQueue(entry string) string {
	subject, _, _ := strings.Cut(entry, " ")
	return subject
}

func isSubject(entry string) bool {
	return bus.CheckFilterSubject(entry) == nil && !strings.ContainsFunc(entry, unicode.IsControl)
}

func calledDispatchConsumer(entry string) (string, bool) {
	if !isSubject(entry) {
		return "", false
	}
	const create = jsAPI + "CONSUMER.CREATE."
	for _, call := range []string{create, jsAPI + "CONSUMER.INFO.", jsAPI + "CONSUMER.DELETE.", jsAPI + "CONSUMER.MSG.NEXT.", jsAck} {
		rest, called := strings.CutPrefix(entry, call+bus.Stream+".")
		if !called {
			continue
		}
		consumer, tail, more := strings.Cut(rest, ".")
		if !strings.HasPrefix(consumer, dispatchConsumerPrefix) || consumer == dispatchConsumerPrefix || strings.ContainsAny(consumer, `*>/\`) {
			return "", false
		}
		switch call {
		case create:
			return consumer, true
		case jsAck:
			return consumer, tail == ">"
		}
		return consumer, !more
	}
	return "", false
}
