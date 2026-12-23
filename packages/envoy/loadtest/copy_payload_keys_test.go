package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/gosource"
)

// payloadEventWord is what the server names an event's id by: events.id is an event's, refs and
// the graph call it a source_seq or a source_event, and a per-owner position is a seq. Every
// column of the schema that holds an event's id (eventIDColumns) has one of the two words in its
// name.
var payloadEventWord = regexp.MustCompile(`(?i)event|seq`)

// payloadFieldName is the form of a JSON field's name; a map key with a space or a slash is a
// route's or a message's text.
var payloadFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	// sqlJSONPath is a jsonb path literal, as jsonb_set and #> take it: '{key}' or '{key,key}'.
	sqlJSONPath = regexp.MustCompile(`'\{([a-z_][a-z0-9_,]*)\}'`)
	// sqlJSONObjectKey is a key of json_build_object or jsonb_build_object: a quoted name followed
	// by its value.
	sqlJSONObjectKey = regexp.MustCompile(`'([a-z_][a-z0-9_]*)'\s*,`)
	sqlBuildObject   = regexp.MustCompile(`jsonb?_build_object\s*\(`)
)

// payloadKeyCandidates reads every JSON key the Dispatch server's code can write that may hold
// an event's id, with the places that write it. An event's payload is the JSON of the Go value its
// writer gives the broker (events.Broker), with keys the broker's own SQL adds, as a migration may
// rewrite it; so its keys are struct fields' JSON names, string keys of Go maps, and keys of the
// SQL's jsonb_set and json_build_object, which the code reads from:
//   - each struct field of an integer type, or a pointer, slice or array of one, by its JSON name
//     (its tag's, else its own);
//   - each string, of a field name's form, that a map literal or an index assignment keys a value
//     by: a literal, or a string constant of the server's code that the key names;
//   - each jsonb path literal and each json_build_object key of a string literal of the code, and
//     of each SQL file a package embeds (its migrations);
//
// whose key names an event or a sequence (payloadEventWord). It reads the non-test Go of
// cmd/dispatch and of every package of the module it imports, directly or through another, each
// file as go build compiles it for this platform (go/build's MatchFile).
func payloadKeyCandidates(t *testing.T) map[string][]string {
	t.Helper()
	module := strings.TrimSuffix(reflect.TypeFor[store.Pool]().PkgPath(), "/internal/dispatch/store")
	fset := token.NewFileSet()
	found := map[string][]string{}
	add := func(key, site string) {
		if payloadFieldName.MatchString(key) && payloadEventWord.MatchString(key) && !slices.Contains(found[key], site) {
			found[key] = append(found[key], site)
		}
	}
	readSQL := func(text, site string) {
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
	// consts are the string constants of the server's code, by package and name; refs, each map
	// key that names a constant, resolved once every package is read.
	consts := map[string]string{}
	type keyRef struct{ name, site string }
	var refs []keyRef
	queue, seen := []string{"cmd/dispatch"}, map[string]bool{"cmd/dispatch": true}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		dir := filepath.Join("..", filepath.FromSlash(rel))
		parsed, err := gosource.ParseDir(fset, dir, gosource.BuildSelected)
		if err != nil {
			t.Fatal(err)
		}
		files := len(parsed)
		for _, file := range parsed {
			name := filepath.Base(fset.Position(file.Package).Filename)
			imports := map[string]string{}
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				under, ok := strings.CutPrefix(path, module+"/")
				if !ok {
					continue
				}
				alias := under[strings.LastIndex(under, "/")+1:]
				if spec.Name != nil {
					alias = spec.Name.Name
				}
				imports[alias] = under
				if !seen[under] {
					seen[under] = true
					queue = append(queue, under)
				}
			}
			site := func(n ast.Node) string {
				return fmt.Sprintf("%s/%s:%d", rel, name, fset.Position(n.Pos()).Line)
			}
			// key adds a map key: a literal at once, a named constant once every package is read.
			key := func(e ast.Expr, at ast.Node) {
				switch e := e.(type) {
				case *ast.BasicLit:
					if s, ok := stringLiteral(e); ok {
						add(s, site(at))
					}
				case *ast.Ident:
					refs = append(refs, keyRef{rel + "." + e.Name, site(at)})
				case *ast.SelectorExpr:
					if x, ok := e.X.(*ast.Ident); ok && imports[x.Name] != "" {
						refs = append(refs, keyRef{imports[x.Name] + "." + e.Sel.Name, site(at)})
					}
				}
			}
			for _, group := range file.Comments {
				for _, c := range group.List {
					patterns, ok := strings.CutPrefix(c.Text, "//go:embed ")
					if !ok {
						continue
					}
					for _, pattern := range strings.Fields(patterns) {
						matches, err := filepath.Glob(filepath.Join(dir, strings.TrimPrefix(pattern, "all:")))
						if err != nil {
							t.Fatalf("%s: go:embed %s: %v", site(c), pattern, err)
						}
						for _, match := range matches {
							if err := filepath.WalkDir(match, func(path string, d fs.DirEntry, err error) error {
								if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
									return err
								}
								text, err := os.ReadFile(path)
								if err != nil {
									return err
								}
								embedded, _ := filepath.Rel("..", path)
								readSQL(string(text), filepath.ToSlash(embedded))
								return nil
							}); err != nil {
								t.Fatalf("read %s's embedded %s: %v", rel, match, err)
							}
						}
					}
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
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
							add(name, site(field))
						}
					}
				case *ast.GenDecl:
					if n.Tok == token.CONST {
						for _, spec := range n.Specs {
							values := spec.(*ast.ValueSpec)
							for i, ident := range values.Names {
								if i < len(values.Values) {
									if s, ok := stringLiteral(values.Values[i]); ok {
										consts[rel+"."+ident.Name] = s
									}
								}
							}
						}
					}
				case *ast.KeyValueExpr:
					key(n.Key, n)
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						if index, ok := lhs.(*ast.IndexExpr); ok {
							key(index.Index, index)
						}
					}
				case *ast.BasicLit:
					if text, ok := stringLiteral(n); ok {
						readSQL(text, site(n))
					}
				}
				return true
			})
		}
		if files == 0 {
			t.Fatalf("%s holds no file of the server's build", rel)
		}
	}
	for _, ref := range refs {
		if value, ok := consts[ref.name]; ok {
			add(value, ref.site)
		}
	}
	return found
}

// integerType reports whether a field's type is an integer, or a pointer, slice or array of one:
// the types that marshal to a JSON number or to an array of numbers.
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

func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// copyPayloadKeysNotEventIDs are the keys payloadKeyCandidates reads that hold no event's id,
// each with what it holds instead.
var copyPayloadKeysNotEventIDs = map[string]string{
	"AccountedSeq":       "a native context's retention watermark, a sequence of its mailbox stream (listenerwire/native)",
	"AckFloorStreamSeq":  "the stream sequence below which a NATS consumer has every delivered message acknowledged (internal/bus/ci_pull.go)",
	"ConsumerSeq":        "a NATS consumer's own delivery sequence (internal/bus/ci_pull.go)",
	"DeliveredStreamSeq": "the stream sequence of the last message a NATS consumer delivered (internal/bus/ci_pull.go)",
	"EventSeq":           "an event's position among its owner's events, events.seq (textversions)",
	"Events":             "a count of events (docs' block index pass, issuerecords)",
	"EventsLimit":        "the most events a page lists (api/v2_event_pages.go)",
	"FenceSeq":           "the sequence of the mailbox fence a fan-out publish checks (listenerwire/native)",
	"FirstSeq":           "a NATS stream's first sequence (internal/bus)",
	"GapFirstSeq":        "the first stream sequence a gap marker covers (listenerwire/native)",
	"LastEventAt":        "the CI store's time of a check's last event (internal/cistore)",
	"LastEventAtSeq":     "an issue's per-owner sequence of its last event, issues.last_event_at_seq (graphcensus)",
	"LastSeq":            "an owner's last per-owner sequence, issues.last_seq (graphcensus), or a NATS stream's (internal/bus, internal/kvwatch)",
	"LastSequence":       "a frame's predecessor in its NATS stream, Nats-Last-Sequence (listenerwire/native)",
	"LostMarkerSeq":      "the stream sequence of the lost marker that stands for a message (listenerwire/native)",
	"MailboxSeq":         "a native context's sequence in its mailbox stream (listenerwire/native)",
	"NextSeq":            "the stream sequence a stored read's next page starts at (listenerwire/native)",
	"OptStartSeq":        "a NATS consumer's start sequence (internal/bus)",
	"ReadSeq":            "the graph census's position in the tuple log, graph_tuples.seq (graphcensus), or a native context's merged-view cursor (listenerwire/native)",
	"ReceiptSeq":         "the stream sequence a role receipt answers for (listenerwire/native)",
	"RegistrationSeq":    "the sequence of a native context's registration record in ENVOY_NOTIFICATIONS (listenerwire/native)",
	"Seq":                "a row's own serial (graph and priority tuples, delivery changes), an event's per-owner sequence (textversions), or a NATS sequence (internal/bus, consumernames)",
	"Sequence":           "a frame's place in a run's stream (api/going.go) or a NATS message's sequence (internal/bus)",
	"SourceSeq":          "a source message's sequence in its NATS stream (listenerwire/native)",
	"StartSeq":           "a NATS consumer's start sequence (internal/bus)",
	"StreamSeq":          "a NATS message's stream sequence (internal/bus)",
	"accounted_seq":      "a native context's retention watermark, a sequence of its mailbox stream (listenerwire/native)",
	"covered_seq":        "the stream sequence a role frame's gap covers (listenerwire/native)",
	"dispatch_events":    "the channel the events table's trigger notifies (pg_notify in the baseline migration), quoted after a json_build_object of the same file; no payload holds it",
	"event_body_units":   "a count of an event body's units (model)",
	"event_seq":          "an event's per-owner sequence, events.seq, that a result, a retraction or a review records (api/results.go, docs/approval_review.go)",
	"event_ts":           "a timestamp string of a contract's normalised event (internal/contracts)",
	"event_type":         "a type string of a contract's normalised event (internal/contracts)",
	"events_limit":       "the most events a page lists (api/v2_event_pages.go)",
	"expected_sequence":  "the per-owner sequence an issue write expects, issues.last_seq (api/issue_patch.go)",
	"firstSeq":           "the first sequence of the Legion daemon's state stream (legion/state_message.go)",
	"first_seq":          "a NATS stream's first sequence (internal/bus)",
	"last_event_at":      "a time (internal/cistore, delivery changes' migrations)",
	"last_read_seq":      "the per-owner sequence a reader last read (api/state.go, api/v2_me.go)",
	"last_seq":           "an owner's last per-owner sequence, which the broker writes into an owner's payload (events/broker.go), or a NATS stream's",
	"github_event":       "the name of the GitHub event a delivery carries, such as pull_request (listenerwire envelopes)",
	"last_sequence":      "a frame's predecessor in its NATS stream, Nats-Last-Sequence (listenerwire/native)",
	"lowest_seq":         "a CI evidence revision's lowest sequence (cievidence)",
	"mailbox_seq":        "a native context's sequence in its mailbox stream (listenerwire/native)",
	"opt_start_seq":      "a NATS consumer's start sequence (internal/bus)",
	"owed_seq":           "a merge-state record's count of the triggers that owe its read, kept in NATS (internal/mergestate), or the column events.owed_seq, an owner's last_seq the outbox read (outbox); neither is in a payload",
	"placement_seq":      "the tuple-log position of a node's placement in the issue tree's history read, which no writer sets (displaymodel/issue_tree_history.go)",
	"prevention":         "the value risk/prevention of the lens catalogue's graph tuples the baseline migration inserts, quoted after a json_build_object of the same file, whose name holds the word event; no payload holds it",
	"previous_last_seq":  "an issue's per-owner sequence before a status write (api/status_change.go)",
	"read_seq":           "a native context's merged-view cursor (listenerwire/native)",
	"registration_seq":   "the sequence of a native context's registration record in ENVOY_NOTIFICATIONS (listenerwire/native)",
	"raw_sequence":       "a CI receipt's sequence in the listener's raw CI copy stream (internal/contracts/github_ci.go)",
	"seq":                "an event's per-owner sequence, events.seq (api), a NATS sequence (internal/bus), a CI evidence revision's (cievidence) or the Legion state stream's (legion)",
	"sequence":           "a run frame's sequence (model.GraphFrame, graphstore/interaction.go), a NATS message's (internal/bus) or a process's in GitHub's rate records (githubrate)",
	"stream_seq":         "a parked CI message's sequence in its NATS stream, which a repair replay names (internal/contracts/ci_repair.go)",
	"source_event_id":    "an envelope's identity at its source, a string in listenerwire's envelope schema, which the copy's event map, of numbers, never reads: a GitHub delivery's GUID, a runner event's run and kind (mergebot/runner) or the outbox's text of a Dispatch event's id (outbox/publisher.go)",
	"stateSeq":           "the Legion daemon's state sequence (legion/state.go)",
}

// derivedPayloadEventIDKeys are the keys payloadKeyCandidates reads from the server's code that
// copyPayloadKeysNotEventIDs does not say hold something else: the keys the copy must map.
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

// TestEveryPayloadKeyThatHoldsAnEventIDIsMapped reads from the server's code each JSON key it can
// write that may hold an event's id (payloadKeyCandidates). Each is one the copy maps through its
// event map at any depth of an event's payload (copyPayloadEventIDKeys, loadtest_copy.evp), or
// one copyPayloadKeysNotEventIDs says holds something else. The test fails naming each key that
// is neither, with the places that write it, each key that is both, and each classification of a
// key the code no longer writes.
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
	for _, key := range copyPayloadEventIDKeys {
		if found[key] == nil {
			t.Errorf("copyPayloadEventIDKeys names %s, which the server's code no longer writes", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(copyPayloadKeysNotEventIDs)) {
		if found[key] == nil {
			t.Errorf("copyPayloadKeysNotEventIDs names %s, which the server's code no longer writes", key)
		}
	}
}
