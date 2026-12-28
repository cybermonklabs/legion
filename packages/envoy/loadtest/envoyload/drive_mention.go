package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

const (
	mentionDrive = "held_first_delivery_mention"

	mentionSend = "mention_send"
	eventCopy   = "event_copy"

	dispatchPrincipal = "system:serviceaccount:envoyload:dispatch"
	listenerAudience  = "envoyload-listener"
	identityLifetime  = 24 * time.Hour

	accountTokenFileSetting  = "ENVOY_ACCOUNT_TOKEN_FILE"
	oidcIssuerSetting        = "ENVOY_OIDC_ISSUER"
	oidcAudienceSetting      = "ENVOY_OIDC_AUDIENCE"
	oidcAccountsSetting      = "ENVOY_OIDC_ACCOUNTS"
	dispatchPrincipalSetting = "ENVOY_DISPATCH_PRINCIPAL"

	mentionStopWait = 2*driveProgramStopWait + 30*time.Second
)

var identitySettings = []string{accountTokenFileSetting, oidcIssuerSetting, oidcAudienceSetting, oidcAccountsSetting, dispatchPrincipalSetting}

// DriveProgram is one program that a drive acted on: its process, the build it ran at, and whether
// the drive started it for itself (Own) or acted on the one of the run's own that carries the load.
type DriveProgram struct {
	Program    string `json:"program"`
	InstanceID string `json:"instance_id"`
	Build      string `json:"build"`
	Own        bool   `json:"own"`
}

type issuerSetup struct{ cleanups []func() }

type issuerFailure struct{ error }

func (*issuerSetup) Helper() {}

func (*issuerSetup) Fatalf(format string, args ...any) {
	panic(issuerFailure{fmt.Errorf(format, args...)})
}

func (s *issuerSetup) Cleanup(cleanup func()) { s.cleanups = append(s.cleanups, cleanup) }

func (s *issuerSetup) stop() {
	for _, cleanup := range slices.Backward(s.cleanups) {
		cleanup()
	}
}

func (w *loadWorkload) startDispatchIdentity() (stop func(), err error) {
	setup := &issuerSetup{}
	if !slices.ContainsFunc(w.oc.Run.Phases, func(p EffectivePhase) bool {
		return slices.ContainsFunc(p.Events, func(e ScheduledEvent) bool { return e.Name == mentionDrive })
	}) {
		return setup.stop, nil
	}
	defer func() {
		if failed := recover(); failed != nil {
			failure, ok := failed.(issuerFailure)
			if !ok {
				panic(failed)
			}
			err = fmt.Errorf("start the issuer of Dispatch's identity: %w", failure.error)
		}
		if err != nil {
			setup.stop()
		}
	}()
	issuer := oidctest.New(setup)
	claims := issuer.Claims(dispatchPrincipal, listenerAudience)
	claims["exp"] = time.Now().Add(identityLifetime).Unix()
	token := issuer.Mint(setup, issuer.PublishKey(setup, "envoyload"), claims)
	file := filepath.Join(w.oc.WorkDir, "dispatch-listener-token")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		return nil, err
	}
	w.identity = map[string]map[string]string{
		programDispatch: {accountTokenFileSetting: file},
		programListener: {
			oidcIssuerSetting: issuer.URL(), oidcAudienceSetting: listenerAudience,
			oidcAccountsSetting: dispatchPrincipal, dispatchPrincipalSetting: dispatchPrincipal,
		},
	}
	return setup.stop, nil
}

type mentionPair struct {
	dispatch DriveProgram
	listener DriveProgram
	base     string
	user     string
	client   *listenerclient.Client
	stop     func(context.Context) error
}

func (w *loadWorkload) mentionPair(ctx context.Context, e *EventContext, target string) (*mentionPair, error) {
	if slices.ContainsFunc(w.oc.Run.Builds, func(b BuildSpec) bool { return b.Drive == mentionDrive }) {
		return w.startMentionPair(ctx, e, target)
	}
	pair := &mentionPair{stop: func(context.Context) error { return nil }}
	for _, program := range w.oc.Run.Run.Programs {
		if len(program.Generations) == 0 || program.Edge {
			continue
		}
		generation := program.Generations[0]
		build, _ := buildFor(w.oc.Run.Builds, program.Program, "")
		named := DriveProgram{Program: program.Program, InstanceID: generation.InstanceID, Build: build.revision()}
		switch {
		case program.Program == programDispatch && pair.base == "":
			pair.dispatch, pair.base, pair.user = named, "http://"+generation.Address, generation.NATSUser
		case program.Program == programListener && pair.listener.Program == "":
			pair.listener = named
		}
	}
	if pair.base == "" {
		return nil, errors.New("the run serves no Dispatch")
	}
	return pair, nil
}

func (w *loadWorkload) startMentionPair(ctx context.Context, e *EventContext, target string) (pair *mentionPair, err error) {
	name := w.driveMark("mention")
	listenerUser, err := NewWebhookListenerGenerationUser(name+"-listener", name+"-listener", w.secret)
	if err != nil {
		return nil, err
	}
	dispatchUser, err := NewDispatchGenerationUser(name+"-dispatch", name+"-dispatch", w.secret)
	if err != nil {
		return nil, err
	}
	listenerUser.Measured, dispatchUser.Measured = false, false

	var stops []func(context.Context) error
	stop := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mentionStopWait)
		defer cancel()
		var errs []error
		for _, stop := range slices.Backward(stops) {
			errs = append(errs, stop(ctx))
		}
		return errors.Join(errs...)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, stop(ctx))
		}
	}()

	const plainInboxes = nats.InboxPrefix + ">"
	next := w.auth.clone()
	driven := func(u AuthUserSpec) bool { return u.Program == ProgramSession && u.InstanceID == target }
	i := slices.IndexFunc(next.Users, driven)
	if i < 0 {
		return nil, fmt.Errorf("the authorization has no user of session %s", target)
	}
	next.Users[i].Permissions.Publish = append(next.Users[i].Permissions.Publish, plainInboxes)
	next.Users = append(next.Users, listenerUser, dispatchUser)
	if err := w.applyAuth(ctx, e, next); err != nil {
		return nil, fmt.Errorf("add the users of the drive's programs: %w", err)
	}
	stops = append(stops, func(ctx context.Context) error {
		without := w.auth.clone()
		without.Users = slices.DeleteFunc(without.Users, func(u AuthUserSpec) bool { return u.Name == listenerUser.Name || u.Name == dispatchUser.Name })
		if i := slices.IndexFunc(without.Users, driven); i >= 0 {
			granted := &without.Users[i].Permissions
			granted.Publish = slices.DeleteFunc(granted.Publish, func(subject string) bool { return subject == plainInboxes })
		}
		return w.applyAuth(ctx, e, without)
	})

	start := func(program string, user AuthUserSpec, resources map[string]string) (address string, named DriveProgram, err error) {
		if address, err = freeLoopbackAddress(); err != nil {
			return "", named, err
		}
		settings := maps.Clone(resources)
		maps.Copy(settings, w.identity[program])
		child, err := w.startDriveProgram(ctx, mentionDrive, program, RunGeneration{
			InstanceID: user.InstanceID, Address: address, InboxPrefix: defaultInboxPrefix, NATSUser: user.Name,
		}, settings)
		if child != nil {
			stops = append(stops, func(ctx context.Context) error { return w.stopDriveProgram(ctx, child) })
		}
		if err != nil {
			return "", named, fmt.Errorf("start the drive's %s: %w", program, err)
		}
		build, _ := buildFor(w.oc.Run.Builds, program, mentionDrive)
		return "http://" + address, DriveProgram{Program: program, InstanceID: user.InstanceID, Build: build.revision(), Own: true}, nil
	}

	pair = &mentionPair{user: dispatchUser.Name, stop: stop}
	stops = append(stops, func(ctx context.Context) error {
		if err := w.js.DeleteConsumer(ctx, bus.Stream, bus.ListenerDurable(listenerUser.MachineID)); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			return err
		}
		return nil
	})
	listener, named, err := start(programListener, listenerUser, map[string]string{})
	if err != nil {
		return nil, err
	}
	pair.listener, pair.client = named, &listenerclient.Client{URL: listener, Token: w.apiToken, HTTP: w.opts.HTTP}

	dsn, drop, err := w.createDriveDatabase(ctx)
	if err != nil {
		return nil, fmt.Errorf("make the database of the drive's Dispatch: %w", err)
	}
	stops = append(stops, drop)
	if pair.base, pair.dispatch, err = start(programDispatch, dispatchUser, map[string]string{"DATABASE_URL": dsn, "ENVOY_URL": listener}); err != nil {
		return nil, err
	}
	if _, _, err := w.call(ctx, http.MethodPost, pair.base+"/api/v1/projects", map[string]string{"key": workloadProject, "name": "Load workload"}); err != nil {
		return nil, fmt.Errorf("create project %s at the drive's Dispatch: %w", workloadProject, err)
	}
	return pair, nil
}

func (w *loadWorkload) createDriveDatabase(ctx context.Context) (dsn string, drop func(context.Context) error, err error) {
	address, err := url.Parse(w.dsn)
	if err != nil {
		return "", nil, err
	}
	name := fmt.Sprintf("envoyload_mention_%d_%d", os.Getpid(), time.Now().UnixNano())
	statement := func(ctx context.Context, statement string) error {
		server, err := pgx.Connect(ctx, w.dsn)
		if err != nil {
			return err
		}
		_, err = server.Exec(ctx, statement)
		return errors.Join(err, server.Close(ctx))
	}
	identifier := pgx.Identifier{name}.Sanitize()
	if err := statement(ctx, "create database "+identifier); err != nil {
		return "", nil, err
	}
	address.Path = "/" + name
	return address.String(), func(ctx context.Context) error {
		return statement(ctx, "drop database "+identifier+" with (force)")
	}, nil
}

func mentionProgramIssues(at string, d jvDrive, builds []BuildSpec) []string {
	var issues issueList
	programs, programsErr := driveReadAs[[]DriveProgram](d, "programs")
	copies, copiesErr := driveReadAs[[]DriveMessage](d, "stored_mention")
	if err := errors.Join(programsErr, copiesErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	for _, name := range driveStarts[mentionDrive] {
		i := slices.IndexFunc(programs, func(p DriveProgram) bool { return p.Program == name })
		if i < 0 || programs[i].InstanceID == "" || programs[i].Build == "" {
			issues.addf("%s names no %s that it acted on, with its build", at, name)
			continue
		}
		program := programs[i]
		for _, build := range builds {
			if own := build.revision(); build.Drive == mentionDrive && build.Program == name && (!program.Own || program.Build != own) {
				issues.addf("%s acted on %s %s at %s, not on one of its own at %s, which its run gives it", at, name, program.InstanceID, program.Build, own)
			}
		}
		if name != programDispatch {
			continue
		}
		if program.Build != d.Build {
			issues.addf("%s names build %s, and the Dispatch it acted on ran at %s", at, d.Build, program.Build)
		}
		for _, copy := range copies {
			switch {
			case copy.Path != mentionSend:
				issues.addf("%s's session received the mention as %q, not by Dispatch's own send of it (%s)", at, copy.Path, mentionSend)
			case copy.Sender != program.InstanceID:
				issues.addf("%s's session received a mention that %q sent, not the Dispatch it acted on, %s", at, copy.Sender, program.InstanceID)
			}
		}
	}
	return issues
}
