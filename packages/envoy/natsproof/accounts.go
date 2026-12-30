package natsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

type row struct{ kind, text string }

type account map[row]int

const settingKind = "setting "

func accountOf(name string, raw json.RawMessage) (account, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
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
