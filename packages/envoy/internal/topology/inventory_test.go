//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	inventoryModule = "github.com/sjawhar/envoy"
	natsGoPath      = "github.com/nats-io/nats.go"
	jetstreamPath   = "github.com/nats-io/nats.go/jetstream"
	busPath         = inventoryModule + "/internal/bus"
)

// legacyStoreWrites, jetstreamStoreWrites and busStoreWrites are the calls that make, change or
// delete a stream, a bucket or an object store: the legacy JetStream context's, the jetstream
// package's, and internal/bus's own, whichever of them exist when the inventory runs (nats.go
// v1.55.0's legacy context has no UpdateKeyValue, and internal/bus no longer has any of its three).
// storeWriteSubjects are the JetStream API requests a raw request would carry to do the same.
var (
	legacyStoreWrites    = []string{"AddStream", "UpdateStream", "DeleteStream", "CreateKeyValue", "UpdateKeyValue", "DeleteKeyValue", "CreateObjectStore", "DeleteObjectStore"}
	jetstreamStoreWrites = []string{"CreateStream", "UpdateStream", "CreateOrUpdateStream", "DeleteStream", "CreateKeyValue", "UpdateKeyValue", "CreateOrUpdateKeyValue", "DeleteKeyValue", "CreateObjectStore", "UpdateObjectStore", "CreateOrUpdateObjectStore", "DeleteObjectStore"}
	busStoreWrites       = []string{"EnsureKeyValue", "SetKeyValueMaxAge", "RaiseMaxAge"}
	storeWriteSubjects   = []string{"STREAM.CREATE", "STREAM.UPDATE", "STREAM.DELETE", "STREAM.RESTORE"}
)

// servingPatterns are the packages whose programs serve: the listener, Dispatch and every package
// under internal/, less the ones notServing names.
var servingPatterns = []string{"./cmd/listener", "./cmd/dispatch", "./internal/..."}

// notServing reports whether path, a package servingPatterns matches, is one the inventory leaves
// out: internal/topology, whose Apply is the provisioning step; internal/testnats and
// internal/bus/bustest, the test helpers that provision a test's own server; and internal/streamset,
// the held operator's package (`envoy-infra streams`, the writer hold), which no serving program
// links (TestTopologyImportsNoServingPackage holds the import direction).
func notServing(path string) bool {
	switch {
	case path == inventoryModule+"/internal/topology",
		path == inventoryModule+"/internal/bus/bustest",
		path == inventoryModule+"/internal/streamset",
		path == inventoryModule+"/internal/testnats",
		strings.HasPrefix(path, inventoryModule+"/internal/testnats/"):
		return true
	}
	return false
}

// inventoryPackage is one package as `go list -deps -export -json` lists it.
type inventoryPackage struct {
	ImportPath, Name, Dir, Export string
	GoFiles                       []string
	DepOnly                       bool
}

// inventoryListing is every package servingPatterns names, with its dependencies, listed from the
// module's root with the export data of each: the type-checker reads an import from it, so a
// constant another package declares has its value here (go/types), as the compiler gives it.
type inventoryListing struct {
	matched []inventoryPackage
	listed  map[string]inventoryPackage
}

func listInventory(t *testing.T) inventoryListing {
	t.Helper()
	args := append([]string{"list", "-deps", "-export", "-json=ImportPath,Name,Dir,GoFiles,Export,DepOnly"}, servingPatterns...)
	list := exec.CommandContext(testwait.Context(t), "go", args...)
	list.Dir = testcheckout.In(t, "../..")
	var stderr strings.Builder
	list.Stderr = &stderr
	output, err := list.Output()
	require.NoError(t, err, "go list the serving packages: %s", stderr.String())
	listing := inventoryListing{listed: map[string]inventoryPackage{}}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg inventoryPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		listing.listed[pkg.ImportPath] = pkg
		if !pkg.DepOnly {
			listing.matched = append(listing.matched, pkg)
		}
	}
	return listing
}

// check type-checks pkg's files, with extra beside them, against the listing's export data, and
// returns every store write its files make (storeWrites).
func (l inventoryListing) check(t *testing.T, pkg inventoryPackage, extra ...string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, 0)
		require.NoError(t, err)
		files = append(files, file)
	}
	for i, source := range extra {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, fmt.Sprintf("planted_%d.go", i)), source, 0)
		require.NoError(t, err)
		files = append(files, file)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}}
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		dep, ok := l.listed[path]
		if !ok || dep.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(dep.Export)
	})}
	_, err := config.Check(pkg.ImportPath, fset, files, info)
	require.NoError(t, err, "type-check %s", pkg.ImportPath)
	return storeWrites(fset, files, info)
}

// storeWrites names every place in files that makes, changes or deletes a store: a use of a
// method of the legacy JetStream context or of the jetstream package that legacyStoreWrites or
// jetstreamStoreWrites names, its call or a method value of it alike, whatever type embeds the
// method; a use of a function of internal/bus that busStoreWrites names; and every constant string
// expression, a named constant's value among them (go/types), that holds a subject of
// storeWriteSubjects. Each is "<file>:<line>: <what>", sorted, each place once.
func storeWrites(fset *token.FileSet, files []*ast.File, info *types.Info) []string {
	found := map[string]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			function, ok := info.Uses[selector.Sel].(*types.Func)
			if !ok || function.Pkg() == nil {
				return true
			}
			path, name := function.Pkg().Path(), function.Name()
			method := function.Type().(*types.Signature).Recv() != nil
			if (path == natsGoPath && method && slices.Contains(legacyStoreWrites, name)) ||
				(path == jetstreamPath && method && slices.Contains(jetstreamStoreWrites, name)) ||
				(path == busPath && !method && slices.Contains(busStoreWrites, name)) {
				position := fset.Position(selector.Sel.Pos())
				found[fmt.Sprintf("%s:%d: %s.%s", position.Filename, position.Line, path, name)] = true
			}
			return true
		})
	}
	for expr, value := range info.Types {
		if value.Value == nil || value.Value.Kind() != constant.String {
			continue
		}
		text := constant.StringVal(value.Value)
		for _, subject := range storeWriteSubjects {
			if strings.Contains(text, subject) {
				position := fset.Position(expr.Pos())
				found[fmt.Sprintf("%s:%d: a constant holding %s", position.Filename, position.Line, subject)] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// plantedStoreWrites is a file of the control's copy: one use of each store write the inventory
// knows and nats.go v1.55.0 declares, and a constant of each subject, one of them built from a named
// constant, so only go/types finds its value.
const plantedStoreWrites = `package %s

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	plantedPrefix  = "$JS.API.STREAM."
	plantedStream  = "ENVOY_PLANTED"
	plantedCreate  = "$JS.API.STREAM.CREATE." + plantedStream
	plantedUpdate  = "$JS.API." + "STREAM.UPDATE." + plantedStream
	plantedDelete  = plantedPrefix + "DELETE." + plantedStream
	plantedRestore = plantedPrefix + "RESTORE." + plantedStream
)

func plantedStoreWrites(ctx context.Context, js nats.JetStreamContext, s jetstream.JetStream) {
	_, _ = js.AddStream(nil)
	_, _ = js.UpdateStream(nil)
	_ = js.DeleteStream(plantedStream)
	_, _ = js.CreateKeyValue(nil)
	_ = js.DeleteKeyValue(plantedStream)
	_, _ = js.CreateObjectStore(nil)
	_ = js.DeleteObjectStore(plantedStream)
	_, _ = s.CreateStream(ctx, jetstream.StreamConfig{})
	_, _ = s.UpdateStream(ctx, jetstream.StreamConfig{})
	_, _ = s.CreateOrUpdateStream(ctx, jetstream.StreamConfig{})
	_ = s.DeleteStream(ctx, plantedStream)
	_, _ = s.CreateKeyValue(ctx, jetstream.KeyValueConfig{})
	_, _ = s.UpdateKeyValue(ctx, jetstream.KeyValueConfig{})
	_, _ = s.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{})
	_ = s.DeleteKeyValue(ctx, plantedStream)
	_, _ = s.CreateObjectStore(ctx, jetstream.ObjectStoreConfig{})
	_, _ = s.UpdateObjectStore(ctx, jetstream.ObjectStoreConfig{})
	_, _ = s.CreateOrUpdateObjectStore(ctx, jetstream.ObjectStoreConfig{})
	_ = s.DeleteObjectStore(ctx, plantedStream)
	_, _, _, _ = plantedCreate, plantedUpdate, plantedDelete, plantedRestore
}
`

// No serving package makes, changes or deletes a stream, a bucket or an object store: the
// provisioning step does (envoy-infra topology apply, internal/topology's Apply), and no serving
// grant allows it. The inventory type-checks every non-test file of the listener, Dispatch and
// every package under internal/ but the ones notServing names - internal/store, internal/session,
// internal/cistore and internal/bus, its forwarding wrappers of stream calls among them, are read -
// and fails on any store write storeWrites names, naming each place.
//
// Its control is a copy of one serving package, internal/kvwatch, with one planted use of each kind
// beside its own files (plantedStoreWrites): the inventory must name every one of them, so an
// inventory that stopped seeing a kind fails here rather than passing every serving package.
func TestNoServingPackageChangesAStreamOrBucketConfiguration(t *testing.T) {
	t.Parallel()
	listing := listInventory(t)
	var read []string
	var writes []string
	for _, pkg := range listing.matched {
		if notServing(pkg.ImportPath) || len(pkg.GoFiles) == 0 {
			continue
		}
		read = append(read, pkg.ImportPath)
		writes = append(writes, listing.check(t, pkg)...)
	}
	for _, want := range []string{"/cmd/listener", "/cmd/dispatch", "/internal/bus", "/internal/store", "/internal/session", "/internal/cistore"} {
		require.Contains(t, read, inventoryModule+want, "the inventory read no %s, so it holds nothing for it", want)
	}
	if len(writes) > 0 {
		t.Fatalf("serving packages make, change or delete a store, which only the provisioning step does:\n%s", strings.Join(writes, "\n"))
	}

	control, ok := listing.listed[inventoryModule+"/internal/kvwatch"]
	require.True(t, ok, "go list named no internal/kvwatch for the control")
	planted := listing.check(t, control, fmt.Sprintf(plantedStoreWrites, control.Name))
	var missed []string
	for _, kind := range slices.Concat(
		prefixed(natsGoPath+".", slices.DeleteFunc(slices.Clone(legacyStoreWrites), func(name string) bool { return name == "UpdateKeyValue" })),
		prefixed(jetstreamPath+".", jetstreamStoreWrites),
		prefixed("a constant holding ", storeWriteSubjects),
	) {
		if !slices.ContainsFunc(planted, func(place string) bool { return strings.HasSuffix(place, ": "+kind) }) {
			missed = append(missed, kind)
		}
	}
	if len(missed) > 0 {
		t.Fatalf("the control's planted store writes the inventory did not name: %s; it named:\n%s", strings.Join(missed, ", "), strings.Join(planted, "\n"))
	}
}

// prefixed is each of names with prefix in front of it.
func prefixed(prefix string, names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = prefix + name
	}
	return out
}
