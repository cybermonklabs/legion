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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type event struct {
	Phase string `json:"phase"`
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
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

func requests(conn *nats.Conn) []func(context.Context, context.Context) error {
	first := func(native, observed context.Context) error {
		recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
		_, err := conn.RequestWithContext(native, "$JS.API.STREAM.INFO.S", nil)
		recorded.Returned(err)
		return err
	}
	unrelated := func(value string) string { return value }
	_ = unrelated("separating-literal")
	second := func(native, observed context.Context) error {
		recorded := siterecord.Raw(observed, conn, "$JS.API.STREAM.INFO.S")
		_, err := conn.RequestWithContext(native, "$JS.API.STREAM.INFO.S", nil)
		recorded.Returned(err)
		return err
	}
	return []func(context.Context, context.Context) error{first, second}
}

func Run(url, records, mode string) error {
	if mode != "denied" && mode != "cutoff" {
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
	returned := make(chan result, 2)
	start := func(name string, which int, native context.Context) {
		go func() {
			err := calls[which](native, ctx)
			text := ""
			if err != nil {
				text = err.Error()
			}
			out.emit(event{Phase: "returned", Name: name, Error: text})
			returned <- result{name: name, err: err}
		}()
	}
	out.emit(event{Phase: "ready"})
	if mode == "denied" {
		start("blocked", 0, block)
		<-block.entered
		start("parked", 0, ctx)
	} else {
		start("first", 0, ctx)
	}
	secondStarted := mode == "denied"
	finished := false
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
		case "second":
			if finished || mode != "cutoff" || secondStarted {
				return fmt.Errorf("second outside first live cutoff request")
			}
			secondStarted = true
			start("second", 1, ctx)
		case "fence":
			if finished {
				return fmt.Errorf("fence after finish")
			}
			siterecord.Denied(conn)
			out.emit(event{Phase: "fenced"})
		case "closing":
			if finished || mode != "cutoff" || !secondStarted {
				return fmt.Errorf("closing outside live cutoff case")
			}
			siterecord.Closing(conn)
			select {
			case early := <-returned:
				return fmt.Errorf("request %s returned during Closing: %v", early.name, early.err)
			default:
			}
			out.emit(event{Phase: "closing"})
		case "finish":
			if finished || !secondStarted {
				return fmt.Errorf("finish outside complete live request set")
			}
			conn.Close()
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
				for range 2 {
					result := <-returned
					if !errors.Is(result.err, nats.ErrConnectionClosed) {
						return fmt.Errorf("request %s returned %v", result.name, result.err)
					}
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
