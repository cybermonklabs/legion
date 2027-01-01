package natsproof

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

type accountOn struct{ server, account string }

type place struct {
	accountOn
	kind string
}

type difference struct {
	place
	label, text string
}

type reading struct {
	complete bool
	cause    error
	files    map[string]string
	found    []difference
	unread   map[accountOn]bool
	looked   bool
	stored   error
}

type standing struct {
	settled bool
	err     error
}

func standingAfter(readings []reading) standing {
	type sight struct {
		difference
		times int
	}
	files, seen := map[string]string{}, map[place]sight{}
	var stored error
	for _, r := range readings {
		maps.Copy(files, r.files)
		if r.looked {
			stored = r.stored
		}
		if !r.complete {
			continue
		}
		looked := map[place]sight{}
		for at, before := range seen {
			if r.unread[at.accountOn] {
				looked[at] = before
			}
		}
		for _, found := range r.found {
			looked[found.place] = sight{found, seen[found.place].times + 1}
		}
		seen = looked
	}
	var differing []string
	for _, server := range slices.Sorted(maps.Keys(files)) {
		if files[server] != "" {
			differing = append(differing, files[server])
		}
	}
	var counted, once []difference
	for _, at := range slices.SortedFunc(maps.Keys(seen), func(a, b place) int {
		return cmp.Or(cmp.Compare(a.server, b.server), cmp.Compare(a.account, b.account), cmp.Compare(a.kind, b.kind))
	}) {
		if seen[at].times > 1 {
			counted = append(counted, seen[at].difference)
		} else {
			once = append(once, seen[at].difference)
		}
	}
	last := readings[len(readings)-1]
	uncompared := last.cause
	if len(once) > 0 {
		uncompared = beside(uncompared, errors.New("no second reading shows again that "+byServer(once)))
	}
	if len(counted) > 0 {
		differing = append(differing, byServer(counted))
	}
	return standing{settled: last.complete && len(once) == 0 && (last.looked || len(counted) > 0), err: refusal(strings.Join(differing, "; "), stored, uncompared)}
}

func beside(first, second error) error {
	if first == nil {
		return second
	}
	return fmt.Errorf("%w; %w", first, second)
}

func byServer(found []difference) string {
	var texts []string
	for i, d := range found {
		if i > 0 && found[i-1].server == d.server {
			texts[len(texts)-1] += ", " + d.text
			continue
		}
		texts = append(texts, d.label+" "+d.text)
	}
	return strings.Join(texts, "; ")
}

func refusal(differing string, stored, uncompared error) (refused error) {
	if differing != "" {
		refused = fmt.Errorf("%w, as nats-server %s reads it: %s", ErrDiffers, natsserver.VERSION, differing)
	}
	if stored != nil {
		refused = beside(refused, fmt.Errorf("%w. `envoy-infra census readers` names each reader", stored))
	}
	switch {
	case uncompared == nil:
		return refused
	case refused == nil:
		return fmt.Errorf("natsproof: could not compare: %w", uncompared)
	}
	return fmt.Errorf("%w; and could not compare: %w", refused, uncompared)
}

func (r *reading) look(servers []string, read []natscensus.ServerAccounts, stores []natscensus.Store, answers []natscensus.JSZ, failure error) {
	uncounted := func(why error) { r.cause = beside(r.cause, fmt.Errorf("look for readers that a store takes: %w", why)) }
	if failure != nil {
		uncounted(failure)
		return
	}
	found, err := natscensus.FindStoredReadersOnRunning(servers, answers, stores)
	if err != nil && !errors.Is(err, natscensus.ErrStoredReader) {
		uncounted(err)
		return
	}
	for _, server := range found.Servers {
		if slices.ContainsFunc(read, func(accounts natscensus.ServerAccounts) bool {
			return accounts.Name == server.Name && accounts.After.ID != "" && accounts.After.ID != server.ID
		}) {
			uncounted(fmt.Errorf("%q started anew after it had answered about its accounts", server.Name))
			return
		}
	}
	r.looked, r.stored = true, err
}

func (d declaration) judge(servers []string, read []natscensus.ServerAccounts, failure error) reading {
	r := reading{complete: true, files: map[string]string{}, unread: map[accountOn]bool{}}
	var causes, undeclared []string
	missing := func(server, why string) {
		r.complete = false
		causes = append(causes, strconv.Quote(server)+" "+why)
	}
	answered, twice := map[string]natscensus.ServerAccounts{}, map[string]bool{}
	for _, server := range read {
		if _, again := answered[server.Name]; again {
			twice[server.Name] = true
			missing(server.Name, "answered twice")
		}
		if !slices.Contains(servers, server.Name) {
			r.complete = false
			undeclared = append(undeclared, strconv.Quote(server.Name)+" answered and is no server of the hub")
		}
		answered[server.Name] = server
	}
	for _, name := range servers {
		server, ok := answered[name]
		switch {
		case !ok:
			missing(name, "did not answer")
			continue
		case server.Before.ID == "" || server.After.ID == "":
			missing(name, "gave no id")
			continue
		case twice[name]:
			continue
		}
		before, after := server.Before.Metadata[natslayout.FileEntryKey], server.After.Metadata[natslayout.FileEntryKey]
		r.files[name] = ""
		if after != d.entry {
			r.complete = false
			r.files[name] = fmt.Sprintf("%s runs another file: it named %s, then %s, and the hub's file is %s", versioned(server), fileNamed(before), fileNamed(after), fileNamed(d.entry))
		}
		if server.Before.ID != server.After.ID {
			missing(name, "started anew between two of its answers")
		} else if after == d.entry && before != d.entry {
			missing(name, "took the hub's file while it was read: before its first answer it named "+fileNamed(before))
		} else if after == d.entry && !server.Before.Equal(server.After) {
			missing(name, "said another thing of itself after its answers than before them")
		}
	}
	if failure != nil {
		cause := fmt.Errorf("read the servers' accounts: %w", failure)
		if len(undeclared) > 0 {
			cause = beside(cause, errors.New(strings.Join(undeclared, "; ")))
		}
		return reading{files: r.files, cause: cause}
	}
	causes = append(undeclared, causes...)
	if r.complete {
		for _, name := range servers {
			causes = append(causes, r.compare(answered[name], d.accounts)...)
		}
	}
	if len(causes) > 0 {
		r.cause = errors.New(strings.Join(causes, "; "))
	}
	return r
}

func (r *reading) compare(server natscensus.ServerAccounts, declared map[string]account) (causes []string) {
	names := map[string]bool{}
	for name := range declared {
		names[name] = true
	}
	for name := range server.Accounts {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		at := accountOn{server.Name, name}
		add := func(kind, text string) {
			r.found = append(r.found, difference{place: place{at, kind}, label: versioned(server), text: text})
		}
		want, inFile := declared[name]
		raw, onServer := server.Accounts[name]
		if !onServer {
			add("account", fmt.Sprintf("lacks the account %q", name))
			continue
		}
		got, err := accountOf(name, raw)
		switch {
		case err != nil:
			r.unread[at] = true
			causes = append(causes, fmt.Sprintf("%s account %q: %v", versioned(server), name, err))
		case !inFile:
			add("account", fmt.Sprintf("has the account %q, which the file does not declare", name))
		default:
			kinds := differingKinds(want, got)
			for _, kind := range slices.Sorted(maps.Keys(kinds)) {
				add(kind, fmt.Sprintf("in the account %q %s", name, kinds[kind]))
			}
		}
	}
	return causes
}

func versioned(server natscensus.ServerAccounts) string {
	return fmt.Sprintf("%q (nats-server %s)", server.Name, server.After.Version)
}

func fileNamed(entry string) string {
	switch {
	case entry == "":
		return "no file"
	case !natslayout.IsFileEntry(entry):
		return "no ConfigMap's name and hash"
	}
	return strconv.Quote(entry)
}
