package envoylogin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	// lookSession is the session of look 1. The program's entry in the broker's BROKER_EXCHANGE_JOB_ACCOUNTS fixes it.
	lookSession   = "envoy-login-look"
	tradeLimit    = 5 * time.Second
	askedAsCut    = "asked as the service connection-cut, the program"
	askedAsItself = "asked as the session " + lookSession + ", the program"
)

var (
	errCutNotListed   = errors.New(askedAsCut + " lets in an account that " + config.NATSServicesVariable + " does not list")
	errCutEndsUnread  = errors.New(askedAsCut + " cannot read whether the account has ended")
	errCutRights      = errors.New(askedAsCut + " gives other rights than those of a connection cut")
	errNoPathOfItsOwn = errors.New(askedAsItself + " lets it in without a mail path or without a label")
	errInAtARestore   = errors.New(askedAsItself + " lets it in, while no session gets in during a restore")
	// errPathNotTold is no reason to stay out: the broker could not say the path, and the program found it itself.
	errPathNotTold = errors.New("the broker's token names no mail path, and the program has found the path itself")
)

// signIn is what a session's program presents to the hub, and the path that its token names.
type signIn struct {
	token, nonce, signature string
	told                    sessionpath.Told
}

func (in signIn) request() natscallout.Request {
	return natscallout.Request{Received: time.Now(), Nonce: in.nonce, Token: in.token, Sig: in.signature}
}

// answers finds out whether the program answers as the broker does. It asks itself by the code that decides a question
// of the hub: once as the service by which it cuts connections, and once as a session of its own.
type answers struct {
	nats  config.NATSCallout
	paths natslogin.Paths
	// today and native are what the program decides by at the two sets of servers.
	today, native natscallout.Deps
	// trade gets a new token of lookSession, and signs in with it.
	trade func(context.Context) (signIn, error)
}

// newAnswers takes deps for the questions of a look, which are no sign-ins: they have no line in the log and count as no
// decision.
func newAnswers(nats config.NATSCallout, paths natslogin.Paths, deps natscallout.Deps, trade func(context.Context) (signIn, error)) *answers {
	quiet := func(deps natscallout.Deps) natscallout.Deps {
		deps.Program, deps.Metrics, deps.Log = "", nil, slog.New(slog.DiscardHandler)
		return deps
	}
	return &answers{nats: nats, paths: paths, today: quiet(deps), native: quiet(natslogin.OnNewServers(deps)), trade: trade}
}

// asService asks with the token by which the program signs in to cut connections. Where nothing is cut, the list names no
// such account, and the right answer is that refusal.
func (a *answers) asService(ctx context.Context) error {
	option, _ := natscred.ConnectionCut(natscred.ServiceFile(a.nats.ServiceTokenFile, natscred.ServiceTokenFileEnvVar))
	var options nats.Options
	if err := option(&options); err != nil {
		return err
	}
	user, token := options.UserInfo()
	decision, refused := natscallout.DecideWithin(ctx, a.today, a.nats.Services, natscallout.Request{Received: time.Now(), User: user, Password: token})
	cuts := a.nats.ServerNames != nil
	switch {
	case !cuts && refused != nil && refused.Label == natscallout.LabelServiceNotListed:
		return nil
	case refused != nil:
		return fmt.Errorf("%s refuses itself: %w", askedAsCut, refused)
	case !cuts:
		return errCutNotListed
	case decision.EndUnread:
		return errCutEndsUnread
	case !natsgrant.IsConnectionCut(decision.Grant):
		return errCutRights
	}
	return nil
}

// asSession asks with a new token of lookSession, whose rows it deletes first: a session that the login knows already is
// only read, and a program that cannot write would pass. errPathNotTold is its answer where all is right but the broker's
// token names no path.
func (a *answers) asSession(ctx context.Context) error {
	if err := errors.Join(a.paths.Lists.Forget(ctx, lookSession), a.paths.Store.Forget(ctx, lookSession)); err != nil {
		return err
	}
	in, err := a.trade(ctx)
	if err != nil {
		return fmt.Errorf("the broker gives the session %s no token: %w", lookSession, err)
	}
	restores := a.paths.Rules.Offer == sessionpath.Restoring
	told, introspect := in.told, a.today.Introspect
	untold := !restores && told.Path == "" && told.Problem == sessionpath.TryAgain
	if untold {
		if told, err = a.findPath(ctx, in.token); err != nil {
			return err
		}
		introspect = withPath(introspect, told)
	}
	deps, request := a.today, in.request()
	if a.onNewServersAlone(told.Path) {
		deps, request.ServerTags = a.native, []string{natslayout.StepTag(natslayout.StepNative)}
	}
	asked := fmt.Errorf("%w: no time was left to ask about the token", ciphertoken.ErrNoAnswer)
	deps.Introspect = func(ctx context.Context, token string) (answer oauthwire.Introspection, err error) {
		answer, err = introspect(ctx, token)
		asked = err
		return answer, err
	}
	decision, refused := natscallout.DecideWithin(ctx, deps, a.nats.Services, request)
	switch {
	case restores && refused != nil && refused.Label == natscallout.LabelPathTryAgain && refused.Cause == nil:
		return nil
	case refused != nil && refused.Label == natscallout.LabelBudget:
		return fmt.Errorf("%s refuses itself: %w", askedAsItself, errors.Join(refused, asked))
	case refused != nil:
		return fmt.Errorf("%s refuses itself: %w", askedAsItself, errors.Join(refused, refused.Cause))
	case restores:
		return errInAtARestore
	case !decision.Path.Known() || len(decision.Labels) == 0:
		return errNoPathOfItsOwn
	case untold:
		return errPathNotTold
	}
	return nil
}

// onNewServersAlone is whether a session on path gets in at the new servers and not at today's.
func (a *answers) onNewServersAlone(path sessionpath.Path) bool {
	return path == sessionpath.Native && a.nats.NativeURLs != nil && a.nats.PathsLetIn != nil && !slices.Contains(a.nats.PathsLetIn, path)
}

// findPath asks the login's tables what the broker would have asked them for the token.
func (a *answers) findPath(ctx context.Context, token string) (sessionpath.Told, error) {
	answer, err := a.today.Introspect(ctx, token)
	if err != nil {
		return sessionpath.Told{}, fmt.Errorf("the broker does not say whose token it gave: %w", err)
	}
	told, err := a.paths.Tell(ctx, sessionpath.TokenRequest{
		Session: lookSession, Holder: sessionpath.LoginOf(answer).Holder, Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native},
	})
	if err != nil {
		return sessionpath.Told{}, fmt.Errorf("the path of the session %s: %w", lookSession, err)
	}
	return told, nil
}

func withPath(introspect func(context.Context, string) (oauthwire.Introspection, error), told sessionpath.Told) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, err := introspect(ctx, token)
		answer.Path.Path, answer.Path.Problem = string(told.Path), string(told.Problem)
		return answer, err
	}
}

// brokerTrade trades the program's own token, in file, for one of lookSession, and signs in with it, both by the code of a
// session's program. The broker holds each proof against its public address, and the program calls it at inner.
func brokerTrade(public, inner, file string) func(context.Context) (signIn, error) {
	return func(ctx context.Context) (signIn, error) {
		address, err := url.Parse(inner)
		if err != nil {
			return signIn{}, err
		}
		key, err := proof.NewKey()
		if err != nil {
			return signIn{}, err
		}
		client, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(public), Key: key, Subject: cipherclient.NewProjectedToken(file), Session: lookSession,
			Paths: []string{string(sessionpath.Legacy), string(sessionpath.Native)}, HTTP: &http.Client{Transport: innerAddress{address}},
		})
		if err != nil {
			return signIn{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, tradeLimit)
		defer cancel()
		token, err := client.Token(ctx)
		if err != nil {
			return signIn{}, err
		}
		return signInOf(client, token)
	}
}

// signInOf signs as nats.go has a session's program sign: first the nonce, and then the token that was signed for.
func signInOf(client *cipherclient.Client, token *cipherclient.Token) (signIn, error) {
	option, _ := natscred.Session(client)
	var options nats.Options
	if err := option(&options); err != nil {
		return signIn{}, err
	}
	in := signIn{nonce: rand.Text(), told: sessionpath.Told{Path: sessionpath.Path(token.Path), Problem: sessionpath.Problem(token.PathProblem)}}
	signature, err := options.SignatureCB([]byte(in.nonce))
	if err != nil {
		return signIn{}, err
	}
	in.signature, in.token = base64.RawURLEncoding.EncodeToString(signature), options.TokenHandler()
	return in, nil
}

// innerAddress sends each request to the broker's address inside the cluster, whatever address its proof is signed for.
type innerAddress struct{ broker *url.URL }

func (i innerAddress) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.URL.Scheme, request.URL.Host, request.Host = i.broker.Scheme, i.broker.Host, ""
	return http.DefaultTransport.RoundTrip(request)
}
