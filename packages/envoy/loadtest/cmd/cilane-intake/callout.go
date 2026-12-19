package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
)

// unsignedServiceToken is a platform token naming account, issued now and lapsing in 55 minutes,
// which this rig's auth service reads unverified, as cilanehub's does.
func unsignedServiceToken(account string, now time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(55 * time.Minute).Unix()}) + ".unsigned"
}

func writeToken(path, account string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(unsignedServiceToken(account, time.Now())), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// calloutServices is BROKER_NATS_SERVICES as this rig's auth service reads it: the webhook listener
// of machine, the topology service and Dispatch, each granted what the natsgrant of the tree this
// binary is built from grants it, as production's broker does.
func calloutServices(machine string) string {
	return string(config.NATSWebhookListener) + "/" + machine + "/*=" + webhookAcct + " " +
		string(config.NATSTopology) + "/-/*=" + topologyAcct + " " +
		string(config.NATSDispatch) + "/dispatch/*=" + dispatchAcct
}

// callout runs the auth service on the hub cilanehub setup wrote to -dir, admitting the webhook
// listener of -machine, the topology service and Dispatch, and writes token, topology-token and
// dispatch-token, each rewritten every 10 minutes. It prints "callout: ready" once the service
// answers, which cilane/common.sh's start_hub waits for (HUB_CALLOUT).
func callout(args []string) error {
	fs := flag.NewFlagSet("callout", flag.ExitOnError)
	dir := fs.String("dir", "", "cilanehub setup's directory")
	machine := fs.String("machine", "", "the webhook listener's machine id")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	services, err := config.ParseNATSServices(calloutServices(*machine), boot.Settings{})
	if err != nil {
		return err
	}
	service, err := natscallout.Start(ctx, natscallout.Settings{
		URLs: urls(), SeedFile: filepath.Join(*dir, "service.seed"),
		IssuerSeedFile: filepath.Join(*dir, "issuer.seed"), XKeySeedFile: filepath.Join(*dir, "xkey.seed"), Services: services,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			parts := strings.Split(raw, ".")
			if len(parts) != 3 {
				return identity.Caller{}, errors.New("not a token")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				return identity.Caller{}, err
			}
			var claims struct {
				Sub      string
				Iat, Exp int64
			}
			if err := json.Unmarshal(payload, &claims); err != nil {
				return identity.Caller{}, err
			}
			return identity.Caller{Account: identity.Account{Kind: services[0].Account.Kind, Address: claims.Sub},
				IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
		},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	if err != nil {
		return fmt.Errorf("start the auth service: %w", err)
	}
	defer service.Close()
	ready, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := service.Ready(ready); err != nil {
		return fmt.Errorf("the auth service is not ready: %w", err)
	}
	tokens := map[string]string{
		filepath.Join(*dir, "token"):          webhookAcct,
		filepath.Join(*dir, "topology-token"): topologyAcct,
		filepath.Join(*dir, dispatchToken):    dispatchAcct,
	}
	write := func() error {
		for path, account := range tokens {
			if err := writeToken(path, account); err != nil {
				return err
			}
		}
		return nil
	}
	if err := write(); err != nil {
		return err
	}
	fmt.Println("callout: ready")
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := write(); err != nil {
				fmt.Fprintln(os.Stderr, "callout: token rewrite:", err)
			}
		}
	}
}
