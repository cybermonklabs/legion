package envoyload

// auth.go is the harness's NATS authorization: the static users of each account of the
// harness's cluster, each holding a grant natsgrant builds, written as one file of users for each
// account, which RenderServerConfig's AuthIncludePath includes inside that account's block of
// nats.conf. A reload rewrites the files alone and sends the servers SIGHUP (NodeSupervisor.Reload),
// so the accounts, their JetStream limits, exports and imports, which nats.conf holds, are the
// same before and after every reload: a reload only revokes a user or narrows a grant.
//
// Users by account:
//   - ENVOY: one user for each generation of each measured program, holding the grant that
//     program's kind holds in a deployment (natsgrant.Listener, Edge or Dispatch), one user for
//     each simulated session (natsgrant.Session), and the harness's own users: harness, which
//     reads the census bucket (bus.CensusBucket) for the settle's read of census/frontier,
//     harness-admin, which sets up and drives a run, and, in a run that selects an observer other
//     than core, harness-observer, which observes the run for those observers and changes nothing
//     (NewObserverUser). In such a run whose checks hold h-v-traffic and whose listener build is
//     the observation build, each listener generation also has an operation user, its own grant
//     under an inbox prefix of its own (operationUser).
//   - AUDIT: harness-audit, which subscribes every subject of the account and publishes only its
//     marker, on the advisory subject.
//   - SYS: harness-sys, which asks each server's VARZ and reads the answers on its inbox.
//   - NOJS: harness-nojs, where a run file names that account (AuthClusterSpec.IncludeNOJS).

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// The accounts of the harness's cluster (H3a): nats/nats.conf.tmpl holds ENVOY, AUDIT and SYS,
// and RenderServerConfig adds NOJS on IncludeNOJS.
const (
	AccountENVOY = "ENVOY"
	AccountAUDIT = auditAccount
	AccountSYS   = "SYS"
	AccountNOJS  = noJetStreamAccount
)

// The programs a user of the authorization is for (AuthUserSpec.Program).
const (
	ProgramListener = "envoy-listener"
	// ProgramEdge is envoy-listener in edge mode (ENVOY_EDGE_PROJECTS), which takes natsgrant.Edge.
	ProgramEdge     = "envoy-listener-edge"
	ProgramDispatch = "envoy-dispatch"
	// ProgramSession is a simulated session, which the harness runs and does not measure.
	ProgramSession = "session"
	// ProgramHarness is the harness itself.
	ProgramHarness = "harness"
	// ProgramObserver is the connection the harness opens for the run's registered observers
	// (NewObserverUser), which no measured program makes.
	ProgramObserver = "observer"
)

// The harness's own users.
const (
	// HarnessUser is the harness's user in ENVOY that reads: JetStream's account info and the
	// census bucket (harnessKVReads of bus.CensusBucket).
	HarnessUser = "harness"
	// HarnessAdminUser is the harness's user in ENVOY that sets up and drives a run: every
	// subject of the account.
	HarnessAdminUser = "harness-admin"
	HarnessAuditUser = "harness-audit"
	HarnessSysUser   = "harness-sys"
	HarnessNOJSUser  = "harness-nojs"
	// HarnessObserverUser is the user of the run's observer connection (NewObserverUser) and the
	// name that connection carries.
	HarnessObserverUser = "harness-observer"
)

const (
	// defaultInboxPrefix is nats.go's inbox prefix before a caller selects its own.
	defaultInboxPrefix = "_INBOX"
	// authInboxes is every inbox under defaultInboxPrefix.
	authInboxes = defaultInboxPrefix + ".>"
	// harnessAdminInboxPrefix and harnessCensusInboxPrefix lie inside the existing _INBOX grants
	// so request taps can attribute even closed harness connections (runCheck.programs reserves them).
	harnessAdminInboxPrefix  = defaultInboxPrefix + "." + HarnessAdminUser
	harnessCensusInboxPrefix = defaultInboxPrefix + "." + HarnessUser
	// The subject spaces of NATS itself that a refusal's deny names: the JetStream API, a KV
	// bucket's keys and the stream behind a bucket.
	authJSAPI    = "$JS.API."
	authKVKeys   = "$KV."
	authKVStream = "KV_"
	// sysVarzRequest is the system account's VARZ request of any server.
	sysVarzRequest = "$SYS.REQ.SERVER.*.VARZ"
	// observerInboxPrefix is the inbox prefix of the run's observer connection: its own, apart
	// from every generation's (runCheck.programs refuses a generation's prefix inside it).
	observerInboxPrefix = "_OBSERVER"
	// operationInboxPrefix holds each listener generation's operation user's inbox prefix
	// (operationUser), apart from every generation's own (runCheck.programs refuses a generation's
	// prefix inside it) and from the observer's.
	operationInboxPrefix = "_OPERATION"
)

// harnessKVReads are the calls a reader of one bucket makes and nothing that writes it: the
// bucket's stream info, direct and stream message gets, its watchers' consumer create and delete,
// and their flow-control replies. It holds no write to a key and no create or update of the
// bucket's stream, so the harness's reading user can neither change an entry nor make the bucket.
func harnessKVReads(bucket string) []string {
	stream := authKVStream + bucket
	return []string{
		authJSAPI + "STREAM.INFO." + stream,
		authJSAPI + "DIRECT.GET." + stream + ".>",
		authJSAPI + "STREAM.MSG.GET." + stream,
		authJSAPI + "CONSUMER.CREATE." + stream + ".>",
		authJSAPI + "CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// authInstanceID is the form of an instance id: one word a user name and a connection name can
// carry, as l0.g1 for the second generation of the first listener.
var authInstanceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

// AuthUserSpec is one user of the authorization: its name and password, its account, the grant
// it holds, and what it is for.
type AuthUserSpec struct {
	// Name is the user's name, unique in the authorization.
	Name string
	// Password is the user's password.
	Password string
	// Account is the account the user is in.
	Account string
	// Permissions is the user's grant, as nats-server applies it: each direction's allow list,
	// then its deny list.
	Permissions natsgrant.Permissions
	// Program is the program the user is for (ProgramListener, ...).
	Program string
	// InstanceID names the program's process generation, or the session's id. Each generation
	// has a user of its own, so a denial or a connection names the generation it is of.
	InstanceID string
	// MachineID is the machine id the program runs as, which its grant is built for; empty for a
	// session and the harness.
	MachineID string
	// InboxPrefix is the request inbox prefix each connection for this user sets
	// (nats.CustomInboxPrefix), inside its existing subscribe grant. prepareCluster replaces a
	// measured generation's default with its run-file prefix. Sessions make no requests and
	// leave it empty; the admin and census reader use reserved prefixes under _INBOX.
	InboxPrefix string
	// Measured is whether the user is a measured program's.
	Measured bool
}

// AuthClusterSpec is the whole authorization of the cluster: every user, whether the cluster has
// the account NOJS, and the consumer limit of each account with JetStream limits.
type AuthClusterSpec struct {
	Users []AuthUserSpec
	// IncludeNOJS is whether the cluster has the account NOJS (ServerConfigOptions.IncludeNOJS).
	IncludeNOJS bool
	// MaxConsumers, above 0, is the consumer limit of each account with JetStream limits
	// (ServerConfigOptions.MaxConsumers); 0 keeps the chart's.
	MaxConsumers int
}

// NewListenerGenerationUser is the user of one generation, instanceID, of envoy-listener as
// machine machineID: natsgrant.Listener of the machine, in ENVOY. Two generations of one listener
// hold the same grant under two users.
func NewListenerGenerationUser(instanceID, machineID, password string) (AuthUserSpec, error) {
	if err := checkGeneration(ProgramListener, instanceID, machineID); err != nil {
		return AuthUserSpec{}, err
	}
	return generationUser(ProgramListener, instanceID, machineID, password, defaultInboxPrefix, natsgrant.Listener(machineID)), nil
}

// NewWebhookListenerGenerationUser is the user of one generation, instanceID, of an
// envoy-listener that receives GitHub webhooks (ENVOY_WEBHOOKS includes github):
// natsgrant.WebhookListener of machineID, in ENVOY.
func NewWebhookListenerGenerationUser(instanceID, machineID, password string) (AuthUserSpec, error) {
	if err := checkGeneration(ProgramListener, instanceID, machineID); err != nil {
		return AuthUserSpec{}, err
	}
	return generationUser(ProgramListener, instanceID, machineID, password, defaultInboxPrefix, natsgrant.WebhookListener(machineID)), nil
}

// NewEdgeGenerationUser is the user of one generation, instanceID, of the edge listener as machine
// machineID serving projects: natsgrant.Edge, in ENVOY, whose connections take the machine's own
// inbox prefix (natsgrant.EdgeInboxPrefix), the one the grant subscribes. Each edge generation
// takes a fresh machine id, which AuthClusterSpec holds two edge users to.
func NewEdgeGenerationUser(instanceID, machineID string, projects []string, password string) (AuthUserSpec, error) {
	if err := checkGeneration(ProgramEdge, instanceID, machineID); err != nil {
		return AuthUserSpec{}, err
	}
	grant, err := natsgrant.Edge(machineID, projects)
	if err != nil {
		return AuthUserSpec{}, fmt.Errorf("envoyload: edge generation %s: %w", instanceID, err)
	}
	return generationUser(ProgramEdge, instanceID, machineID, password, natsgrant.EdgeInboxPrefix(machineID), grant), nil
}

// NewDispatchGenerationUser is the user of one generation, instanceID, of envoy-dispatch and the
// envoy-listener beside it, as machine machineID: natsgrant.Dispatch, in ENVOY.
func NewDispatchGenerationUser(instanceID, machineID, password string) (AuthUserSpec, error) {
	if err := checkGeneration(ProgramDispatch, instanceID, machineID); err != nil {
		return AuthUserSpec{}, err
	}
	return generationUser(ProgramDispatch, instanceID, machineID, password, defaultInboxPrefix, natsgrant.Dispatch(machineID)), nil
}

// generationUser is the measured user of one generation, instanceID, of program as machine
// machineID, in ENVOY: it holds grant, and its connections take inboxPrefix. The caller has checked
// the generation (checkGeneration).
func generationUser(program, instanceID, machineID, password, inboxPrefix string, grant natsgrant.Permissions) AuthUserSpec {
	return AuthUserSpec{
		Name:        program + "-" + instanceID,
		Password:    password,
		Account:     AccountENVOY,
		Permissions: grant,
		Program:     program,
		InstanceID:  instanceID,
		MachineID:   machineID,
		InboxPrefix: inboxPrefix,
		Measured:    true,
	}
}

// NewSessionUser is the user of the simulated session sessionID: natsgrant.Session, in ENVOY, as
// the auth service answers a session it admits.
func NewSessionUser(sessionID, password string) (AuthUserSpec, error) {
	grant, err := natsgrant.Session(sessionID)
	if err != nil {
		return AuthUserSpec{}, fmt.Errorf("envoyload: session user: %w", err)
	}
	return AuthUserSpec{
		Name:        ProgramSession + "-" + sessionID,
		Password:    password,
		Account:     AccountENVOY,
		Permissions: grant,
		Program:     ProgramSession,
		InstanceID:  sessionID,
	}, nil
}

// SessionIdentitySource declares the session counts a load run needs beyond its schedule and
// register events, by ID prefix. prepareCluster calls each source before starting any server,
// so the sessions hold their own grants without an authorization reload during measured load.
type SessionIdentitySource func(*EffectiveRun) (map[string]int, error)

var sessionIdentitySources = struct {
	sync.RWMutex
	sources map[string]SessionIdentitySource
}{sources: map[string]SessionIdentitySource{}}

func RegisterSessionIdentitySource(name string, source SessionIdentitySource) {
	sessionIdentitySources.Lock()
	defer sessionIdentitySources.Unlock()
	if name == "" || source == nil || sessionIdentitySources.sources[name] != nil {
		panic("session identity source: empty or duplicate registration: " + name)
	}
	sessionIdentitySources.sources[name] = source
}

type sessionIdentityReservation struct {
	count int
	taken int
}

type sessionIdentityPool struct {
	mu       sync.Mutex
	prefixes map[string]sessionIdentityReservation
}

func sessionIdentitiesOf(run *EffectiveRun) (*sessionIdentityPool, error) {
	sessionIdentitySources.RLock()
	sources := maps.Clone(sessionIdentitySources.sources)
	sessionIdentitySources.RUnlock()
	pool := &sessionIdentityPool{prefixes: map[string]sessionIdentityReservation{}}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		counts, err := sources[name](run)
		if err != nil {
			return nil, fmt.Errorf("session identity source %s: %w", name, err)
		}
		for prefix, count := range counts {
			if !natsgrant.SessionToken(prefix) || count < 0 {
				return nil, fmt.Errorf("session identity source %s: invalid prefix %q or count %d", name, prefix, count)
			}
			if _, exists := pool.prefixes[prefix]; exists {
				return nil, fmt.Errorf("session identity source %s: prefix %q is already reserved by another source", name, prefix)
			}
			pool.prefixes[prefix] = sessionIdentityReservation{count: count}
		}
	}
	return pool, nil
}

func sessionIdentityID(prefix string, number int) string {
	return fmt.Sprintf("%s-%08d", prefix, number)
}

func (p *sessionIdentityPool) next(prefix string) (string, error) {
	if p == nil {
		return "", errors.New("session identities were not prepared before the run started")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	reservation, ok := p.prefixes[prefix]
	if !ok || reservation.taken == reservation.count {
		return "", fmt.Errorf("session identity prefix %q has no unused predeclared session (%d reserved)", prefix, reservation.count)
	}
	reservation.taken++
	p.prefixes[prefix] = reservation
	return sessionIdentityID(prefix, reservation.taken), nil
}

// NewHarnessUsers are the harness's own users, each with password: HarnessUser and
// HarnessAdminUser in ENVOY, HarnessAuditUser in AUDIT, HarnessSysUser in SYS, and, with
// includeNOJS, HarnessNOJSUser in NOJS, whose control runs send JetStream requests from an account
// without JetStream.
func NewHarnessUsers(password string, includeNOJS bool) []AuthUserSpec {
	harness := func(name, account string, grant natsgrant.Permissions) AuthUserSpec {
		prefix := defaultInboxPrefix
		switch name {
		case HarnessAdminUser:
			prefix = harnessAdminInboxPrefix
		case HarnessUser:
			prefix = harnessCensusInboxPrefix
		}
		return AuthUserSpec{Name: name, Password: password, Account: account, Permissions: grant, Program: ProgramHarness, InboxPrefix: prefix}
	}
	users := []AuthUserSpec{
		harness(HarnessUser, AccountENVOY, natsgrant.Permissions{
			Publish:   append([]string{authJSAPI + "INFO"}, harnessKVReads(bus.CensusBucket)...),
			Subscribe: []string{authInboxes},
		}),
		harness(HarnessAdminUser, AccountENVOY, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}),
		harness(HarnessAuditUser, AccountAUDIT, natsgrant.Permissions{Publish: []string{advisorySubject}, Subscribe: []string{">"}}),
		harness(HarnessSysUser, AccountSYS, natsgrant.Permissions{Publish: []string{sysVarzRequest}, Subscribe: []string{authInboxes}}),
	}
	if includeNOJS {
		users = append(users, harness(HarnessNOJSUser, AccountNOJS, natsgrant.Permissions{Publish: []string{authJSAPI + ">"}, Subscribe: []string{authInboxes}}))
	}
	return users
}

// NewObserverUser is the user of the run's observer connection, HarnessObserverUser in ENVOY with
// password, made only in a run that selects an observer other than core (LoadDriver). It subscribes
// what an observer taps: every JetStream API request ($JS.API.>), every acknowledgement
// ($JS.ACK.>), the consumer advisories ($JS.EVENT.ADVISORY.CONSUMER.>), the inbox of each of
// generationPrefixes, the inbox prefixes of the run's generations, which carries each answer to a
// generation's request, and its own inbox (observerInboxPrefix). It publishes nothing but its own
// reads of the JetStream API: the account's info, a stream's info, names, list and stored messages,
// and a consumer's info, names and list. So it can create, change, delete, purge or pull nothing,
// and it sends no message a session or a program receives. A generation prefix that is empty, holds
// a wildcard or a space, or lies inside the observer's own is refused, naming it.
func NewObserverUser(password string, generationPrefixes []string) (AuthUserSpec, error) {
	subscribe := []string{authJSAPI + ">", "$JS.ACK.>", "$JS.EVENT.ADVISORY.CONSUMER.>", observerInboxPrefix + ".>"}
	for _, prefix := range generationPrefixes {
		switch {
		case prefix == "" || strings.ContainsAny(prefix, "*> \t\r\n"):
			return AuthUserSpec{}, fmt.Errorf("envoyload: observer user: generation inbox prefix %q is empty or holds a wildcard or a space", prefix)
		case observerInbox(prefix):
			return AuthUserSpec{}, fmt.Errorf("envoyload: observer user: generation inbox prefix %q lies inside the observer's own, %s", prefix, observerInboxPrefix)
		}
		if entry := prefix + ".>"; !slices.Contains(subscribe, entry) {
			subscribe = append(subscribe, entry)
		}
	}
	return AuthUserSpec{
		Name:     HarnessObserverUser,
		Password: password,
		Account:  AccountENVOY,
		Permissions: natsgrant.Permissions{
			Publish: []string{
				authJSAPI + "INFO",
				authJSAPI + "STREAM.INFO.*", authJSAPI + "STREAM.NAMES", authJSAPI + "STREAM.LIST",
				authJSAPI + "STREAM.MSG.GET.*", authJSAPI + "DIRECT.GET.>",
				authJSAPI + "CONSUMER.INFO.*.*", authJSAPI + "CONSUMER.NAMES.*", authJSAPI + "CONSUMER.LIST.*",
			},
			Subscribe: subscribe,
		},
		Program:     ProgramObserver,
		InstanceID:  HarnessObserverUser,
		InboxPrefix: observerInboxPrefix,
	}, nil
}

// observerInbox reports whether prefix is the observer's inbox prefix or lies inside it.
func observerInbox(prefix string) bool {
	return prefix == observerInboxPrefix || strings.HasPrefix(prefix, observerInboxPrefix+".")
}

// inboxPrefixesOverlap reports whether a reply under either prefix could be filed under the other.
func inboxPrefixesOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}

// operationInbox reports whether prefix is the operation users' inbox prefix or lies inside it.
func operationInbox(prefix string) bool {
	return prefix == operationInboxPrefix || strings.HasPrefix(prefix, operationInboxPrefix+".")
}

// operationUser is the operation user of the listener generation whose user is generation, for the
// second client its observation build's control opens (DriverView.OperationClient): generation's
// account, grant, program, instance and machine, so the servers, the program map and the audit
// count that client's connection and requests as the generation's, under the name
// <generation's name>-operation with the inbox prefix _OPERATION.<instance id>, which its grant
// subscribes beside generation's own inboxes. An instance id that leaves an empty token in that
// prefix is refused, naming it.
func operationUser(generation AuthUserSpec) (AuthUserSpec, error) {
	prefix := operationInboxPrefix + "." + generation.InstanceID
	if slices.Contains(strings.Split(prefix, "."), "") {
		return AuthUserSpec{}, fmt.Errorf("envoyload: operation user of %s: inbox prefix %q holds an empty token", generation.InstanceID, prefix)
	}
	user := generation
	user.Name, user.InboxPrefix = generation.Name+"-operation", prefix
	user.Permissions = natsgrant.Permissions{
		Publish:       slices.Clone(generation.Permissions.Publish),
		Subscribe:     append(slices.Clone(generation.Permissions.Subscribe), prefix+".>"),
		PublishDeny:   slices.Clone(generation.Permissions.PublishDeny),
		SubscribeDeny: slices.Clone(generation.Permissions.SubscribeDeny),
	}
	return user, nil
}

// checkGeneration refuses an instance id that is not one word (authInstanceID) and a machine id
// natsgrant does not take.
func checkGeneration(program, instanceID, machineID string) error {
	if !authInstanceID.MatchString(instanceID) {
		return fmt.Errorf("envoyload: %s generation %q: an instance id is one word of letters, digits and _.:-", program, instanceID)
	}
	if !natsgrant.MachineIDToken(machineID) {
		return fmt.Errorf("envoyload: %s generation %s: machine id %q is empty or holds a wildcard, a space or a control character", program, instanceID, machineID)
	}
	return nil
}

// Accounts are the accounts the authorization writes a file of users for, sorted: AUDIT, ENVOY,
// NOJS with IncludeNOJS, and SYS. RenderServerConfig's AuthIncludePath includes each.
func (s AuthClusterSpec) Accounts() []string {
	accounts := []string{AccountAUDIT, AccountENVOY, AccountSYS}
	if s.IncludeNOJS {
		accounts = append(accounts, AccountNOJS)
	}
	slices.Sort(accounts)
	return accounts
}

// ServerOptions is base with the options the authorization decides: its NOJS account, its consumer
// limit and authIncludePath, the directory, relative to the server's config, that WriteAuthDir
// wrote. It sets no AccountUsers, which AuthIncludePath excludes.
func (s AuthClusterSpec) ServerOptions(base ServerConfigOptions, authIncludePath string) ServerConfigOptions {
	base.IncludeNOJS = s.IncludeNOJS
	base.MaxConsumers = s.MaxConsumers
	base.AuthIncludePath = authIncludePath
	base.AccountUsers = nil
	return base
}

// User is the user named name, and whether the authorization has one.
func (s AuthClusterSpec) User(name string) (AuthUserSpec, bool) {
	i := slices.IndexFunc(s.Users, func(u AuthUserSpec) bool { return u.Name == name })
	if i < 0 {
		return AuthUserSpec{}, false
	}
	return s.Users[i], true
}

// clone is s with lists of its own, so a change to the copy changes no list of s.
func (s AuthClusterSpec) clone() AuthClusterSpec {
	users := make([]AuthUserSpec, len(s.Users))
	for i, u := range s.Users {
		u.Permissions = natsgrant.Permissions{
			Publish:       slices.Clone(u.Permissions.Publish),
			Subscribe:     slices.Clone(u.Permissions.Subscribe),
			PublishDeny:   slices.Clone(u.Permissions.PublishDeny),
			SubscribeDeny: slices.Clone(u.Permissions.SubscribeDeny),
		}
		users[i] = u
	}
	s.Users = users
	return s
}

// validate refuses an authorization no server should take: a user name twice, a name, password
// or subject the file cannot hold as written, a user of an account the cluster does not have, an
// open direction (natsgrant.OpenDirection: an empty allow list admits every subject), two edge
// generations on one machine id, and a negative consumer limit.
func (s AuthClusterSpec) validate() error {
	if s.MaxConsumers < 0 {
		return fmt.Errorf("MaxConsumers %d is below 0", s.MaxConsumers)
	}
	accounts := s.Accounts()
	names := make(map[string]bool, len(s.Users))
	edgeMachines := map[string]string{}
	for _, u := range s.Users {
		if !authWord(u.Name) {
			return fmt.Errorf("user name %q is empty or holds a space, a quote, a backslash or a character outside printable ASCII", u.Name)
		}
		if names[u.Name] {
			return fmt.Errorf("user %s is named twice", u.Name)
		}
		names[u.Name] = true
		if !authWord(u.Password) {
			return fmt.Errorf("user %s's password is empty or holds a space, a quote, a backslash or a character outside printable ASCII", u.Name)
		}
		if !slices.Contains(accounts, u.Account) {
			if u.Account == AccountNOJS {
				return fmt.Errorf("user %s is in %s, which the cluster has only with IncludeNOJS", u.Name, AccountNOJS)
			}
			return fmt.Errorf("user %s is in account %q, which is none of %v", u.Name, u.Account, accounts)
		}
		if direction, open := natsgrant.OpenDirection(u.Permissions); open {
			return fmt.Errorf("user %s's %s allow list is empty or holds a blank entry, which admits every subject", u.Name, direction)
		}
		for _, list := range [][]string{u.Permissions.Publish, u.Permissions.PublishDeny, u.Permissions.Subscribe, u.Permissions.SubscribeDeny} {
			for _, entry := range list {
				if !authSubject(entry) {
					return fmt.Errorf("user %s's grant holds %q, which is empty, starts or ends with a space, or holds a quote, a backslash or a character outside printable ASCII", u.Name, entry)
				}
			}
		}
		if u.Program == ProgramEdge {
			if other, ok := edgeMachines[u.MachineID]; ok {
				return fmt.Errorf("edge users %s and %s share machine id %q: each edge generation takes a fresh machine id", other, u.Name, u.MachineID)
			}
			edgeMachines[u.MachineID] = u.Name
		}
	}
	return nil
}

// authSubject reports whether entry is a grant entry the file holds between double quotes as it
// is: printable ASCII with no quote and no backslash, not empty and with no space at either end.
// A subscribe entry's queue group stands after one space inside it.
func authSubject(entry string) bool {
	if entry == "" || strings.TrimSpace(entry) != entry {
		return false
	}
	for i := range len(entry) {
		if c := entry[i]; c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// authWord reports whether value is an authSubject with no space: what a user's name and password
// are.
func authWord(value string) bool {
	return authSubject(value) && !strings.Contains(value, " ")
}

// WriteAuthDir writes the authorization into dir, which it makes where it is missing: one file
// for each account (Accounts), ACCOUNT.conf, holding that account's users, each with its name,
// password and grant, and an empty list for an account with none, since nats.conf includes every
// account's file. Each file is written in full under a temporary name and renamed over the old, so
// a server that reloads reads a whole file. It writes nothing when spec is one validate refuses.
func WriteAuthDir(dir string, spec AuthClusterSpec) error {
	if err := spec.validate(); err != nil {
		return fmt.Errorf("envoyload: the authorization: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("envoyload: the authorization's directory: %w", err)
	}
	for _, account := range spec.Accounts() {
		var users []AuthUserSpec
		for _, u := range spec.Users {
			if u.Account == account {
				users = append(users, u)
			}
		}
		if err := writeAuthFile(filepath.Join(dir, account+".conf"), []byte(renderAccountUsers(account, users))); err != nil {
			return fmt.Errorf("envoyload: the users of %s: %w", account, err)
		}
	}
	return nil
}

// renderAccountUsers is account's file of users: `users: [...]`, one user to a line.
func renderAccountUsers(account string, users []AuthUserSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s.conf: the users of account %s (envoyload.WriteAuthDir), which each reload rewrites.\n", account, account)
	if len(users) == 0 {
		b.WriteString("users: []\n")
		return b.String()
	}
	b.WriteString("users: [\n")
	for i, u := range users {
		if i > 0 {
			b.WriteString(",\n")
		}
		fmt.Fprintf(&b, "  {user: %s, password: %s, permissions: {publish: %s, subscribe: %s}}",
			authQuote(u.Name), authQuote(u.Password),
			authRules(u.Permissions.Publish, u.Permissions.PublishDeny), authRules(u.Permissions.Subscribe, u.Permissions.SubscribeDeny))
	}
	b.WriteString("\n]\n")
	return b.String()
}

// authRules is one direction of a grant: its allow list, and its deny list where it has one.
func authRules(allow, deny []string) string {
	quoted := func(entries []string) string {
		out := make([]string, len(entries))
		for i, entry := range entries {
			out[i] = authQuote(entry)
		}
		return strings.Join(out, ", ")
	}
	if len(deny) == 0 {
		return "{allow: [" + quoted(allow) + "]}"
	}
	return "{allow: [" + quoted(allow) + "], deny: [" + quoted(deny) + "]}"
}

// authQuote is value between double quotes; validate has refused a value with a quote or a
// backslash, so it needs no escape.
func authQuote(value string) string { return `"` + value + `"` }

// writeAuthFile writes data to a temporary file beside path and renames it over path.
func writeAuthFile(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// RevokeUser is spec without the user named name: the reload that follows refuses that user's
// connections and closes the ones it has. spec itself is unchanged.
func RevokeUser(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	if _, ok := spec.User(name); !ok {
		return AuthClusterSpec{}, fmt.Errorf("envoyload: no user %s to revoke", name)
	}
	out := spec.clone()
	out.Users = slices.DeleteFunc(out.Users, func(u AuthUserSpec) bool { return u.Name == name })
	return out, nil
}

// DenyPublishSubjects is spec with each of subjects added to the publish deny list of the user
// named name: the reload that follows refuses that user's publish to each, on the connections it
// has as on new ones, while the rest of its grant stands. spec itself is unchanged.
func DenyPublishSubjects(spec AuthClusterSpec, name string, subjects ...string) (AuthClusterSpec, error) {
	if len(subjects) == 0 {
		return AuthClusterSpec{}, errors.New("envoyload: a deny names at least one subject")
	}
	for _, subject := range subjects {
		if !authWord(subject) {
			return AuthClusterSpec{}, fmt.Errorf("envoyload: %q is no publish subject a deny can name", subject)
		}
	}
	out := spec.clone()
	i := slices.IndexFunc(out.Users, func(u AuthUserSpec) bool { return u.Name == name })
	if i < 0 {
		return AuthClusterSpec{}, fmt.Errorf("envoyload: no user %s to narrow", name)
	}
	for _, subject := range subjects {
		if !slices.Contains(out.Users[i].Permissions.PublishDeny, subject) {
			out.Users[i].Permissions.PublishDeny = append(out.Users[i].Permissions.PublishDeny, subject)
		}
	}
	return out, nil
}

// KnownSessionReadSubjects are the listener's reads of the known-session store
// (bus.KnownSessionBucket, internal/session's known.go): a key's direct get and stored-message get,
// and its watch's consumer create. A reload that denies them makes known_session_unavailable.
func KnownSessionReadSubjects() []string {
	stream := authKVStream + bus.KnownSessionBucket
	return []string{
		authJSAPI + "DIRECT.GET." + stream + ".>",
		authJSAPI + "STREAM.MSG.GET." + stream,
		authJSAPI + "CONSUMER.CREATE." + stream + ".>",
	}
}

// EdgeReleaseWriteSubjects are the edge listener's writes of the role claims (bus.RoleClaimBucket),
// whose release of another project's claim (cmd/listener's releaseRefusedRoles) is one. A reload
// that denies them makes edge_release_failed.
func EdgeReleaseWriteSubjects() []string {
	return []string{authKVKeys + bus.RoleClaimBucket + ".>"}
}

// SessionConsumerCreateSubjects are the session consumers' create on the notification stream, with
// and without a filter subject in the subject (natsgrant's sessionConsumerCalls). A NATS wildcard
// is a whole token, so the deny also refuses a create of the listener's own durable, which a
// listener that is running has already made. A reload that denies them makes consumer_error.
func SessionConsumerCreateSubjects() []string {
	return []string{
		authJSAPI + "CONSUMER.CREATE." + bus.Stream + ".*",
		authJSAPI + "CONSUMER.CREATE." + bus.Stream + ".*.>",
	}
}

// InterestPutSubjects are the writes of the interest store (bus.InterestBucket). A reload that
// denies them makes the interest store's write error.
func InterestPutSubjects() []string {
	return []string{authKVKeys + bus.InterestBucket + ".>"}
}

// RefuseKnownSessionRead is spec with the user named name refused the known-session read
// (KnownSessionReadSubjects); the user must hold each of those subjects.
func RefuseKnownSessionRead(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	return refuseGranted(spec, name, "the known-session read", KnownSessionReadSubjects())
}

// RefuseEdgeReleaseWrite is spec with the user named name refused the role claims' writes, the
// edge's release among them (EdgeReleaseWriteSubjects); the user must hold that subject.
func RefuseEdgeReleaseWrite(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	return refuseGranted(spec, name, "the edge's release write", EdgeReleaseWriteSubjects())
}

// RefuseSessionConsumerCreate is spec with the user named name refused the session consumers'
// create (SessionConsumerCreateSubjects); the user must hold both subjects, which only a user of
// natsgrant.Listener or Edge does.
func RefuseSessionConsumerCreate(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	return refuseGranted(spec, name, "the session consumers' create", SessionConsumerCreateSubjects())
}

// RefuseInterestPut is spec with the user named name refused the interest store's writes
// (InterestPutSubjects); the user must hold that subject.
func RefuseInterestPut(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	return refuseGranted(spec, name, "the interest store's put", InterestPutSubjects())
}

// refuseGranted is DenyPublishSubjects of subjects, each of which the user's publish allow list
// must hold as written: a deny of a subject the user was never granted would refuse nothing the
// reload changed, and the cause it is to make would not be the reload's.
func refuseGranted(spec AuthClusterSpec, name, what string, subjects []string) (AuthClusterSpec, error) {
	u, ok := spec.User(name)
	if !ok {
		return AuthClusterSpec{}, fmt.Errorf("envoyload: no user %s to refuse %s", name, what)
	}
	for _, subject := range subjects {
		if !slices.Contains(u.Permissions.Publish, subject) {
			return AuthClusterSpec{}, fmt.Errorf("envoyload: user %s holds no grant of %s (%s), so its deny would refuse nothing", name, subject, what)
		}
	}
	return DenyPublishSubjects(spec, name, subjects...)
}
