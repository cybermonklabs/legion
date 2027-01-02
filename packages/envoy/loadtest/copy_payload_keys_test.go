package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var payloadEventWord = regexp.MustCompile(`(?i)event|seq`)

var payloadFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	sqlJSONPath      = regexp.MustCompile(`'\{([a-z_][a-z0-9_,]*)\}'`)
	sqlJSONObjectKey = regexp.MustCompile(`'([a-z_][a-z0-9_]*)'\s*,`)
	sqlBuildObject   = regexp.MustCompile(`jsonb?_build_object\s*\(`)
	// An element of an array of plain strings is no key of an object that the same text builds.
	sqlStringArray = regexp.MustCompile(`(?i)array\[\s*'[^']*'(?:\s*,\s*'[^']*')*\s*\]`)
	sqlCreatedName = regexp.MustCompile(`(?i)create\s+(?:or\s+replace\s+)?(?:constraint\s+|unlogged\s+|materialized\s+)?(?:table|view|function|trigger)\s+(?:if\s+not\s+exists\s+)?(?:"?public"?\.)?"?([a-z_][a-z0-9_]*)`)
)

func payloadKeyCandidates(t *testing.T) map[string][]string {
	t.Helper()
	return payloadKeysIn(func(readFile func(serverSource), readSQL func(text, site string)) {
		walkServerSource(t, readFile, readSQL)
	})
}

// payloadKeysIn finds in the source that walk reads each JSON key that may hold an event's id, with the
// places that write it. A map that a package declares, and whose every key names a table, a view, a
// function or a trigger that the source's SQL creates, is a list of the schema and no payload.
func payloadKeysIn(walk func(readFile func(serverSource), readSQL func(text, site string))) map[string][]string {
	found := map[string][]string{}
	add := func(key, site string) {
		if payloadFieldName.MatchString(key) && payloadEventWord.MatchString(key) && !slices.Contains(found[key], site) {
			found[key] = append(found[key], site)
		}
	}
	created := map[string]bool{}
	readSQL := func(text, site string) {
		for _, m := range sqlCreatedName.FindAllStringSubmatch(text, -1) {
			created[strings.ToLower(m[1])] = true
		}
		text = sqlStringArray.ReplaceAllString(text, " ")
		for _, m := range sqlJSONPath.FindAllStringSubmatch(text, -1) {
			for key := range strings.SplitSeq(m[1], ",") {
				add(key, site)
			}
		}
		for _, loc := range sqlBuildObject.FindAllStringIndex(text, -1) {
			for _, m := range sqlJSONObjectKey.FindAllStringSubmatch(text[loc[1]:], -1) {
				add(m[1], site)
			}
		}
	}
	consts := map[string]string{}
	var refs []keyRef
	declared := map[string][]keyRef{}
	listed := map[*ast.KeyValueExpr]bool{}
	type assigned struct {
		list string
		key  keyRef
	}
	var assignments []assigned
	walk(func(source serverSource) {
		source.stringConstants(consts)
		for _, decl := range source.file.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, literal := range value.Values {
					if keys := literalKeys(source, literal, listed); keys != nil {
						declared[source.rel+"."+value.Names[i].Name] = keys
					}
				}
			}
		}
		key := func(e ast.Expr, at ast.Node) {
			if s, ok := stringLiteral(e); ok {
				add(s, source.site(at))
			} else if name := source.constantName(e); name != "" {
				refs = append(refs, keyRef{name, source.site(at)})
			}
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.StructType:
				for _, field := range n.Fields.List {
					if !integerType(field.Type) {
						continue
					}
					var names []string
					if field.Tag != nil {
						tag, _ := strconv.Unquote(field.Tag.Value)
						if name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); name == "-" {
							continue
						} else if name != "" {
							names = []string{name}
						}
					}
					if names == nil {
						for _, ident := range field.Names {
							if ident.IsExported() {
								names = append(names, ident.Name)
							}
						}
					}
					for _, name := range names {
						add(name, source.site(field))
					}
				}
			case *ast.KeyValueExpr:
				if !listed[n] {
					key(n.Key, n)
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					index, ok := lhs.(*ast.IndexExpr)
					if !ok {
						continue
					}
					name, plain := stringLiteral(index.Index)
					if of, ok := index.X.(*ast.Ident); ok && plain {
						assignments = append(assignments, assigned{source.rel + "." + of.Name, keyRef{name, source.site(index)}})
					} else {
						key(index.Index, index)
					}
				}
			case *ast.BasicLit:
				if text, ok := stringLiteral(n); ok {
					readSQL(text, source.site(n))
				}
			}
			return true
		})
	}, readSQL)
	for _, ref := range refs {
		if value, ok := consts[ref.name]; ok {
			add(value, ref.site)
		}
	}
	ofTheSchema := map[string]bool{}
	for list, keys := range declared {
		if !slices.ContainsFunc(keys, func(key keyRef) bool { return !created[key.name] }) {
			ofTheSchema[list] = true
			continue
		}
		for _, key := range keys {
			add(key.name, key.site)
		}
	}
	for _, to := range assignments {
		if !ofTheSchema[to.list] || !created[to.key.name] {
			add(to.key.name, to.key.site)
		}
	}
	return found
}

// literalKeys answers the keys of a map or struct literal whose every key is a plain string, and marks
// its elements as listed. It answers none for another expression.
func literalKeys(source serverSource, e ast.Expr, listed map[*ast.KeyValueExpr]bool) []keyRef {
	literal, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var keys []keyRef
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		name, ok := stringLiteral(pair.Key)
		if !ok {
			return nil
		}
		keys = append(keys, keyRef{name, source.site(pair)})
	}
	for _, element := range literal.Elts {
		listed[element.(*ast.KeyValueExpr)] = true
	}
	return keys
}

// keyRef is a key, or the name of a constant that holds one, and the place that writes it.
type keyRef struct{ name, site string }

func integerType(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.StarExpr:
		return integerType(e.X)
	case *ast.ArrayType:
		return integerType(e.Elt)
	case *ast.Ident:
		switch e.Name {
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
			return true
		}
	}
	return false
}

var copyPayloadKeysNotEventIDs = map[string]string{
	"AccountedSeq":                "a native context's retention watermark, a sequence of its mailbox stream (listenerwire/native)",
	"AckFloorStreamSeq":           "the stream sequence below which a NATS consumer has every delivered message acknowledged (internal/bus/ci_pull.go)",
	"AnswerEvent":                 "the id of the answer's event that a person's mark names (asks.Agreement), written to the column answer_agreements.answer_event_id, which the copy maps by its own rule (copyRules); no payload and no stored JSON holds the mark",
	"CommentEvents":               "a count of the unpublished events of new comments that owe a mention its delivery (graphcensus/owed_copies.go)",
	"ConsumerSeq":                 "a NATS consumer's own delivery sequence (internal/bus/ci_pull.go)",
	"DeliveredStreamSeq":          "the stream sequence of the last message a NATS consumer delivered (internal/bus/ci_pull.go)",
	"EventHorizon":                "the size of the event horizon's connection pool (store/role_pools.go)",
	"EventSeq":                    "an event's position among its owner's events, events.seq (textversions)",
	"Events":                      "a count of events (docs' block index pass, issuerecords)",
	"EventsLimit":                 "the most events a page lists (api/v2_event_pages.go)",
	"ExpectedLastSubjectSequence": "the sequence a mailbox subject's last message must have for a role copy's publish (listenerwire/native/header.go)",
	"FenceSeq":                    "the sequence of the mailbox fence a fan-out publish checks (listenerwire/native)",
	"FinalSeq":                    "the per-owner sequence, events.seq, of the event that recorded a pull request's merge (api/gate_joined_landed.go)",
	"FirstSeq":                    "a NATS stream's first sequence (internal/bus)",
	"GapFirstSeq":                 "the first stream sequence a gap marker covers (listenerwire/native)",
	"LastEventAt":                 "the CI store's time of a check's last event (internal/cistore)",
	"LastEventAtSeq":              "an issue's per-owner sequence of its last event, issues.last_event_at_seq (graphcensus)",
	"LastLostLogSeq":              "the last lost message's sequence in the log of all messages, in a gap entry of fan-out (listenerwire/native/copy_generated.go)",
	"LastSeq":                     "an owner's last per-owner sequence, issues.last_seq (graphcensus), or a NATS stream's (internal/bus, internal/kvwatch)",
	"LastSequence":                "a frame's predecessor in its NATS stream, Nats-Last-Sequence (listenerwire/native)",
	"LegacySeq":                   "the per-owner sequence just before the event that changed a task, for an approval that names no basis (api/gate_joined_landed.go)",
	"ListLogSeq":                  "the sequence in the log of all messages of the list entry in force for a session whose copies wait (listenerwire/native/fanout_generated.go)",
	"ListSeq":                     "a mail copy's sequence in its session's list (listenerwire/native/session_mail.go)",
	"LogSeq":                      "a mail copy's sequence in the log of all messages (listenerwire/native/session_mail.go)",
	"MailboxSeq":                  "a native context's sequence in its mailbox stream (listenerwire/native)",
	"NamedSeq":                    "the highest sequence in the log of all messages that a mailbox copy names (listenerwire/native/fanout_generated.go)",
	"NextSeq":                     "the stream sequence a stored read's next page starts at (listenerwire/native)",
	"OpenedEventID":               "the id of the event that opened an ask, in the server's own form of it (asks.Ask), which refuses to be encoded; its wire form (model.Ask) writes opened_event_id, which the copy maps",
	"OptStartSeq":                 "a NATS consumer's start sequence (internal/bus)",
	"ReadSeq":                     "the graph census's position in the tuple log, graph_tuples.seq (graphcensus), or a native context's merged-view cursor (listenerwire/native)",
	"ReceiptSequence":             "the stream sequence of a CI receipt, which a read of the raw stream must reach (internal/bus/sequence_presence.go)",
	"RegistrationSeq":             "the sequence of a native context's registration record in ENVOY_NOTIFICATIONS (listenerwire/native)",
	"RemovalSeq":                  "the sequence in the log of all messages of a session's newest list entry whose project_removed word is stored (listenerwire/native/fanout_generated.go)",
	"Seq":                         "a row's own serial (graph and priority tuples, delivery changes), an event's per-owner sequence (textversions), or a NATS sequence (internal/bus, consumernames)",
	"Sequence":                    "a frame's place in a run's stream (api/going.go) or a NATS message's sequence (internal/bus)",
	"SourceSeq":                   "a source message's sequence in its NATS stream (listenerwire/native)",
	"StartSeq":                    "a NATS consumer's start sequence (internal/bus)",
	"StreamSeq":                   "a NATS message's stream sequence (internal/bus)",
	"accounted_seq":               "a native context's retention watermark, a sequence of its mailbox stream (listenerwire/native)",
	"after_sequence":              "the stream sequence a session's registration follows a topic from (internal/session/known_expiry.go)",
	"by_seq":                      "the per-owner sequence, issues.last_seq, that a stop gave the stopped issue, in the notice to another issue (api/core/issue_stop_fanout.go)",
	"cancelled_close_seq":         "the per-owner sequence, events.seq, of an issue's last close where that cancelled it (model, displaymodel)",
	"close_sequence":              "the per-owner sequence, events.seq, of the close that cancelled an issue (api/issue_close.go)",
	"dispatch_events":             "the channel the events table's trigger notifies (pg_notify in the baseline migration), quoted after a json_build_object of the same file; no payload holds it",
	"event_body_units":            "a count of an event body's units (model)",
	"event_cursor":                "the per-owner sequence of the event that carried a check's state, check_states.event_seq (dispatchwire/report)",
	"event_seq":                   "an event's per-owner sequence, events.seq, that a result, a retraction or a review records (api/results.go, docs/approval_review.go)",
	"event_ts":                    "a timestamp string of a contract's normalised event (internal/contracts)",
	"event_type":                  "a type string of a contract's normalised event (internal/contracts)",
	"events_limit":                "the most events a page lists (api/v2_event_pages.go)",
	"expected_sequence":           "the per-owner sequence an issue write expects, issues.last_seq (api/issue_patch.go)",
	"firstSeq":                    "the first sequence of the Legion daemon's state stream (legion/state_message.go)",
	"first_seq":                   "a NATS stream's first sequence (internal/bus)",
	"first_sequence":              "a NATS stream's first sequence when a consumer's floor was read (internal/session/known_expiry.go)",
	"last_event_at":               "a time (internal/cistore, delivery changes' migrations)",
	"last_read_seq":               "the per-owner sequence a reader last read (api/state.go, api/v2_me.go)",
	"last_seq":                    "an owner's last per-owner sequence, which the broker writes into an owner's payload (events/broker.go), or a NATS stream's",
	"last_sequence":               "a frame's predecessor in its NATS stream, Nats-Last-Sequence (listenerwire/native)",
	"lowest_seq":                  "a CI evidence revision's lowest sequence (cievidence)",
	"mailbox_seq":                 "a native context's sequence in its mailbox stream (listenerwire/native)",
	"opt_start_seq":               "a NATS consumer's start sequence (internal/bus)",
	"owed_seq":                    "a merge-state record's count of the triggers that owe its read, kept in NATS (internal/mergestate), or the column events.owed_seq, an owner's last_seq the outbox read (outbox); neither is in a payload",
	"placement_seq":               "the tuple-log position of a node's placement in the issue tree's history read, which no writer sets (displaymodel/issue_tree_history.go)",
	"prevention":                  "the value risk/prevention of the lens catalogue's graph tuples the baseline migration inserts, quoted after a json_build_object of the same file, whose name holds the word event; no payload holds it",
	"previous_last_seq":           "an issue's per-owner sequence before a status write (api/status_change.go)",
	"read_seq":                    "a native context's merged-view cursor (listenerwire/native)",
	"registration_seq":            "the sequence of a native context's registration record in ENVOY_NOTIFICATIONS (listenerwire/native)",
	"raw_sequence":                "a CI receipt's sequence in the listener's raw CI copy stream (internal/contracts/github_ci.go)",
	"seq":                         "an event's per-owner sequence, events.seq (api), a NATS sequence (internal/bus), a CI evidence revision's (cievidence) or the Legion state stream's (legion)",
	"sequence":                    "a run frame's sequence (model.GraphFrame, graphstore/interaction.go), a NATS message's (internal/bus) or a process's in GitHub's rate records (githubrate)",
	"stream_seq":                  "a parked CI message's sequence in its NATS stream, which a repair replay names (internal/contracts/ci_repair.go)",
	"source_event_id":             "an envelope's identity at its source, a string in listenerwire's envelope schema, which the copy's event map, of numbers, never reads: a GitHub delivery's GUID, a runner event's run and kind (mergebot/runner) or the outbox's text of a Dispatch event's id (outbox/publisher.go)",
	"stateSeq":                    "the Legion daemon's state sequence (legion/state.go)",
	"team_seq":                    "the per-owner sequence, issues.last_seq, of a task's team issue when the attempt was written, which each replica's events keep as their source's (workflowstore/task_custody.go)",
}

func derivedPayloadEventIDKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	for key := range payloadKeyCandidates(t) {
		if _, other := copyPayloadKeysNotEventIDs[key]; !other {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// TestAPayloadKeyIsFoundBesideTheNamesOfTheSchema reads a source whose lists of tables and functions name
// an event, as the store's do, with a payload's key at each place where such a name stands. The names of
// the schema are no payload's keys, also where they are assigned to a list or stand in an array of SQL.
// Each payload's key is found, a map with one key that the schema does not hold is read as a payload
// whole, and so is every map inside a function, whatever its keys name.
func TestAPayloadKeyIsFoundBesideTheNamesOfTheSchema(t *testing.T) {
	t.Parallel()
	const schema = `create table public.event_gaps (id bigint); create table event_parts (id bigint); create table event_kept (id bigint);
		create or replace function public.event_gaps_stamp() returns trigger as $$ begin
			perform jsonb_build_object('planted_built_event', new.id); return started && array['event_gaps', 'event_parts']; end $$;`
	const code = `package store
var classes = List{"event_gaps": {Class: 1}, "event_parts": {}}
var functions = map[string]struct{}{"event_gaps_stamp": {}}
var mixed = map[string]any{"event_kept": 1, "planted_mixed_event": 2}
func init() {
	classes["event_parts"] = other
	classes["planted_assigned_event"] = other
	payload := map[string]any{"event_gaps": 1, "planted_inner_event": 2}
	payload["planted_added_event"] = 3
}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", code, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := payloadKeysIn(func(readFile func(serverSource), readSQL func(text, site string)) {
		readFile(serverSource{rel: "store", file: file, site: func(n ast.Node) string { return strconv.Itoa(fset.Position(n.Pos()).Line) }})
		readSQL(schema, "schema")
	})
	want := map[string][]string{
		"event_gaps": {"8"}, "event_kept": {"4"}, "planted_added_event": {"9"}, "planted_assigned_event": {"7"},
		"planted_built_event": {"schema"}, "planted_inner_event": {"8"}, "planted_mixed_event": {"4"},
	}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("the planted source writes the keys %v, want %v", found, want)
	}
}

// TestEveryPayloadKeyThatHoldsAnEventIDIsMapped reads from the server's code each JSON key it can
// write that may hold an event's id (payloadKeyCandidates). Each is one the copy maps through its
// event map at any depth of an event's payload (copyPayloadEventIDKeys, loadtest_copy.evp), or
// one copyPayloadKeysNotEventIDs says holds something else. The test fails naming each key that
// is neither, with the places that write it, each key that is both, and each non-event
// classification of a key the code no longer writes.
func TestEveryPayloadKeyThatHoldsAnEventIDIsMapped(t *testing.T) {
	t.Parallel()
	found := payloadKeyCandidates(t)
	if len(found) == 0 {
		t.Fatal("the server's code writes no key that names an event or a sequence, so the test reads nothing")
	}
	t.Logf("keys the server's code writes that name an event or a sequence: %s", strings.Join(slices.Sorted(maps.Keys(found)), ", "))
	for _, key := range slices.Sorted(maps.Keys(found)) {
		mapped := slices.Contains(copyPayloadEventIDKeys, key)
		_, other := copyPayloadKeysNotEventIDs[key]
		switch {
		case !mapped && !other:
			t.Errorf("%s may hold an event's id (written at %s), and the copy neither maps it (copyPayloadEventIDKeys) nor says what else it holds (copyPayloadKeysNotEventIDs)", key, strings.Join(found[key], ", "))
		case mapped && other:
			t.Errorf("%s is in copyPayloadEventIDKeys and in copyPayloadKeysNotEventIDs: it is one or the other", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(copyPayloadKeysNotEventIDs)) {
		if found[key] == nil {
			t.Errorf("copyPayloadKeysNotEventIDs names %s, which the server's code no longer writes", key)
		}
	}
}
