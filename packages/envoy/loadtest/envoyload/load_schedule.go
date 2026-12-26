package envoyload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// The kinds of a load action, as a step's record names them (StepLoad.Lag, LoadError.Action). A
// service durable's fetches are a kind of their own, fetchKind.
const (
	actionRegistration = "registration"
	actionChurn        = "churn"
	actionMessage      = "message"
	actionRoleSend     = "role_send"
	actionWebhook      = "webhook"
	actionQuestionMap  = "question_map"
)

func serviceDurableName(n int) string { return fmt.Sprintf("load-service-%d", n) }

// fetchKind names a service durable's fetches, as the kind of the action and as its axis.
func fetchKind(durable string) string { return "fetches/" + durable }

// ScheduleRunOptions supplies only the operations outside Sessions. A schedule
// naming one of these operations without its executor fails rather than omits it.
type ScheduleRunOptions struct {
	Events           *EventContext
	Webhook          func(context.Context, ProfileWebhook) error
	QuestionMap      func(context.Context) error
	BindRole         func(context.Context, string, string) error
	message          func(context.Context, ProfileMessage, resolvedPublication) error
	profileKeep      func(context.Context, int) error
	profileConnected func(context.Context, peakRoleRequest) error
	profileDrain     func(context.Context) error
	// Fetch makes one fetch of a service durable.
	Fetch func(ctx context.Context, durable int) error
	// RoleHolder is the session that holds a role now; nil takes the schedule's own bindings.
	RoleHolder       func(role string) string
	StartConcurrency int
	BeforeClock      func(context.Context) error
	ScheduleStarted  func(time.Time)
	// ScheduleEnded is called once the schedule's duration has passed and its last event has ended,
	// while the load actions that started before may still be waiting for their answers.
	ScheduleEnded func(time.Time)
	Acts          []ScheduleAct
	// Kept, where it is not nil, takes how the load kept the schedule, whatever ended it.
	Kept *ScheduleKept
}

// ScheduleAct is one operation a caller adds to a schedule: Run runs at the offset At, in the
// events' lane.
type ScheduleAct struct {
	At  time.Duration
	Run func(context.Context) error
}

// ScheduleKept is how a step's load kept its schedule, and each error of it the step went on after.
type ScheduleKept struct {
	Errors  []LoadError
	start   time.Time
	actions []loadAction
	timings []loadTiming
}

type laneEvent struct {
	at  time.Duration
	run func(context.Context) error
}

// RunScheduleOnSessions starts the schedule's sessions and binds its roles, then runs its load and
// its events beside each other, each action and each event from its own offset on. A load action
// waits for no earlier one but its session's own (loadLane). The events, and the acts a caller
// adds, run one after another. The first error of either ends both, but a load action that the
// system refused, or whose failure an event explains, ends nothing (EventContext.refused): the load
// measures where the system begins to refuse. The seed has already resolved every draw in
// BuildSchedule.
func RunScheduleOnSessions(ctx context.Context, sched Schedule, sessions Sessions, events []ScheduledEvent, options ...ScheduleRunOptions) ([]EventRecord, error) {
	var opts ScheduleRunOptions
	if len(options) > 1 {
		return nil, errors.New("schedule: more than one options value")
	}
	if len(options) == 1 {
		opts = options[0]
	}
	e := opts.Events
	if e == nil {
		e = &EventContext{}
	}
	e.Sessions = sessions
	if sessions == nil {
		return nil, errors.New("schedule: no sessions driver")
	}
	if sched.Seed == 0 || sched.Duration <= 0 {
		return nil, errors.New("schedule: seed and duration are required")
	}
	if err := sched.validatePhysical(); err != nil {
		return nil, err
	}
	if opts.message == nil {
		for _, publication := range sched.resolved.messages {
			if publication.sender == "" {
				return nil, errors.New("physical schedule: harness publication requires its message executor")
			}
		}
		for _, publication := range sched.resolved.roleSends {
			if publication.sender == "" {
				return nil, errors.New("physical schedule: harness role send requires its message executor")
			}
		}
	}
	if len(sched.resolved.serviceFilters) > 0 && opts.Fetch == nil {
		return nil, errors.New("schedule: no service-durable executor")
	}
	replicas := e.liveReplicas()
	if len(replicas) == 0 {
		return nil, errors.New("schedule: no session assignment replicas")
	}
	if len(sched.Roles) > 0 && opts.BindRole == nil {
		return nil, errors.New("schedule: roles need a role-binding executor")
	}
	specs := make([]SessionSpec, len(sched.Sessions))
	for i, session := range sched.Sessions {
		specs[i] = SessionSpec{ID: scheduleSessionID(session.ID), Listener: replicas[i%len(replicas)].InstanceID, Policy: AnswerPolicy{Settles: true},
			RegistrationInterval: session.RegistrationInterval, Topics: sched.resolved.sessionTopics[session.ID]}
	}
	if err := runBounded(ctx, len(specs), opts.StartConcurrency, func(i int) error {
		if err := sessions.StartSession(ctx, specs[i]); err != nil {
			return err
		}
		specs[i] = placedSpec(sessions, specs[i])
		return nil
	}); err != nil {
		return nil, err
	}
	e.setSpecs(append(e.SessionSpecs, specs...))
	if err := runBounded(ctx, len(sched.Roles), opts.StartConcurrency, func(i int) error {
		role := sched.Roles[i]
		return opts.BindRole(ctx, scheduleRoleID(role.ID), scheduleSessionID(role.Session))
	}); err != nil {
		return nil, err
	}
	actions := loadActions(e, sched, opts)
	var records []EventRecord
	var timed []laneEvent
	for _, event := range events {
		timed = append(timed, laneEvent{event.At, func(ctx context.Context) error {
			e.takeSpecs()
			e.load.event, e.load.record = event, len(records)
			record, err := RunEvent(ctx, e, event)
			records = append(records, record)
			return err
		}})
	}
	for _, act := range opts.Acts {
		if act.Run == nil {
			return nil, errors.New("schedule: an act has nothing to run")
		}
		timed = append(timed, laneEvent{act.At, act.Run})
	}
	outside := func(at time.Duration) bool { return at < 0 || at >= sched.Duration }
	if slices.ContainsFunc(actions, func(a loadAction) bool { return outside(a.at) }) || slices.ContainsFunc(timed, func(t laneEvent) bool { return outside(t.at) }) {
		return nil, errors.New("schedule: operation outside duration")
	}
	slices.SortStableFunc(actions, func(a, b loadAction) int { return cmp.Compare(a.at, b.at) })
	slices.SortStableFunc(timed, func(a, b laneEvent) int { return cmp.Compare(a.at, b.at) })
	if opts.BeforeClock != nil {
		if err := opts.BeforeClock(ctx); err != nil {
			return nil, err
		}
	}
	err := e.runLanes(ctx, sched.Duration, actions, timed, opts)
	loadErrors, counts := e.load.outages.kept()
	for i, byAction := range counts {
		if records[i].Fields == nil {
			records[i].Fields = map[string]any{}
		}
		records[i].Fields["load_errors"] = byAction
		if reloads := e.load.reloads[i]; len(reloads) > 0 {
			records[i].Fields["harness_reloads"] = reloads
		}
	}
	if opts.Kept != nil {
		opts.Kept.Errors = loadErrors
	}
	return records, err
}

// runLanes runs a step's load and its events beside each other from now on, and answers the first
// error of either once both have ended.
func (e *EventContext) runLanes(ctx context.Context, duration time.Duration, actions []loadAction, events []laneEvent, opts ScheduleRunOptions) error {
	lane := newLoadLane(e.now, e.sleep, maxOutstandingActions)
	e.load.lane = lane
	defer func() { e.load.lane = nil }()
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	start := e.now()
	if opts.ScheduleStarted != nil {
		opts.ScheduleStarted(start.UTC())
	}
	var eventLane sync.WaitGroup
	eventLane.Go(func() {
		for _, event := range events {
			if e.sleep(runCtx, start.Add(event.at).Sub(e.now())) != nil {
				return
			}
			if err := event.run(runCtx); err != nil {
				cancel(err)
				return
			}
		}
		if e.sleep(runCtx, start.Add(duration).Sub(e.now())) == nil && opts.ScheduleEnded != nil {
			opts.ScheduleEnded(e.now().UTC())
		}
	})
	if err := lane.run(runCtx, start, duration, actions); err != nil {
		cancel(err)
	}
	eventLane.Wait()
	if opts.Kept != nil {
		opts.Kept.start, opts.Kept.actions, opts.Kept.timings = start, actions, lane.timings
	}
	return context.Cause(runCtx)
}

// loadActions is the schedule's load, each operation with what it adds to the profile's axes. A
// send waits while its session, its role's holder or its sender is stopped and started again.
func loadActions(e *EventContext, sched Schedule, opts ScheduleRunOptions) []loadAction {
	holder := opts.RoleHolder
	if holder == nil {
		bound := make(map[string]string, len(sched.Roles))
		for _, role := range sched.Roles {
			bound[scheduleRoleID(role.ID)] = scheduleSessionID(role.Session)
		}
		holder = func(role string) string { return bound[role] }
	}
	sendMessage := func(ctx context.Context, i int, message ProfileMessage, publication resolvedPublication) error {
		text := fmt.Sprintf("load seed=%d message=%d family=%s", sched.Seed, i, message.Family)
		sender := publication.sender
		if sender == "" {
			return errors.New("physical schedule: harness publication requires its message executor")
		}
		switch publication.path {
		case publicationTopic:
			return e.sending(ctx, func(ctx context.Context) error {
				return e.Sessions.PublishTopic(ctx, sender, publication.subject, text)
			}, sender)
		case publicationDirect:
			return e.sending(ctx, func(ctx context.Context) error {
				return e.Sessions.SendDirect(ctx, sender, publication.target, text)
			}, sender, publication.target)
		case publicationRole:
			return e.sending(ctx, func(ctx context.Context) error {
				return e.Sessions.SendRole(ctx, sender, publication.target, text)
			}, sender, holder(publication.target))
		default:
			return errors.New("physical schedule: unknown publication path")
		}
	}
	effects := map[publicationCause][]axisLoad{}
	if sched.resolved.profile != nil {
		for i, publication := range sched.resolved.messages {
			if publication.cause.kind == causeSelf || publication.cause.kind == causePeriodic {
				continue
			}
			effects[publication.cause] = append(effects[publication.cause], messageLoad(sched.Messages[i], publication)...)
		}
	}
	withEffects := func(axes []axisLoad, kind causeKind, index int) []axisLoad {
		return append(axes, effects[publicationCause{kind: kind, index: index}]...)
	}
	var actions []loadAction
	add := func(action loadAction) {
		run, session := action.run, ""
		if action.kind == actionRegistration || action.kind == actionChurn {
			session = action.turn
		}
		action.run = func(ctx context.Context) error {
			began := e.now()
			err := run(ctx)
			if err != nil && e.refused(ctx, action.kind, session, began, err) {
				return nil
			}
			return err
		}
		actions = append(actions, action)
	}
	for i, registration := range sched.Registrations {
		id := scheduleSessionID(registration.Session)
		add(loadAction{at: registration.At, kind: actionRegistration, turn: id, axes: registrationLoad(registration), run: func(ctx context.Context) error {
			topics := sched.resolved.registrationTopics[i]
			if err := e.Sessions.FollowTopics(ctx, id, topics); err != nil {
				return err
			}
			e.loadFollowed(id, topics)
			return nil
		}})
	}
	for i, churn := range sched.Churn {
		id := scheduleSessionID(churn.Session)
		add(loadAction{at: churn.At, kind: actionChurn, turn: id, axes: withEffects([]axisLoad{{"session_starts_and_ends_per_min", 1}}, causeChurn, i), run: func(ctx context.Context) error {
			return e.churn(ctx, id)
		}})
	}
	for i, message := range sched.Messages {
		publication := sched.resolved.messages[i]
		if publication.path != publicationObserved && publication.path != publicationWebhook {
			turn := ""
			if publication.path == publicationState || publication.path == publicationRate {
				turn = fmt.Sprintf("profile-publication-%d", publication.path)
			}
			add(loadAction{at: message.At, kind: actionMessage, turn: turn, axes: withEffects(messageLoad(message, publication), causeMessage, i), run: func(ctx context.Context) error {
				if opts.message != nil {
					return opts.message(ctx, message, publication)
				}
				return sendMessage(ctx, i, message, publication)
			}})
		}
		for _, group := range message.Recipients {
			if group.Kind != RecipientServiceDurable {
				continue
			}
			for _, recipient := range group.IDs {
				durable := serviceDurableName(recipient)
				add(loadAction{at: message.At, kind: fetchKind(durable), turn: durable, axes: []axisLoad{{fetchKind(durable), 1}}, run: func(ctx context.Context) error {
					if opts.Fetch == nil {
						return errors.New("schedule: no service-durable executor")
					}
					return opts.Fetch(ctx, recipient)
				}})
			}
		}
	}
	for i := range sched.RoleSends {
		publication, message := sched.resolved.roleSends[i], sched.roleSendMessage(i)
		add(loadAction{at: message.At, kind: actionRoleSend, axes: messageLoad(message, publication), run: func(ctx context.Context) error {
			if opts.message != nil {
				return opts.message(ctx, message, publication)
			}
			return sendMessage(ctx, i, message, publication)
		}})
		for _, group := range message.Recipients {
			if group.Kind != RecipientServiceDurable {
				continue
			}
			for _, recipient := range group.IDs {
				durable := serviceDurableName(recipient)
				add(loadAction{at: message.At, kind: fetchKind(durable), turn: durable, axes: []axisLoad{{fetchKind(durable), 1}}, run: func(ctx context.Context) error {
					if opts.Fetch == nil {
						return errors.New("schedule: no service-durable executor")
					}
					return opts.Fetch(ctx, recipient)
				}})
			}
		}
	}
	for i, webhook := range sched.Webhooks {
		turn := ""
		if recipe := webhook.recipe; recipe != nil {
			if recipe.retryOf > 0 {
				turn = fmt.Sprintf("profile-slack-%d", recipe.retryOf)
			} else if recipe.retries > 0 {
				turn = fmt.Sprintf("profile-slack-%d", recipe.serial)
			}
		}
		axis := "webhook_deliveries_per_s/" + webhook.Route + "/" + webhook.Event
		add(loadAction{at: webhook.At, kind: actionWebhook, turn: turn, axes: withEffects([]axisLoad{{axis, 1}}, causeWebhook, i), run: func(ctx context.Context) error {
			if opts.Webhook == nil {
				return errors.New("schedule: no webhook executor")
			}
			return opts.Webhook(ctx, webhook)
		}})
	}
	if profile := sched.resolved.profile; profile != nil {
		for i, keep := range profile.keeps {
			add(loadAction{at: keep.exchangeAt, kind: "keep_claim", turn: scheduleSessionID(keep.holder),
				axes: withEffects(nil, causeKeepClaim, i), run: func(ctx context.Context) error {
					if opts.profileKeep == nil {
						return errors.New("schedule: no kept-role lifecycle executor")
					}
					return opts.profileKeep(ctx, i)
				}})
		}
		for _, request := range profile.connected {
			add(loadAction{at: request.at, kind: actionRoleSend, axes: []axisLoad{{"role_sends_per_s", 1}},
				run: func(ctx context.Context) error {
					if opts.profileConnected == nil {
						return errors.New("schedule: no connected-only role executor")
					}
					return opts.profileConnected(ctx, request)
				}})
		}
	}
	for _, at := range sched.QuestionMaps {
		add(loadAction{at: at, kind: actionQuestionMap, axes: []axisLoad{{"question_map_per_s", 1}}, run: func(ctx context.Context) error {
			if opts.QuestionMap == nil {
				return errors.New("schedule: no question-map executor")
			}
			return opts.QuestionMap(ctx)
		}})
	}
	if profile := sched.resolved.profile; profile != nil {
		var completed []<-chan struct{}
		for i := range actions {
			switch actions[i].kind {
			case actionMessage, actionRoleSend, actionWebhook, actionChurn, "keep_claim":
				done := make(chan struct{})
				run := actions[i].run
				actions[i].run = func(ctx context.Context) error {
					defer close(done)
					return run(ctx)
				}
				completed = append(completed, done)
			}
		}
		actions = append(actions, loadAction{at: profile.lastPublication, kind: "profile_settle",
			run: func(ctx context.Context) error {
				due, ok := ctx.Value(scheduledAtKey{}).(time.Time)
				if !ok || opts.profileDrain == nil {
					return errors.New("schedule: causal profile has no in-window service drain")
				}
				bounded, cancel := context.WithDeadline(ctx, due.Add(sched.Duration-profile.lastPublication))
				defer cancel()
				for _, done := range completed {
					select {
					case <-done:
					case <-bounded.Done():
						return fmt.Errorf("schedule: profile producer did not finish inside its measurement: %w", bounded.Err())
					}
				}
				return opts.profileDrain(bounded)
			}})
	}
	return actions
}

// runBounded calls fn for each of 0 to n-1, at most workers at once, and answers the first error,
// after which it starts no more.
func runBounded(ctx context.Context, n, workers int, fn func(int) error) error {
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan int, n)
	for i := range n {
		next <- i
	}
	close(next)
	var running sync.WaitGroup
	for range min(max(workers, 1), n) {
		running.Go(func() {
			for i := range next {
				if workCtx.Err() != nil {
					return
				}
				if err := fn(i); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	running.Wait()
	return context.Cause(workCtx)
}
