package envoyload

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	handbackDrive    = "takeover_stalled_handback"
	handbackHolder   = "handback-holder"
	handbackStandby  = "handback-standby"
	handbackIntake   = "dispatch-job-intake"
	handbackHoldName = "delivery-intake-" + bus.DispatchJobDurable
	handbackRepo     = "load/handback"
	handbackSubject  = "notifications.github.load.handback.job."

	handbackStandingBy = "dispatch delivery: NATS consumer held by another process; standing by"
	handbackTookHold   = "dispatch delivery: took the intake's hold"
	handbackSevered    = "dispatch delivery: the intake's hold is lost with a hand-back NATS may not have yet, so its connection is severed"

	handbackAcks    = 36
	handbackWaiting = 16

	handbackSteps     = 5
	handbackStepWait  = 30 * time.Second
	handbackReadWait  = time.Second
	handbackRenewWait = 10 * time.Second
	handbackLapse     = 3 * time.Second
	handbackSettle    = 2 * time.Second

	handbackTrackedRead = "%select exists(select 1 from delivery_runs where repo%"
	handbackRenewal     = "%update duty_holds set expires_at%"
)

var handbackDurables = []string{bus.DispatchJobDurable, bus.DispatchDeliveryDurable}

type handbackDelivery struct {
	DriveMessage
	reply       string
	incarnation int
}

type handbackTap struct {
	mu          sync.Mutex
	deliveries  []handbackDelivery
	naks        []DriveMessage
	numbered    uint64
	incarnation int
}

type handbackIntakes struct {
	w   *loadWorkload
	e   *EventContext
	run string

	server   *pgx.Conn
	database string
	dsn      string
	watch    *pgx.Conn
	runs     *pgx.Conn
	hold     *pgx.Conn

	github    *http.Server
	githubURL string
	appKey    string

	subscriptions []*nats.Subscription
	tap           handbackTap

	processes []*ProcessSpool
	consumers []HandbackConsumer
	reading   handbackWaiter
	waiting   []string
}

type handbackWaiter struct {
	pid     int32
	started time.Time
}

func (w *loadWorkload) handbackHooks(e *EventContext) HandbackDriveHooks {
	var i *handbackIntakes
	hooks := HandbackDriveHooks{
		Hold: func(ctx context.Context, proxy HandbackProxy) (string, error) {
			i = &handbackIntakes{w: w, e: e, run: fmt.Sprintf("load-drive-handback-%d", w.readID.Add(1))}
			return i.take(ctx, proxy)
		},
		Acknowledge: func(ctx context.Context) error { return i.acknowledge(ctx) },
		HandBack:    func(context.Context) (uint64, error) { return i.handBack() },
		Lose:        func(ctx context.Context) error { return i.lose(ctx) },
		TakeOver:    func(ctx context.Context) error { return i.takeOver(ctx) },
		Reads:       func(ctx context.Context) (HandbackReads, error) { return i.reads(ctx) },
		Close: func(ctx context.Context) error {
			if i == nil {
				return nil
			}
			return i.close(ctx)
		},
	}
	if len(w.opts.Servers) > 0 {
		hooks.NATSURL = w.natsURL(w.opts.Servers[0], handbackHolder)
	}
	return hooks
}

func (i *handbackIntakes) take(ctx context.Context, proxy HandbackProxy) (client string, err error) {
	for _, durable := range handbackDurables {
		if info, err := i.w.legacy.ConsumerInfo(bus.Stream, durable, nats.Context(ctx)); err == nil {
			return "", fmt.Errorf("the stream holds durable %s already, delivering to %q: another Dispatch runs its intakes", durable, info.Config.DeliverSubject)
		} else if !errors.Is(err, nats.ErrConsumerNotFound) {
			return "", fmt.Errorf("read durable %s: %w", durable, err)
		}
	}
	if err := i.prepare(ctx); err != nil {
		return "", err
	}
	if err := i.start(ctx, handbackHolder, proxy.URL()); err != nil {
		return "", err
	}
	if _, err := i.watch.Exec(ctx, `insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, production_job_names, updated_by)
		values ($1, '.github/workflows/deploy.yml', '.github/workflows/checks.yml', array['deploy'], '{"kind":"agent","id":"envoyload"}')`, handbackRepo); err != nil {
		return "", fmt.Errorf("give the intake its settings: %w", err)
	}
	if err := i.bound(ctx, "holder"); err != nil {
		return "", err
	}
	if err := i.start(ctx, handbackStandby, i.w.natsURLs(handbackStandby)); err != nil {
		return "", err
	}
	if err := i.standsBy(ctx); err != nil {
		return "", err
	}
	if client, err = i.clientOf(ctx, proxy); err != nil {
		return "", err
	}
	return client, i.occupy(ctx)
}

func (i *handbackIntakes) prepare(ctx context.Context) error {
	next := i.w.auth.clone()
	for _, name := range []string{handbackHolder, handbackStandby} {
		if _, ok := next.User(name); ok {
			continue
		}
		user, err := NewDispatchGenerationUser(name, name, i.w.secret)
		if err != nil {
			return err
		}
		user.Name, user.Measured = name, false
		next.Users = append(next.Users, user)
	}
	if len(next.Users) > len(i.w.auth.Users) {
		if err := i.w.applyAuth(ctx, i.e, next); err != nil {
			return fmt.Errorf("add the users of the two Dispatch processes: %w", err)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	i.appKey = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	i.githubURL = "http://" + listener.Addr().String()
	i.github = &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = i.github.Serve(listener) }()
	if err := i.createDatabase(ctx); err != nil {
		return fmt.Errorf("make the drive's database: %w", err)
	}
	acks, err := i.w.conn.Subscribe("$JS.ACK."+bus.Stream+"."+bus.DispatchJobDurable+".>", i.tap.answered)
	if err != nil {
		return err
	}
	deliveries, err := i.w.conn.Subscribe(defaultInboxPrefix+".*", func(m *nats.Msg) { i.tap.delivered(i.run, m) })
	i.subscriptions = append(i.subscriptions, acks, deliveries)
	return errors.Join(err, i.w.conn.FlushTimeout(5*time.Second))
}

func (i *handbackIntakes) createDatabase(ctx context.Context) (err error) {
	if i.server, err = pgx.Connect(ctx, i.w.dsn); err != nil {
		return err
	}
	address, err := url.Parse(i.w.dsn)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("envoyload_handback_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := i.server.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()); err != nil {
		return err
	}
	i.database = name
	address.Path = "/" + name
	i.dsn = address.String()
	for _, conn := range []**pgx.Conn{&i.watch, &i.runs, &i.hold} {
		if *conn, err = pgx.Connect(ctx, i.dsn); err != nil {
			return err
		}
	}
	return nil
}

func (i *handbackIntakes) start(ctx context.Context, name, natsURLs string) error {
	address, err := freeLoopbackAddress()
	if err != nil {
		return err
	}
	child, err := i.w.startDriveProgram(ctx, handbackDrive, programDispatch, RunGeneration{
		InstanceID: i.run + "-" + name, Address: address, InboxPrefix: defaultInboxPrefix, NATSUser: name,
	}, map[string]string{
		"NATS_URLS": natsURLs, "ENVOY_NATS_URLS": natsURLs, "DATABASE_URL": i.dsn,
		"DISPATCH_APP_CLIENT_ID": "envoyload-handback", "DISPATCH_APP_PEM_B64": i.appKey, "DISPATCH_GITHUB_API_BASE": i.githubURL,
	})
	if child != nil {
		i.processes = append(i.processes, child)
	}
	if err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return nil
}

func (i *handbackIntakes) await(ctx context.Context, bound time.Duration, what string, done func() (bool, error)) error {
	deadline := time.Now().Add(bound)
	for {
		ok, err := done()
		if err != nil || ok {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s within %s", what, bound)
		}
		if err := workloadSleep(ctx, handbackPoll); err != nil {
			return err
		}
	}
}

func (i *handbackIntakes) durable(ctx context.Context) (*nats.ConsumerInfo, error) {
	readCtx, cancel := context.WithTimeout(ctx, consumerInfoResendEvery)
	defer cancel()
	info, err := i.w.legacy.ConsumerInfo(bus.Stream, bus.DispatchJobDurable, nats.Context(readCtx))
	switch {
	case err == nil:
		return info, nil
	case errors.Is(err, nats.ErrConsumerNotFound), readCtx.Err() != nil && ctx.Err() == nil:
		return nil, nil
	}
	return nil, fmt.Errorf("read durable %s: %w", bus.DispatchJobDurable, err)
}

func (i *handbackIntakes) bound(ctx context.Context, receiver string) error {
	return i.await(ctx, handbackStepWait, "the "+receiver+" did not bind durable "+bus.DispatchJobDurable, func() (bool, error) {
		info, err := i.durable(ctx)
		if err != nil || info == nil {
			return false, err
		}
		if slices.ContainsFunc(i.consumers, func(c HandbackConsumer) bool { return c.Consumer == info.Config.DeliverSubject }) {
			return false, nil
		}
		var recorded bool
		if err := i.watch.QueryRow(ctx, "select exists(select 1 from duty_holds where name = $1 and token = $2)", handbackHoldName, info.Config.DeliverSubject).Scan(&recorded); err != nil || !recorded {
			return false, err
		}
		if took, err := i.logLines(ctx, i.processes[len(i.processes)-1], handbackTookHold); err != nil || len(took) == 0 {
			return false, err
		}
		i.consumers = append(i.consumers, HandbackConsumer{Consumer: info.Config.DeliverSubject, Receiver: receiver, CreatedAt: info.Created})
		return true, nil
	})
}

func (i *handbackIntakes) logLines(ctx context.Context, child *ProcessSpool, prefix string) ([]DriveLogLine, error) {
	reader, ok := i.w.oc.Recorder.Store.(ObjectReader)
	if !ok {
		return nil, errors.New("the attempt's store reads nothing back")
	}
	data, err := child.Snapshot(ctx, reader)
	if err != nil {
		return nil, err
	}
	lines := parseDriveLogLines(data)
	return slices.DeleteFunc(lines, func(l DriveLogLine) bool {
		return !strings.HasPrefix(l.Msg, prefix) || l.Attrs["name"] != bus.DispatchJobDurable
	}), nil
}

func (i *handbackIntakes) standsBy(ctx context.Context) error {
	standby := i.processes[len(i.processes)-1]
	return i.await(ctx, handbackStepWait, "the standby did not log that it stands by for durable "+bus.DispatchJobDurable, func() (bool, error) {
		lines, err := i.logLines(ctx, standby, handbackStandingBy)
		return len(lines) > 0, err
	})
}

func (i *handbackIntakes) clientOf(ctx context.Context, proxy HandbackProxy) (string, error) {
	raw, err := i.w.monitorRead(ctx, i.w.opts.Servers[0], "/connz?limit=4096")
	if err != nil {
		return "", err
	}
	var connz struct {
		Connections []struct {
			Name string `json:"name"`
			Port int    `json:"port"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &connz); err != nil {
		return "", fmt.Errorf("read the connections of %s: %w", i.w.opts.Servers[0].Name, err)
	}
	for _, relayed := range proxy.Connections() {
		for _, held := range connz.Connections {
			if connectionOf(held.Name, handbackIntake) && held.Port == relayed.Upstream.(*net.TCPAddr).Port {
				return relayed.Client.String(), nil
			}
		}
	}
	return "", fmt.Errorf("%s lists no connection %s that the proxy relays", i.w.opts.Servers[0].Name, handbackIntake)
}

func (i *handbackIntakes) publish(ctx context.Context, kind string, n int, repo string) (string, error) {
	id := i.run + "-" + kind + "-" + strconv.Itoa(n)
	subject := handbackSubject + id + ".completed"
	envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "github", SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: handbackDrive,
		Payload: string(workloadRaw(map[string]string{"kind": "job", "repo": repo, "run_id": strconv.Itoa(n)}))}
	if err := i.w.publishStored(ctx, subject, workloadRaw(envelope)); err != nil {
		return "", fmt.Errorf("store message %s: %w", id, err)
	}
	return id, nil
}

func (i *handbackIntakes) waiter(ctx context.Context, behind *pgx.Conn, query string, after time.Time) (found handbackWaiter, ok bool, err error) {
	err = i.watch.QueryRow(ctx, `select pid, query_start from pg_stat_activity
		where datname = current_database() and query like $1 and query_start > $2
			and exists(select 1 from unnest(pg_blocking_pids(pid)) blocker where blocker = $3 or $3 = any(pg_blocking_pids(blocker)))
		order by query_start limit 1`, query, after, int32(behind.PgConn().PID())).Scan(&found.pid, &found.started)
	if errors.Is(err, pgx.ErrNoRows) {
		return found, false, nil
	}
	return found, err == nil, err
}

func (i *handbackIntakes) awaitWaiter(ctx context.Context, bound time.Duration, what string, behind *pgx.Conn, query string, after time.Time) (handbackWaiter, error) {
	var found handbackWaiter
	err := i.await(ctx, bound, what, func() (ok bool, err error) {
		found, ok, err = i.waiter(ctx, behind, query, after)
		return ok, err
	})
	return found, err
}

func (i *handbackIntakes) occupy(ctx context.Context) error {
	for _, statement := range []string{"begin", "lock table delivery_runs in access exclusive mode"} {
		if _, err := i.runs.Exec(ctx, statement); err != nil {
			return fmt.Errorf("lock the table the intake reads: %w", err)
		}
	}
	deadline := time.Now().Add(handbackStepWait)
	for n := 1; ; n++ {
		if _, err := i.publish(ctx, "first", n, handbackRepo); err != nil {
			return err
		}
		var err error
		if i.reading, err = i.awaitWaiter(ctx, handbackReadWait, "the holder did not begin the first message's read", i.runs, handbackTrackedRead, time.Time{}); err == nil {
			break
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return err
		}
	}
	var stored []string
	for n := range handbackAcks {
		id, err := i.publish(ctx, "acknowledged", n+1, "load/other")
		if err != nil {
			return err
		}
		stored = append(stored, id)
	}
	id, err := i.publish(ctx, "second", 1, handbackRepo)
	if err != nil {
		return err
	}
	stored = append(stored, id)
	for n := range handbackWaiting {
		id, err := i.publish(ctx, "waiting", n+1, handbackRepo)
		if err != nil {
			return err
		}
		i.waiting = append(i.waiting, id)
	}
	if err := i.delivered(ctx, handbackStepWait, i.consumers[0].Consumer, append(stored, i.waiting...)); err != nil {
		return err
	}
	if _, err := i.hold.Exec(ctx, "begin"); err != nil {
		return err
	}
	if _, err := i.hold.Exec(ctx, "select 1 from duty_holds where name = $1 for update", handbackHoldName); err != nil {
		return fmt.Errorf("lock the hold's row: %w", err)
	}
	_, err = i.awaitWaiter(ctx, handbackRenewWait, "the holder did not renew its hold", i.hold, handbackRenewal, time.Time{})
	return err
}

func (i *handbackIntakes) delivered(ctx context.Context, bound time.Duration, consumer string, ids []string) error {
	return i.await(ctx, bound, fmt.Sprintf("the incarnation %q of durable %s was not delivered each of %d messages", consumer, bus.DispatchJobDurable, len(ids)), func() (bool, error) {
		seen := map[string]bool{}
		for _, delivery := range i.deliveries() {
			if delivery.Consumer == consumer {
				seen[delivery.EventID] = true
			}
		}
		return !slices.ContainsFunc(ids, func(id string) bool { return !seen[id] }), nil
	})
}

func (i *handbackIntakes) acknowledge(ctx context.Context) error {
	reading, ok, err := i.waiter(ctx, i.runs, handbackTrackedRead, time.Time{})
	if err != nil {
		return err
	}
	if !ok || reading.pid != i.reading.pid || !reading.started.Equal(i.reading.started) {
		return errors.New("the holder's first read ended before the stall, so its acknowledgements went to NATS")
	}
	if _, err := i.watch.Exec(ctx, "select pg_cancel_backend($1)", reading.pid); err != nil {
		return err
	}
	_, err = i.awaitWaiter(ctx, handbackWindow, "the holder did not reach the message behind its acknowledgements", i.runs, handbackTrackedRead, i.reading.started)
	return err
}

func (i *handbackIntakes) handBack() (nakBytes uint64, err error) {
	for _, delivery := range i.deliveries() {
		if slices.Contains(i.waiting, delivery.EventID) {
			nakBytes += uint64(len("PUB " + delivery.reply + " 4\r\n-NAK\r\n"))
		}
	}
	return nakBytes, i.processes[0].Signal(syscall.SIGTERM)
}

func (i *handbackIntakes) lose(ctx context.Context) error {
	if _, renewing, err := i.waiter(ctx, i.hold, handbackRenewal, time.Time{}); err != nil {
		return err
	} else if !renewing {
		return errors.New("the holder gave its renewal up before the hold was lost, so its next one comes too late: the event was not made")
	}
	if _, err := i.hold.Exec(ctx, "update duty_holds set holder = gen_random_uuid(), expires_at = clock_timestamp() + make_interval(secs => $2) where name = $1", handbackHoldName, handbackLapse.Seconds()); err != nil {
		return err
	}
	_, err := i.hold.Exec(ctx, "commit")
	return err
}

func (i *handbackIntakes) takeOver(ctx context.Context) error {
	if err := i.bound(ctx, "standby"); err != nil {
		return err
	}
	return i.delivered(ctx, driveBound(i.e), i.consumers[1].Consumer, i.waiting)
}

func (i *handbackIntakes) reads(ctx context.Context) (HandbackReads, error) {
	if err := i.e.sleep(ctx, handbackSettle); err != nil {
		return HandbackReads{}, err
	}
	if err := i.w.conn.FlushTimeout(5 * time.Second); err != nil {
		return HandbackReads{}, err
	}
	severed, err := i.logLines(ctx, i.processes[0], handbackSevered)
	if err != nil {
		return HandbackReads{}, err
	}
	reads := HandbackReads{HandedBack: i.waiting, DurableCreated: i.consumers, SeveredLines: severed}
	events := map[uint64]string{}
	for _, delivery := range i.deliveries() {
		if delivery.Consumer == "" {
			return HandbackReads{}, fmt.Errorf("message %s was delivered by an incarnation of durable %s that the drive did not read", delivery.EventID, bus.DispatchJobDurable)
		}
		reads.Deliveries = append(reads.Deliveries, delivery.DriveMessage)
		events[delivery.StreamSeq] = delivery.EventID
	}
	i.tap.mu.Lock()
	defer i.tap.mu.Unlock()
	for _, nak := range i.tap.naks {
		if nak.EventID = events[nak.StreamSeq]; nak.EventID != "" {
			reads.NAKs = append(reads.NAKs, nak)
		}
	}
	return reads, nil
}

func (i *handbackIntakes) deliveries() []handbackDelivery {
	i.tap.mu.Lock()
	defer i.tap.mu.Unlock()
	deliveries := slices.Clone(i.tap.deliveries)
	for n := range deliveries {
		if made := deliveries[n].incarnation; made < len(i.consumers) {
			deliveries[n].Consumer, deliveries[n].Receiver = i.consumers[made].Consumer, i.consumers[made].Receiver
		}
	}
	return deliveries
}

func (i *handbackIntakes) close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*driveProgramStopWait)
	defer cancel()
	var errs []error
	for _, subscription := range i.subscriptions {
		if subscription != nil {
			errs = append(errs, subscription.Unsubscribe())
		}
	}
	for _, conn := range []*pgx.Conn{i.runs, i.hold, i.watch} {
		if conn != nil {
			errs = append(errs, conn.Close(ctx))
		}
	}
	stopped := make([]error, len(i.processes))
	var stopping sync.WaitGroup
	for n, child := range i.processes {
		stopping.Go(func() { stopped[n] = i.w.stopDriveProgram(ctx, child) })
	}
	stopping.Wait()
	errs = append(errs, stopped...)
	if len(i.processes) > 0 {
		for _, durable := range handbackDurables {
			if err := i.w.legacy.DeleteConsumer(bus.Stream, durable, nats.Context(ctx)); err != nil && !errors.Is(err, nats.ErrConsumerNotFound) {
				errs = append(errs, fmt.Errorf("delete durable %s: %w", durable, err))
			}
		}
	}
	if i.database != "" {
		_, err := i.server.Exec(ctx, "drop database "+pgx.Identifier{i.database}.Sanitize()+" with (force)")
		errs = append(errs, err)
	}
	if i.server != nil {
		errs = append(errs, i.server.Close(ctx))
	}
	if i.github != nil {
		errs = append(errs, i.github.Close())
	}
	return errors.Join(errs...)
}

func (t *handbackTap) delivered(run string, m *nats.Msg) {
	if !strings.HasPrefix(m.Reply, "$JS.ACK."+bus.Stream+"."+bus.DispatchJobDurable+".") {
		return
	}
	metadata, err := m.Metadata()
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if metadata.Sequence.Consumer <= t.numbered {
		t.incarnation++
	}
	t.numbered = metadata.Sequence.Consumer
	var envelope listenerwire.Envelope
	if json.Unmarshal(m.Data, &envelope) != nil || !strings.HasPrefix(envelope.EventID, run+"-") {
		return
	}
	t.deliveries = append(t.deliveries, handbackDelivery{
		DriveMessage: DriveMessage{EventID: envelope.EventID, StreamSeq: metadata.Sequence.Stream, Count: metadata.NumDelivered, At: time.Now().UTC()},
		reply:        m.Reply, incarnation: t.incarnation,
	})
}

func (t *handbackTap) answered(m *nats.Msg) {
	if !strings.HasPrefix(string(m.Data), "-NAK") {
		return
	}
	metadata, err := (&nats.Msg{Reply: m.Subject, Sub: m.Sub}).Metadata()
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.naks = append(t.naks, DriveMessage{StreamSeq: metadata.Sequence.Stream, Count: metadata.NumDelivered, At: time.Now().UTC()})
}
