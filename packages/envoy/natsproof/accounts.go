package natsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natslayout"
)

type row struct{ kind, text string }

type account map[row]int

const settingKind = "setting "

func accountsOf(raw map[string]json.RawMessage) (map[string]account, error) {
	accounts := make(map[string]account, len(raw))
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		read, err := accountOf(name, raw[name])
		if err != nil {
			return nil, fmt.Errorf("account %q: %w", name, err)
		}
		accounts[name] = read
	}
	return accounts, nil
}

func accountOf(name string, raw json.RawMessage) (account, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	// nats-server writes the type of an open answer as a number, which its own type of an import refuses.
	var info struct {
		natsserver.AccountInfo
		Responses json.RawMessage `json:"responses"`
	}
	if err := decoder.Decode(&info); err != nil {
		if field, unknown := strings.CutPrefix(err.Error(), "json: unknown field "); unknown {
			return nil, fmt.Errorf("its answer holds the field %s, which nats-server %s does not write: another run does not help, and this release has to learn the field first", field, natsserver.VERSION)
		}
		return nil, fmt.Errorf("its answer is not one that nats-server %s writes, so another run does not help", natsserver.VERSION)
	}
	if info.AccountName != name {
		return nil, fmt.Errorf("its answer is one about the account %q, so another run does not help", info.AccountName)
	}
	rows := account{}
	add := func(kind string, prefix string, value any) error {
		text, err := json.Marshal(value)
		if err != nil {
			return errors.New("its answer cannot be written again")
		}
		rows[row{kind, prefix + string(text)}]++
		return nil
	}
	for _, export := range info.Exports {
		slices.Sort(export.ApprovedAccounts)
		if err := add(export.Type.String()+" export", "", export); err != nil {
			return nil, err
		}
	}
	for _, imported := range info.Imports {
		if err := add(imported.Type.String()+" import", "", imported); err != nil {
			return nil, err
		}
	}
	for source, destinations := range info.Mappings {
		slices.SortStableFunc(destinations, func(a, b *natsserver.MapDest) int { return strings.Compare(a.Cluster, b.Cluster) })
		if err := add("mapping", source+" ", destinations); err != nil {
			return nil, err
		}
	}
	info.Exports, info.Imports, info.Mappings = nil, nil, nil
	info.AccountName, info.LastUpdate = "", time.Time{}
	info.LeafCnt, info.ClientCnt, info.SubCnt, info.Sublist = 0, 0, 0, nil
	rest, err := json.Marshal(info.AccountInfo)
	if err != nil {
		return nil, errors.New("its answer cannot be written again")
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(rest, &settings); err != nil {
		return nil, errors.New("its answer cannot be written again")
	}
	for name, value := range settings {
		rows[row{settingKind + name, string(value)}]++
	}
	return rows, nil
}

type difference struct{ server, account, kind, shown, text string }

func (d difference) shownBy(earlier []difference) bool {
	return slices.ContainsFunc(earlier, func(e difference) bool {
		return e.server == d.server && e.account == d.account && e.kind == d.kind
	})
}

func byServer(found []difference) []string {
	var texts []string
	for i, d := range found {
		if i > 0 && found[i-1].server == d.server {
			texts[len(texts)-1] += ", " + d.text
			continue
		}
		texts = append(texts, d.shown+" "+d.text)
	}
	return texts
}

type findings struct {
	missing, otherFile, unknown []string
	accounts                    []difference
}

func (f findings) complete() bool { return len(f.missing)+len(f.otherFile) == 0 }

func (f findings) refusal(earlier []difference) (final bool, err error) {
	var again, once []difference
	for _, d := range f.accounts {
		if d.shownBy(earlier) {
			again = append(again, d)
		} else {
			once = append(once, d)
		}
	}
	differing := slices.Concat(f.otherFile, byServer(again))
	uncompared := slices.Concat(f.missing, f.unknown)
	if len(once) > 0 {
		uncompared = append(uncompared, "no second reading shows again that "+strings.Join(byServer(once), "; "))
	}
	final = f.complete() && len(once) == 0
	switch {
	case len(differing)+len(uncompared) == 0:
		return false, nil
	case len(differing) == 0:
		return final, errors.New("natsproof: could not compare: " + strings.Join(uncompared, "; "))
	case len(uncompared) > 0:
		differing = append(differing, "and could not compare: "+strings.Join(uncompared, "; "))
	}
	return final, fmt.Errorf("%w, as nats-server %s reads it: %s", ErrDiffers, natsserver.VERSION, strings.Join(differing, "; "))
}

func (d declaration) judge(servers []string, read []natscensus.ServerAccounts) findings {
	var found findings
	missing := func(server, why string) { found.missing = append(found.missing, strconv.Quote(server)+" "+why) }
	answered := map[string]natscensus.ServerAccounts{}
	for _, server := range read {
		if _, twice := answered[server.Name]; twice {
			missing(server.Name, "answered twice")
		}
		if !slices.Contains(servers, server.Name) {
			missing(server.Name, "answered and is no server of the hub")
		}
		answered[server.Name] = server
	}
	for _, name := range servers {
		server, ok := answered[name]
		before, after := server.Before.Metadata[natslayout.FileEntryKey], server.After.Metadata[natslayout.FileEntryKey]
		switch {
		case !ok:
			missing(name, "did not answer")
		case server.Before.ID == "":
			missing(name, "gave no id")
		case server.Before.ID != server.After.ID:
			missing(name, "started anew between two of its answers")
		case before != d.entry || after != d.entry:
			found.otherFile = append(found.otherFile, fmt.Sprintf("%s runs another file: it named %s, then %s, and the hub's file is %s",
				versioned(server), fileNamed(before), fileNamed(after), fileNamed(d.entry)))
		case !server.Before.Equal(server.After):
			missing(name, "said another thing of itself after its answers than before them")
		}
	}
	if !found.complete() {
		return found
	}
	for _, name := range servers {
		server := answered[name]
		live, err := accountsOf(server.Accounts)
		if err != nil {
			found.unknown = append(found.unknown, versioned(server)+" "+err.Error())
			continue
		}
		found.accounts = append(found.accounts, differences(server, d.accounts, live)...)
	}
	return found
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

func differences(server natscensus.ServerAccounts, declared, live map[string]account) []difference {
	var found []difference
	add := func(account, kind, text string) {
		found = append(found, difference{server: server.Name, account: account, kind: kind, shown: versioned(server), text: text})
	}
	names := maps.Clone(declared)
	maps.Copy(names, live)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		want, inFile := declared[name]
		got, onServer := live[name]
		switch {
		case !onServer:
			add(name, "account", fmt.Sprintf("lacks the account %q", name))
		case !inFile:
			add(name, "account", fmt.Sprintf("has the account %q, which the file does not declare", name))
		default:
			kinds := differingKinds(want, got)
			for _, kind := range slices.Sorted(maps.Keys(kinds)) {
				add(name, kind, fmt.Sprintf("in the account %q %s", name, kinds[kind]))
			}
		}
	}
	return found
}

func differingKinds(want, got account) map[string]string {
	type count struct{ lacking, extra int }
	counts := map[string]count{}
	rows := maps.Clone(want)
	maps.Copy(rows, got)
	for r := range rows {
		c := counts[r.kind]
		c.lacking += max(want[r]-got[r], 0)
		c.extra += max(got[r]-want[r], 0)
		counts[r.kind] = c
	}
	found := map[string]string{}
	for kind, c := range counts {
		setting, ok := strings.CutPrefix(kind, settingKind)
		switch {
		case c == count{}:
		case ok:
			found[kind] = "has another " + setting
		case c.extra == 0:
			found[kind] = fmt.Sprintf("lacks %d %s of the file", c.lacking, kind)
		case c.lacking == 0:
			found[kind] = fmt.Sprintf("has %d %s that the file does not have", c.extra, kind)
		default:
			found[kind] = fmt.Sprintf("lacks %d %s of the file, has %d that the file does not have", c.lacking, kind, c.extra)
		}
	}
	return found
}
