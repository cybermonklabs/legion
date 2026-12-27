package rawparked

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type event struct {
	Phase         string `json:"phase"`
	Name          string `json:"name,omitempty"`
	Result        string `json:"result,omitempty"`
	Error         string `json:"error,omitempty"`
	Subscriptions int    `json:"subscriptions,omitempty"`
}

func outcome(name, result string, err error) event {
	value := event{Phase: "returned", Name: name, Result: result}
	if err != nil {
		value.Error = err.Error()
	}
	return value
}

type output struct {
	mu sync.Mutex
}

func (out *output) emit(value event) {
	out.mu.Lock()
	defer out.mu.Unlock()
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type beforePublication struct {
	context.Context
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	output  *output
}

func (ctx *beforePublication) Err() error {
	ctx.once.Do(func() {
		ctx.output.emit(event{Phase: "blocked", Name: "blocked"})
		close(ctx.entered)
		<-ctx.release
	})
	return ctx.Context.Err()
}

type request struct {
	name string
	send func(context.Context, context.Context, <-chan struct{}) (*nats.Msg, error)
}

func settled(recorded siterecord.Request, reply *nats.Msg, err error) (*nats.Msg, error) {
	if reply != nil {
		recorded.Answered()
	}
	recorded.Returned(err)
	return reply, err
}

func requests(conn *nats.Conn) []request {
	first := func(native, observed context.Context, _ <-chan struct{}) (*nats.Msg, error) {
		recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
		reply, err := conn.RequestWithContext(native, "$JS.API.STREAM.INFO.S", []byte("first"))
		return settled(recorded, reply, err)
	}
	unrelated := func(value string) string { return value }
	_ = unrelated("separating-literal")
	second := func(native, observed context.Context, _ <-chan struct{}) (*nats.Msg, error) {
		recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
		reply, err := conn.RequestWithContext(native, "$JS.API.STREAM.INFO.S", []byte("second"))
		return settled(recorded, reply, err)
	}
	return []request{
		{"first", first},
		{"second", second},
		{"Publish", func(_, observed context.Context, released <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			err := conn.Publish("$JS.API.STREAM.INFO.S", []byte("publish"))
			recorded.Published()
			<-released
			return settled(recorded, nil, err)
		}},
		{"PublishRequest", func(_, observed context.Context, released <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			err := conn.PublishRequest("$JS.API.STREAM.INFO.S", "unread", []byte("publish-request"))
			recorded.Published()
			<-released
			return settled(recorded, nil, err)
		}},
		{"PublishMsg", func(_, observed context.Context, released <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			err := conn.PublishMsg(&nats.Msg{Subject: "$JS.API.STREAM.INFO.S", Data: []byte("publish-msg"), Header: nats.Header{"X-Entry": {"publish-msg"}}})
			recorded.Published()
			<-released
			return settled(recorded, nil, err)
		}},
		{"Request", func(_, observed context.Context, _ <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			reply, err := conn.Request("$JS.API.STREAM.INFO.S", []byte("request"), time.Hour)
			return settled(recorded, reply, err)
		}},
		{"RequestMsg", func(_, observed context.Context, _ <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			reply, err := conn.RequestMsg(&nats.Msg{Subject: "$JS.API.STREAM.INFO.S", Data: []byte("request-msg"), Header: nats.Header{"X-Entry": {"request-msg"}}}, time.Hour)
			return settled(recorded, reply, err)
		}},
		{"RequestMsgWithContext", func(native, observed context.Context, _ <-chan struct{}) (*nats.Msg, error) {
			recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
			reply, err := conn.RequestMsgWithContext(native, &nats.Msg{Subject: "$JS.API.STREAM.INFO.S", Data: []byte("request-msg-with-context"), Header: nats.Header{"X-Entry": {"request-msg-with-context"}}})
			return settled(recorded, reply, err)
		}},
	}
}

func handles(conn *nats.Conn) (nats.JetStreamContext, jetstream.JetStream, error) {
	legacy, err := bus.RecordedJetStream(conn, nats.MaxWait(time.Minute))
	if err != nil {
		return nil, nil, err
	}
	options := []jetstream.JetStreamOpt{jetstream.WithDefaultTimeout(time.Minute)}
	modern, err := jetstream.New(conn, append(options, siterecord.TypedTrace(conn, options)...)...)
	return legacy, siterecord.JetStreamNew(modern), err
}

func listings(legacy nats.JetStreamContext, modern jetstream.JetStream) (string, error) {
	var names []string
	for name := range legacy.StreamNames() {
		names = append(names, name)
	}
	lister := modern.StreamNames(context.Background())
	for name := range lister.Name() {
		names = append(names, name)
	}
	listed := strings.Join(names, " ")
	if err := lister.Err(); err != nil {
		return listed, err
	}
	_, err := modern.Stream(context.Background(), "S")
	return listed, err
}

func Run(url, records, mode string) error {
	mode, old := strings.CutSuffix(mode, "-old")
	if mode != "denied" && mode != "cutoff" && mode != "listings" {
		return fmt.Errorf("unknown rawparked case %q", mode)
	}
	if records == "" {
		return fmt.Errorf("rawparked requires an evidence destination")
	}
	if err := os.Unsetenv("ENVOY_STOREAUDIT_SITES"); err != nil {
		return err
	}
	conn, err := bus.Dial("generated-rawparked", []string{url}, func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.Opts.UseOldRequestStyle = old
	out := &output{}
	var deniedOnce sync.Once
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
			siterecord.Denied(nc)
			deniedOnce.Do(func() { out.emit(event{Phase: "denied"}) })
			return
		}
		out.emit(event{Phase: "connection-error", Error: err.Error()})
	})
	if err := os.Setenv("ENVOY_STOREAUDIT_SITES", records); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	block := &beforePublication{Context: ctx, entered: make(chan struct{}), release: make(chan struct{}), output: out}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(block.release) }) }
	defer release()
	calls := requests(conn)
	type result struct {
		name string
		err  error
	}
	held := make(chan struct{})
	returned := make(chan result, len(calls))
	start := func(name string, requested request, native context.Context, released <-chan struct{}) {
		go func() {
			reply, err := requested.send(native, ctx, released)
			text := ""
			if reply != nil {
				text = string(reply.Data)
			}
			out.emit(outcome(name, text, err))
			returned <- result{name: name, err: err}
		}()
	}
	waiting := 0
	finished := false
	out.emit(event{Phase: "ready"})
	switch mode {
	case "denied":
		start("blocked", calls[0], block, held)
		<-block.entered
		start("parked", calls[0], ctx, held)
	case "listings":
		legacy, modern, err := handles(conn)
		if err != nil {
			return err
		}
		names, err := listings(legacy, modern)
		out.emit(outcome("listings", names, err))
		finished = true
		out.emit(event{Phase: "finished"})
	}
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		command := strings.TrimSpace(commands.Text())
		if !finished {
			select {
			case early := <-returned:
				return fmt.Errorf("request %s returned before finish: %v", early.name, early.err)
			default:
			}
		}
		switch command {
		case "answered":
			if finished || mode != "cutoff" || waiting != 0 {
				return fmt.Errorf("answered outside an idle cutoff case")
			}
			answered := make(chan struct{})
			close(answered)
			for _, requested := range calls {
				start(requested.name, requested, ctx, answered)
				<-returned
			}
		case "next":
			if finished || mode != "cutoff" || waiting == len(calls) {
				return fmt.Errorf("next outside a cutoff case with a request left")
			}
			start(calls[waiting].name, calls[waiting], ctx, held)
			waiting++
		case "fence":
			if finished {
				return fmt.Errorf("fence after finish")
			}
			siterecord.Denied(conn)
			out.emit(event{Phase: "fenced"})
		case "closing":
			if finished || mode != "cutoff" || waiting != len(calls) {
				return fmt.Errorf("closing outside live cutoff case")
			}
			siterecord.Closing(conn)
			select {
			case early := <-returned:
				return fmt.Errorf("request %s returned during Closing: %v", early.name, early.err)
			default:
			}
			out.emit(event{Phase: "closing", Subscriptions: conn.NumSubscriptions()})
		case "finish":
			if finished || mode == "cutoff" && waiting != len(calls) {
				return fmt.Errorf("finish outside complete live request set")
			}
			conn.Close()
			close(held)
			if mode == "denied" {
				parked := <-returned
				if parked.name != "parked" || !errors.Is(parked.err, nats.ErrConnectionClosed) {
					return fmt.Errorf("parked request returned %s: %v", parked.name, parked.err)
				}
				release()
				blocked := <-returned
				if blocked.name != "blocked" || !errors.Is(blocked.err, nats.ErrConnectionClosed) {
					return fmt.Errorf("blocked request returned %s: %v", blocked.name, blocked.err)
				}
			} else {
				for range calls {
					<-returned
				}
			}
			cancel()
			finished = true
			out.emit(event{Phase: "finished"})
		case "exit":
			if !finished {
				return fmt.Errorf("exit before finish")
			}
			return nil
		default:
			return fmt.Errorf("unknown rawparked command %q", command)
		}
	}
	if err := commands.Err(); err != nil {
		return err
	}
	return fmt.Errorf("rawparked command input closed before exit")
}
