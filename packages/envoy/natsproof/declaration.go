package natsproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/natslayout"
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
	prepared, err := natslayout.PrepareConf(file, natslayout.ConfAllowance{})
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: the hub's file: %w", err)
	}
	if hidden, err := hiddenSettings(string(prepared)); err != nil {
		return declaration{}, err
	} else if len(hidden) > 0 {
		return declaration{}, fmt.Errorf("natsproof: could not compare, and another run does not help: no server's answer shows these settings of the hub's file: %s", strings.Join(hidden, "; "))
	}
	raw, err := loadedAccounts(string(prepared))
	if err != nil {
		return declaration{}, err
	}
	accounts, err := accountsOf(raw)
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: the hub's file, read by nats-server %s: %w", natsserver.VERSION, err)
	}
	return declaration{entry: entry, digest: digest, accounts: accounts}, nil
}

const (
	referenceStart = 30 * time.Second
	referenceStore = 1 << 20
)

func loadedAccounts(prepared string) (accounts map[string]json.RawMessage, err error) {
	refused := errors.New("natsproof: could not compare: nats-server " + natsserver.VERSION + " does not load the accounts of the hub's file")
	declared := &natsserver.Options{}
	if err := declared.ProcessConfigString(prepared); err != nil {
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

func hiddenSettings(prepared string) ([]string, error) {
	parsed, err := conf.Parse(prepared)
	if err != nil {
		return nil, errors.New("natsproof: could not compare: nats-server's configuration parser refuses the hub's file")
	}
	var h hidden
	root := h.fields("the top level", parsed, "authorization", "no_auth_user", "ping_interval", "ping_max", "server_tags", "server_metadata", "accounts", "mappings", "leafnodes")
	h.mappings("the top level", root["mappings"])
	accounts, _ := root["accounts"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		at := fmt.Sprintf("account %q", name)
		account := h.fields(at, accounts[name], "jetstream", "users", "default_permissions", "exports", "imports", "mappings")
		if stream, ok := account["jetstream"]; ok && stream != "enabled" {
			h.add(at + ": a jetstream that is not enabled alone")
		}
		h.rows(at+": an export", account["exports"], "service", "stream", "accounts", "response_type", "response_threshold")
		h.rows(at+": an import", account["imports"], "service", "stream", "to", "prefix")
		h.mappings(at, account["mappings"])
	}
	return h, nil
}

type hidden []string

func (h *hidden) add(setting string) {
	if !slices.Contains(*h, setting) {
		*h = append(*h, setting)
	}
}

func (h *hidden) fields(at string, value any, shown ...string) map[string]any {
	block, _ := value.(map[string]any)
	fields := make(map[string]any, len(block))
	for _, key := range slices.Sorted(maps.Keys(block)) {
		lower := strings.ToLower(key)
		fields[lower] = block[key]
		if !slices.Contains(shown, lower) {
			h.add(at + ": " + lower)
		}
	}
	return fields
}

func (h *hidden) rows(at string, value any, shown ...string) {
	rows, _ := value.([]any)
	for _, row := range rows {
		fields := h.fields(at, row, shown...)
		for _, kind := range []string{"service", "stream"} {
			h.fields(at+"'s "+kind, fields[kind], "account", "subject")
		}
	}
}

func (h *hidden) mappings(at string, value any) {
	mappings, _ := value.(map[string]any)
	for _, source := range slices.Sorted(maps.Keys(mappings)) {
		destinations, _ := mappings[source].([]any)
		for _, destination := range destinations {
			h.fields(at+": a mapping", destination, "destination", "weight", "cluster")
		}
	}
}
