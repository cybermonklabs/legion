package natslayout

import (
	"fmt"
	"maps"
	"slices"
)

const (
	// OldHubAPI is the JetStream API of the old servers as the mirrors on the new ones name it. A leaf connection
	// carries nothing under $JS.API, so the old servers map this name to it.
	OldHubAPI = "$JS.OLD.API"

	// HubLinkAccount is the account of the new servers in which the connections of the old ones arrive. No user
	// sits in it.
	HubLinkAccount = "HUB_LINK"

	// HubLinkPort is the port on which the new servers take those connections.
	HubLinkPort = 7422

	// HubLinkSeedVariable is the environment variable from which an old server reads the seed of the key that it
	// signs in with. nats-server refuses to start, and refuses a reload, where its file names a variable that is
	// not set.
	HubLinkSeedVariable = "NATS_HUB_LINK_SEED"
)

// HubLinkVariables binds the one variable that an auth.conf holds, HubLinkSeedVariable in the file of the old
// servers, to a literal that is no seed.
func HubLinkVariables() map[string]ConfVariable {
	return map[string]ConfVariable{"leafnodes.remotes.[].nkey": {Name: HubLinkSeedVariable, Value: `"validation-seed"`}}
}

// MirrorDelivery is the prefix of the subjects on which the old servers send stream to its mirror.
func MirrorDelivery(stream string) string { return "MIRROR." + stream }

// Linked is the layout with HubLinkAccount and, for each stream of stores, the crossings between it and the account
// that holds the stream, by which stores names it: the calls with which the stream's mirror makes and ends its reader on the old servers, the
// mirror's answers to that reader's flow control, and what the reader delivers. Nothing else crosses.
func (l Layout) Linked(stores map[string][]string) (Layout, error) {
	linked := l
	linked.Accounts = make([]Account, len(l.Accounts))
	for i, a := range l.Accounts {
		linked.Accounts[i] = a.clone()
	}
	link := Account{Name: HubLinkAccount, Why: "The connections of the old servers, while their stores move to these. No user sits here."}
	for _, holder := range slices.Sorted(maps.Keys(stores)) {
		i := slices.IndexFunc(linked.Accounts, func(a Account) bool { return a.Name == holder })
		if i < 0 {
			return Layout{}, fmt.Errorf("natslayout: %s has no account %s, to which %v move", l.Step, holder, stores[holder])
		}
		to := &linked.Accounts[i]
		for _, stream := range stores[holder] {
			for _, call := range []string{
				OldHubAPI + ".CONSUMER.CREATE." + stream, OldHubAPI + ".CONSUMER.DELETE." + stream + ".*", jsFlow + stream + ".*.*",
			} {
				link.ServiceExports = append(link.ServiceExports, ServiceExport{Subject: call, To: []string{holder}})
				to.ServiceImports = append(to.ServiceImports, ServiceImport{Subject: call, From: HubLinkAccount})
			}
			delivered := MirrorDelivery(stream) + ".>"
			link.StreamExports = append(link.StreamExports, StreamExport{Subject: delivered, To: []string{holder}})
			to.StreamImports = append(to.StreamImports, StreamImport{Subject: delivered, From: HubLinkAccount, Local: SameName()})
		}
	}
	linked.Accounts = append(linked.Accounts, link)
	return linked, nil
}
