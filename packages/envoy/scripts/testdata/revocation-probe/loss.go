package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/fixturesession"
	"github.com/sjawhar/envoy/internal/lossdispatchtest"
)

const (
	accessAccount    = "system:serviceaccount:revocation:broker"
	listenerAccount  = "system:serviceaccount:revocation:listener"
	dispatchAudience = "revocation-dispatch"
	listenerAudience = "revocation-listener"
	lossOwner        = "owner@example.com"
	// lossUnaffected is the part whose person loses nothing.
	lossUnaffected = "unaffected"

	serverStart = 3 * time.Minute
	// lossApart keeps two losses of a phase out of one note.
	lossApart = 4 * time.Second
	// lossAfterRefusal keeps the refused requests of three people under ciphertoken.DefaultAddressLimit,
	// five a second: past it a server answers 429 to every token from the probe's address.
	lossAfterRefusal = time.Second
	// lossSession is a session without a project, so the listener shows it to each caller.
	lossSession = "revocation-loss-shown"
	// lossWatched is how long after its loss a token is still sent.
	lossWatched = revocationBound + 3*time.Second
)

var (
	lossParts = []string{"removed", "private", "limited"}
	// lossRoutes are a read of each server that names no project and that a limited member may use.
	// Dispatch refuses any other request by its own lists at once, so such a request does not show how long
	// the token itself is taken.
	lossRoutes = map[string]string{"dispatch": "/api/v1/whoami", "listener": "/v1/registry/" + lossSession + "?view=registration"}
)

func lossRows() []string {
	var rows []string
	for _, phase := range tenfoldPhases {
		for _, part := range append([]string{lossUnaffected}, lossParts...) {
			for route := range lossRoutes {
				rows = append(rows, lossRow(phase, part, route))
			}
		}
	}
	return rows
}

func lossRow(phase, part, route string) string { return "loss." + phase + "." + part + "." + route }

// lossWorld is the real Dispatch and the real listener of loss mode, and the people who lose access there.
type lossWorld struct {
	o       options
	iss     *issuer
	ports   map[string]*net.TCPListener
	origins map[string]string
	pool    *pgxpool.Pool
	access  *lossdispatchtest.Dispatch
	samples []*lossSample
}

// lossSample is one person of one phase, with a token for one project, and the time just before the
// commit of their loss.
type lossSample struct {
	phase, part, person, project string

	key    *ecdsa.PrivateKey
	token  string
	probes map[string]*prober
	at     time.Time
	err    error
}

// newLossWorld takes the servers' ports, since the brokers' settings name Dispatch before it runs.
func newLossWorld(o options, iss *issuer) (*lossWorld, error) {
	w := &lossWorld{o: o, iss: iss, ports: map[string]*net.TCPListener{}, origins: map[string]string{}}
	for server := range lossRoutes {
		port, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, fmt.Errorf("take a port for %s: %w", server, err)
		}
		w.ports[server], w.origins[server] = port, "http://"+port.Addr().String()
	}
	return w, nil
}

func (w *lossWorld) brokerSettings() ([]string, error) {
	file, err := writeSecret(w.o.dir, "access-token", w.iss.mint(accessAccount, dispatchAudience, ""))
	return []string{
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount + " listener=" + listenerAccount,
		"BROKER_PROJECT_ACCESS_URL=" + w.origins["dispatch"],
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + file,
		"BROKER_MACHINE_LOGIN_URL=" + w.origins["dispatch"] + "/credentials/machine",
	}, err
}

// start runs both servers. Dispatch uses broker a and the listener broker b, so a note that a takes has to
// end what b answers.
func (w *lossWorld) start(ctx context.Context, a, b *broker) error {
	natsURL, err := startNATS(filepath.Join(w.o.dir, "nats"))
	if err != nil {
		return err
	}
	if err := holdSession(ctx, natsURL); err != nil {
		return err
	}
	dispatchToken, err := writeSecret(w.o.dir, "dispatch-token", w.iss.mint(apiAccount, brokerAudience, ""))
	if err != nil {
		return err
	}
	listenerToken, err := writeSecret(w.o.dir, "listener-token", w.iss.mint(listenerAccount, brokerAudience, ""))
	if err != nil {
		return err
	}
	dashboard := filepath.Join(w.o.dir, "no-dashboard")
	if err := os.Mkdir(dashboard, 0o700); err != nil {
		return err
	}
	apiToken := randomText(24)
	if err := w.serve(ctx, "listener", w.o.listenerBinary, "/readyz",
		"ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_PUBLIC_URL="+w.origins["listener"],
		"ENVOY_API_TOKEN="+apiToken, "ENVOY_MACHINE_ID=revocation-listener", "NATS_URLS="+natsURL,
		"ENVOY_OIDC_ISSUER="+w.iss.stand.URL(), "ENVOY_OIDC_AUDIENCE="+listenerAudience, "ENVOY_DISPATCH_PRINCIPAL="+apiAccount,
		"ENVOY_AGENT_SECRETS_URL="+b.base, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+listenerToken,
	); err != nil {
		return err
	}
	if err := w.serve(ctx, "dispatch", w.o.dispatchBinary, "/api/v1",
		"DATABASE_URL="+w.o.dispatchURL, "DISPATCH_LISTEN_FD=3", "DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_SERVER_URL="+w.origins["dispatch"],
		"DISPATCH_IDENTITY=cookie", "DISPATCH_AGENT_TOKEN="+randomText(24), "DISPATCH_WEB_DIST="+dashboard,
		"ENVOY_URL="+w.origins["listener"], "ENVOY_TOKEN="+apiToken, "ENVOY_MACHINE_ID=revocation-dispatch", "NATS_URLS="+natsURL,
		"DISPATCH_OIDC_ISSUER="+w.iss.stand.URL(), "DISPATCH_OIDC_AUDIENCE="+dispatchAudience,
		"DISPATCH_OIDC_ACCOUNTS="+accessAccount, "DISPATCH_ACCESS_ACCOUNTS="+accessAccount,
		"DISPATCH_AGENT_SECRETS_URL="+a.base, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+dispatchToken,
	); err != nil {
		return err
	}
	if w.pool, err = pgxpool.New(ctx, w.o.dispatchURL); err != nil {
		return fmt.Errorf("open Dispatch's database: %w", err)
	}
	standTB{}.Cleanup(w.pool.Close)
	w.access = lossdispatchtest.On(standTB{}, w.o.lossBinary, w.o.dispatchURL)
	return nil
}

func startNATS(dir string) (string, error) {
	server, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT,
		JetStream: true, StoreDir: dir, NoLog: true, NoSigs: true})
	if err != nil {
		return "", fmt.Errorf("make the NATS server: %w", err)
	}
	go server.Start()
	standTB{}.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
	})
	if !server.ReadyForConnections(30 * time.Second) {
		return "", errors.New("the NATS server took no connection within 30 s")
	}
	conn, err := nats.Connect(server.ClientURL())
	if err != nil {
		return "", fmt.Errorf("reach the NATS server: %w", err)
	}
	defer conn.Close()
	if err := bustest.Provision(conn, 1); err != nil {
		return "", err
	}
	return server.ClientURL(), bustest.ProvisionNative(context.Background(), conn, 1)
}

// holdSession keeps lossSession on the server until ctx ends.
func holdSession(ctx context.Context, url string) error {
	conn, err := nats.Connect(url)
	if err != nil {
		return fmt.Errorf("reach the NATS server: %w", err)
	}
	standTB{}.Cleanup(conn.Close)
	session := fixturesession.New(lossSession)
	if err := errors.Join(session.List(ctx, conn), session.Beat(ctx, conn)); err != nil {
		return err
	}
	go func() {
		for pause(ctx, fixturesession.BeatEvery) {
			_ = session.Beat(ctx, conn)
		}
	}()
	return nil
}

// serve runs a server on the port that is held for it, until the probe's end, and waits until it answers
// 200 at ready.
func (w *lossWorld) serve(ctx context.Context, name, binary, ready string, settings ...string) error {
	home, logPath := filepath.Join(w.o.dir, name+"-home"), filepath.Join(w.o.dir, name+".log")
	if err := os.Mkdir(home, 0o700); err != nil {
		return err
	}
	socket, err := w.ports[name].File()
	if err != nil {
		return err
	}
	defer socket.Close()
	log, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	command := exec.Command(binary)
	command.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, settings...)
	command.ExtraFiles, command.Stdout, command.Stderr = []*os.File{socket}, log, log
	if err := command.Start(); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	_ = w.ports[name].Close()
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	standTB{}.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-exited
		}
	})
	running := true
	answered := until(ctx, serverStart, 250*time.Millisecond, func() bool {
		select {
		case <-exited:
			running = false
			return true
		default:
		}
		status, err := getStatus(ctx, w.origins[name]+ready, nil)
		return err == nil && status == http.StatusOK
	})
	if !answered || !running {
		return fmt.Errorf("%s did not answer 200 at %s within %s, or ended first; see %s", name, ready, serverStart, logPath)
	}
	return nil
}

var routeClient = &http.Client{Timeout: 5 * time.Second}

func getStatus(ctx context.Context, url string, header http.Header) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	request.Header = header
	answer, err := routeClient.Do(request)
	if err != nil {
		return 0, err
	}
	return answer.StatusCode, answer.Body.Close()
}

// addPeople makes the load's project and each phase's people, and signs each of them in at b for one
// project of their own.
func (w *lossWorld) addPeople(ctx context.Context, b *broker, apiToken string) error {
	w.access.AddPeople(standTB{}, ada, lossOwner)
	w.access.AddProject(standTB{}, project, ada)
	for _, phase := range tenfoldPhases {
		for _, part := range append([]string{lossUnaffected}, lossParts...) {
			s := &lossSample{phase: phase, part: part, person: part + "-" + phase + "@example.com",
				project: "LOSS" + strconv.Itoa(len(w.samples)), probes: map[string]*prober{}}
			w.samples = append(w.samples, s)
			w.access.AddPeople(standTB{}, s.person)
			w.access.AddProject(standTB{}, s.project, lossOwner)
			if part == "removed" {
				w.access.AddPerson(standTB{}, s.project, s.person)
				w.access.MakePrivate(standTB{}, s.project)
			}
		}
	}
	// The note of a project that turned private ends the tokens of before, so each token comes after it.
	left := -1
	if !until(ctx, time.Minute, 100*time.Millisecond, func() bool {
		return w.pool.QueryRow(ctx, "select count(*) from access_losses").Scan(&left) == nil && left == 0
	}) {
		return fmt.Errorf("Dispatch told the broker of no loss within a minute: %d notes are left", left)
	}
	for _, s := range w.samples {
		if err := s.signIn(ctx, b, apiToken); err != nil {
			return fmt.Errorf("sign %s in for %s: %w", s.person, s.project, err)
		}
		for route, path := range lossRoutes {
			s.probes[route] = routeProbe(w.origins[route]+path, s.key, s.token)
		}
	}
	return nil
}

// signIn is a machine login of the person, and its trade for a session's token with the project.
func (s *lossSample) signIn(ctx context.Context, b *broker, apiToken string) error {
	name, _, _ := strings.Cut(s.person, "@")
	login, err := b.authorize(ctx, s.person, name)
	if err != nil {
		return err
	}
	if err := b.approveLogin(ctx, login, s.person, apiToken); err != nil {
		return err
	}
	machine, _, err := b.redeem(ctx, login)
	if err != nil {
		return err
	}
	form := exchangeForm(machine, "revocation-loss-"+name)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeAccessToken)
	form.Set(oauthwire.FormProjects, s.project)
	s.key = login.key
	s.token, err = b.exchange(ctx, s.key, form, "")
	return err
}

// routeProbe is a prober of a server's route: a pass is 200, and any other answer is its status in words.
func routeProbe(url string, key *ecdsa.PrivateKey, token string) *prober {
	proven, _, _ := strings.Cut(url, "?")
	return &prober{afterRefusal: lossAfterRefusal, decide: func(ctx context.Context) (bool, string) {
		signed, err := dpopproof.Sign(key, http.MethodGet, proven, "", dpopproof.TokenHash(token))
		if err != nil {
			return false, err.Error()
		}
		status, err := getStatus(ctx, url, http.Header{"Authorization": {"DPoP " + token}, "Dpop": {signed}})
		if err != nil {
			return false, err.Error()
		}
		return status == http.StatusOK, strconv.Itoa(status)
	}}
}

// lose runs one phase's losses beside the load, and sends each person's token to both routes from the
// phase's start until lossWatched after the last loss.
func (w *lossWorld) lose(ctx context.Context, phase *phaseStats) {
	if !pause(ctx, time.Until(phase.start)) {
		return
	}
	probeCtx, stop := context.WithCancel(ctx)
	defer stop()
	var running sync.WaitGroup
	losses := 0
	for _, s := range w.samples {
		if s.phase != phase.name {
			continue
		}
		for _, probe := range s.probes {
			running.Add(1)
			go probe.run(probeCtx, &running)
		}
		if s.part == lossUnaffected {
			continue
		}
		at := phase.start.Add(tenfoldArmAfter + time.Duration(losses)*lossApart)
		losses++
		running.Go(func() {
			if !pause(probeCtx, time.Until(at)) {
				return
			}
			s.err = guarded(func() error {
				switch s.part {
				case "removed":
					s.at = w.access.RemovePerson(standTB{}, s.project, s.person)
				case "private":
					s.at = w.access.MakePrivate(standTB{}, s.project)
				case "limited":
					s.at = w.access.Limit(standTB{}, s.person)
				}
				return nil
			})
		})
	}
	pause(ctx, time.Until(phase.start.Add(tenfoldArmAfter+time.Duration(losses-1)*lossApart+lossWatched)))
	stop()
	running.Wait()
}

func (w *lossWorld) report(rep *report) {
	for _, s := range w.samples {
		for route, probe := range s.probes {
			seen := probe.decisions()
			if s.part == lossUnaffected {
				refused := slices.DeleteFunc(slices.Clone(seen), func(d decision) bool { return d.admitted })
				rep.check(lossRow(s.phase, s.part, route), len(seen) > 0 && len(refused) == 0,
					"a token of a person who lost nothing, sent every 100 ms in the same time, passes each time",
					fmt.Sprintf("%d requests, %d refused%s", len(seen), len(refused), firstWhy(refused)), nil)
				continue
			}
			last, wrong := lossJudged(seen, s.at)
			if s.err != nil {
				wrong = append(wrong, "the loss failed: "+s.err.Error())
			}
			observed := fmt.Sprintf("the last request passed %.3f s after the commit, of %d requests", last.Seconds(), len(seen))
			if len(wrong) > 0 {
				observed = strings.Join(wrong, "; ") + "; " + observed
			}
			rep.check(lossRow(s.phase, s.part, route), len(wrong) == 0,
				fmt.Sprintf("the token, sent every 100 ms and after a refusal every second, passes until the loss, passes last at most %s after its commit, and is 401 from then on", revocationBound),
				observed, map[string]any{"commit": s.at.UTC().Format(time.RFC3339Nano), "last_pass_seconds": seconds(last), "requests": len(seen)})
		}
	}
}

func firstWhy(refused []decision) string {
	if len(refused) == 0 {
		return ""
	}
	return ", the first with " + refused[0].why
}

// lossJudged is how long after the commit at the last request passed, and each way in which the answers
// fail their row, in words.
func lossJudged(seen []decision, at time.Time) (last time.Duration, wrong []string) {
	if at.IsZero() {
		return 0, []string{"the loss was never committed"}
	}
	var before, after, refusedBefore, failed []decision
	for _, d := range seen {
		if d.admitted {
			last = d.decided.Sub(at)
		} else if d.why != strconv.Itoa(http.StatusUnauthorized) {
			failed = append(failed, d)
		}
		switch {
		case !d.decided.Before(at):
			after = append(after, d)
		case d.admitted:
			before = append(before, d)
		default:
			refusedBefore = append(refusedBefore, d)
		}
	}
	if len(before) == 0 || len(refusedBefore) > 0 {
		wrong = append(wrong, fmt.Sprintf("%d requests passed before the loss and %d did not%s", len(before), len(refusedBefore), firstWhy(refusedBefore)))
	}
	if last > revocationBound {
		wrong = append(wrong, fmt.Sprintf("a request passed later than %s after the commit", revocationBound))
	}
	if len(failed) > 0 {
		wrong = append(wrong, fmt.Sprintf("%d requests got neither 200 nor 401%s", len(failed), firstWhy(failed)))
	}
	if len(after) == 0 || after[len(after)-1].started.Sub(at) < revocationBound {
		wrong = append(wrong, fmt.Sprintf("no request was sent %s after the commit or later", revocationBound))
	}
	return last, wrong
}
