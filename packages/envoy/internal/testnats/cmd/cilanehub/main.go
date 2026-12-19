// Command cilanehub is the CI lane's real-surface and load rig (packages/envoy/loadtest/cilane): a
// three-server nats-server hub admitted through the auth callout, as production's is, the
// deliveries a scenario posts, and the reads that judge what the hub stored, for any kind the lane
// carries.
//
//	cilanehub setup -dir D -data D [-n 3] [-max-file-store 1433Gi]
//	cilanehub callout -dir D -machine M        the auth service (natscallout): webhook-listener and topology
//	cilanehub provision -dir D                 the buckets a listener copies, at 3 copies
//	cilanehub bodies -fixtures DIR -set F -out DIR
//	cilanehub postset -url U -secret S -bodies DIR -prefix P -out F [-redelivery]
//	cilanehub replay -url U -secret-file F -duration D [-corpus DIR -corpus-rate R] [-class ...]... [-sent F]
//	cilanehub notif -dir D -bodies DIR -answers F -out F
//	cilanehub order -watch F -answers F
//	cilanehub apiwatch -dir D -out F [-lanes]
//	cilanehub sample -dir D -out F -listener-pid P -nats-pids a,b,c [-every 5s]
//	cilanehub verify -dir D -sent a.jsonl[,b] -bodies DIR[,DIR] -from-seq N -notif-from-seq N -out F [-lines F] [-kinds k,...] [-start-bytes B]
//	cilanehub limit -dir D -stream S
//	cilanehub flood -dir D -subject S -rate R -size B -duration D [-out F]
//	cilanehub lastseq -dir D -stream S
//	cilanehub streams -dir D
//	cilanehub stats -sent a.jsonl[,b]
//	cilanehub schema -schema F -file F
//
// Every read connects as the hub's admin user (setup writes its seed), which may publish and
// subscribe to everything; the listener and the topology service connect through the callout
// under their production grants. A delivery's answer line, which postset and replay both write,
// is sentLine. verify alone judges what the lane stored; notif and order report what the GitHub
// lane holds and the order the two lanes were published in.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	// Off a pod's own NATS sidecar (4222, 8222): the hub's three servers listen on 14222-14224,
	// route on 16222-16224 and serve monitoring on 18222-18224.
	clientPort      = 14222
	routePort       = 16222
	monitorPort     = 18222
	webhookAccount  = "system:serviceaccount:envoy:cilane-webhook-listener"
	topologyAccount = "system:serviceaccount:envoy:cilane-topology"
)

// exitCode is a command's exit code other than 1, which main exits with without printing it.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprint("exit ", int(e)) }

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: cilanehub <command> [flags]"))
	}
	commands := map[string]func([]string) error{
		"setup": setup, "callout": callout, "provision": provision, "bodies": bodies,
		"postset": postset, "replay": replay, "notif": notif, "order": order, "apiwatch": apiwatch,
		"sample": sample, "verify": verifyCmd, "limit": limit, "flood": flood, "lastseq": lastseq,
		"streams": streams, "stats": stats, "schema": schema,
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
	if err := cmd(os.Args[2:]); err != nil {
		var code exitCode
		if errors.As(err, &code) {
			os.Exit(int(code))
		}
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "cilanehub: %v\n", err)
	os.Exit(1)
}

func urls(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("nats://127.0.0.1:%d", clientPort+i)
	}
	return out
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	dir := fs.String("dir", "", "the directory the configurations and seeds are written to")
	n := fs.Int("n", 3, "servers")
	maxFile := fs.String("max-file-store", "1433Gi", "each server's JetStream file store")
	data := fs.String("data", "", "the root of the servers' store directories")
	_ = fs.Parse(args)
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return err
	}
	if err := keys.WriteSeeds(*dir); err != nil {
		return err
	}
	admin, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	seed, _ := admin.Seed()
	public, _ := admin.PublicKey()
	if err := os.WriteFile(filepath.Join(*dir, "admin.seed"), seed, 0o600); err != nil {
		return err
	}
	auth := testnats.CalloutAuthorization(keys, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	var routes []string
	for i := range *n {
		routes = append(routes, fmt.Sprintf("%q", fmt.Sprintf("nats-route://127.0.0.1:%d", routePort+i)))
	}
	for i := range *n {
		conf := fmt.Sprintf(`server_name: "hub-%d"
listen: "127.0.0.1:%d"
http: "127.0.0.1:%d"
ping_interval: "20s"
ping_max: 2
jetstream {
  store_dir: %q
  max_file_store: %s
}
cluster {
  name: "envoy-hub"
  listen: "127.0.0.1:%d"
  routes: [ %s ]
  no_advertise: true
  ping_interval: "30s"
  ping_max: 2
}
%s`, i, clientPort+i, monitorPort+i, filepath.Join(*data, fmt.Sprintf("js-%d", i)), *maxFile, routePort+i, strings.Join(routes, ", "), auth)
		if err := os.WriteFile(filepath.Join(*dir, fmt.Sprintf("nats-%d.conf", i)), []byte(conf), 0o600); err != nil {
			return err
		}
	}
	fmt.Println("setup: wrote", *n, "server configurations; admin", public)
	return nil
}

func adminConn(dir string) (*natsgo.Conn, error) {
	opt, err := natsgo.NkeyOptionFromSeed(filepath.Join(dir, "admin.seed"))
	if err != nil {
		return nil, err
	}
	return natsgo.Connect(strings.Join(urls(3), ","), opt, natsgo.Name("cilanehub-admin"), natsgo.MaxReconnects(-1))
}

func unsignedServiceToken(account string) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	now := time.Now()
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(55 * time.Minute).Unix()}) + ".unsigned"
}

func writeToken(path, account string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(unsignedServiceToken(account)), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// callout runs the auth service with two services, as BROKER_NATS_SERVICES names them in
// production: the webhook listener of machine -machine (natsgrant.WebhookListener) and the topology
// service (natsgrant.Topology), which envoy-infra topology connects as. Each is granted what the
// natsgrant of the tree this binary is built from grants it. It writes token (the webhook
// listener's) and topology-token, each rewritten every 10 minutes.
func callout(args []string) error {
	fs := flag.NewFlagSet("callout", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	machine := fs.String("machine", "", "the webhook listener's machine id")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	services, err := config.ParseNATSServices(string(config.NATSWebhookListener)+"/"+*machine+"/*="+webhookAccount+" "+string(config.NATSTopology)+"/-/*="+topologyAccount, boot.Settings{})
	if err != nil {
		return err
	}
	service, err := natscallout.Start(ctx, natscallout.Settings{
		URLs: urls(3), SeedFile: filepath.Join(*dir, "service.seed"),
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
	tokens := map[string]string{filepath.Join(*dir, "token"): webhookAccount, filepath.Join(*dir, "topology-token"): topologyAccount}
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

func provision(args []string) error {
	fs := flag.NewFlagSet("provision", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	replicas := fs.Int("replicas", 3, "copies of each bucket")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err = bustest.Provision(conn, *replicas)
		if err == nil || time.Now().After(deadline) {
			break
		}
		fmt.Fprintln(os.Stderr, "provision: again after:", err)
		time.Sleep(3 * time.Second)
	}
	if err != nil {
		return err
	}
	fmt.Println("provision: the buckets a listener copies, at", *replicas, "copies")
	return nil
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func list(value string) []string {
	var out []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func eventOf(name string) string {
	event, _, _ := strings.Cut(name, "-")
	return event
}
