package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testnatsstream"
)

const readyPace = time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "natsd: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	calloutWSSPort := flags.Int("callout-wss-port", 0, "with -callout-keys, also take WebSocket clients over TLS on this port (-1: one that the kernel picks), by a certificate for the address that is in (or is made in) that directory: wss-cert.pem and wss-key.pem")
	staticSeed := flags.String("callout-static-seed", "", "with -callout-keys, the seed file (made when absent) of one user that the server admits with no callout and with every right")
	envoyStream := flags.Bool("envoy-stream", false, "provision the Envoy notification stream before reporting it ready")
	clickHouseDurable := flags.Bool("clickhouse-durable", false, "with -envoy-stream, create ClickHouse's consumer on the stream, as a listener does")
	privateProjects := flags.Bool("private-projects", false, "provision the private-projects topology row")
	claimFor := flags.Int("claim-for", 0, "with no -a, claim the address for this process id (a script's own, which outlasts a restart) rather than for natsd's own; the claim is free once that process exits, and a later claim sweeps its file")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return err
	}
	if opts == nil {
		return nil
	}
	if (*envoyStream || *privateProjects) && *calloutDir != "" {
		return errors.New("-envoy-stream and -private-projects cannot be used with -callout-keys")
	}
	if *calloutWSSPort != 0 && *calloutDir == "" {
		return errors.New("-callout-wss-port needs -callout-keys")
	}
	if *clickHouseDurable && !*envoyStream {
		return errors.New("-clickhouse-durable needs -envoy-stream")
	}
	if *staticSeed != "" && *calloutDir == "" {
		return errors.New("-callout-static-seed needs -callout-keys")
	}
	host, release, err := listenHost(opts.Host, *claimFor)
	if err != nil {
		return err
	}
	defer release()
	var admin nkeys.KeyPair
	if *calloutDir != "" {
		if admin, err = nkeys.CreateUser(); err != nil {
			return err
		}
		adminKey, err := admin.PublicKey()
		if err != nil {
			return err
		}
		config, err := calloutConfig(*calloutDir, adminKey, *staticSeed)
		if err != nil {
			return err
		}
		if err := opts.ProcessConfigFile(config); err != nil {
			return fmt.Errorf("read %s: %w", config, err)
		}
		// makeStreams makes the topology table's streams, whose byte limits the store reserves.
		opts.JetStreamMaxStore = int64(testnats.LargeFileStoreLimit)
	}
	if *calloutWSSPort != 0 {
		certificate, err := wssCertificate(*calloutDir, host)
		if err != nil {
			return err
		}
		opts.Websocket.Port = *calloutWSSPort
		opts.Websocket.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	}
	testnats.ListenOn(opts, host)
	opts.JetStream = true
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return err
	}
	srv.ConfigureLogger()
	stopped := make(chan struct{})
	go func() {
		srv.WaitForShutdown()
		close(stopped)
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	returned := make(chan struct{})
	defer func() {
		<-returned
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	go func() {
		defer close(returned)
		srv.Start()
	}()
	ready := make(chan error, 1)
	go func() {
		for !srv.ReadyForConnections(readyPace) {
			select {
			case <-stopped:
				return
			default:
			}
		}
		if admin != nil {
			ready <- makeStreams(srv.ClientURL(), admin)
			return
		}
		ready <- nil
	}()
	select {
	case err := <-ready:
		if err != nil {
			return err
		}
		var streamName string
		if *envoyStream {
			config, err := testnatsstream.Provision([]string{srv.ClientURL()}, testnatsstream.Settings{
				Replicas: 1, Environment: testnats.SeedOnly(""),
			})
			if err != nil {
				return err
			}
			streamName = config.Name
		}
		if *clickHouseDurable {
			if err := withJetStream(srv.ClientURL(), func(js nats.JetStreamContext) error {
				durable := bus.ClickHouseDurableConfig()
				_, err := js.AddConsumer(streamName, &durable)
				return err
			}); err != nil {
				return fmt.Errorf("create %s on %s: %w", bus.ClickHouseDurable, streamName, err)
			}
		}
		if *privateProjects {
			if err := withJetStream(srv.ClientURL(), func(js nats.JetStreamContext) error {
				return bustest.ProvisionPrivateProjects(js, 1)
			}); err != nil {
				return err
			}
			fmt.Println("natsd: provisioned KV_envoy_private_projects")
		}
		if streamName != "" {
			fmt.Printf("natsd: provisioned %s\n", streamName)
		}
		<-signals
	case <-signals:
	case <-stopped:
		return fmt.Errorf("the server on %s:%d shut down before it accepted a connection", opts.Host, opts.Port)
	}
	return nil
}

func withJetStream(url string, do func(nats.JetStreamContext) error) error {
	conn, err := nats.Connect(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	return do(js)
}

func listenHost(requested string, claimFor int) (string, func(), error) {
	if requested != "" {
		if ip := net.ParseIP(requested); ip == nil || !ip.IsLoopback() {
			return "", nil, fmt.Errorf("-a %s is no loopback address; natsd listens on loopback only", requested)
		}
		return requested, func() {}, nil
	}
	dir, owner := testport.ClaimDir(), os.Getpid()
	if claimFor < 0 {
		return "", nil, fmt.Errorf("-claim-for %d names no process", claimFor)
	}
	if claimFor != 0 {
		owner = claimFor
	}
	host, err := testport.Claim(dir, owner)
	if err != nil {
		return "", nil, err
	}
	if owner != os.Getpid() {
		return host, func() {}, nil
	}
	return host, func() {
		if err := testport.Release(dir, host, owner); err != nil {
			fmt.Fprintf(os.Stderr, "natsd: release the claim on %s: %v\n", host, err)
		}
	}, nil
}

var calloutSeeds = [3]string{"service.seed", "issuer.seed", "xkey.seed"}

func adminUser(nkey string) testnats.StaticUser {
	return testnats.StaticUser{NKey: nkey, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
}

const makeStreamsWait = time.Minute

func makeStreams(url string, admin nkeys.KeyPair) error {
	adminKey, err := admin.PublicKey()
	if err != nil {
		return err
	}
	conn, err := nats.Connect(url, nats.Nkey(adminKey, admin.Sign), nats.Name("natsd-admin"))
	if err != nil {
		return fmt.Errorf("connect as the admin user: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), makeStreamsWait)
	defer cancel()
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return err
	}
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if !stream.Copied {
			continue
		}
		if _, err := js.KeyValue(stream.Bucket.Bucket); !errors.Is(err, nats.ErrBucketNotFound) {
			if err != nil {
				return fmt.Errorf("read the copied bucket %s as the admin user: %w", stream.Name, err)
			}
			continue
		}
		if _, err := js.CreateKeyValue(stream.Bucket); err != nil {
			return fmt.Errorf("create the copied bucket %s as the admin user: %w", stream.Name, err)
		}
	}
	if err := streamset.EnsureStreams(ctx, conn, streamset.Settings{}); err != nil {
		return fmt.Errorf("make the declared streams as the admin user: %w", err)
	}
	fmt.Println("natsd: made the declared streams as its admin user")
	return nil
}

func calloutConfig(dir, adminKey, staticSeed string) (string, error) {
	keys, err := readCalloutKeys(dir)
	if errors.Is(err, fs.ErrNotExist) {
		keys, err = writeCalloutKeys(dir)
	}
	if err != nil {
		return "", err
	}
	static := []testnats.StaticUser{adminUser(adminKey)}
	if staticSeed != "" {
		public, err := staticUserKey(staticSeed)
		if err != nil {
			return "", err
		}
		static = append(static, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	}
	path := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(path, []byte(testnats.CalloutConfig(keys, static...)), 0o600); err != nil {
		return "", fmt.Errorf("write the callout configuration: %w", err)
	}
	return path, nil
}

func staticUserKey(path string) (string, error) {
	seed, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		seed, err = writeUserSeed(path)
	}
	if err != nil {
		return "", fmt.Errorf("the static user's seed: %w", err)
	}
	pair, err := nkeys.FromSeed(seed)
	if err != nil {
		return "", fmt.Errorf("%s holds no user's seed: %w", path, err)
	}
	public, err := pair.PublicKey()
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return "", fmt.Errorf("%s holds no user's seed", path)
	}
	return public, nil
}

func writeUserSeed(path string) ([]byte, error) {
	pair, err := nkeys.CreateUser()
	if err != nil {
		return nil, err
	}
	seed, err := pair.Seed()
	if err != nil {
		return nil, err
	}
	return seed, os.WriteFile(path, seed, 0o600)
}

func readCalloutKeys(dir string) (testnats.CalloutKeys, error) {
	var keys testnats.CalloutKeys
	targets := [3][2]*string{
		{&keys.ServiceSeed, &keys.ServicePublic},
		{&keys.IssuerSeed, &keys.IssuerPublic},
		{&keys.XKeySeed, &keys.XKeyPublic},
	}
	var missing []string
	for index, name := range calloutSeeds {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return keys, fmt.Errorf("read %s: %w", name, err)
		}
		pair, err := nkeys.FromSeed(raw)
		if err != nil {
			return keys, fmt.Errorf("%s holds no seed: %w", name, err)
		}
		public, err := pair.PublicKey()
		if err != nil {
			return keys, fmt.Errorf("%s: %w", name, err)
		}
		*targets[index][0], *targets[index][1] = string(raw), public
	}
	switch len(missing) {
	case 0:
		return keys, nil
	case len(calloutSeeds):
		return keys, fs.ErrNotExist
	}
	return keys, fmt.Errorf("%s holds some of the callout's seeds but not %s", dir, missing[0])
}

func writeCalloutKeys(dir string) (testnats.CalloutKeys, error) {
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return keys, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return keys, err
	}
	for index, seed := range [3]string{keys.ServiceSeed, keys.IssuerSeed, keys.XKeySeed} {
		if err := os.WriteFile(filepath.Join(dir, calloutSeeds[index]), []byte(seed), 0o600); err != nil {
			return keys, fmt.Errorf("write %s: %w", calloutSeeds[index], err)
		}
	}
	return keys, nil
}

func wssCertificate(dir, host string) (tls.Certificate, error) {
	certFile, keyFile := filepath.Join(dir, "wss-cert.pem"), filepath.Join(dir, "wss-key.pem")
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	hasCert, hasKey := !errors.Is(certErr, fs.ErrNotExist), !errors.Is(keyErr, fs.ErrNotExist)
	if hasCert != hasKey {
		return tls.Certificate{}, fmt.Errorf("%s holds one of wss-cert.pem and wss-key.pem without the other", dir)
	}
	if hasCert {
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return pair, err
		}
		if now := time.Now(); pair.Leaf.VerifyHostname(host) == nil && now.After(pair.Leaf.NotBefore) && now.Before(pair.Leaf.NotAfter) {
			return pair, nil
		}
	}
	return makeWSSCertificate(certFile, keyFile, host)
}

func makeWSSCertificate(certFile, keyFile, host string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		IPAddresses:           []net.IP{net.ParseIP(host)},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	for file, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der},
		keyFile:  {Type: "PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
			return tls.Certificate{}, fmt.Errorf("write %s: %w", file, err)
		}
	}
	return tls.LoadX509KeyPair(certFile, keyFile)
}
