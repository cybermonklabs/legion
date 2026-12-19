// Package causepaths holds what the production check of Dispatch's long transactions reads and
// judges, beside the transaction log's reader (internal/dispatch/longtx):
//
//   - the table of the code paths a long transaction is classified by (paths.json): the paths
//     whose transactions were found to run long (R1), the lock waits moved out of their
//     transactions, and the census of every other path. The transaction recipe,
//     packages/envoy/scripts/short-transactions.ts, reads the same file, so the two cannot name
//     different paths;
//   - the access log's request rate, and the first hour after a roll that is as busy as a
//     sampled interval and in which every serving process writes the transaction log (rate.go);
//   - the processes that served or stopped in a span, from rollout events and from the lines the
//     processes wrote (processes.go);
//   - Query Insights' statement families with calls over 4 s (insights.go);
//   - the report that joins those with the reader's verdict (report.go).
package causepaths

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Role is what a path is to the check.
type Role string

// The roles of the table's paths.
const (
	// R1 is a path whose transactions were found to run long: none may stay open past 5 s.
	R1 Role = "r1"
	// MovedWait is a lock wait moved out of its transaction: none of its transactions may stay
	// open past 5 s.
	MovedWait Role = "moved-wait"
	// Census is every other path: its long transactions are listed and fail nothing.
	Census Role = "census"
)

// OtherID is the census path every transaction no other path names falls to.
const OtherID = "other"

// Path is one row of paths.json.
type Path struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Role  Role   `json:"role"`
	// Wait is the lock a moved wait's path waits for, as the recipe's lock-wait phase holds it.
	Wait string `json:"wait,omitempty"`
	// Kinds are the recipe's load kinds whose requests reach the path.
	Kinds []string `json:"kinds"`
	// Statements are the recipe's patterns of the path's statements, as JavaScript regular
	// expressions it compiles case-blind. The production check has no statement text of a
	// transaction and does not read them.
	Statements []string `json:"statements"`
	// Frames are the functions that open the path's transactions, each written pkg.Name or
	// pkg.Type.Name (the last element of its import path, its receiver's type where it has one,
	// and its name), which the production check finds in a long transaction's path (Classify).
	Frames []string `json:"frames"`
	Note   string   `json:"note,omitempty"`
}

// table is paths.json: the paths in their order, and the catch-all of the transactions that wait
// for their first locks before they begin.
type table struct {
	Paths []Path `json:"paths"`
	Held  Path   `json:"held"`
}

//go:embed paths.json
var pathsJSON []byte

// paths is paths.json read once, with each path's frames parsed.
var paths = mustLoad(pathsJSON)

type loadedTable struct {
	table
	frames [][]frame
	held   []frame
}

// mustLoad reads a table and refuses one this package cannot classify by: a frame that is not
// pkg.Name or pkg.Type.Name, a role it does not know, or a last path that is not the census's
// other with no frame.
func mustLoad(data []byte) loadedTable {
	loaded, err := load(data)
	if err != nil {
		panic(fmt.Sprintf("causepaths: paths.json: %v", err))
	}
	return loaded
}

func load(data []byte) (loadedTable, error) {
	var t loadedTable
	if err := json.Unmarshal(data, &t.table); err != nil {
		return loadedTable{}, err
	}
	if len(t.Paths) == 0 {
		return loadedTable{}, fmt.Errorf("it holds no path")
	}
	if last := t.Paths[len(t.Paths)-1]; last.ID != OtherID || last.Role != Census || len(last.Frames) != 0 {
		return loadedTable{}, fmt.Errorf("its last path is %q, not the census path %q with no frame", last.ID, OtherID)
	}
	seen := map[string]bool{}
	for _, path := range append(append([]Path{}, t.Paths...), t.Held) {
		if path.ID == "" || seen[path.ID] {
			return loadedTable{}, fmt.Errorf("a path's id %q is empty or not its own", path.ID)
		}
		seen[path.ID] = true
		switch path.Role {
		case R1, MovedWait, Census:
		default:
			return loadedTable{}, fmt.Errorf("path %s has role %q", path.ID, path.Role)
		}
		if path.ID == t.Held.ID && path.Role != MovedWait {
			return loadedTable{}, fmt.Errorf("the held catch-all %s has role %q, not %q", path.ID, path.Role, MovedWait)
		}
		parsed, err := patterns(path)
		if err != nil {
			return loadedTable{}, err
		}
		if path.ID == t.Held.ID {
			t.held = parsed
		} else {
			t.frames = append(t.frames, parsed)
		}
	}
	return t, nil
}

// patternForm is a frame pattern: pkg.Name or pkg.Type.Name.
var patternForm = regexp.MustCompile(`^[a-z][a-z0-9_]*\.(?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*$`)

func patterns(path Path) ([]frame, error) {
	var parsed []frame
	for _, pattern := range path.Frames {
		if !patternForm.MatchString(pattern) {
			return nil, fmt.Errorf("path %s: frame %q is not pkg.Name or pkg.Type.Name", path.ID, pattern)
		}
		parts := strings.Split(pattern, ".")
		f := frame{pkg: parts[0], name: parts[len(parts)-1]}
		if len(parts) == 3 {
			f.recv = parts[1]
		}
		parsed = append(parsed, f)
	}
	return parsed, nil
}

// Paths answers the table's paths in their order, the census's other last.
func Paths() []Path { return paths.Paths }

// Held answers the table's catch-all of the transactions that open holding their first locks
// (store.Pool.BeginHolding): a lock wait moved out of a transaction, at a site no moved wait's
// path names.
func Held() Path { return paths.Held }

// Classification is the path a long transaction is classified by.
type Classification struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Role  Role   `json:"role"`
	// Frame is the frame of the transaction's path the table matched, "" for the census's
	// other.
	Frame string `json:"frame,omitempty"`
}

// Classify answers the path a transaction log record's path (longtx.PathKey) names: the first
// path of the table, in its order, one of whose frames is a function of the record's path; else the
// catch-all of held transactions (Held), as a moved wait; else the census's other. The order puts
// every R1 path before every moved wait, and both before the census, as the recipe orders them.
func Classify(path string) Classification {
	functions := frames(path)
	for i, def := range paths.Paths {
		if matched, ok := match(paths.frames[i], functions); ok {
			return Classification{ID: def.ID, Title: def.Title, Role: def.Role, Frame: matched}
		}
	}
	if matched, ok := match(paths.held, functions); ok {
		return Classification{ID: paths.Held.ID, Title: paths.Held.Title, Role: MovedWait, Frame: matched}
	}
	other := paths.Paths[len(paths.Paths)-1]
	return Classification{ID: other.ID, Title: other.Title, Role: other.Role}
}

// frame is one function of a path: the last element of its import path, its receiver's type
// where it is a method, and its name, with any closure of it read as the function itself.
type frame struct {
	pkg, recv, name string
	text            string
}

func match(patterns, functions []frame) (string, bool) {
	for _, function := range functions {
		for _, pattern := range patterns {
			if function.pkg == pattern.pkg && function.name == pattern.name && (pattern.recv == "" || pattern.recv == function.recv) {
				return function.text, true
			}
		}
	}
	return "", false
}

// frames reads a record's path: up to four functions joined by " < ", as runtime.Frame names
// them less the module's prefix, the first followed by its file and line
// (store.watchedConn.path).
func frames(path string) []frame {
	var found []frame
	for part := range strings.SplitSeq(path, " < ") {
		function, _, _ := strings.Cut(strings.TrimSpace(part), " ")
		if f, ok := parseFunction(function); ok {
			found = append(found, f)
		}
	}
	return found
}

// closureSegment is a part of a function's name that the compiler adds for a closure or a
// wrapper of it: func1, a nested closure's number, gowrap1, deferwrap1.
var closureSegment = regexp.MustCompile(`^(?:func|gowrap|deferwrap)?[0-9]+$`)

// parseFunction reads a function as runtime.Frame.Function names it: its import path, a dot,
// then a function (name), a method ((*T).name or T.name), or a closure or a method value of
// either (name.func1, name.func1.2, name-fm). Type arguments ([...]) are left out.
func parseFunction(function string) (frame, bool) {
	text := function
	for {
		open := strings.Index(function, "[")
		if open < 0 {
			break
		}
		closing := strings.Index(function[open:], "]")
		if closing < 0 {
			return frame{}, false
		}
		function = function[:open] + function[open+closing+1:]
	}
	slash := strings.LastIndex(function, "/")
	dot := strings.Index(function[slash+1:], ".")
	if dot < 0 {
		return frame{}, false
	}
	pkg, rest := function[slash+1:slash+1+dot], function[slash+1+dot+1:]
	f := frame{pkg: pkg, text: text}
	if strings.HasPrefix(rest, "(") {
		end := strings.Index(rest, ").")
		if end < 0 {
			return frame{}, false
		}
		f.recv, rest = strings.TrimPrefix(rest[1:end], "*"), rest[end+2:]
	}
	parts := strings.Split(rest, ".")
	for len(parts) > 1 && closureSegment.MatchString(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], "-fm")
	switch {
	case len(parts) == 1:
		f.name = parts[0]
	case len(parts) == 2 && f.recv == "":
		f.recv, f.name = parts[0], parts[1]
	default:
		// A closure of a closure the compiler named otherwise: the outermost function.
		if f.recv == "" {
			f.recv = parts[0]
			parts = parts[1:]
		}
		f.name = parts[0]
	}
	if f.pkg == "" || f.name == "" {
		return frame{}, false
	}
	return f, true
}
