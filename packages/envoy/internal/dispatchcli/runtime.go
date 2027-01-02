package dispatchcli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
)

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

type runtimeFrame struct {
	getenv            func(string) string
	clock             dispatchclient.Clock
	version           string
	stdio             Stdio
	exit              ExitCode
	transports        sync.Map
	resolveCredential func(context.Context, string) (dispatchclient.Doer, error)
	configOnce        sync.Once
	config            dispatchSettings
	configErr         error
}

func (f *runtimeFrame) Getenv(name string) string   { return f.getenv(name) }
func (f *runtimeFrame) Clock() dispatchclient.Clock { return f.clock }

func (f *runtimeFrame) UserAgent(commandPath string) string {
	version, _, _ := strings.Cut(f.version, " ")
	agent := "dispatch/" + version
	if path := strings.TrimPrefix(commandPath, "dispatch "); path != "" && path != "dispatch" {
		return agent + " (" + path + ")"
	}
	return agent
}

func (f *runtimeFrame) clientOptions(ctx context.Context, session, userAgent string, project bool) (dispatchclient.Options, error) {
	opts := dispatchclient.Options{
		UserAgent: userAgent, Clock: f.clock, Cache: filepath.Join(stateRoot(f.getenv), "openapi"),
	}
	var err error
	if project {
		opts.BaseURL, opts.Doer, err = f.projectCredential()
		return opts, err
	}
	if opts.Doer, err = f.credentialFor(session).resolve(ctx); err != nil {
		return dispatchclient.Options{}, err
	}
	if opts.BaseURL, err = f.dispatchURL(); err != nil {
		return dispatchclient.Options{}, err
	}
	opts.RefreshDoer = func(ctx context.Context) (dispatchclient.Doer, error) { return f.credential(ctx, session) }
	return opts, nil
}

func (f *runtimeFrame) CheckOperation(ctx context.Context, session, method, pathTemplate string, queryKeys ...string) error {
	doc := tools.Public
	if strings.HasPrefix(pathTemplate, "/api/internal/") {
		doc = tools.Internal
	} else if strings.HasPrefix(pathTemplate, "/api/v1/") {
		doc = tools.Unlisted
	}
	if doc == tools.Unlisted {
		return nil
	}
	opts, err := f.clientOptions(ctx, session, f.UserAgent("dispatch"), false)
	if err != nil {
		return commandFailure(err, nil)
	}
	index := dispatchclient.NewIndex(opts)
	return commandFailure(index.Check(ctx, tools.Route{Method: method, Path: pathTemplate, Document: doc}, queryKeys, nil), nil)
}

func (x *commandExec) resolveClient(ctx context.Context) error {
	if x.client != nil {
		return nil
	}
	var session string
	if !x.sessionless {
		identity, err := x.Session(ctx)
		if err != nil {
			return err
		}
		session = tradeIdentity(identity.Session)
	}
	opts, err := x.clientOptions(ctx, session, x.UserAgent(x.cmd.CommandPath()), x.sessionless)
	if err != nil {
		return err
	}
	x.index = dispatchclient.NewIndex(opts)
	opts.Index = x.index
	x.client = dispatchclient.New(opts)
	return nil
}

func (x *commandExec) OpenAPI(ctx context.Context, doc tools.Document) ([]byte, bool, error) {
	if x.DryRun() {
		return nil, false, clikit.Usage("--dry-run cannot read an OpenAPI document.")
	}
	if doc != tools.Public && doc != tools.Internal {
		return nil, false, clikit.Failure(clikit.Problem{Code: "UNKNOWN_OPENAPI_DOCUMENT", Detail: "Choose the public or internal OpenAPI document."})
	}
	base, err := x.dispatchURL()
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := withClockTimeout(ctx, x.clock, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+string(doc), nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", x.UserAgent(x.cmd.CommandPath()))
	response, err := dispatchclient.Retry(ctx, oneExchangeHTTP(), x.clock, req)
	if err != nil {
		return nil, false, clikit.Failure(clikit.Problem{Code: clikit.CodeTransport, Detail: "Could not read " + string(doc) + ": " + err.Error()})
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, false, clikit.Failure(clikit.Problem{Code: "OPENAPI_REFUSED", Status: response.StatusCode, Detail: fmt.Sprintf("%s returned HTTP %d.", doc, response.StatusCode)})
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, false, clikit.Failure(clikit.Problem{Code: clikit.CodeTransport, Detail: "Could not read " + string(doc) + ": " + err.Error()})
	}
	return body, true, nil
}

func (x *commandExec) Print(kind clikit.Kind, body []byte, text string) error {
	machine, _ := x.cmd.Flags().GetBool("json")
	output := clikit.Output{JSON: machine, Fields: flagValue(x.cmd, "fields")}
	var host string
	if output.Fields != "" || !machine && len(text) > clikit.HostTextLimit {
		host = x.Getenv("DISPATCH_HOST")
	}
	if !machine && len(text) > clikit.HostTextLimit && (host == "claude" || host == "codex") {
		if identity, err := x.Session(x.cmd.Context()); err == nil && identity.Session != "" {
			if dir, err := sessionDirectory(stateRoot(x.getenv), identity.Session); err == nil {
				output.Cut = &clikit.TextCut{Limit: clikit.HostTextLimit, Dir: filepath.Join(dir, "out"), Capped: func() bool { return true }}
			}
		}
	}
	return output.Write(x.cmd.OutOrStdout(), kind, body, text)
}

func withClockTimeout(parent context.Context, clock dispatchclient.Clock, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	timer := clock.After(limit)
	go func() {
		select {
		case <-timer:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(nil) }
}
