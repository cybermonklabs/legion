//go:build testhooks

package routes_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type keyedAskEvent struct {
	id, seq    int64
	ask, issue string
	write      string
}

type keyedAskOrder struct{ issues, writes, seqs map[string]string }

func keyedAskOrderOf(t *testing.T, rows []string) keyedAskOrder {
	t.Helper()
	written, asked := map[int64]keyedAskEvent{}, map[string]int64{}
	for _, row := range rows {
		var event struct {
			ID        int64
			Seq       int64
			Type      string
			Issue     string `json:"issue_key"`
			CreatedAt string `json:"created_at"`
			Payload   json.RawMessage
		}
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			t.Fatalf("read an event for the order of its asks: %v", err)
		}
		if event.Issue == "" || event.Type != "ask.opened" && event.Type != "ask.resolved" {
			continue
		}
		var ask struct{ ID string }
		if err := json.Unmarshal(event.Payload, &ask); err != nil {
			t.Fatalf("read the ask of event %d: %v", event.ID, err)
		}
		written[event.ID] = keyedAskEvent{
			id: event.ID, seq: event.Seq, ask: ask.ID, issue: event.Issue,
			write: strings.Join([]string{event.Issue, event.Type, event.CreatedAt}, " "),
		}
		if first, held := asked[ask.ID]; !held || event.ID < first {
			asked[ask.ID] = event.ID
		}
	}
	together := map[string][]keyedAskEvent{}
	for _, event := range written {
		if event.id != asked[event.ask] {
			together[event.write] = append(together[event.write], event)
		}
	}
	order := keyedAskOrder{issues: map[string]string{}, writes: map[string]string{}, seqs: map[string]string{}}
	for write, events := range together {
		if len(events) == 1 {
			continue
		}
		seqs := make([]int64, len(events))
		for at, event := range events {
			seqs[at] = event.seq
		}
		slices.Sort(seqs)
		for _, event := range events {
			id := strconv.FormatInt(event.id, 10)
			order.issues[event.ask] = event.issue
			order.writes[id] = write
			order.seqs[id] = fmt.Sprintf("<events.seq %d>", seqs)
		}
	}
	return order
}

func (order keyedAskOrder) sharedBy(table string, row map[string]json.RawMessage) string {
	switch table {
	case "events":
		return order.writes[string(row["id"])]
	case "graph_tuples":
		return cmp.Or(order.writes[string(row["source_event"])], keyedGoneBlocks(row))
	case "search_items_queue", "search_term_queue":
		var ask string
		if json.Unmarshal(row["item_id"], &ask) == nil {
			return order.issues[ask]
		}
	case "backlink_pending":
		var kind, key string
		if json.Unmarshal(row["kind"], &kind) == nil && json.Unmarshal(row["key"], &key) == nil {
			mark := "#"
			if strings.HasSuffix(kind, "_block_row") {
				mark = "/"
			}
			if owner, _, block := strings.Cut(key, mark); block {
				return kind + " " + owner
			}
		}
	}
	return ""
}

func keyedGoneBlocks(row map[string]json.RawMessage) string {
	if string(row["from_kind"]) != `"block"` || string(row["kind"]) != `"state"` ||
		string(row["to_kind"]) != `"value"` || string(row["to_id"]) != `"gone"` {
		return ""
	}
	var from string
	if json.Unmarshal(row["from_id"], &from) != nil {
		return ""
	}
	document, block, _ := strings.Cut(from, "#")
	if len(block) != len(uuid.Nil.String()) || !apitest.KeywordUUID.MatchString(block) {
		return ""
	}
	return "gone blocks of " + document + " in " + string(row["source_event"])
}

func keyedVersionTimes(t *testing.T, versions, events []string) map[string]int {
	t.Helper()
	type slot struct {
		artifact string
		number   int
	}
	widths := map[slot]int{}
	for _, row := range versions {
		var version struct {
			Artifact string `json:"artifact_id"`
			Number   int
			Markdown string
		}
		if err := json.Unmarshal([]byte(row), &version); err != nil {
			t.Fatalf("read a version for the times in its text: %v", err)
		}
		widths[slot{version.Artifact, version.Number}] = len(version.Markdown) - len(apitest.KeywordTime.ReplaceAllString(version.Markdown, ""))
	}
	times := map[string]int{}
	for _, row := range events {
		var event struct {
			ID      json.Number
			Type    string
			Payload json.RawMessage
		}
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			t.Fatalf("read an event for the version it names: %v", err)
		}
		if event.Type != "artifact.version" {
			continue
		}
		var written struct {
			Artifact string `json:"artifact_id"`
			Version  struct{ Number int }
		}
		if err := json.Unmarshal(event.Payload, &written); err != nil {
			t.Fatalf("read the version event %s names: %v", event.ID, err)
		}
		times[event.ID.String()] = widths[slot{written.Artifact, written.Version.Number}]
	}
	return times
}

type keyedNames struct {
	before, after keyedState
	objects       map[string]string
	places        map[keyedColumn]map[string]string
	asks          func() keyedAskOrder
	times         func() map[string]int
}

func (names *keyedNames) Rows(t *testing.T, table string, rows []string) []keyedRow {
	t.Helper()
	named := make([]keyedRow, len(rows))
	for at, row := range rows {
		named[at] = names.row(t, table, apitest.KeywordUUID.ReplaceAllStringFunc(row, func(id string) string { return names.object(t, id) }))
	}
	return named
}

func (names *keyedNames) row(t *testing.T, table, text string) keyedRow {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(apitest.KeywordTime.ReplaceAllString(text, "<time>")))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("read a row of %s: %v", table, err)
	}
	for column := range names.after.reads.xids {
		if column.table == table && value[column.name] != nil {
			value[column.name] = "<transaction>"
		}
	}
	if table == "events" {
		id := fmt.Sprint(value["id"])
		if seqs, shared := names.asks().seqs[id]; shared {
			value["seq"] = seqs
		}
		payload, _ := value["payload"].(map[string]any)
		version, _ := payload["version"].(map[string]any)
		if stored, sized := version["size"].(json.Number); sized {
			size, err := strconv.Atoi(stored.String())
			if err != nil {
				t.Fatalf("read the version size of event %s: %v", id, err)
			}
			version["size"] = json.Number(strconv.Itoa(size - names.times()[id]))
		}
	}
	if inputs, held := value["inputs"].(string); held && table == "search_coverage_issues" {
		parts := map[string]any{}
		for at, part := range strings.SplitN(inputs, ":", len(keyedCoverageInputs)) {
			parts[keyedCoverageInputs[at]] = part
		}
		value["inputs"] = parts
	}
	var row keyedRow
	names.fields(table, "", "", value, &row)
	return row
}

func (names *keyedNames) fields(table, path, member string, value any, row *keyedRow) {
	var text string
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			names.fields(table, path+"."+name, name, value[name], row)
		}
		if len(value) > 0 {
			return
		}
	case []any:
		for at, item := range value {
			names.fields(table, fmt.Sprintf("%s[%d]", path, at), member, item, row)
		}
		if len(value) > 0 {
			return
		}
	case string:
		text = strconv.Quote(keyedFreshPattern.ReplaceAllStringFunc(value, func(word string) string {
			if at := slices.Index(names.before.fresh, word); at >= 0 {
				return fmt.Sprintf("<fresh %d>", at+1)
			}
			return word
		}))
	case json.Number:
		text = names.number(table, path, member, value.String())
	}
	if text == "" {
		text = fmt.Sprint(value)
	}
	*row = append(*row, keyedField{path: path, value: text})
}

func (names *keyedNames) number(table, path, member, value string) string {
	if slices.Contains(keyedMeasured, keyedColumn{table, member}) {
		return "<measured>"
	}
	column, serial := names.after.reads.serials[keyedColumn{table, strings.TrimPrefix(path, ".")}]
	if !serial && slices.ContainsFunc(keyedEventReferences, func(suffix string) bool { return strings.HasSuffix(member, suffix) }) {
		column, serial = keyedColumn{"events", "id"}, true
	}
	if serial {
		if place, held := names.Place(column)[value]; held {
			return fmt.Sprintf("<%s.%s %s>", column.table, column.name, place)
		}
	}
	return value
}

func (names *keyedNames) Place(column keyedColumn) map[string]string {
	if places, read := names.places[column]; read {
		return places
	}
	shares := map[int64]string{}
	removed, _ := keyedRowDifference(names.before.rows[column.table], names.after.rows[column.table])
	for _, row := range slices.Concat(removed, names.after.rows[column.table]) {
		members := names.after.reads.members(row)
		if value, err := strconv.ParseInt(string(members[column.name]), 10, 64); err == nil && value > 0 {
			shares[value] = cmp.Or(names.asks().sharedBy(column.table, members), strconv.FormatInt(value, 10))
		}
	}
	taken := map[string][]int{}
	for at, value := range slices.Sorted(maps.Keys(shares)) {
		taken[shares[value]] = append(taken[shares[value]], at+1)
	}
	places := map[string]string{}
	for value, share := range shares {
		places[strconv.FormatInt(value, 10)] = strings.Trim(fmt.Sprint(taken[share]), "[]")
	}
	names.places[column] = places
	return places
}

func (names *keyedNames) object(t *testing.T, id string) string {
	if name, named := names.objects[id]; named {
		return name
	}
	var holders []string
	for _, state := range []keyedState{names.after, names.before} {
		for table, rows := range state.rows {
			if besideKeyedWrites[table] != "" {
				continue
			}
			for _, row := range rows {
				if strings.Contains(row, id) {
					row = apitest.KeywordUUID.ReplaceAllString(strings.ReplaceAll(row, id, "<self>"), "<uuid>")
					naming := slices.DeleteFunc(names.row(t, table, row), func(field keyedField) bool {
						return slices.Contains(keyedUnnaming, keyedColumn{table, strings.TrimPrefix(field.path, ".")})
					})
					for at, field := range naming {
						if strings.HasPrefix(field.value, `"`) {
							naming[at].value = keyedFreshPattern.ReplaceAllString(field.value, "<fresh>")
						}
					}
					holders = append(holders, table+" "+fmt.Sprint(naming))
				}
			}
		}
		if len(holders) > 0 {
			break
		}
	}
	slices.Sort(holders)
	digest := sha256.Sum256([]byte(strings.Join(holders, "\n")))
	name := fmt.Sprintf("<object %x>", digest[:6])
	names.objects[id] = name
	return name
}
