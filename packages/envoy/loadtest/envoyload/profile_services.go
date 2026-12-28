package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const profileServiceBatch = 128

const profileServiceActionBound = 5 * time.Second

const profileServiceCleanupBound = 30 * time.Second

const profileServiceDrainPause = 10 * time.Millisecond

var profileServiceGeneration atomic.Uint64

type profileServiceReaders struct {
	work     *loadWorkload
	readers  map[int]*profileServiceReader
	ids      []int
	mu       sync.RWMutex
	closed   bool
	subjects []string
}

type profileServiceReader struct {
	mu         sync.Mutex
	id         int
	role       string
	replica    int
	real       bool
	standInFor string
	name       string
	created    time.Time
	filters    []string
	pull       *nats.Subscription
	retiredAt  time.Time
}

type profileServiceRecord struct {
	Reader     int                     `json:"reader"`
	Role       string                  `json:"role"`
	Replica    int                     `json:"replica"`
	Real       bool                    `json:"real"`
	StandInFor string                  `json:"stand_in_for,omitempty"`
	Consumer   string                  `json:"consumer"`
	Created    time.Time               `json:"created"`
	Filters    []string                `json:"filters"`
	ReadAt     time.Time               `json:"read_at"`
	RetiredAt  *time.Time              `json:"retired_at,omitempty"`
	Info       *jetstream.ConsumerInfo `json:"info"`
}

type profileServiceEvent struct {
	Action  string                 `json:"action"`
	Readers []profileServiceRecord `json:"readers"`
}

func (w *loadWorkload) prepareProfileServices(ctx context.Context, schedule Schedule) (_ *profileServiceReaders, err error) {
	profile := schedule.resolved.profile
	if len(profile.serviceRoles) == 0 && len(schedule.resolved.serviceFilters) == 0 {
		return &profileServiceReaders{work: w}, nil
	}
	if profile.serviceFactor < 1 || len(profile.serviceRoles) == 0 ||
		len(profile.serviceReaders) != len(profile.serviceRoles)*profile.serviceFactor ||
		len(profile.serviceReaders) != len(schedule.resolved.serviceFilters) {
		return nil, fmt.Errorf("profile services: %d roles at factor %d do not account for %d readers and %d filter sets",
			len(profile.serviceRoles), profile.serviceFactor, len(profile.serviceReaders), len(schedule.resolved.serviceFilters))
	}
	r := &profileServiceReaders{
		work: w, readers: make(map[int]*profileServiceReader, len(profile.serviceReaders)),
		ids: slices.Sorted(maps.Keys(profile.serviceReaders)),
	}
	for _, message := range schedule.resolved.messages {
		r.subjects = append(r.subjects, message.subject)
	}
	r.subjects = slices.Compact(slices.Sorted(slices.Values(r.subjects)))
	taken := make(map[peakServiceReader]bool, len(profile.serviceReaders))
	for _, id := range r.ids {
		position := profile.serviceReaders[id]
		if id < 0 || position.role < 0 || position.role >= len(profile.serviceRoles) ||
			position.replica < 0 || position.replica >= profile.serviceFactor || taken[position] {
			return nil, fmt.Errorf("profile services: reader %d names no distinct role and replica position", id)
		}
		taken[position] = true
		role := profile.serviceRoles[position.role]
		filters := profileServiceFilters(schedule.resolved.serviceFilters[id])
		if role.name == "" || len(filters) == 0 || !slices.Equal(filters, profileServiceFilters(role.filters)) {
			return nil, fmt.Errorf("profile services: reader %d carries %q, not role %q's complete filters %q",
				id, filters, role.name, role.filters)
		}
		for _, filter := range filters {
			if err := bus.CheckFilterSubject(filter); err != nil {
				return nil, fmt.Errorf("profile services: reader %d filter: %w", id, err)
			}
		}
		r.readers[id] = &profileServiceReader{
			id: id, role: role.name, replica: position.replica,
			real: role.real && position.replica == 0, filters: filters,
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, r.Close(ctx))
		}
	}()
	records := make([]profileServiceRecord, 0, len(r.ids))
	bound := make(map[string]int, len(r.ids))
	for _, id := range r.ids {
		reader := r.readers[id]
		if !reader.real {
			continue
		}
		name, source, err := w.profileServiceSource(ctx, reader.role)
		if err != nil {
			return nil, err
		}
		if other, found := bound[name]; found {
			return nil, fmt.Errorf("profile services: roles %q and %q both resolve to the consumer %s",
				r.readers[other].role, reader.role, name)
		}
		if !slices.Equal(reader.filters, profileServiceFilters(source)) {
			return nil, fmt.Errorf("profile services: role %s is modeled with filters %q, and %s reads %q in this build",
				reader.role, reader.filters, name, source)
		}
		bound[name] = id
		reader.name = name
		record, err := r.read(ctx, reader)
		if err != nil {
			if consumerNotFound(err) && w.allowAbsentRealService(reader.role) {
				reader.real = false
				reader.standInFor = name
				reader.name = ""
				continue
			}
			return nil, fmt.Errorf("profile services: role %s needs its own consumer %s: %w", reader.role, name, err)
		}
		reader.created = record.Info.Created
		records = append(records, record)
	}
	generation := profileServiceGeneration.Add(1)
	for _, id := range r.ids {
		reader := r.readers[id]
		if reader.real {
			continue
		}
		reader.name = fmt.Sprintf("load-profile-service-g%d-%d", generation, id)
		consumer, err := w.js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
			Durable: reader.name, FilterSubjects: reader.filters,
			DeliverPolicy: jetstream.DeliverNewPolicy, AckPolicy: jetstream.AckExplicitPolicy,
		})
		if err != nil {
			return nil, fmt.Errorf("profile services: create %s for role %s replica %d: %w", reader.name, reader.role, reader.replica, err)
		}
		reader.created = consumer.CachedInfo().Created
		if err := r.bindPull(reader); err != nil {
			return nil, err
		}
		record, err := r.read(ctx, reader)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := r.record(ctx, "prepared", records); err != nil {
		return nil, err
	}
	return r, nil
}

func profileServiceFilters(filters []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(filters)))
}

func (w *loadWorkload) profileServiceSource(ctx context.Context, role string) (string, []string, error) {
	switch role {
	case bus.ListenerCIRepairsDurable:
		return role, []string{bus.ListenerCIRepairsDurableConfig().FilterSubject}, nil
	case bus.DispatchLegionStateDurable:
		return role, []string{contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix}, nil
	case bus.DispatchCINotificationsDurable:
		return role, []string{contracts.GithubCIRepairFilter()}, nil
	}
	for _, program := range w.runListeners() {
		if role != bus.ListenerDurable(program) {
			continue
		}
		mode, err := w.listenerConsumerNames()
		if err != nil {
			return "", nil, err
		}
		if mode == consumernames.ModeFixed {
			return role, bus.StreamSubjects(), nil
		}
		name, err := w.freshListenerConsumer(ctx, role)
		return name, bus.StreamSubjects(), err
	}
	return "", nil, fmt.Errorf("profile services: no program of this run owns the real role %s", role)
}

func (w *loadWorkload) runListeners() []string {
	if w.oc == nil || w.oc.Run == nil {
		return nil
	}
	var machines []string
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programListener && !program.Edge {
			machines = append(machines, program.MachineID)
		}
	}
	return machines
}

func (w *loadWorkload) listenerConsumerNames() (consumernames.Mode, error) {
	if w.oc == nil || w.oc.Run == nil {
		return consumernames.ModeFixed, nil
	}
	if build, ok := buildFor(w.oc.Run.Builds, programListener, ""); ok {
		return consumernames.ParseMode(build.Settings[consumernames.ModeEnvVar])
	}
	return consumernames.ModeFixed, nil
}

func (w *loadWorkload) listenerOfAnotherBuild(role string) bool {
	if !slices.ContainsFunc(w.runListeners(), func(program string) bool { return role == bus.ListenerDurable(program) }) {
		return false
	}
	build, ok := buildFor(w.oc.Run.Builds, programListener, "")
	return ok && build.Commit != w.oc.Run.Run.Harness.Commit
}

func (r *profileServiceReaders) readsAlike(modeled, own []string) bool {
	return !slices.ContainsFunc(r.subjects, func(subject string) bool {
		return serviceFilterMatches(modeled, subject) != serviceFilterMatches(own, subject)
	})
}

func consumerNotFound(err error) bool {
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeConsumerNotFound
}

func (w *loadWorkload) allowAbsentRealService(role string) bool {
	switch role {
	case bus.ListenerCIRepairsDurable:
		return w.programBeforeCounters(programListener)
	case bus.DispatchCINotificationsDurable:
		return w.programBeforeCounters(programDispatch)
	default:
		return false
	}
}

func (w *loadWorkload) programBeforeCounters(program string) bool {
	if before, ok := w.beforeCounters[program]; ok {
		return before
	}
	if w.oc == nil || w.oc.Run == nil {
		return false
	}
	if build, ok := buildFor(w.oc.Run.Builds, program, ""); ok {
		return build.BeforeCounters
	}
	for _, build := range w.oc.Run.Run.Builds {
		if build.Program == program && build.Drive == "" {
			return build.BeforeCounters
		}
	}
	return false
}

func (w *loadWorkload) freshListenerConsumer(ctx context.Context, durable string) (string, error) {
	key := consumernames.DurableKey(durable)
	store := consumernames.NewKVStore(bus.ConnRequester{Conn: w.conn})
	state, err := store.State(ctx)
	if err == nil {
		err = consumernames.Admit(state)
	}
	if err != nil {
		return "", fmt.Errorf("profile services: the selection store of %s: %w", durable, err)
	}
	record, _, err := store.Read(ctx, key)
	if err != nil {
		return "", fmt.Errorf("profile services: the selection record of %s: %w", durable, err)
	}
	if err := consumernames.CheckFamily(consumernames.SessionFamily, key, record); err != nil {
		return "", fmt.Errorf("profile services: the selection record of %s: %w", durable, err)
	}
	if record.Current == "" {
		return "", fmt.Errorf("profile services: the selection record of %s names no current consumer", durable)
	}
	return record.Current, nil
}

func (r *profileServiceReaders) read(ctx context.Context, reader *profileServiceReader) (profileServiceRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	reply, err := requestNATS(ctx, r.work.conn, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+reader.name, nil)
	at := time.Now().UTC()
	if err != nil {
		return profileServiceRecord{}, fmt.Errorf("read the consumer %s: %w", reader.name, err)
	}
	var answer struct {
		jetstream.ConsumerInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return profileServiceRecord{}, fmt.Errorf("read the consumer %s: %w", reader.name, err)
	}
	if answer.Error != nil {
		return profileServiceRecord{}, fmt.Errorf("read the consumer %s: %w", reader.name, answer.Error)
	}
	info := &answer.ConsumerInfo
	r.work.observeConsumer(at, info)
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	if own := profileServiceFilters(filters); reader.created.IsZero() && r.work.listenerOfAnotherBuild(reader.role) && r.readsAlike(reader.filters, own) {
		reader.filters = own
	}
	record := profileServiceRecord{
		Reader: reader.id, Role: reader.role, Replica: reader.replica, Real: reader.real,
		StandInFor: reader.standInFor, Consumer: reader.name, Created: info.Created,
		Filters: slices.Clone(reader.filters), ReadAt: at, Info: info,
	}
	switch {
	case info.Name != reader.name || info.Config.Durable != reader.name || info.Created.IsZero() ||
		!reader.created.IsZero() && !reader.created.Equal(info.Created):
		return record, fmt.Errorf("the consumer %s is not the lifetime this reader bound", reader.name)
	case !slices.Equal(reader.filters, profileServiceFilters(filters)):
		return record, fmt.Errorf("the consumer %s reads %q, not the modeled %q", reader.name, filters, reader.filters)
	case strings.HasPrefix(info.Name, consumernames.SessionFixedPrefix) ||
		info.Config.Metadata[consumernames.SessionIDMetadataKey] != "" ||
		strings.HasPrefix(info.Name, retentionConsumerNamePrefix):
		return record, fmt.Errorf("the consumer %s is a session or retention consumer, which no service role models", reader.name)
	case reader.real && reader.name != reader.role:
		if err := consumernames.OwnsFamily(consumernames.SessionFamily, consumernames.DurableKey(reader.role), info); err != nil {
			return record, err
		}
	case !reader.real && info.Config.DeliverSubject != "":
		return record, fmt.Errorf("the synthetic consumer %s is no pull consumer", reader.name)
	}
	return record, nil
}

func (r *profileServiceReaders) record(ctx context.Context, action string, records []profileServiceRecord) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileServiceCleanupBound)
	defer cancel()
	return r.work.emit(ctx, serviceReadersRow, profileServiceEvent{Action: action, Readers: records})
}

func (r *profileServiceReaders) reads(id int) bool {
	reader, found := r.readers[id]
	return !found || !reader.real
}

func (r *profileServiceReaders) Fetch(ctx context.Context, id int) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return fmt.Errorf("profile services: reader %d was fetched after its readers closed", id)
	}
	reader, found := r.readers[id]
	if !found {
		return fmt.Errorf("profile services: no modeled reader %d", id)
	}
	if reader.real {
		return fmt.Errorf("profile services: %s is read by its own program, not by the harness", reader.name)
	}
	reader.mu.Lock()
	defer reader.mu.Unlock()
	actionCtx, cancel := context.WithTimeout(ctx, profileServiceActionBound)
	defer cancel()
	_, err := r.pull(actionCtx, reader, profileServiceBatch)
	return err
}

func (r *profileServiceReaders) Drain(ctx context.Context) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return errors.New("profile services: the readers were drained after they closed")
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return errors.New("profile services: a drain runs under the caller's deadline")
	}
	end, err := r.work.lastStored(ctx, time.Until(deadline))
	if err != nil {
		return fmt.Errorf("profile services: %w", err)
	}
	if err := r.work.tracker.DrainTo(ctx, end); err != nil {
		return fmt.Errorf("profile services: %w", err)
	}
	records := make([]profileServiceRecord, 0, len(r.ids))
	var failures error
	for _, id := range r.ids {
		reader := r.readers[id]
		reader.mu.Lock()
		var (
			record profileServiceRecord
			err    error
		)
		if reader.real {
			record, err = r.read(ctx, reader)
			if err != nil {
				err = fmt.Errorf("profile services: %w", err)
			}
		} else {
			record, err = r.drain(ctx, reader, r.work.tracker.lastMatching(reader.filters))
		}
		reader.mu.Unlock()
		if record.Info != nil {
			records = append(records, record)
		}
		failures = errors.Join(failures, err)
	}
	return errors.Join(failures, r.record(ctx, serviceReadersDrained, records))
}

// nats-server acknowledges a stored message before it adds the message to a consumer's pending
// count, so a drain is done once the reader was delivered last, the last stored message of its filter.
func (r *profileServiceReaders) drain(ctx context.Context, reader *profileServiceReader, last uint64) (profileServiceRecord, error) {
	for {
		record, err := r.read(ctx, reader)
		if err != nil {
			return record, fmt.Errorf("profile services: %w", err)
		}
		if record.Info.Delivered.Stream >= last && record.Info.NumPending == 0 && record.Info.NumAckPending == 0 {
			return record, nil
		}
		var fetched int
		if record.Info.NumPending > 0 {
			fetched, err = r.pull(ctx, reader, int(min(uint64(profileServiceBatch), record.Info.NumPending)))
			if err != nil {
				return record, err
			}
		}
		if err := flushNATS(ctx, r.work.conn); err != nil {
			return record, fmt.Errorf("profile services: send %s's acknowledgements: %w", reader.name, err)
		}
		if fetched > 0 {
			continue
		}
		if err := workloadSleep(ctx, profileServiceDrainPause); err != nil {
			return record, fmt.Errorf("profile services: %s was delivered message %d of %d and still holds %d pending and %d unacknowledged messages: %w",
				reader.name, record.Info.Delivered.Stream, last, record.Info.NumPending, record.Info.NumAckPending, err)
		}
	}
}

func (r *profileServiceReaders) bindPull(reader *profileServiceReader) error {
	sub, err := r.work.conn.SubscribeSync(r.work.conn.NewInbox())
	if err != nil {
		return fmt.Errorf("profile services: subscribe the pull inbox of %s: %w", reader.name, err)
	}
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		_ = sub.Unsubscribe()
		return fmt.Errorf("profile services: the pull inbox of %s: %w", reader.name, err)
	}
	reader.pull = sub
	return nil
}

func (r *profileServiceReaders) pull(ctx context.Context, reader *profileServiceReader, batch int) (received int, err error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if reader.pull == nil {
		if err := r.bindPull(reader); err != nil {
			return 0, err
		}
	}
	defer func() {
		if err != nil && reader.pull != nil {
			err = errors.Join(err, reader.pull.Unsubscribe())
			reader.pull = nil
		}
	}()
	request, err := json.Marshal(struct {
		Batch  int  `json:"batch"`
		NoWait bool `json:"no_wait"`
	}{Batch: batch, NoWait: true})
	if err != nil {
		return 0, err
	}
	began := time.Now()
	defer func() { r.work.addSample(&r.work.fetchTimes, began, time.Now()) }()
	if err := r.work.conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+reader.name, reader.pull.Subject, request); err != nil {
		return 0, fmt.Errorf("profile services: pull %s: %w", reader.name, err)
	}
	for received < batch {
		msg, err := nextNATS(ctx, reader.pull)
		if err != nil {
			return received, fmt.Errorf("profile services: pull %s: %w", reader.name, err)
		}
		if status := msg.Header.Get("Status"); status != "" && len(msg.Data) == 0 {
			switch status {
			case "100":
				continue
			case "404", "408":
				return received, nil
			}
			return received, fmt.Errorf("profile services: the server refused %s's pull: %s %s", reader.name, status, msg.Header.Get("Description"))
		}
		metadata, err := msg.Metadata()
		if err != nil {
			return received, fmt.Errorf("profile services: %s was delivered a message with no readable metadata: %w", reader.name, err)
		}
		if metadata.Stream != bus.Stream || metadata.Consumer != reader.name || metadata.Sequence.Stream == 0 ||
			!serviceFilterMatches(reader.filters, msg.Subject) {
			return received, fmt.Errorf("profile services: %s was delivered %s of %s at stream sequence %d, which its own filters do not hold",
				reader.name, msg.Subject, metadata.Stream, metadata.Sequence.Stream)
		}
		if err := msg.Ack(); err != nil {
			return received, fmt.Errorf("profile services: acknowledge %s's stream sequence %d: %w", reader.name, metadata.Sequence.Stream, err)
		}
		received++
	}
	return received, nil
}

func (r *profileServiceReaders) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileServiceCleanupBound)
	defer cancel()
	records := make([]profileServiceRecord, 0, len(r.ids))
	var failures error
	for _, id := range r.ids {
		reader := r.readers[id]
		if reader.name == "" || reader.created.IsZero() {
			continue
		}
		record, err := r.read(ctx, reader)
		failures = errors.Join(failures, err)
		if reader.real {
			if record.Info != nil {
				records = append(records, record)
			}
			continue
		}
		if reader.pull != nil {
			failures = errors.Join(failures, reader.pull.Unsubscribe())
			reader.pull = nil
		}
		if record.Info != nil && !record.Info.Created.Equal(reader.created) {
			records = append(records, record)
			continue
		}
		if err := r.work.js.DeleteConsumer(ctx, bus.Stream, reader.name); err != nil {
			failures = errors.Join(failures, fmt.Errorf("profile services: retire %s: %w", reader.name, err))
			if record.Info != nil {
				records = append(records, record)
			}
			continue
		}
		reader.retiredAt = time.Now().UTC()
		if record.Info != nil {
			record.RetiredAt = &reader.retiredAt
			records = append(records, record)
		}
	}
	if len(records) == 0 {
		return failures
	}
	return errors.Join(failures, r.record(ctx, "closed", records))
}
