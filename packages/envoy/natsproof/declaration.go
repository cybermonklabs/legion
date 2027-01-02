package natsproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

type declaration struct {
	entry, digest string
	accounts      map[string]account
}

func declarationOf(file []byte) (declaration, error) {
	entry, err := natslayout.FileEntryOf(file)
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: the hub's file does not name itself: %w", err)
	}
	digest, err := natslayout.DeclaredGraphDigestOf(file)
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: %w", err)
	}
	graph, err := natslayout.DeclaredGraphOf(file)
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: %w", err)
	}
	if err := refuseOtherForms(graph); err != nil {
		return declaration{}, err
	}
	loaded, err := loadedAccounts(file)
	if err != nil {
		return declaration{}, err
	}
	accounts := make(map[string]account, len(loaded))
	for name, raw := range loaded {
		if accounts[name], err = accountOf(name, raw); err != nil {
			return declaration{}, fmt.Errorf("natsproof: could not compare: the hub's file, read by nats-server %s: account %q: %w", natsserver.VERSION, name, err)
		}
	}
	return declaration{entry: entry, digest: digest, accounts: accounts}, nil
}

const (
	referenceStart = 30 * time.Second
	referenceStore = 1 << 20
)

func loadedAccounts(file []byte) (accounts map[string]json.RawMessage, err error) {
	refused := errors.New("natsproof: could not compare: nats-server " + natsserver.VERSION + " does not load the accounts of the hub's file")
	declared := &natsserver.Options{}
	if err := declared.ProcessConfigString(string(file)); err != nil {
		return nil, refused
	}
	store, err := os.MkdirTemp("", "envoy-natsproof-")
	if err != nil {
		return nil, fmt.Errorf("natsproof: could not compare: a directory for temporary files: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(store)) }()
	srv, err := natsserver.NewServer(&natsserver.Options{
		ServerName: "envoy-natsproof", Accounts: declared.Accounts, DontListen: true, NoSigs: true, NoLog: true,
		JetStream: true, StoreDir: store, JetStreamMaxMemory: referenceStore, JetStreamMaxStore: referenceStore,
	})
	if err != nil {
		return nil, refused
	}
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	srv.Start()
	if !srv.ReadyForConnections(referenceStart) || !srv.JetStreamEnabled() {
		return nil, refused
	}
	list, err := srv.Accountz(nil)
	if err != nil {
		return nil, refused
	}
	accounts = map[string]json.RawMessage{}
	for _, name := range list.Accounts {
		answer, err := srv.Accountz(&natsserver.AccountzOptions{Account: name})
		if err != nil {
			return nil, refused
		}
		if accounts[name], err = json.Marshal(answer.Account); err != nil {
			return nil, refused
		}
	}
	return accounts, nil
}
