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

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/verify"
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
	graph, err := natslayout.DeclaredGraphOf(file)
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: %w", err)
	}
	digest, err := graph.Digest()
	if err != nil {
		return declaration{}, fmt.Errorf("natsproof: could not compare: %w", err)
	}
	if err := hiddenSettings(graph).refusal(); err != nil {
		return declaration{}, err
	}
	raw, err := loadedAccounts(file)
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

func loadedAccounts(file []byte) (accounts map[string]json.RawMessage, err error) {
	refused := errors.New("natsproof: could not compare: nats-server " + natsserver.VERSION + " does not load the accounts of the hub's file")
	declared := &natsserver.Options{}
	if err := declared.ProcessConfigString(string(file)); err != nil {
		return nil, refused
	}
	for _, account := range declared.Accounts {
		if name := account.Name; name == "." || name == ".." || strings.Contains(name, "/") {
			return nil, fmt.Errorf("natsproof: could not compare, and another run does not help: nats-server would keep the store of the account %q of the hub's file outside the account's own directory", name)
		}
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
	loaded := map[string]*natsserver.AccountInfo{}
	accounts = map[string]json.RawMessage{}
	for _, name := range list.Accounts {
		answer, err := srv.Accountz(&natsserver.AccountzOptions{Account: name})
		if err != nil {
			return nil, refused
		}
		loaded[name] = answer.Account
		if accounts[name], err = json.Marshal(answer.Account); err != nil {
			return nil, refused
		}
	}
	return accounts, hiddenExports(loaded).refusal()
}

var (
	shownOfExports = map[string][]string{"service": {"service", "accounts", "response_type", "response_threshold"}, "stream": {"stream", "accounts"}}
	shownOfImports = map[string][]string{"service": {"service", "to"}, "stream": {"stream", "to", "prefix"}}
)

func hiddenSettings(graph natslayout.DeclaredGraph) hidden {
	var h hidden
	h.fields("the top level", graph.Options, "mappings", "leafnodes")
	h.mappings("the top level", graph.Options["mappings"])
	for _, name := range slices.Sorted(maps.Keys(graph.Accounts)) {
		at := fmt.Sprintf("account %q", name)
		account := graph.Accounts[name]
		h.fields(at, account, "jetstream", "exports", "imports", "mappings")
		if stream, ok := account["jetstream"]; ok && stream != "enabled" {
			h.add(at + ": a jetstream that is not enabled alone")
		}
		h.rows(at+": an export", account["exports"], shownOfExports)
		h.rows(at+": an import", account["imports"], shownOfImports)
		h.mappings(at, account["mappings"])
	}
	return h
}

func hiddenExports(accounts map[string]*natsserver.AccountInfo) hidden {
	var h hidden
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		for _, imported := range accounts[name].Imports {
			subject, matching := string(imported.Subject), map[string]bool{}
			if exporter := accounts[imported.Account]; exporter != nil {
				for _, export := range exporter.Exports {
					if filter := string(export.Subject); export.Type == imported.Type && natsserver.SubjectMatchesFilter(subject, filter) {
						matching[filter] = true
					}
				}
			}
			if len(matching) > 1 && !matching[subject] {
				h.add(fmt.Sprintf("account %q: an import: which of the exports that match its subject it takes", name))
			}
		}
	}
	return h
}

type hidden []string

func (h hidden) refusal() error {
	if len(h) == 0 {
		return nil
	}
	return errors.New("natsproof: could not compare, and another run does not help: no server's answer shows these settings of the hub's file: " + strings.Join(h, "; "))
}

func (h *hidden) add(setting string) {
	if !slices.Contains(*h, setting) {
		*h = append(*h, setting)
	}
}

func (h *hidden) fields(at string, value any, shown ...string) {
	block, _ := value.(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if !slices.Contains(shown, key) {
			h.add(at + ": " + key)
		}
	}
}

func (h *hidden) rows(at string, value any, shown map[string][]string) {
	rows, _ := value.([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		for kind, fields := range shown {
			if crossing, ok := row[kind]; ok {
				h.fields(at, row, fields...)
				h.fields(at+"'s "+kind, crossing, "account", "subject")
				h.placeholder(at, crossing)
				if reference, imported := crossing.(map[string]any); imported {
					h.placeholder(at, reference["subject"])
				}
			}
		}
		h.placeholder(at, row["to"])
		h.placeholder(at, row["prefix"])
		if row["to"] != nil && row["prefix"] != nil {
			h.add(at + ": to beside prefix")
		}
	}
}

func (h *hidden) placeholder(at string, subject any) {
	if text, _ := subject.(string); verify.Placeholder(text) != "" {
		h.add(at + ": a subject with a placeholder")
	}
}

func (h *hidden) mappings(at string, value any) {
	mappings, _ := value.(map[string]any)
	sources := slices.Sorted(maps.Keys(mappings))
	for i, source := range sources {
		h.placeholder(at+": a mapping", source)
		if mappings[source] == "" {
			h.add(at + ": a mapping: an empty destination")
		}
		if slices.ContainsFunc(sources[:i], func(other string) bool { return natsserver.SubjectsCollide(source, other) }) {
			h.add(at + ": the order of two mappings that overlap")
		}
		destinations, _ := mappings[source].([]any)
		for _, destination := range destinations {
			h.fields(at+": a mapping", destination, "destination", "weight", "cluster")
		}
	}
}
