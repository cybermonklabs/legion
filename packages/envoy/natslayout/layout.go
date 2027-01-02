package natslayout

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The accounts the steps declare. JETSTREAM holds the notification stream at every step, and every
// store at the first hold; the containment cut moves the other stores into the nine store accounts
// after it. CLIENTS is the callout account, where every client the step places nowhere else sits.
// Every other account holds the identities that must not share an account with CLIENTS' clients.
// StepNative has another callout account, GlobalAccount; SESSION, PROGRAMS, TOPOLOGY, STEPDOWN, DAEMON, WAKES and
// AUDIT_DRILL are its alone.
const (
	JetStreamAccount      = "JETSTREAM"
	ClientsAccount        = "CLIENTS"
	ClickHouseAccount     = "CLICKHOUSE"
	RoleAccount           = "ROLE"
	FanoutAccount         = "FANOUT"
	CatchupStoreAccount   = "CATCHUP_STORE"
	ServingAccount        = "SERVING"
	IntakeAccount         = "INTAKE"
	MoveToolAccount       = "MOVETOOL"
	BrokerWakeAccount     = "BROKER_WAKE"
	MailboxesAccount      = "MAILBOXES"
	LegacyAccount         = "LEGACY"
	RoleClaimsAccount     = "ROLECLAIMS"
	CIStateAccount        = "CISTATE"
	RoleLeasesAccount     = "ROLELEASES"
	RoleSuccessionAccount = "ROLESUCCESSION"
	PresenceAccount       = "PRESENCE"
	RedeliveryAccount     = "REDELIVERY"
	StoreAccount          = "STORE"
	SessionAccount        = "SESSION"
	ProgramsAccount       = "PROGRAMS"
	TopologyAccount       = "TOPOLOGY"
	StepDownAccount       = "STEPDOWN"
	DaemonAccount         = "DAEMON"
	WakesAccount          = "WAKES"
	AuditDrillAccount     = "AUDIT_DRILL"
)

// SystemAccount is nats-server's system account, which no step declares: the hold's census user and
// the connection-cut login sit in it at every step.
const SystemAccount = "$SYS"

// SourceGlobal is nats-server's global account, where every store and client sits with no layout.
// It is only ever a move's source: NATS's own releases refuse an accounts block that declares it, and a
// step that moves stores places no user in it, since it loses JetStream as soon as the render declares any
// account.
const SourceGlobal = "$G"

// GlobalAccount is the same account as StepNative uses it: the auth service's own user signs in there, and
// nobody else. nats-server puts a user that no account names into it, so a file need not declare it.
const GlobalAccount = SourceGlobal

const readerAccountPrefix = "READER_"

// ReaderAccount is the reader account of storeAccount, where the diagnostic readers of that store
// account's streams sit.
func ReaderAccount(storeAccount string) string { return readerAccountPrefix + storeAccount }

// CatchupSessionResponseThreshold is how long the Serving account's export of catch-up's session
// subjects keeps a request's response route (response_threshold): catch-up may answer a session's
// request that long after it.
const CatchupSessionResponseThreshold = 30 * time.Minute

// The occupant kinds a placement names beside natsgrant's: every static user of a hub's render,
// every session, every program that follows topics under its own name (natsgrant.Program), and whoever
// copies the stores of one account.
const (
	KindStatic  = "static"
	KindSession = "session"
	KindProgram = "program"
	KindBackup  = "backup"
)

// LiveSubjects are the live subjects of every session: the store of its mail repeats each message there, and
// the role service says there that a role's mail waits.
const LiveSubjects = native.SessionLivePrefix + "*.*"

// SessionServices are the subjects on which StepNative lets a session hear the programs of CLIENTS: its live
// subjects, and the addresses of its answers from the read service and the role service. The sessions'
// account offers each as a service, and its subject is a pattern. So an answer of the server that somebody
// in CLIENTS aims at a session stays in CLIENTS; a stream would carry it to a session on another server,
// since servers pass an answer on as a plain message.
func SessionServices() []string {
	return []string{
		LiveSubjects,
		ReadServiceAnswers,
		roleServiceAnswers,
	}
}

// ReadServiceAnswers are the addresses on which the read service answers sessions and programs.
const ReadServiceAnswers = native.SessionInboxPrefix + "*.*." + native.CatchupReplyToken + ".>"

const roleServiceAnswers = native.SessionInboxPrefix + "*.*." + native.RoleReplyToken + ".>"

// SessionCallSubjects are the subjects on which a session asks the read service and the role service.
func SessionCallSubjects() []string {
	return []string{bus.CatchupSessionSubjects, native.RoleServicePrefix + "*.session.>"}
}

// SessionsAnswerNothingOn are the subjects that come to the sessions and that no session answers: its mail as it
// arrives, and the answers of the services. The verifier takes every other subject that comes to them for a
// question, whose asker names where the answer goes.
func SessionsAnswerNothingOn() []string {
	return []string{LiveSubjects, ReadServiceAnswers, roleServiceAnswers}
}

// StoredSends are the subjects on which a login of account stores a message of its own in the log of StepNative,
// where its stack or its record gives it the right. Each crosses as a service, so the log's answer comes back to
// the account that sent, and each is a pattern: NATS stores an answer of a server that somebody aims at a crossing
// of one exact name, also from a login that may not publish there.
func StoredSends(account string) []string {
	switch account {
	case SessionAccount:
		return []string{natsgrant.SessionAgentSends, natsgrant.SessionTeamSends}
	case ProgramsAccount:
		return []string{native.ProgramTopicPrefix + ">"}
	}
	return nil
}

// Occupant is a placed identity, by its kind and its CONNECT user: a natsgrant kind, KindSession or
// KindStatic. User "" stands for every user of its kind.
type Occupant struct{ Kind, User string }

// Placement is the account a step places an occupant in.
type Placement struct {
	Occupant
	Account string
}

// ServiceImport is a service import of the account that lists it, of Subject from From's export
// of it, under its own name: the account's clients send its requests on Subject. With Share the
// server tells the exporting account which login asks: its report on a change of a store names nobody
// without it. On a subject that a store keeps, the same would write the login and its address into each
// stored message.
type ServiceImport struct {
	Subject, From string
	Share         bool
}

// Local is where a stream import puts the subjects it imports in the importing account: under
// their own names (SameName, the zero value), mapped onto another subject (MapTo) or under a
// prefix (WithPrefix).
type Local struct {
	mapping, prefix string
}

// SameName imports a stream's subjects under their own names.
func SameName() Local { return Local{} }

// MapTo imports a stream's subjects onto subject.
func MapTo(subject string) Local { return Local{mapping: subject} }

// WithPrefix imports a stream's subjects under prefix.
func WithPrefix(prefix string) Local { return Local{prefix: prefix} }

// Mapping is the subject MapTo maps onto, "" for any other Local.
func (l Local) Mapping() string { return l.mapping }

// Prefix is WithPrefix's prefix, "" for any other Local.
func (l Local) Prefix() string { return l.prefix }

// StreamImport is a stream import of the account that lists it, of Subject from From's export of
// it, put where Local says.
type StreamImport struct {
	Subject, From string
	Local         Local
}

// LocalSubject is the subject the import's messages arrive on in the importing account: Subject,
// its mapping, or its prefix and a dot before Subject, as nats-server joins them.
func (i StreamImport) LocalSubject() string {
	switch {
	case i.Local.mapping != "":
		return i.Local.mapping
	case i.Local.prefix != "":
		return strings.TrimSuffix(i.Local.prefix, ".") + "." + i.Subject
	}
	return i.Subject
}

// ResponseType is how many answers a request across an account takes: one (ResponseSingleton) or a
// stream of them (ResponseStream), as nats-server's response_type of a service export names them.
// Its zero value is no type, and Declared refuses a storage call that carries none rather than
// reading it as the server's default.
type ResponseType int

// The response types a storage call carries.
const (
	ResponseSingleton ResponseType = iota + 1
	ResponseStream
)

// Response is a service export's response type and threshold, the zero value for neither, which
// nats-server reads as one response kept for its default time.
type Response struct {
	Type      ResponseType
	Threshold time.Duration
}

// ServiceExport is a service export of Subject to the accounts To names.
type ServiceExport struct {
	Subject  string
	To       []string
	Response Response
}

// StreamExport is a stream export of Subject to the accounts To names.
type StreamExport struct {
	Subject string
	To      []string
}

// JetStream is a store account's JetStream: the streams it holds, a bucket by its stream KV_<bucket>.
type JetStream struct{ Streams []string }

// Account is one declared account: Why it cannot join its neighbours, its JetStream (nil for none)
// and its crossings.
type Account struct {
	Name, Why      string
	JetStream      *JetStream
	ServiceImports []ServiceImport
	StreamImports  []StreamImport
	ServiceExports []ServiceExport
	StreamExports  []StreamExport
}

func (a Account) clone() Account {
	c := a
	if a.JetStream != nil {
		c.JetStream = &JetStream{Streams: slices.Clone(a.JetStream.Streams)}
	}
	c.ServiceImports = slices.Clone(a.ServiceImports)
	c.StreamImports = slices.Clone(a.StreamImports)
	c.ServiceExports = slices.Clone(a.ServiceExports)
	for i := range c.ServiceExports {
		c.ServiceExports[i].To = slices.Clone(a.ServiceExports[i].To)
	}
	c.StreamExports = slices.Clone(a.StreamExports)
	for i := range c.StreamExports {
		c.StreamExports[i].To = slices.Clone(a.StreamExports[i].To)
	}
	return c
}

// Move is a store a step moves From one account To another.
type Move struct{ Store, From, To string }

// Reader is one of fan-out's provisioned readers: its stream and its durable.
type Reader struct{ Stream, Durable string }

// CatchupStorageCall names the store for one request or stored publish. Target is its stream name,
// including KV_<bucket> for a bucket; Response specifies how its answer crosses accounts. On the
// records of session moves (native.TransfersBucket) Call is a read, since the move tool's account
// alone writes them.
type CatchupStorageCall struct {
	Call, Target string
	Response     ResponseType
}

// Inputs supplies edge-machine inboxes, fan-out readers, and catch-up storage calls. TopologyInputs
// derives production values from topology and the storage grant. CatchupStreamSubjects supplies
// additional capture-validation facts, not stream provisioning.
type Inputs struct {
	EdgeMachines          []string
	FanoutReaders         []Reader
	CatchupStorageCalls   []CatchupStorageCall
	CatchupStreamSubjects map[string][]string
}

// Layout is one step's declaration: its accounts in render order, the account the callout places
// an occupant it has no placement for in, each occupant's placement, the stores the step moves,
// and the readers it was built from. Absent are the kinds that have no place at the step: Place would give
// them the callout account, where none of them belongs. From the containment cut on, and at StepNative, an
// account imports a stream's flow control only beside the create of each of that stream's consumers
// (verify's rule flow-control-export). A consumer that is acknowledged by its flow control counts such an
// answer as an acknowledgement, so whoever can send one can move the consumer past messages that nobody
// handled.
type Layout struct {
	Step           Step
	CalloutAccount string
	Accounts       []Account
	Placements     []Placement
	Absent         []string
	Moves          []Move
	FanoutReaders  []Reader
}

// Place is the account the layout places o in: its placement's, else CalloutAccount, which is ""
// with no layout.
func (l Layout) Place(o Occupant) string {
	if i := slices.IndexFunc(l.Placements, func(p Placement) bool { return p.Occupant == o }); i >= 0 {
		return l.Placements[i].Account
	}
	return l.CalloutAccount
}

// Account is a copy of the account the layout declares under name.
func (l Layout) Account(name string) (Account, bool) {
	if i := slices.IndexFunc(l.Accounts, func(a Account) bool { return a.Name == name }); i >= 0 {
		return l.Accounts[i].clone(), true
	}
	return Account{}, false
}

// StoreAccounts are copies of the accounts that hold JetStream, in the layout's order.
func (l Layout) StoreAccounts() []Account {
	var stores []Account
	for _, a := range l.Accounts {
		if a.JetStream != nil {
			stores = append(stores, a.clone())
		}
	}
	return stores
}

// GlobalSourceStores are the stores of the layout's moves out of the global account
// (SourceGlobal), in the moves' order: those whose source side no declared account holds, so the
// operator's user with no step, which sits in that account, holds it.
func (l Layout) GlobalSourceStores() []string {
	var stores []string
	for _, m := range l.Moves {
		if m.From == SourceGlobal {
			stores = append(stores, m.Store)
		}
	}
	return stores
}

// AccountWord is the word that names account in its operator user and its reply prefixes:
// notifications for JETSTREAM, which holds the notification stream, and the account's name in
// lower case for every other.
func AccountWord(account string) string {
	if account == JetStreamAccount {
		return "notifications"
	}
	return strings.ToLower(account)
}

// WakeAdvisoriesInbox is the inbox prefix of the wake-advisories subscriber (natsgrant.WakeAdvisories),
// _INBOX.notifications.wake-advisories: natsgrant.WakeAdvisoriesInbox with the word of JETSTREAM. It
// lies under _INBOX.<word of JETSTREAM>, which the two steps of the move carry from JETSTREAM to CLIENTS;
// StepNative carries this prefix alone, to WAKES. So the answers to the subscriber's creates and its
// consumers' deliveries reach it in the account where it signs in. The subscriber names it as its
// connection's inbox prefix and puts each deliver subject under it.
func WakeAdvisoriesInbox() string {
	return natsgrant.WakeAdvisoriesInbox(AccountWord(JetStreamAccount))
}

// OperatorUser is the CONNECT user of the held operator's user in storeAccount.
func OperatorUser(storeAccount string) string {
	return natscred.OperatorUserPrefix + AccountWord(storeAccount)
}

// StepDownCalls are the calls of natsgrant.StepDown on streams, which an account that holds streams exports.
func StepDownCalls(streams []string) []string {
	return slices.DeleteFunc(natsgrant.StepDown().Publish, func(call string) bool { return !slices.Contains(streams, calledStream(call)) })
}

func readerUser(storeAccount string) string {
	return natscred.ReaderUserPrefix + AccountWord(storeAccount)
}

// JSReadUsers are the CONNECT users of the diagnostic readers at StepNative, one for each account with
// stores. Together they see every stream of a server.
func JSReadUsers() []string {
	users := make([]string, len(nativeStoreAccounts))
	for i, account := range nativeStoreAccounts {
		users[i] = readerUser(account)
	}
	return users
}

// StoreAccountWords are the words (AccountWord) of every store account of every declared step.
func StoreAccountWords() []string {
	var words []string
	for _, step := range []Step{StepFirstHold, StepContainment} {
		for _, account := range storeAccountsOf(step) {
			if word := AccountWord(account); !slices.Contains(words, word) {
				words = append(words, word)
			}
		}
	}
	return words
}

// OperatorUsers are the operator users of every store account of every declared step.
func OperatorUsers() []string {
	users := StoreAccountWords()
	for i, word := range users {
		users[i] = natscred.OperatorUserPrefix + word
	}
	return users
}

var operatorUsers = OperatorUsers()

// IsOperatorUser reports whether user is the operator user of a store account of a declared step.
func IsOperatorUser(user string) bool { return slices.Contains(operatorUsers, user) }
