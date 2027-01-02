package dispatchcli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient"
)

func (x *commandExec) DryRun() bool {
	dry, _ := x.cmd.Flags().GetBool("dry-run")
	return dry
}

func (x *commandExec) Written(line string) {
	machine, _ := x.cmd.Flags().GetBool("json")
	if machine || flagValue(x.cmd, "fields") != "" || x.writtenErr != nil || line == "" {
		return
	}
	if utf8.RuneCountInString(line) > clikit.HostTextLimit/2 {
		if host := x.Getenv("DISPATCH_HOST"); host == "claude" || host == "codex" {
			return
		}
	}
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	_, x.writtenErr = io.WriteString(x.stdout, line)
	x.writtenLine = line
}

func (x *commandExec) Warn(line string) {
	x.notices = append(x.notices, strings.NewReplacer("\n", " ", "\r", " ").Replace(line))
}

func (x *commandExec) Link(path string) string {
	if public := strings.TrimRight(strings.TrimSpace(x.Getenv("DISPATCH_PUBLIC_URL")), "/"); public != "" {
		return public + path
	}
	return x.DispatchURL() + path
}

func (x *commandExec) Subscriptions(ctx context.Context) ([]string, bool) {
	if x.DryRun() || x.sessionless {
		return nil, false
	}
	if x.subscriptions == nil {
		x.subscriptions = sync.OnceValues(func() ([]string, bool) { return x.sessionSubscriptions(ctx) })
	}
	return x.subscriptions()
}

func (x *commandExec) sessionSubscriptions(parent context.Context) ([]string, bool) {
	identity, err := x.Session(parent)
	if err != nil || identity.Session == "" {
		return nil, false
	}
	ctx, cancel := withClockTimeout(parent, x.clock, 1500*time.Millisecond)
	defer cancel()
	settings, err := envoysettings.Load(func(name string) (string, bool) {
		value := x.Getenv(name)
		return value, value != ""
	}, "")
	if err != nil || !settings.Enabled {
		return nil, false
	}
	bearer, err := settings.Bearer(ctx)
	if err != nil || bearer == "" && x.Getenv("AGENT_SECRETS_URL") == "" {
		return nil, false
	}
	client, err := listenerclient.NewCaller(ctx, listenerclient.Options{
		BaseURL: settings.URL, Bearer: bearer, Lookup: x.Getenv, OwnerSession: tradeIdentity(identity.Session),
		Managed: bearer == "", UserAgent: x.UserAgent(x.cmd.CommandPath()),
	})
	if err != nil {
		return nil, false
	}
	answer, err := client.Interest(ctx, identity.Session)
	if err == nil {
		return answer.Value.Topics, true
	}
	var response *listenerclient.Error
	return nil, errors.As(err, &response) && response.Status == http.StatusNotFound
}
