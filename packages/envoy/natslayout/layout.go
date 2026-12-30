package natslayout

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

// GlobalAccount is nats-server's global account. With no layout every store and client sits in it.
// The session step declares it with the stores a stack has today, and every program stays in it
// until the stack's setting names its kind (Kinds).
const GlobalAccount = "$G"

// The other accounts the session step declares. MAILBOXES, ROLELEASES, ROLESUCCESSION and STORE hold
// the stores no stack had before the step. SESSION holds every session, and CLIENTS every program
// without an account of its own. Every other account holds the identities that must not share an
// account with CLIENTS' clients.
const (
	ClientsAccount        = "CLIENTS"
	SessionAccount        = "SESSION"
	ClickHouseAccount     = "CLICKHOUSE"
	RoleAccount           = "ROLE"
	FanoutAccount         = "FANOUT"
	CatchupStoreAccount   = "CATCHUP_STORE"
	IntakeAccount         = "INTAKE"
	BrokerWakeAccount     = "BROKER_WAKE"
	TopologyAccount       = "TOPOLOGY"
	MailboxesAccount      = "MAILBOXES"
	RoleLeasesAccount     = "ROLELEASES"
	RoleSuccessionAccount = "ROLESUCCESSION"
	StoreAccount          = "STORE"
)

// SystemAccount is nats-server's system account, which no step declares: the hold's census user
// sits in it with a layout and without one.
const SystemAccount = "$SYS"

const readerAccountPrefix = "READER_"

// ReaderAccount is the reader account of storeAccount, where the diagnostic readers of that store
// account's streams sit, named by the account's word (AccountWord).
func ReaderAccount(storeAccount string) string {
	return readerAccountPrefix + strings.ToUpper(AccountWord(storeAccount))
}

// The occupant kinds a placement names beside natsgrant's: every static user of a hub's render,
// and every session.
const (
	KindStatic  = "static"
	KindSession = "session"
)

// Occupant is a placed identity, by its kind and its CONNECT user: a natsgrant kind, KindSession or
// KindStatic. User "" stands for every user of its kind.
type Occupant struct{ Kind, User string }

// Placement is the account a step places an occupant in. Always is whether it sits there whatever
// kinds have changed over: a user of the render, which stays in the global account, and the held
// operator's user of one store account and the hold's census, which the hold admits and no changeover.
type Placement struct {
	Occupant
	Account string
	Always  bool
}

// ServiceImport is a service import of the account that lists it, of Subject from From's export
// of it. Alias, "" for a same-name import, is the importing account's own subject for it: a literal
// alias under $JS.<alias>.API. for a JetStream API request a JetStream-enabled account imports from
// another account, whose own JetStream would otherwise answer the same $JS.API. request.
type ServiceImport struct {
	Subject, From, Alias string
}

// LocalSubject is the subject a client of the importing account sends the import's requests on:
// Alias, or Subject for a same-name import.
func (i ServiceImport) LocalSubject() string {
	if i.Alias != "" {
		return i.Alias
	}
	return i.Subject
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

// Response is a service export's response type and threshold, the zero value for neither, which
// nats-server reads as one response kept for its default time.
type Response struct {
	Type      topology.ResponseType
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

// DisjointPair is two service imports of Account whose subject patterns overlap, which pass only as
// this listed pair: the server writes on First only subjects of the form FirstForm and on Second
// only subjects of the form SecondForm, and ClientDeny refuses every client each subject both
// patterns match, so no message reaches both imports.
type DisjointPair struct {
	Account, First, Second, FirstForm, SecondForm string
	ClientDeny                                    []string
}

// Reader is one of fan-out's provisioned readers: its stream and its durable.
type Reader struct{ Stream, Durable string }

// ContextStream is one subject of the context source that crosses as a stream.
type ContextStream struct{ Subject string }

// ContextService is one service crossing of the context source: Subject in the account that holds
// the context records, Local in the notification stream's account, and its response.
type ContextService struct {
	Subject, Local string
	Response       Response
}

// CatchupStorageCall is one call of catch-up's storage grant: Call, the subject of a request or a
// stored publish; Target, the store it names (a bucket by its stream, KV_<bucket>) or the durable
// it names, by its name; and the Response its answer takes.
type CatchupStorageCall struct {
	Call, Target string
	Response     topology.ResponseType
}

// Inputs are what a step's declaration takes beyond itself: the edge machines whose inbox prefixes
// the delivery exports name, the context source's crossings and fan-out's readers, which the
// topology's rows give (TopologyInputs), and catch-up's storage calls with the subjects each of
// catch-up's target streams captures beyond those this module declares, by the stream's name.
type Inputs struct {
	EdgeMachines          []string
	ContextSourceServices []ContextService
	ContextSourceStreams  []ContextStream
	FanoutReaders         []Reader
	CatchupStorageCalls   []CatchupStorageCall
	CatchupStreamSubjects map[string][]string
}

// Layout is one step's declaration: its accounts in render order, the account the callout answers
// in, where every occupant sits whose kind has not changed over, each occupant's placement, the
// listed disjoint pairs, and the context source and readers it was built from.
type Layout struct {
	Step                  Step
	CalloutAccount        string
	Accounts              []Account
	Placements            []Placement
	Disjoint              []DisjointPair
	ContextSourceServices []ContextService
	ContextSourceStreams  []ContextStream
	FanoutReaders         []Reader
}

// Place is the account the layout places o in while changed are the kinds that have changed over:
// its placement's once changed names o's kind, or whatever changed names for a placement that
// always holds, and CalloutAccount for every other, which is "" with no layout.
func (l Layout) Place(o Occupant, changed Changed) string {
	i := slices.IndexFunc(l.Placements, func(p Placement) bool { return p.Occupant == o })
	if i >= 0 && (l.Placements[i].Always || changed.Has(o.Kind)) {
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

// AccountWord is the word that names account in its operator user, its reader's user and account,
// and its reply prefixes: notifications for the global account, which holds the notification
// stream, and the account's name in lower case for every other.
func AccountWord(account string) string {
	if account == GlobalAccount {
		return "notifications"
	}
	return strings.ToLower(account)
}

// OperatorUser is the CONNECT user of the held operator's user in storeAccount.
func OperatorUser(storeAccount string) string {
	return natscred.OperatorUserPrefix + AccountWord(storeAccount)
}

// StoreAccountWords are the words (AccountWord) of every store account, in the order in which the
// rights of a hub's static listener name them: another order is another text of the hub's file, for
// which a hub on a VM gets a new VM.
func StoreAccountWords() []string {
	var words []string
	for _, account := range storeAccountNames() {
		words = append(words, AccountWord(account))
	}
	return words
}

// OperatorUsers are the operator users of every store account.
func OperatorUsers() []string {
	users := StoreAccountWords()
	for i, word := range users {
		users[i] = natscred.OperatorUserPrefix + word
	}
	return users
}

var operatorUsers = OperatorUsers()

// IsOperatorUser reports whether user is the operator user of a store account.
func IsOperatorUser(user string) bool { return slices.Contains(operatorUsers, user) }

// ReaderUser is the CONNECT user of the diagnostic reader of storeAccount's streams.
func ReaderUser(storeAccount string) string {
	return natscred.ReaderUserPrefix + AccountWord(storeAccount)
}

// JSReadUsers are the diagnostic readers' users of every store account, the global one among them.
// Whoever wants every stream of a hub whose readers have changed over reads as each of them in
// turn, since each sees one account's streams and natscred.ServiceUser is refused there. Before the
// changeover it is the other way round: these users are refused, and natscred.ServiceUser reads the
// stores where they stand.
func JSReadUsers() []string {
	users := StoreAccountWords()
	for i, word := range users {
		users[i] = natscred.ReaderUserPrefix + word
	}
	return users
}

var readerUsers = JSReadUsers()

// IsReaderUser reports whether user is the diagnostic reader's user of a store account.
func IsReaderUser(user string) bool { return slices.Contains(readerUsers, user) }
