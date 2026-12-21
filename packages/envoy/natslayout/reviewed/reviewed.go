// Package reviewed is the reviewed data the account layout declaration and its verifier are
// judged by: the placements of each step, the protected family table with each family's class, the
// first hold's closed crossing list and legion lanes, the route-exclusion subjects, the residual
// exceptions, the supported operations of today's clients and the fixture grants of the writers
// and cut writer sets. Each file is written from the approved spec's text and the publisher
// census, apart from the code it judges, so a change to that code cannot move the expectation
// with it. Every family pattern the verifier and the tests name comes from here.
//
// The files are embedded and decoded strictly: a field a row lacks, or one it holds beyond those
// named here, refuses the whole file, so no row is read as a default.
package reviewed

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/natsgrant"
)

//go:embed placements.json families.json crossings.json route-exclusion.json residual-exceptions.json supported-operations.json writer-grants.json cut-writers.json
var files embed.FS

// steps are the layout steps the reviewed rows are written for, by their names.
var steps = []string{"first-hold", "containment"}

// The identities the reviewed rows name: the writers of the family table, the holders of the
// residual exceptions and of the fixture grants. The listener processes are the NATS listener, the
// webhook listener and the listener beside Dispatch, which runs under natsgrant.Dispatch.
const (
	IdentityListener            = "listener"
	IdentityWebhookListener     = "webhook-listener"
	IdentityDispatchListener    = "dispatch-listener"
	IdentityDispatchOutbox      = "dispatch-outbox"
	IdentityEdgeListener        = "edge-listener"
	IdentityIntakeReceiver      = "intake-receiver"
	IdentityDaemon              = "daemon"
	IdentityFanout              = "fanout"
	IdentityRoleStorage         = "role-storage"
	IdentityRoleNonWriter       = "role-non-writer"
	IdentityCatchupStore        = "catchup-store"
	IdentityHeldOperator        = "held-operator"
	IdentityRetirementWriter    = "retirement-writer"
	IdentityJSAPIRequester      = "jsapi-requester"
	IdentityStreamCreator       = "stream-creator"
	IdentityConsumerCreator     = "consumer-creator"
	IdentityReadinessReader     = "readiness-reader"
	IdentityReadinessProbe      = "readiness-probe"
	IdentityNonWriter           = "non-writer"
	IdentityRoleMarkerCollector = "role-marker-collector"
)

// Class is how a protected family may cross into the account whose stream captures it.
type Class string

const (
	// ClassNeverJoins: the family's forgery decides a security outcome, so it crosses only from
	// its writers' own account, where every identity is a named writer of it.
	ClassNeverJoins Class = "never-joins"
	// ClassMayJoin: the family's writers sit in CLIENTS, and it crosses from there once a reviewed
	// change names its writers and accepts the exposure until the serving-account step.
	ClassMayJoin Class = "may-join"
	// ClassNoCrossing: no crossing carries the family at all.
	ClassNoCrossing Class = "no-crossing"
)

// The routes of a residual exception: every route an identity has (its grant, its crossings and
// the answers it aims), an answer aimed at a reply subject, a stream's republish or source, and a
// push consumer's deliver subject.
const (
	RouteAny       = "any"
	RouteReply     = "reply"
	RouteRepublish = "republish"
	RouteDeliver   = "deliver"
)

// PhaseWindow is the phase of the retirement writer's exception: while its window is open.
const PhaseWindow = "window"

// StreamConfigurationCut is the cut that takes stream create and update from the listener family,
// after the first hold and before the containment cut.
const StreamConfigurationCut = "stream-configuration-cut"

// The operations a supported operation names: a publish a stream stores and acknowledges, a core
// publish to another subscriber of the same account, a key write, a JetStream API request and an
// acknowledgement.
const (
	OperationStoredPublish = "stored-publish"
	OperationCorePublish   = "core-publish"
	OperationKVPut         = "kv-put"
	OperationRequest       = "request"
	OperationAck           = "ack"
)

// Occupant is a placed identity by its kind and CONNECT user: a natsgrant kind, "session" or
// "static". User is "" where the row stands for every user of its kind: a session, which presents
// a token and no user, and every static user.
type Occupant struct{ Kind, User string }

// Placement is where a step places an occupant.
type Placement struct {
	Occupant
	Account string
}

// Family is one row of the protected family table.
type Family struct {
	Pattern string
	// Writers are the identities that may publish the family; Except are the patterns of rows
	// under Pattern whose writers this row leaves out.
	Writers, Except []string
	Class           Class
	// WriterAccounts are the accounts its writers sit in, and CaptureAccount the account whose
	// stream captures it, "" where no stream does, each keyed by step.
	WriterAccounts map[string][]string
	CaptureAccount map[string]string
}

// ResidualException is a writer of a captured subject that no covered row names, which the
// verifier allows: Identity in Phase ("" for every phase) on Route, until the cut EndsAt ("" for
// never). The cuts come in this order: the first hold, StreamConfigurationCut, the containment
// cut.
type ResidualException struct{ Identity, Phase, Route, EndsAt string }

// SupportedOperation is one operation a client of Kind uses today, on Subject, a concrete subject
// or the pattern it supports. Crosses is whether it reaches the store account from Kind's account;
// a row that does not names a lane that stays in that account or a protected family that must not
// cross from it. Steps are the steps the row holds at, nil for every step.
type SupportedOperation struct {
	Kind, Operation, Subject string
	Crosses                  bool
	Steps                    []string
}

// AppliesTo reports whether the operation is supported at step.
func (o SupportedOperation) AppliesTo(step string) bool {
	return o.Steps == nil || slices.Contains(o.Steps, step)
}

// Grant is a fixture grant, in the shape every grant of natsgrant takes.
type Grant = natsgrant.Permissions

// Placements are the placements step declares, nil for a step the rows do not name.
func Placements(step string) []Placement { return slices.Clone(loaded().placements[step]) }

// Families are the rows of the protected family table.
func Families() []Family {
	families := slices.Clone(loaded().families)
	for index, family := range families {
		families[index].Writers = slices.Clone(family.Writers)
		families[index].Except = slices.Clone(family.Except)
		families[index].WriterAccounts = make(map[string][]string, len(family.WriterAccounts))
		for step, accounts := range family.WriterAccounts {
			families[index].WriterAccounts[step] = slices.Clone(accounts)
		}
		families[index].CaptureAccount = maps.Clone(family.CaptureAccount)
	}
	return families
}

// ClosedCrossings are the protected families that CLIENTS writers publish today, which the first
// hold crosses one by one.
func ClosedCrossings() []string { return slices.Clone(loaded().closed) }

// LegionLanes are the lanes under notifications.legion. that clients publish today, which the first
// hold crosses one by one.
func LegionLanes() []string { return slices.Clone(loaded().legionLanes) }

// RouteExclusions are the subjects no reply, alias or API-body destination may write from an
// account with no named writer of them.
func RouteExclusions() []string { return slices.Clone(loaded().routeExclusions) }

// ResidualExceptions are the writers the verifier allows on a captured subject no covered row names.
func ResidualExceptions() []ResidualException { return slices.Clone(loaded().residual) }

// SupportedOperations are the operations today's clients use.
func SupportedOperations() []SupportedOperation {
	operations := slices.Clone(loaded().operations)
	for index, operation := range operations {
		operations[index].Steps = slices.Clone(operation.Steps)
	}
	return operations
}

// WriterGrants are the fixture grants of the family writers and readiness readers that no builder
// of this module holds yet, by identity.
func WriterGrants() map[string]Grant {
	grants := make(map[string]Grant, len(loaded().writerGrants))
	for identity, grant := range loaded().writerGrants {
		grants[identity] = cloneGrant(grant)
	}
	return grants
}

// CutWriters are the grants each named occupant holds as the planned cuts leave it at step, nil
// for a step the rows do not name.
func CutWriters(step string) map[Occupant]Grant {
	written, ok := loaded().cutWriters[step]
	if !ok {
		return nil
	}
	grants := make(map[Occupant]Grant, len(written))
	for occupant, grant := range written {
		grants[occupant] = cloneGrant(grant)
	}
	return grants
}

func cloneGrant(grant Grant) Grant {
	return Grant{
		Publish:       slices.Clone(grant.Publish),
		Subscribe:     slices.Clone(grant.Subscribe),
		PublishDeny:   slices.Clone(grant.PublishDeny),
		SubscribeDeny: slices.Clone(grant.SubscribeDeny),
	}
}

// reviewedData is every file, decoded.
type reviewedData struct {
	placements      map[string][]Placement
	families        []Family
	closed          []string
	legionLanes     []string
	routeExclusions []string
	residual        []ResidualException
	operations      []SupportedOperation
	writerGrants    map[string]Grant
	cutWriters      map[string]map[Occupant]Grant
}

// fileDecoders decode each embedded file into a reviewedData.
var fileDecoders = []struct {
	name   string
	decode func(raw []byte, into *reviewedData) error
}{
	{"placements.json", decodePlacements},
	{"families.json", decodeFamilies},
	{"crossings.json", decodeCrossings},
	{"route-exclusion.json", decodeRouteExclusion},
	{"residual-exceptions.json", decodeResidualExceptions},
	{"supported-operations.json", decodeSupportedOperations},
	{"writer-grants.json", decodeWriterGrants},
	{"cut-writers.json", decodeCutWriters},
}

var load = sync.OnceValues(func() (*reviewedData, error) {
	var data reviewedData
	for _, file := range fileDecoders {
		raw, err := files.ReadFile(file.name)
		if err != nil {
			return nil, err
		}
		if err := file.decode(raw, &data); err != nil {
			return nil, fmt.Errorf("reviewed: %s: %w", file.name, err)
		}
	}
	return &data, nil
})

// loaded is the decoded data. The files are compiled in and TestEachReviewedFileDecodesStrictly
// decodes each, so a file that does not decode is a defect of the build, not of its input.
func loaded() *reviewedData {
	data, err := load()
	if err != nil {
		panic(err)
	}
	return data
}

type placementRow struct {
	Step    string `json:"step"`
	Kind    string `json:"kind"`
	User    string `json:"user"`
	Account string `json:"account"`
}

func decodePlacements(raw []byte, into *reviewedData) error {
	var rows []placementRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.placements = map[string][]Placement{}
	for _, row := range rows {
		if !slices.Contains(steps, row.Step) {
			return fmt.Errorf("the step %q is no reviewed step", row.Step)
		}
		if row.Kind == "" || row.Account == "" {
			return fmt.Errorf("a placement of %s names no kind or no account", row.Step)
		}
		occupant := Occupant{Kind: row.Kind, User: row.User}
		if slices.ContainsFunc(into.placements[row.Step], func(p Placement) bool { return p.Occupant == occupant }) {
			return fmt.Errorf("%s places %s/%s twice", row.Step, row.Kind, row.User)
		}
		into.placements[row.Step] = append(into.placements[row.Step], Placement{Occupant: occupant, Account: row.Account})
	}
	return nil
}

type stepAccounts struct {
	FirstHold   []string `json:"first-hold"`
	Containment []string `json:"containment"`
}

type stepAccount struct {
	FirstHold   string `json:"first-hold"`
	Containment string `json:"containment"`
}

type familyRow struct {
	Pattern        string       `json:"pattern"`
	Writers        []string     `json:"writers"`
	Except         []string     `json:"except"`
	Class          Class        `json:"class"`
	WriterAccounts stepAccounts `json:"writer_accounts"`
	CaptureAccount stepAccount  `json:"capture_account"`
}

// identities are the names a family writer or a residual exception may give.
var identities = []string{
	IdentityListener, IdentityWebhookListener, IdentityDispatchListener, IdentityDispatchOutbox,
	IdentityEdgeListener, IdentityIntakeReceiver, IdentityDaemon, IdentityFanout, IdentityRoleStorage, IdentityRoleNonWriter,
	IdentityCatchupStore, IdentityHeldOperator, IdentityRetirementWriter, IdentityJSAPIRequester,
	IdentityStreamCreator, IdentityConsumerCreator, IdentityReadinessReader, IdentityReadinessProbe,
	IdentityNonWriter, IdentityRoleMarkerCollector,
}

func decodeFamilies(raw []byte, into *reviewedData) error {
	var rows []familyRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.families = nil
	for _, row := range rows {
		if row.Pattern == "" {
			return errors.New("a family row names no pattern")
		}
		if slices.ContainsFunc(into.families, func(f Family) bool { return f.Pattern == row.Pattern }) {
			return fmt.Errorf("the family %s has two rows", row.Pattern)
		}
		if !slices.Contains([]Class{ClassNeverJoins, ClassMayJoin, ClassNoCrossing}, row.Class) {
			return fmt.Errorf("the family %s has the class %q, which is none of the three", row.Pattern, row.Class)
		}
		if err := knownOnce(row.Writers, identities, "writer"); err != nil {
			return fmt.Errorf("the family %s: %w", row.Pattern, err)
		}
		if slices.Contains(row.Except, "") {
			return fmt.Errorf("the family %s names an empty exception", row.Pattern)
		}
		into.families = append(into.families, Family{
			Pattern: row.Pattern,
			Writers: row.Writers,
			Except:  row.Except,
			Class:   row.Class,
			WriterAccounts: map[string][]string{
				"first-hold":  row.WriterAccounts.FirstHold,
				"containment": row.WriterAccounts.Containment,
			},
			CaptureAccount: map[string]string{
				"first-hold":  row.CaptureAccount.FirstHold,
				"containment": row.CaptureAccount.Containment,
			},
		})
	}
	return nil
}

type crossingsFile struct {
	Closed      []string `json:"closed"`
	LegionLanes []string `json:"legion_lanes"`
}

func decodeCrossings(raw []byte, into *reviewedData) error {
	var file crossingsFile
	if err := decodeStrict(raw, &file); err != nil {
		return err
	}
	if err := subjectsOnce(file.Closed); err != nil {
		return fmt.Errorf("the closed list: %w", err)
	}
	if err := subjectsOnce(file.LegionLanes); err != nil {
		return fmt.Errorf("the legion lanes: %w", err)
	}
	into.closed, into.legionLanes = file.Closed, file.LegionLanes
	return nil
}

type routeExclusionFile struct {
	Subjects []string `json:"subjects"`
}

func decodeRouteExclusion(raw []byte, into *reviewedData) error {
	var file routeExclusionFile
	if err := decodeStrict(raw, &file); err != nil {
		return err
	}
	if err := subjectsOnce(file.Subjects); err != nil {
		return err
	}
	into.routeExclusions = file.Subjects
	return nil
}

type residualRow struct {
	Identity string `json:"identity"`
	Phase    string `json:"phase"`
	Route    string `json:"route"`
	EndsAt   string `json:"ends_at"`
}

func decodeResidualExceptions(raw []byte, into *reviewedData) error {
	var rows []residualRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.residual = nil
	for _, row := range rows {
		switch {
		case !slices.Contains(identities, row.Identity):
			return fmt.Errorf("the residual exception names the identity %q, which is no reviewed identity", row.Identity)
		case !slices.Contains([]string{"", string(natsgrant.OperatorPhaseHeld), PhaseWindow}, row.Phase):
			return fmt.Errorf("the residual exception of %s names the phase %q", row.Identity, row.Phase)
		case !slices.Contains([]string{RouteAny, RouteReply, RouteRepublish, RouteDeliver}, row.Route):
			return fmt.Errorf("the residual exception of %s names the route %q", row.Identity, row.Route)
		case row.EndsAt != "" && !slices.Contains([]string{"first-hold", StreamConfigurationCut, "containment"}, row.EndsAt):
			return fmt.Errorf("the residual exception of %s ends at %q, which is no cut", row.Identity, row.EndsAt)
		}
		into.residual = append(into.residual, ResidualException(row))
	}
	return nil
}

type operationRow struct {
	Kind      string   `json:"kind"`
	Operation string   `json:"operation"`
	Subject   string   `json:"subject"`
	Crosses   bool     `json:"crosses"`
	Steps     []string `json:"steps,omitempty"`
}

func decodeSupportedOperations(raw []byte, into *reviewedData) error {
	var rows []operationRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.operations = nil
	operations := []string{OperationStoredPublish, OperationCorePublish, OperationKVPut, OperationRequest, OperationAck}
	for _, row := range rows {
		operation := SupportedOperation(row)
		switch {
		case row.Kind == "" || row.Subject == "":
			return errors.New("a supported operation names no kind or no subject")
		case !slices.Contains(operations, row.Operation):
			return fmt.Errorf("the supported operation of %s on %s is %q, which is none of the operations", row.Kind, row.Subject, row.Operation)
		case slices.ContainsFunc(into.operations, func(o SupportedOperation) bool {
			return o.Kind == operation.Kind && o.Operation == operation.Operation && o.Subject == operation.Subject
		}):
			return fmt.Errorf("the %s of %s on %s is listed twice", row.Operation, row.Kind, row.Subject)
		case row.Steps != nil && len(row.Steps) == 0:
			return fmt.Errorf("the %s of %s on %s names no step", row.Operation, row.Kind, row.Subject)
		}
		for index, step := range row.Steps {
			if !slices.Contains(steps, step) || slices.Contains(row.Steps[:index], step) {
				return fmt.Errorf("the %s of %s on %s names the step %q, which is no reviewed step or is named twice", row.Operation, row.Kind, row.Subject, step)
			}
		}
		into.operations = append(into.operations, operation)
	}
	return nil
}

type grantFields struct {
	Publish       []string `json:"publish"`
	Subscribe     []string `json:"subscribe"`
	PublishDeny   []string `json:"publish_deny"`
	SubscribeDeny []string `json:"subscribe_deny"`
}

// grant is fields as a Grant, refused where a direction's allow list is empty, which nats-server
// reads as every subject in that direction.
func (fields grantFields) grant() (Grant, error) {
	grant := Grant{Publish: fields.Publish, Subscribe: fields.Subscribe, PublishDeny: fields.PublishDeny, SubscribeDeny: fields.SubscribeDeny}
	if direction, open := natsgrant.OpenDirection(grant); open {
		return Grant{}, fmt.Errorf("its %s allow list is empty", direction)
	}
	return grant, nil
}

type writerGrantRow struct {
	Identity string `json:"identity"`
	grantFields
}

func decodeWriterGrants(raw []byte, into *reviewedData) error {
	var rows []writerGrantRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.writerGrants = map[string]Grant{}
	for _, row := range rows {
		if !slices.Contains(identities, row.Identity) {
			return fmt.Errorf("the writer grant of %q names no reviewed identity", row.Identity)
		}
		if _, twice := into.writerGrants[row.Identity]; twice {
			return fmt.Errorf("%s has two writer grants", row.Identity)
		}
		grant, err := row.grant()
		if err != nil {
			return fmt.Errorf("the writer grant of %s: %w", row.Identity, err)
		}
		into.writerGrants[row.Identity] = grant
	}
	return nil
}

type cutWriterRow struct {
	Step string `json:"step"`
	Kind string `json:"kind"`
	User string `json:"user"`
	grantFields
}

func decodeCutWriters(raw []byte, into *reviewedData) error {
	var rows []cutWriterRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.cutWriters = map[string]map[Occupant]Grant{}
	for _, row := range rows {
		if !slices.Contains(steps, row.Step) {
			return fmt.Errorf("the step %q is no reviewed step", row.Step)
		}
		if row.Kind == "" || row.User == "" {
			return fmt.Errorf("a cut writer of %s names no kind or no user", row.Step)
		}
		occupant := Occupant{Kind: row.Kind, User: row.User}
		if _, twice := into.cutWriters[row.Step][occupant]; twice {
			return fmt.Errorf("%s has two cut writer grants for %s/%s", row.Step, row.Kind, row.User)
		}
		grant, err := row.grant()
		if err != nil {
			return fmt.Errorf("the cut writer %s/%s of %s: %w", row.Kind, row.User, row.Step, err)
		}
		if into.cutWriters[row.Step] == nil {
			into.cutWriters[row.Step] = map[Occupant]Grant{}
		}
		into.cutWriters[row.Step][occupant] = grant
	}
	return nil
}

// knownOnce refuses a value of values that known does not hold, or that values holds twice.
func knownOnce(values, known []string, what string) error {
	for index, value := range values {
		if !slices.Contains(known, value) {
			return fmt.Errorf("the %s %q is no reviewed identity", what, value)
		}
		if slices.Contains(values[:index], value) {
			return fmt.Errorf("the %s %s is named twice", what, value)
		}
	}
	return nil
}

// subjectsOnce refuses an empty list, an empty subject, or a subject the list holds twice.
func subjectsOnce(subjects []string) error {
	if len(subjects) == 0 {
		return errors.New("the list is empty")
	}
	for index, subject := range subjects {
		if subject == "" {
			return errors.New("the list holds an empty subject")
		}
		if slices.Contains(subjects[:index], subject) {
			return fmt.Errorf("the list holds %s twice", subject)
		}
	}
	return nil
}

// decodeStrict decodes raw, one JSON value, into v, refusing a field of an object that v's type does
// not name and an object that lacks one of the fields it names.
func decodeStrict(raw []byte, v any) error {
	if err := requireFields(raw, reflect.TypeOf(v).Elem()); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the file holds more after its JSON value")
	}
	return nil
}

// requireFields refuses an object of raw that lacks a field its type t names, at any depth, and a
// null where t is a struct or a list. A field tagged omitempty may be absent. Embedded structs'
// fields are the object's own.
func requireFields(raw json.RawMessage, t reflect.Type) error {
	switch t.Kind() {
	case reflect.Struct:
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return err
		}
		if object == nil {
			return errors.New("null in place of an object")
		}
		return requireStructFields(object, t)
	case reflect.Slice:
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		if items == nil {
			return errors.New("null in place of a list")
		}
		for index, item := range items {
			if err := requireFields(item, t.Elem()); err != nil {
				return fmt.Errorf("[%d]: %w", index, err)
			}
		}
	}
	return nil
}

func requireStructFields(object map[string]json.RawMessage, t reflect.Type) error {
	for index := range t.NumField() {
		field := t.Field(index)
		if field.Anonymous {
			if err := requireStructFields(object, field.Type); err != nil {
				return err
			}
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		value, ok := object[name]
		if !ok && options == "omitempty" {
			continue
		}
		if !ok {
			return fmt.Errorf("the field %q is missing", name)
		}
		if err := requireFields(value, field.Type); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
