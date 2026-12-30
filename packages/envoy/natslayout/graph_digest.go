package natslayout

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// ProofsConfigMap is the name of the ConfigMap that holds the proof that every server of a hub runs
	// the accounts of its file. natsproof writes it.
	ProofsConfigMap = "envoy-deny-proofs"
	// LayoutProofKey is the key of that proof: the DeclaredGraphDigestOf of the file whose accounts every
	// server was last shown to run. A ConfigMap without it holds no proof.
	LayoutProofKey = "layout"
)

var errGraphConfiguration = errors.New("natslayout: auth.conf has an invalid declared graph")

// DeclaredGraph is an auth.conf as its text declares it, each key in lower case. Accounts hold every
// row of the file, also what DeclaredGraphDigestOf leaves out of them: who may sign in, and the
// crossings that each machine of a stack adds. Options are the file's other settings that the digest
// covers, so without who may sign in, the pings, the tags and the metadata of a server.
type DeclaredGraph struct {
	Accounts map[string]map[string]any
	Options  map[string]any
}

// DeclaredGraphOf reads the graph that authConf declares, for a caller that has to judge each row of it
// and not the digest alone. It refuses a file with an include or a variable.
func DeclaredGraphOf(authConf []byte) (DeclaredGraph, error) {
	graph, _, err := parsedGraph(authConf)
	return graph, err
}

// DeclaredGraphDigestOf is the hex SHA-256 of the graph that authConf declares, whatever the order in
// which it declares it.
func DeclaredGraphDigestOf(authConf []byte) (string, error) {
	graph, step, err := parsedGraph(authConf)
	if err != nil {
		return "", err
	}
	for _, kind := range perStackRowKinds {
		excludeStackCrossings(graph.Accounts, step, kind)
	}
	for _, account := range graph.Accounts {
		delete(account, "users")
		delete(account, "default_permissions")
		for _, key := range []string{"imports", "exports"} {
			if rows, present := account[key].([]any); present {
				if len(rows) == 0 {
					delete(account, key)
				} else {
					account[key], err = sortedGraphRows(rows)
					if err != nil {
						return "", err
					}
				}
			}
		}
	}
	accounts := make(map[string]any, len(graph.Accounts))
	for name, account := range graph.Accounts {
		accounts[name] = account
	}
	canonical, err := graphEncoding(map[string]any{"version": 1, "accounts": accounts, "options": graph.Options})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func parsedGraph(authConf []byte) (DeclaredGraph, Step, error) {
	text, err := PrepareConf(authConf, ConfAllowance{})
	if err != nil {
		return DeclaredGraph{}, StepNone, fmt.Errorf("natslayout: auth.conf must contain only literal configuration, without includes or variables: %w", err)
	}
	parsed, err := conf.Parse(string(text))
	if err != nil {
		return DeclaredGraph{}, StepNone, errGraphConfiguration
	}
	root, err := graphFields(parsed)
	if err != nil {
		return DeclaredGraph{}, StepNone, err
	}
	step, err := graphStep(root["server_tags"])
	if err != nil {
		return DeclaredGraph{}, StepNone, err
	}
	accounts, err := graphAccounts(root["accounts"])
	if err != nil {
		return DeclaredGraph{}, StepNone, err
	}
	if raw, present := root["mappings"]; present {
		root["mappings"], err = graphMappings(raw)
		if err != nil {
			return DeclaredGraph{}, StepNone, err
		}
	}
	for _, key := range []string{"accounts", "authorization", "no_auth_user", "ping_interval", "ping_max", "server_tags", "server_metadata"} {
		delete(root, key)
	}
	return DeclaredGraph{Accounts: accounts, Options: root}, step, nil
}

func graphAccounts(raw any) (map[string]map[string]any, error) {
	accounts := map[string]map[string]any{}
	if raw == nil {
		return accounts, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return nil, errGraphConfiguration
	}
	for name, raw := range block {
		fields, ok := raw.(map[string]any)
		if !ok {
			return nil, errGraphConfiguration
		}
		account, err := graphFields(fields)
		if err != nil {
			return nil, err
		}
		for _, key := range []string{"imports", "exports"} {
			if raw, present := account[key]; present {
				account[key], err = graphRows(raw, key == "imports")
				if err != nil {
					return nil, err
				}
			}
		}
		if raw, present := account["mappings"]; present {
			account["mappings"], err = graphMappings(raw)
			if err != nil {
				return nil, err
			}
		}
		accounts[name] = account
	}
	return accounts, nil
}

func graphFields(fields map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(fields))
	for key, value := range fields {
		key = strings.ToLower(key)
		if _, duplicate := out[key]; duplicate {
			return nil, errGraphConfiguration
		}
		out[key] = value
	}
	return out, nil
}

func graphRows(raw any, imported bool) ([]any, error) {
	rows, ok := raw.([]any)
	if !ok {
		return nil, errGraphConfiguration
	}
	for index, raw := range rows {
		fields, ok := raw.(map[string]any)
		if !ok {
			return nil, errGraphConfiguration
		}
		row, err := graphFields(fields)
		if err != nil {
			return nil, err
		}
		_, service := row["service"]
		_, stream := row["stream"]
		if service == stream {
			return nil, errGraphConfiguration
		}
		key := "stream"
		if service {
			key = "service"
		}
		if imported {
			ref, ok := row[key].(map[string]any)
			if !ok {
				return nil, errGraphConfiguration
			}
			ref, err = graphFields(ref)
			if err != nil {
				return nil, err
			}
			if !graphNonemptyString(ref["account"]) || !graphNonemptyString(ref["subject"]) {
				return nil, errGraphConfiguration
			}
			row[key] = ref
		} else {
			if !graphNonemptyString(row[key]) {
				return nil, errGraphConfiguration
			}
			if destinations, present := row["accounts"]; present {
				list, ok := destinations.([]any)
				if !ok {
					return nil, errGraphConfiguration
				}
				for _, destination := range list {
					if !graphNonemptyString(destination) {
						return nil, errGraphConfiguration
					}
				}
				row["accounts"], err = sortedGraphRows(list)
				if err != nil {
					return nil, err
				}
			}
		}
		rows[index] = row
	}
	return rows, nil
}

func graphNonemptyString(value any) bool {
	text, ok := value.(string)
	return ok && text != ""
}

func graphMappings(raw any) (map[string]any, error) {
	mappings, ok := raw.(map[string]any)
	if !ok {
		return nil, errGraphConfiguration
	}
	for source, destinations := range mappings {
		if _, ok := destinations.(string); ok {
			continue
		}
		rows, ok := destinations.([]any)
		if !ok {
			return nil, errGraphConfiguration
		}
		for index, raw := range rows {
			fields, ok := raw.(map[string]any)
			if !ok {
				return nil, errGraphConfiguration
			}
			row, err := graphFields(fields)
			if err != nil || !graphNonemptyString(row["destination"]) {
				return nil, errGraphConfiguration
			}
			rows[index] = row
		}
		var err error
		mappings[source], err = sortedGraphRows(rows)
		if err != nil {
			return nil, err
		}
	}
	return mappings, nil
}

func graphStep(raw any) (Step, error) {
	if raw == nil {
		return StepNone, nil
	}
	rows, ok := raw.([]any)
	if !ok {
		return StepNone, errGraphConfiguration
	}
	tags := make([]string, len(rows))
	for index, raw := range rows {
		tag, ok := raw.(string)
		if !ok {
			return StepNone, errGraphConfiguration
		}
		tags[index] = tag
	}
	step, err := StepFromTags(tags)
	if err != nil {
		return StepNone, errGraphConfiguration
	}
	return step, nil
}

func graphEncoding(value any) ([]byte, error) {
	if !graphEncodable(value) {
		return nil, errGraphConfiguration
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, errGraphConfiguration
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

func graphEncodable(value any) bool {
	switch value := value.(type) {
	case nil, bool, string, int, int64:
		return true
	case map[string]any:
		for _, child := range value {
			if !graphEncodable(child) {
				return false
			}
		}
		return true
	case []any:
		for _, child := range value {
			if !graphEncodable(child) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func sortedGraphRows(rows []any) ([]any, error) {
	type encodedRow struct {
		value   any
		encoded []byte
	}
	encoded := make([]encodedRow, len(rows))
	for index, row := range rows {
		data, err := graphEncoding(row)
		if err != nil {
			return nil, err
		}
		encoded[index] = encodedRow{row, data}
	}
	slices.SortFunc(encoded, func(a, b encodedRow) int { return bytes.Compare(a.encoded, b.encoded) })
	for index, row := range encoded {
		rows[index] = row.value
	}
	return rows, nil
}

func excludeStackCrossings(accounts map[string]map[string]any, step Step, kind perStackRowKind) {
	if step == StepNone {
		return
	}
	client, ok := accounts[kind.importer]
	if !ok {
		return
	}
	imports, _ := client["imports"].([]any)
	for name, account := range accounts {
		exports, _ := account["exports"].([]any)
		for index := 0; index < len(exports); {
			export := exports[index].(map[string]any)
			subject, stream := export["stream"].(string)
			destinations, restricted := export["accounts"].([]any)
			if !stream || len(export) != 2 || !restricted || len(destinations) != 1 || destinations[0] != kind.importer || !stackCrossingSubject(kind, step, name, subject) {
				index++
				continue
			}
			paired := slices.IndexFunc(imports, func(raw any) bool {
				row := raw.(map[string]any)
				ref, stream := row["stream"].(map[string]any)
				return stream && len(row) == 1 && len(ref) == 2 && ref["account"] == name && ref["subject"] == subject
			})
			if paired < 0 {
				index++
				continue
			}
			exports = slices.Delete(exports, index, index+1)
			imports = slices.Delete(imports, paired, paired+1)
		}
		if _, present := account["exports"]; present {
			account["exports"] = exports
		}
	}
	if _, present := client["imports"]; present {
		client["imports"] = imports
	}
}

func stackCrossingSubject(kind perStackRowKind, step Step, account, subject string) bool {
	for _, crossing := range kind.crossings {
		if crossing.step != step || crossing.exporter != account {
			continue
		}
		machine, ok := strings.CutPrefix(subject, kind.prefix)
		if !ok || !strings.HasSuffix(machine, crossing.suffix) {
			continue
		}
		machine = strings.TrimSuffix(machine, crossing.suffix)
		if strings.Contains(machine, ".") {
			continue
		}
		id, err := url.PathUnescape(machine)
		if err == nil && CheckEdgeMachines([]string{id}) == nil && natsgrant.EdgeInboxPrefix(id)+crossing.suffix == subject {
			return true
		}
	}
	return false
}
