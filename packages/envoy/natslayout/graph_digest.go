package natslayout

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natsgrant"
)

var errGraphConfiguration = errors.New("natslayout: auth.conf has an invalid declared graph")

func DeclaredGraphDigestOf(authConf []byte) (string, error) {
	text := string(authConf)
	guard := graphText{input: text}
	if !guard.object(0) {
		return "", errors.New("natslayout: auth.conf must contain only literal configuration, without includes or variables")
	}
	parsed, err := conf.Parse(text)
	if err != nil {
		return "", errGraphConfiguration
	}
	root, err := graphFields(parsed)
	if err != nil {
		return "", err
	}
	accounts := map[string]any{}
	if raw, present := root["accounts"]; present {
		block, ok := raw.(map[string]any)
		if !ok {
			return "", errGraphConfiguration
		}
		for name, raw := range block {
			fields, ok := raw.(map[string]any)
			if !ok {
				return "", errGraphConfiguration
			}
			account, err := graphFields(fields)
			if err != nil {
				return "", err
			}
			delete(account, "users")
			delete(account, "default_permissions")
			for _, key := range []string{"imports", "exports"} {
				if raw, present := account[key]; present {
					rows, err := graphRows(raw, key == "imports")
					if err != nil {
						return "", err
					}
					account[key] = rows
				}
			}
			if raw, present := account["mappings"]; present {
				mappings, err := graphMappings(raw)
				if err != nil {
					return "", err
				}
				account["mappings"] = mappings
			}
			accounts[name] = account
		}
	}
	step, err := graphStep(root["server_tags"])
	if err != nil {
		return "", err
	}
	for _, kind := range perStackRowKinds {
		excludeStackCrossings(accounts, step, kind)
	}
	for _, raw := range accounts {
		account := raw.(map[string]any)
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
	delete(root, "accounts")
	for _, key := range []string{"authorization", "no_auth_user", "ping_interval", "ping_max", "server_tags"} {
		delete(root, key)
	}
	if raw, present := root["mappings"]; present {
		root["mappings"], err = graphMappings(raw)
		if err != nil {
			return "", err
		}
	}
	canonical, err := graphEncoding(map[string]any{"version": 1, "accounts": accounts, "options": root})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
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

func excludeStackCrossings(accounts map[string]any, step Step, kind perStackRowKind) {
	if step == StepNone {
		return
	}
	client, ok := accounts[kind.importer].(map[string]any)
	if !ok {
		return
	}
	imports, _ := client["imports"].([]any)
	for name, raw := range accounts {
		account := raw.(map[string]any)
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

// The parser resolves includes and unquoted variables while parsing. This guard visits
// value positions first, so neither operation can run even in an otherwise invalid text.
type graphText struct {
	input string
	pos   int
}

func (s *graphText) whitespace() {
	for s.pos < len(s.input) {
		r, width := utf8.DecodeRuneInString(s.input[s.pos:])
		if !unicode.IsSpace(r) {
			return
		}
		s.pos += width
	}
}

func (s *graphText) trivia() {
	for {
		s.whitespace()
		if s.pos == len(s.input) {
			return
		}
		if s.input[s.pos] == '#' || strings.HasPrefix(s.input[s.pos:], "//") {
			if end := strings.IndexAny(s.input[s.pos:], "\r\n"); end >= 0 {
				s.pos += end
				continue
			}
			s.pos = len(s.input)
			return
		}
		return
	}
}

func (s *graphText) object(end byte) bool {
	for {
		s.trivia()
		if s.pos == len(s.input) {
			return end == 0
		}
		if end != 0 && s.input[s.pos] == end {
			s.pos++
			return true
		}
		if s.input[s.pos] == ',' || s.input[s.pos] == ';' {
			s.pos++
			continue
		}
		if end == 0 && s.input[s.pos] == '{' {
			s.pos++
			if !s.object('}') {
				return false
			}
			continue
		}
		start := s.pos
		if quote := s.input[s.pos]; quote == '\'' || quote == '"' {
			s.pos++
			for s.pos < len(s.input) && s.input[s.pos] != quote {
				s.pos++
			}
			if s.pos == len(s.input) {
				return false
			}
			s.pos++
		} else {
			for s.pos < len(s.input) {
				r, width := utf8.DecodeRuneInString(s.input[s.pos:])
				if unicode.IsSpace(r) || r == ':' || r == '=' {
					break
				}
				if strings.ContainsRune("{}[];,\\", r) {
					return false
				}
				s.pos += width
			}
			if strings.EqualFold(s.input[start:s.pos], "include") {
				return false
			}
		}
		if s.pos == start {
			return false
		}
		s.whitespace()
		if s.pos < len(s.input) && (s.input[s.pos] == ':' || s.input[s.pos] == '=') {
			s.pos++
			s.whitespace()
		}
		if !s.value() {
			return false
		}
	}
}

func (s *graphText) value() bool {
	if s.pos == len(s.input) {
		return false
	}
	switch s.input[s.pos] {
	case '$', '(', '}', ']', ',', ';':
		return false
	case '{':
		s.pos++
		return s.object('}')
	case '[':
		s.pos++
		for {
			s.trivia()
			if s.pos == len(s.input) {
				return false
			}
			if s.input[s.pos] == ']' {
				s.pos++
				return true
			}
			if s.input[s.pos] == ',' {
				s.pos++
				continue
			}
			if !s.value() {
				return false
			}
		}
	case '\'', '"':
		quote := s.input[s.pos]
		s.pos++
		for s.pos < len(s.input) {
			c := s.input[s.pos]
			s.pos++
			if c == quote {
				return true
			}
			if c == '\\' && quote == '"' {
				if s.pos == len(s.input) {
					return false
				}
				s.pos++
			}
		}
		return false
	default:
		start := s.pos
		for s.pos < len(s.input) {
			r, width := utf8.DecodeRuneInString(s.input[s.pos:])
			if unicode.IsSpace(r) || strings.ContainsRune(",;}]", r) {
				break
			}
			if r == '\\' || r == '\'' {
				return false
			}
			s.pos += width
		}
		return s.pos > start
	}
}
