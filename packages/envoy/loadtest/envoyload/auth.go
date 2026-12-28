package envoyload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// The accounts of the harness's cluster: nats/nats.conf.tmpl holds ENVOY, AUDIT and SYS,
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
	defaultInboxPrefix      = "_INBOX"
	authInboxes             = defaultInboxPrefix + ".>"
	harnessAdminInboxPrefix = defaultInboxPrefix + "." + HarnessAdminUser
	authJSAPI               = "$JS.API."
	authKVKeys              = "$KV."
	authKVStream            = "KV_"
	sysVarzRequest          = "$SYS.REQ.SERVER.*.VARZ"
	observerInboxPrefix     = "_OBSERVER"
)

var authInstanceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

// AuthUserSpec is one user of the authorization: its name and password, its account, the grant
// it holds, and what it is for.
type AuthUserSpec struct {
	Name        string
	Password    string
	Account     string
	Permissions natsgrant.Permissions
	Program     string
	InstanceID  string
	MachineID   string
	InboxPrefix string
	Measured    bool
}

// AuthClusterSpec is the whole authorization of the cluster: every user, whether the cluster has
// the account NOJS, and the consumer limit of each account with JetStream limits.
type AuthClusterSpec struct {
	Users        []AuthUserSpec
	IncludeNOJS  bool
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

// NewHarnessUsers are the harness's own users, each with password: HarnessAdminUser in ENVOY,
// HarnessAuditUser in AUDIT, HarnessSysUser in SYS, and, with includeNOJS, HarnessNOJSUser in NOJS,
// whose control runs send JetStream requests from an account without JetStream.
func NewHarnessUsers(password string, includeNOJS bool) []AuthUserSpec {
	harness := func(name, account string, grant natsgrant.Permissions) AuthUserSpec {
		prefix := defaultInboxPrefix
		if name == HarnessAdminUser {
			prefix = harnessAdminInboxPrefix
		}
		return AuthUserSpec{Name: name, Password: password, Account: account, Permissions: grant, Program: ProgramHarness, InboxPrefix: prefix}
	}
	users := []AuthUserSpec{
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

func observerInbox(prefix string) bool {
	return prefix == observerInboxPrefix || strings.HasPrefix(prefix, observerInboxPrefix+".")
}

func inboxPrefixesOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}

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

func authQuote(value string) string { return `"` + value + `"` }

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

// SessionLeaderReadSubjects are the listener's reads of a session's key from the leader of the
// session bucket's stream (bus.SessionBucket): a stored-message get, which a session's delete makes.
// A direct get of the same key is on another subject, which a deny of these leaves granted.
func SessionLeaderReadSubjects() []string {
	return []string{authJSAPI + "STREAM.MSG.GET." + authKVStream + bus.SessionBucket}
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

// RefuseSessionLeaderRead is spec with the user named name refused the reads of the session bucket
// from its stream's leader (SessionLeaderReadSubjects); the user must hold that subject.
func RefuseSessionLeaderRead(spec AuthClusterSpec, name string) (AuthClusterSpec, error) {
	return refuseGranted(spec, name, "the session bucket's read from its leader", SessionLeaderReadSubjects())
}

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
