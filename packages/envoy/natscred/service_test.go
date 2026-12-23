package natscred_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// presented records each service token the auth service was presented, in order.
type presented struct {
	mu     sync.Mutex
	tokens []string
}

func (p *presented) serviceToken(_ context.Context, raw string) (identity.Caller, error) {
	p.mu.Lock()
	p.tokens = append(p.tokens, raw)
	p.mu.Unlock()
	return readPlatformToken(raw)
}

func (p *presented) count(token string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, each := range p.tokens {
		if each == token {
			n++
		}
	}
	return n
}

func renewalOf(t *testing.T, token string) time.Time {
	t.Helper()
	expiry, err := natscred.ExpiryOf(token)
	require.NoError(t, err)
	return expiry.Add(-natscred.ServiceRenewBefore)
}

// awaitRenewalOf waits until a service's keeper, past a reconnect that presented token, waits on
// fake for token's renewal. The keeper may still be in a ServicePoll wait for the reconnect to
// present it, so the fake is moved one poll on: that ends such a wait and fires no renewal.
func awaitRenewalOf(t *testing.T, fake *clocktest.Fake, token string) {
	t.Helper()
	fake.AwaitArmed(t, "the keeper's wait past its reconnect", 1)
	fake.Advance(natscred.ServicePoll)
	fake.AwaitArmedAt(t, "the keeper's wait for the next renewal", renewalOf(t, token))
}

func watchReconnects(count *atomic.Int64) (<-chan struct{}, nats.Option) {
	first := make(chan struct{})
	return first, nats.ReconnectHandler(func(*nats.Conn) {
		if count.Add(1) == 1 {
			close(first)
		}
	})
}

func awaitReconnect(t *testing.T, reconnected <-chan struct{}, within time.Duration, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", what, ctx.Err())
	}
}

// A service's keeper reads the expiry of the token its connection presented and, ServiceRenewBefore
// ahead of it, dials a throwaway connection with the later token its file holds by then, and once
// that is admitted reconnects once with it: the auth service is presented the later token twice,
// by the probe and by the reconnect, the connection is cut once, after the probe was admitted, and
// it stays up.
func TestServiceKeeperReconnectsBeforeExpiry(t *testing.T) {
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(daemonAccount, fake.Now().Add(natscred.ServiceRenewBefore+2*time.Second))
	later := platformToken(daemonAccount, fake.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))

	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	var disconnected, reconnected, laterBeforeReconnect atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	beforeConnect := func(opts *nats.Options) error {
		userInfo := opts.UserInfo
		opts.UserInfo = func() (string, string) {
			user, token := userInfo()
			if token == later {
				laterBeforeReconnect.Store(int64(seen.count(later)))
			}
			return user, token
		}
		return nil
	}
	nc, err := nats.Connect(rig.url, option, beforeConnect, nats.Timeout(10*time.Second),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnected.Add(1) }), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go keeper.Keep(ctx, nc)

	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	renewal := renewalOf(t, first)
	fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	fake.Set(renewal)
	awaitReconnect(t, firstReconnect, 10*time.Second, "the keeper's reconnect with the later token")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, fake, later)
	require.Equal(t, 2, seen.count(later), "the keeper probed or reconnected again with a token it had already presented")
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected again with a token it had already presented")
	require.EqualValues(t, 1, disconnected.Load())
	require.EqualValues(t, 1, laterBeforeReconnect.Load(), "the reconnect tried the later token before the probe was admitted")
	require.Equal(t, 1, seen.count(first))
}

// While the auth service is down at a service's renewal point, its keeper leaves the connection
// as it is: a reconnect then is refused until the service answers again, and the user the
// connection holds still has ServiceRenewBefore to live. It dials a throwaway connection, named for
// the service's with " probe", with the later token until one is admitted, and only then cuts
// over, once. The control is the keeper that reconnected unconditionally, which cut the connection
// at the renewal point with nothing up to admit it again.
func TestServiceKeeperHoldsTheConnectionWhileTheAuthServiceIsDown(t *testing.T) {
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(daemonAccount, fake.Now().Add(natscred.ServiceRenewBefore+3*time.Second))
	later := platformToken(daemonAccount, fake.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))

	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	var disconnected, reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnected.Add(1) }), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go keeper.Keep(ctx, nc)

	rig.stopService()
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	renewal := renewalOf(t, first)
	fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	fake.Set(renewal)
	fake.AwaitArmedAt(t, "the keeper's wait to probe again once the down auth service refused a probe", renewal.Add(natscred.ServicePoll))
	require.Zero(t, disconnected.Load(), "the keeper cut the connection while the auth service was down")
	require.True(t, nc.IsConnected(), "the keeper cut the connection while the auth service was down")
	testwait.WithinPolling(t, 5*time.Second, 100*time.Millisecond, "the hub's record of a refused probe", func() bool {
		return slices.Contains(closedNames(t, rig.server), "daemon probe")
	})
	require.Zero(t, seen.count(later), "the auth service was presented the later token while it was down")

	rig.startService(t)
	fake.Advance(natscred.ServicePoll)
	awaitReconnect(t, firstReconnect, 15*time.Second, "the keeper's reconnect once the auth service answered")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, fake, later)
	require.EqualValues(t, 1, disconnected.Load(), "the keeper cut the connection again")
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected again")
	require.Equal(t, 2, seen.count(later), "the later token was presented other than by the admitted probe and the reconnect")
	require.Equal(t, 1, seen.count(first))
}

// The operator's connection renews as the operator. Its keeper's probe presents ServiceUser and
// the later token, as every CONNECT of Service's credential does, and is admitted as
// operator/<account>; the reconnect the keeper then forces is a new client of the hub's, decided
// as the operator again, with natsgrant.Operator(OperatorPhaseHeld) while the hold row reads held,
// so JetStream answers it a stream list, which no other phase's grant publishes.
//
// It fails naming the probe when the probe presents another CONNECT user: the auth service
// refuses that probe, so the keeper never moves the connection to the later token before the
// first lapses. It fails at the reconnect when that is decided as someone other than the
// operator, or under another phase's grant.
func TestTheOperatorsRenewalIsDecidedAsTheOperator(t *testing.T) {
	seen := &presented{}
	rig := newOperatorRig(t, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	nc := rig.renewedOnce(t, seen, keptService{
		who:    "the operator",
		name:   "operator",
		inbox:  natsgrant.OperatorInbox,
		probe:  "operator probe",
		user:   "operator/" + operatorAccount,
		option: option,
		keeper: keeper,
		file:   file,
		fake:   fake,
		first:  platformToken(operatorAccount, fake.Now().Add(30*time.Minute)),
		later:  platformToken(operatorAccount, fake.Now().Add(50*time.Minute)),
	})

	// Released's and prepare's grants do not publish the stream list, so its answer shows the
	// reconnect was given held's.
	list := "$JS.API.STREAM.LIST"
	require.NotContains(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased).Publish, list)
	require.NotContains(t, natsgrant.Operator(natsgrant.OperatorPhasePrepare).Publish, list)
	reply, err := nc.Request(list, []byte("{}"), 5*time.Second)
	require.NoError(t, err, "the reconnect's stream list, which Operator(held) publishes")
	var answer struct {
		Type  string `json:"type"`
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(reply.Data, &answer), "%s", reply.Data)
	require.Nil(t, answer.Error, "%s", reply.Data)
	require.Equal(t, "io.nats.jetstream.api.v1.stream_list_response", answer.Type)
}

// stepdownAccount is the service account the step-down tests' tokens name, listed in a stepdown
// entry alone.
const stepdownAccount = "system:serviceaccount:example-ns:example-stepdown"

// userInfo is the CONNECT user and password option sends, read as nats.go reads them at each
// CONNECT: the option applied to nats.go's default options, and their UserInfo handler called.
func userInfo(t *testing.T, option nats.Option) (string, string) {
	t.Helper()
	opts := nats.GetDefaultOptions()
	require.NoError(t, option(&opts))
	require.NotNil(t, opts.UserInfo, "the option sets no UserInfo handler")
	require.True(t, opts.IgnoreAuthErrorAbort, "the option does not retry a refused token")
	return opts.UserInfo()
}

// The step-down credential sends the CONNECT user stepdown (StepDownUser), the one user the auth
// service answers an account's stepdown entry for, and as the password the token its reader holds
// at each CONNECT, retrying a refusal as Service does. The control is Service on the same reader,
// which sends the user service and the same token.
func TestTheStepDownCredentialSendsUserStepDownAndTheReadersToken(t *testing.T) {
	require.Equal(t, "stepdown", natscred.StepDownUser)
	require.Equal(t, "service", natscred.ServiceUser)
	file := filepath.Join(t.TempDir(), "token")
	first := platformToken(stepdownAccount, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))
	reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")

	option, _ := natscred.StepDown(reader)
	user, password := userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user)
	require.Equal(t, first, password)
	later := platformToken(stepdownAccount, time.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	user, password = userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user, "the next CONNECT")
	require.Equal(t, later, password, "the next CONNECT sent a token the reader no longer holds")

	t.Run("control: Service sends the user service", func(t *testing.T) {
		option, _ := natscred.Service(reader)
		user, password := userInfo(t, option)
		require.Equal(t, natscred.ServiceUser, user)
		require.Equal(t, later, password)
	})
}

// The step-down credential's Keeper probes and renews as the step-down user. The hub's auth
// service lists the account in a stepdown entry alone, which the user service does not reach, so
// the connection is admitted as stepdown/<account>; ServiceRenewBefore ahead of its token's expiry
// the keeper's probe, presenting user stepdown and the later token its file holds by then, is
// admitted as stepdown/<account>, and the keeper reconnects once with that token, decided as
// stepdown/<account> again. No connection is refused service_not_listed.
//
// A probe presenting user service, whatever the credential's user, is refused service_not_listed,
// so the keeper never moves the connection to the later token before the first lapses: the test
// fails naming the probe and the user it was closed as.
func TestTheStepDownKeeperProbesAndRenewsAsTheStepDownUser(t *testing.T) {
	seen := &presented{}
	rig := startRig(t, "stepdown/-/*="+stepdownAccount, natscallout.Deps{ServiceToken: seen.serviceToken})
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(stepdownAccount, fake.Now().Add(30*time.Minute))
	option, keeper := natscred.StepDownOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	rig.renewedOnce(t, seen, keptService{
		who:    "the step-down service",
		name:   "stepdown",
		inbox:  natsgrant.StepDownInbox,
		probe:  "stepdown probe",
		user:   "stepdown/" + stepdownAccount,
		option: option,
		keeper: keeper,
		file:   file,
		fake:   fake,
		first:  first,
		later:  platformToken(stepdownAccount, fake.Now().Add(50*time.Minute)),
	})
	require.Equal(t, 1, seen.count(first))
	require.Zero(t, rig.refused(t, "service_not_listed"), "a connection of the step-down credential asked for an entry other than its stepdown entry")
}

// keptService is a service's connection that renewedOnce opens, keeps with its keeper and watches
// renew once.
type keptService struct {
	// who names the service in a failure message; name and inbox are the connection's name and
	// inbox prefix (nats.Name, nats.CustomInboxPrefix), probe the name the keeper's probe
	// connects with, and user the name the hub authorizes the connection, the probe and the
	// reconnect as.
	who, name, inbox, probe, user string
	// option and keeper are the service's credential, whose token reader reads file: first when
	// the connection is made, and later once it is up.
	option             nats.Option
	keeper             natscred.Keeper
	fake               *clocktest.Fake
	file, first, later string
}

// renewedOnce opens service's connection to the rig's hub, closed when the test ends, keeps it
// with its keeper until then, and returns it once the keeper has renewed it: the
// connection is admitted as service.user; ServiceRenewBefore ahead of the first token's expiry
// the keeper's probe, presenting the later token, is admitted as service.user; and the keeper
// reconnects once with the later token, which the auth service is then presented twice (seen),
// by the probe and by the reconnect, as a new client of the hub's, admitted as service.user
// again. It fails naming the probe, each user the hub closed it as and why, when the probe is
// never admitted as service.user.
func (r *rig) renewedOnce(t *testing.T, seen *presented, service keptService) *nats.Conn {
	t.Helper()
	require.NoError(t, os.WriteFile(service.file, []byte(service.first+"\n"), 0o600))
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(r.url, service.option, nats.Name(service.name), nats.CustomInboxPrefix(service.inbox),
		nats.Timeout(10*time.Second), onReconnect)
	require.NoError(t, err, "%s's token was refused:\n%s", service.who, r.log.String())
	t.Cleanup(nc.Close)
	before, err := nc.GetClientID()
	require.NoError(t, err)
	require.Equal(t, service.user, authorizedUser(t, r.server, before), "%s's first connection", service.who)
	go service.keeper.Keep(t.Context(), nc)

	require.NoError(t, os.WriteFile(service.file, []byte(service.later+"\n"), 0o600))
	renewal := renewalOf(t, service.first)
	service.fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	service.fake.Set(renewal)
	var refusedAs []string
	admitted := func() bool {
		refusedAs = refusedAs[:0]
		for _, each := range connections(t, r.server, "state=closed&auth=1") {
			if each.Name != service.probe {
				continue
			}
			if each.AuthorizedUser == service.user {
				return true
			}
			refusedAs = append(refusedAs, each.AuthorizedUser+" ("+each.Reason+")")
		}
		return false
	}
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, admitted) {
		t.Fatalf("the keeper's probe %q was never admitted as %s: the hub closed it %d times, as %v, and the connection reconnected %d times\n%s",
			service.probe, service.user, len(refusedAs), refusedAs, reconnected.Load(), r.log.String())
	}

	awaitReconnect(t, firstReconnect, 10*time.Second, "the keeper's reconnect with the later token")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, service.fake, service.later)
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected more than once")
	require.Equal(t, 2, seen.count(service.later), "only the probe and reconnect present the later token")
	after, err := nc.GetClientID()
	require.NoError(t, err)
	require.NotEqual(t, before, after, "the keeper's reconnect kept the client id of the connection it replaced")
	require.Equal(t, service.user, authorizedUser(t, r.server, after), "the keeper's reconnect")
	return nc
}

// connection is one client connection as a server's monitoring endpoint reports it: auth=1 adds
// the user it was authorized as, which for a user the auth service admitted is the name its
// decision gave (nats-server sets the connection's user to the callout's user name), and for one
// it refused the CONNECT's own user.
type connection struct {
	CID            uint64 `json:"cid"`
	Name           string `json:"name"`
	AuthorizedUser string `json:"authorized_user"`
	Reason         string `json:"reason"`
}

// connections is each client connection server's monitoring endpoint reports at /connz?query.
func connections(t *testing.T, server *testnats.Server, query string) []connection {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/connz?" + query)
	require.NoError(t, err)
	var connz struct {
		Connections []connection `json:"connections"`
	}
	decoded := json.NewDecoder(response.Body).Decode(&connz)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode, "/connz?%s", query)
	require.NoError(t, decoded)
	return connz.Connections
}

// authorizedUser is the user server authorized its open client connection cid as.
func authorizedUser(t *testing.T, server *testnats.Server, cid uint64) string {
	t.Helper()
	open := connections(t, server, "auth=1&cid="+strconv.FormatUint(cid, 10))
	require.Len(t, open, 1, "the hub's open connection %d", cid)
	require.Equal(t, cid, open[0].CID, "the hub answered another connection than %d", cid)
	return open[0].AuthorizedUser
}

// closedNames is the name of each client connection server has closed, as its monitoring endpoint
// reports them (/connz?state=closed).
func closedNames(t *testing.T, server *testnats.Server) []string {
	t.Helper()
	closed := connections(t, server, "state=closed")
	names := make([]string, 0, len(closed))
	for _, each := range closed {
		names = append(names, each.Name)
	}
	return names
}

// A service whose token the auth service refuses keeps trying, and is admitted once the service
// answers: here the first two decisions refuse it. The control is the same client without
// IgnoreAuthErrorAbort, which nats.go closes after the same refusal twice.
func TestServiceCredentialRetriesAfterRefusals(t *testing.T) {
	var asked atomic.Int64
	refuseTwice := func(_ context.Context, raw string) (identity.Caller, error) {
		if asked.Add(1) <= 2 {
			return identity.Caller{}, errors.New("the broker could not verify the token yet")
		}
		return readPlatformToken(raw)
	}
	rig := newRig(t, nil, refuseTwice)
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(platformToken(daemonAccount, time.Now().Add(time.Hour))), 0o600))
	retrying := []nats.Option{nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond), nats.Timeout(5 * time.Second)}

	option, _ := natscred.Service(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"))
	nc, err := nats.Connect(rig.url, append(retrying, option)...)
	require.NoError(t, err)
	defer nc.Close()
	testwait.WithinPolling(t, 20*time.Second, 50*time.Millisecond, "the service's connection after two refusals", nc.IsConnected)
	require.GreaterOrEqual(t, asked.Load(), int64(3))

	t.Run("control: without IgnoreAuthErrorAbort", func(t *testing.T) {
		asked.Store(0)
		reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")
		closed := make(chan struct{})
		control, err := nats.Connect(rig.url, append(retrying,
			nats.UserInfoHandler(func() (string, string) { token, _ := reader.Read(); return natscred.ServiceUser, token }),
			nats.ClosedHandler(func(*nats.Conn) { close(closed) }))...)
		require.NoError(t, err)
		defer control.Close()
		select {
		case <-closed:
		case <-time.After(20 * time.Second):
			t.Fatalf("the control kept trying after the same refusal twice; connected: %t", control.IsConnected())
		}
		require.False(t, control.IsConnected())
	})
}

// Identity names the account a platform token is for, unverified: a Kubernetes token's subject.
func TestIdentityNamesTheTokensAccount(t *testing.T) {
	account, err := natscred.Identity(platformToken(daemonAccount, time.Now().Add(time.Hour)))
	require.NoError(t, err)
	require.Equal(t, daemonAccount, account)
	_, err = natscred.Identity("not-a-jwt")
	require.Error(t, err)
}

// The CONNECT user check takes the users a service presents beside its platform token: service,
// stepdown and capture-read, the hold's census user, and an operator user, operator- and one
// account word of lower-case letters, digits and '_'. It takes no other name, ClickHouse's user
// among them, so a client naming another user never reaches the service entries. Which entry and
// which account admit a user is the auth service's to decide: a well-formed operator user that no
// step declares is refused there.
func TestTheConnectUserCheckTakesTheServiceUsers(t *testing.T) {
	t.Parallel()
	for user, want := range map[string]bool{
		"service":                 true,
		"stepdown":                true,
		"capture-read":            true,
		"Capture-read":            false,
		"hold-census":             true,
		"operator-notifications":  true,
		"operator-rolesuccession": true,
		"operator-catchup_store":  true,
		"operator-nosuch":         true,
		"":                        false,
		"clickhouse":              false,
		"session":                 false,
		"operator":                false,
		"operator-":               false,
		"operator-Notifications":  false,
		"operator-a.b":            false,
		"operator-*":              false,
		"operator->":              false,
		"operator-a b":            false,
		"Operator-notifications":  false,
		"hold-census-2":           false,
		"Service":                 false,
		" service":                false,
		"stepdown ":               false,
	} {
		require.Equal(t, want, natscred.IsServiceUser(user), "IsServiceUser(%q)", user)
	}
}
