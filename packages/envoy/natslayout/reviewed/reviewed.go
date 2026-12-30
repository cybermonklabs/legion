// Package reviewed is the reviewed data the account layout declaration and its verifier are
// judged by: the placements of each step, the protected family table with each family's class, the
// closed crossing list and legion lanes, the route-exclusion subjects, the residual exceptions, the
// supported operations of today's clients and the fixture grants of the writers and cut writer
// sets. Each file is written apart from the code it judges, so a change to that
// code cannot move the expectation with it. Every family pattern the verifier and the tests name
// comes from here.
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
	"sync"

	"github.com/sjawhar/envoy/natsgrant"
)

//go:embed placements.json stores.json families.json crossings.json route-exclusion.json residual-exceptions.json supported-operations.json writer-grants.json cut-writers.json
var files embed.FS

var steps = []string{"session"}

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
	IdentityBrokerWake          = "broker-wake"
	IdentityDaemon              = "daemon"
	IdentityFanout              = "fanout"
	IdentityRoleStorage         = "role-storage"
	IdentityRoleNonWriter       = "role-non-writer"
	IdentityCatchupStore        = "catchup-store"
	IdentityHeldOperator        = "held-operator"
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
	// change names its writers and accepts the exposure.
	ClassMayJoin Class = "may-join"
	// ClassNoCrossing: no crossing carries the family into an account whose stream captures it.
	ClassNoCrossing Class = "no-crossing"
)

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

// Placement is where a step places an occupant once its kind has changed over, or whatever kinds
// have with Always.
type Placement struct {
	Occupant
	Account string
	Always  bool
}

// StreamCrossing is a stream that From exports and To imports under its own name.
type StreamCrossing struct{ From, To, Subject string }

// Family is one row of the protected family table. Writers are the identities that may publish the
// family; Except are the patterns of rows under Pattern whose writers this row leaves out.
// WriterAccounts are the accounts its writers sit in, and CaptureAccount the account whose stream
// captures it, "" where no stream does, each keyed by step.
type Family struct {
	Pattern         string
	Writers, Except []string
	Class           Class
	WriterAccounts  map[string][]string
	CaptureAccount  map[string]string
}

// ResidualException is a writer of a captured subject that no covered row names, which the
// verifier allows: Identity in Phase ("" for every phase).
type ResidualException struct{ Identity, Phase string }

// SupportedOperation is one operation a client of Kind uses today, on Subject, a concrete subject
// or the pattern it supports. Crosses is whether it reaches the store account from Kind's account;
// a row that does not names a lane that stays in that account or a protected family that must not
// cross from it.
type SupportedOperation struct {
	Kind, Operation, Subject string
	Crosses                  bool
}

// Grant is a fixture grant, in the shape every grant of natsgrant takes.
type Grant = natsgrant.Permissions

// Placements are the placements step declares, nil for a step the rows do not name.
func Placements(step string) []Placement { return slices.Clone(loaded().placements[step]) }

// Stores are the stores step declares, each with the account that holds it, nil for a step the rows
// do not name.
func Stores(step string) map[string]string { return maps.Clone(loaded().stores[step]) }

// StreamCrossings are the stream crossings between accounts, each way a crossing of its own. A
// stack's edge machines and the context source's rows add theirs beside them.
func StreamCrossings() []StreamCrossing { return slices.Clone(loaded().streams) }

// SessionServices are the services that the sessions' account offers to CLIENTS.
func SessionServices() []string { return slices.Clone(loaded().sessionServices) }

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

// ClosedCrossings are the protected families that CLIENTS writers publish today, which cross one by
// one.
func ClosedCrossings() []string { return slices.Clone(loaded().closed) }

// LegionLanes are the lanes under notifications.legion. that clients publish today, which cross one
// by one.
func LegionLanes() []string { return slices.Clone(loaded().legionLanes) }

// RouteExclusions are the subjects no reply, alias or API-body destination may write from an
// account with no named writer of them.
func RouteExclusions() []string { return slices.Clone(loaded().routeExclusions) }

// ResidualExceptions are the writers the verifier allows on a captured subject no covered row names.
func ResidualExceptions() []ResidualException { return slices.Clone(loaded().residual) }

// SupportedOperations are the operations today's clients use.
func SupportedOperations() []SupportedOperation { return slices.Clone(loaded().operations) }

// WriterGrants are the fixture grants of the family writers and readiness readers that no builder
// of this module holds, by identity.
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

type reviewedData struct {
	placements      map[string][]Placement
	stores          map[string]map[string]string
	streams         []StreamCrossing
	sessionServices []string
	families        []Family
	closed          []string
	legionLanes     []string
	routeExclusions []string
	residual        []ResidualException
	operations      []SupportedOperation
	writerGrants    map[string]Grant
	cutWriters      map[string]map[Occupant]Grant
}

var fileDecoders = []struct {
	name   string
	decode func(raw []byte, into *reviewedData) error
}{
	{"placements.json", decodePlacements},
	{"stores.json", decodeStores},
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
	Always  bool   `json:"always"`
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
		into.placements[row.Step] = append(into.placements[row.Step], Placement{Occupant: occupant, Account: row.Account, Always: row.Always})
	}
	return nil
}

type storeRow struct {
	Step    string `json:"step"`
	Store   string `json:"store"`
	Account string `json:"account"`
}

func decodeStores(raw []byte, into *reviewedData) error {
	var rows []storeRow
	if err := decodeStrict(raw, &rows); err != nil {
		return err
	}
	into.stores = map[string]map[string]string{}
	for _, row := range rows {
		if !slices.Contains(steps, row.Step) {
			return fmt.Errorf("the step %q is no reviewed step", row.Step)
		}
		if row.Store == "" || row.Account == "" {
			return fmt.Errorf("a store of %s names no store or no account", row.Step)
		}
		if _, twice := into.stores[row.Step][row.Store]; twice {
			return fmt.Errorf("%s places %s twice", row.Step, row.Store)
		}
		if into.stores[row.Step] == nil {
			into.stores[row.Step] = map[string]string{}
		}
		into.stores[row.Step][row.Store] = row.Account
	}
	return nil
}

type stepAccounts struct {
	Session []string `json:"session"`
}

type stepAccount struct {
	Session string `json:"session"`
}

type familyRow struct {
	Pattern        string       `json:"pattern"`
	Writers        []string     `json:"writers"`
	Except         []string     `json:"except"`
	Class          Class        `json:"class"`
	WriterAccounts stepAccounts `json:"writer_accounts"`
	CaptureAccount stepAccount  `json:"capture_account"`
}

var identities = []string{
	IdentityListener, IdentityWebhookListener, IdentityDispatchListener, IdentityDispatchOutbox,
	IdentityEdgeListener, IdentityIntakeReceiver, IdentityDaemon, IdentityFanout, IdentityRoleStorage, IdentityRoleNonWriter,
	IdentityBrokerWake,
	IdentityCatchupStore, IdentityHeldOperator, IdentityReadinessReader, IdentityReadinessProbe,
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
		if err := knownOnce(row.Writers); err != nil {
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
				"session": row.WriterAccounts.Session,
			},
			CaptureAccount: map[string]string{
				"session": row.CaptureAccount.Session,
			},
		})
	}
	return nil
}

type crossingsFile struct {
	Closed      []string    `json:"closed"`
	LegionLanes []string    `json:"legion_lanes"`
	Streams     []streamRow `json:"streams"`
	Services    []string    `json:"session_services"`
}

type streamRow struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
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
	if err := subjectsOnce(file.Services); err != nil {
		return fmt.Errorf("the services of the sessions' account: %w", err)
	}
	into.streams = nil
	for _, row := range file.Streams {
		crossing := StreamCrossing(row)
		switch {
		case row.From == "" || row.To == "" || row.Subject == "" || row.From == row.To:
			return fmt.Errorf("a stream crossing of %q names no two accounts or no subject", row.Subject)
		case slices.Contains(into.streams, crossing):
			return fmt.Errorf("the stream %s crosses twice from %s to %s", row.Subject, row.From, row.To)
		}
		into.streams = append(into.streams, crossing)
	}
	into.closed, into.legionLanes, into.sessionServices = file.Closed, file.LegionLanes, file.Services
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
		case !slices.Contains([]string{"", string(natsgrant.OperatorPhaseHeld)}, row.Phase):
			return fmt.Errorf("the residual exception of %s names the phase %q", row.Identity, row.Phase)
		}
		into.residual = append(into.residual, ResidualException(row))
	}
	return nil
}

type operationRow struct {
	Kind      string `json:"kind"`
	Operation string `json:"operation"`
	Subject   string `json:"subject"`
	Crosses   bool   `json:"crosses"`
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

func knownOnce(writers []string) error {
	for index, writer := range writers {
		if !slices.Contains(identities, writer) {
			return fmt.Errorf("the writer %q is no reviewed identity", writer)
		}
		if slices.Contains(writers[:index], writer) {
			return fmt.Errorf("the writer %s is named twice", writer)
		}
	}
	return nil
}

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
		name := field.Tag.Get("json")
		value, ok := object[name]
		if !ok {
			return fmt.Errorf("the field %q is missing", name)
		}
		if err := requireFields(value, field.Type); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
