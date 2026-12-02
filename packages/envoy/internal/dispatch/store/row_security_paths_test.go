package store_test

// row_security_paths_test.go is the list of read paths of the row-security differential run
// (INFRA-7193 R1): every exported function and method of package store, read from the package
// itself with go/types, classed either as a read path the run calls under each viewer or as no
// read of a content table under a viewer, with the reason.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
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
	"strconv"
	"strings"
	"testing"
)

// rsReadPaths is every read path of package store: an exported function or method through which a
// statement of the request role reads rows of a content table under the viewer its context
// carries (or, for the owner paths, as the table owner from a request), each named as rsStoreAPI
// names it. The run calls every one of them under every viewer of every world
// (rsReaders), and fails for one that ran no call or returned no row in any world.
var rsReadPaths = []string{
	"(*Pool).Query",
	"(*Pool).QueryRow",
	"(*Pool).Exec",
	"(*Pool).SendBatch",
	"(*Pool).Begin",
	"(*Pool).BeginTx",
	"ReadSideBySide",
	"ForConcurrentRead",
	"LockOwnerAndRead",
	"LockOwnersAndRead",
	"RunWrite",
	"(*WriteBatch).Queue",
	"(*WriteBatch).QueueBuilt",
	"(*WriteBatch).Send",
	"(*WriteBatch).SendFailed",
	"Queued.Query",
	"Queued.QueryRow",
	"Queued.Exec",
	"AsOwner",
	"AsOwnerIn",
	"QueueAsOwner",
	"(*Store).AsksOutsideAnchorArtifactIndex",
	"ReadRepoRenames",
	"TextVersions.SQL",
}

// rsOwnerPaths are the read paths that read as the table owner from a request (plan D5): what
// they answer is the owner's read of the same statement, every row, which the run requires.
var rsOwnerPaths = []string{"AsOwner", "AsOwnerIn", "QueueAsOwner"}

// The reasons a function or method of package store is no read path of the request role. Each is
// one of these, so the list says why in a few words a reader can check against the code.
const (
	rsNoStatement      = "sends no statement: a value, a context mark, a SQL fragment or a configuration"
	rsRefused          = "refused on the request pool (store.ErrRequestPoolRefuses), which TestRowSecurityRefusesEveryConnectionOnTheRequestPool holds"
	rsSystemOnly       = "opens, migrates, measures or closes a pool or the schema: the server's own work on the system pool"
	rsWrites           = "writes, and hands no row of a content table back"
	rsMachinery        = "reads only tables of class N (machinery and identity, no row security), never a content table"
	rsLocks            = "takes advisory or row locks, and hands back no row of a content table"
	rsReach            = "answers a time, the keyword fill's reach, from its own cursor (class N), the event log's bounds and pg_stat_activity: no row"
	rsRequestPoolMaker = "opens a request pool: every read path above runs on the pool it opens"
	rsHandsTx          = "hands a transaction to a callback of the caller's, which writes through it: a read the callback makes is a statement of that transaction, which (*Pool).Begin's reader reads through"
)

// rsNotReadPaths is every other exported function and method of package store, with why it is
// no read path of the request role.
var rsNotReadPaths = map[string]string{
	"AnnounceAccessChange":                       rsWrites,
	"CanonicalUUID":                              rsNoStatement,
	"CastableUUID":                               rsNoStatement,
	"Census":                                     rsSystemOnly,
	"CheckVersions":                              rsSystemOnly,
	"ComputeTextVersionsReach":                   rsReach,
	"ConnConfig":                                 rsNoStatement,
	"Connect":                                    rsSystemOnly,
	"CountedArgumentBytesForTest":                rsNoStatement,
	"EnsureProjectOwners":                        rsHandsTx,
	"ForConcurrentWorker":                        rsNoStatement,
	"HoldMachineLoginApprovals":                  rsLocks,
	"HoldsConnection":                            rsNoStatement,
	"HoldsPooledConnection":                      rsNoStatement,
	"InXidWindow":                                rsNoStatement,
	"LockMachineLoginApprovals":                  rsLocks,
	"LockOwner":                                  rsLocks,
	"LockOwners":                                 rsLocks,
	"LockOwnersShared":                           rsLocks,
	"MicrosecondCeiling":                         rsNoStatement,
	"MigrationText":                              rsNoStatement,
	"MomentOn":                                   rsNoStatement,
	"OpenXidWindow":                              rsNoStatement,
	"PersonSeesProjectSQL":                       rsNoStatement,
	"PersonSeesProjectSQLIn":                     rsNoStatement,
	"PoolConfig":                                 rsNoStatement,
	"QueueExec":                                  rsNoStatement,
	"QueueLockOwner":                             rsLocks,
	"QuoteLiteral":                               rsNoStatement,
	"RecordMachineLoginRevocation":               rsWrites,
	"RecordReachedProjects":                      rsWrites,
	"RequestPipeline":                            rsNoStatement,
	"RequireViewer":                              rsNoStatement,
	"StatementTimeout":                           rsNoStatement,
	"StatementTimeoutSetting":                    rsNoStatement,
	"ViewerFrom":                                 rsNoStatement,
	"ViewerSettingsStatement":                    rsNoStatement,
	"WithBeforeCommit":                           rsHandsTx,
	"WithSystemWork":                             rsNoStatement,
	"WithTransactionTracking":                    rsNoStatement,
	"WithViewer":                                 rsNoStatement,
	"WithoutBeforeCommit":                        rsNoStatement,
	"WithoutSystemWork":                          rsNoStatement,
	"NewDPoPProofs":                              rsNoStatement,
	"(*DPoPProofs).CheckAndSetDPoPProofUsed":     rsMachinery,
	"(*DPoPProofs).Sweep":                        rsWrites,
	"NewGitHubReadAttempts":                      rsNoStatement,
	"(*GitHubReadAttempts).All":                  rsMachinery,
	"(*GitHubReadAttempts).Record":               rsWrites,
	"(*LeaseCallers).Complete":                   rsNoStatement,
	"(*LeaseCallers).For":                        rsSystemOnly,
	"(*LeaseCallers).ForAll":                     rsSystemOnly,
	"(*LeaseCallers).Reserved":                   rsNoStatement,
	"NewMachineLoginRevocations":                 rsNoStatement,
	"(*MachineLoginRevocations).Claim":           rsMachinery,
	"(*MachineLoginRevocations).NextDue":         rsMachinery,
	"(*MachineLoginRevocations).Owed":            rsMachinery,
	"(*MachineLoginRevocations).Owing":           rsMachinery,
	"(*MachineLoginRevocations).Sendable":        rsMachinery,
	"(*MachineLoginRevocations).Settle":          rsWrites,
	"ArtifactOwner":                              rsNoStatement,
	"IssueOwner":                                 rsNoStatement,
	"OwnerOf":                                    rsNoStatement,
	"ProjectOwner":                               rsNoStatement,
	"TryLockOwners":                              rsLocks,
	"Owner.LockKey":                              rsNoStatement,
	"NewPgPeopleStore":                           rsNoStatement,
	"(*PgPeopleStore).Confirm":                   rsWrites,
	"(*PgPeopleStore).ConfirmSubject":            rsWrites,
	"(*PgPeopleStore).End":                       rsWrites,
	"(*PgPeopleStore).EndSubject":                rsWrites,
	"(*PgPeopleStore).Membership":                rsMachinery,
	"(*PgPeopleStore).Record":                    rsWrites,
	"(*PgPeopleStore).RetirePlainRefreshTokens":  rsWrites,
	"(*PgPeopleStore).SignIn":                    rsWrites,
	"(*PgPeopleStore).SignInSubject":             rsWrites,
	"NewPgSessionStore":                          rsNoStatement,
	"(*PgSessionStore).CurrentSessionGeneration": rsMachinery,
	"(*PgSessionStore).EnsureSession":            rsWrites,
	"(*PgSessionStore).RevokeSessions":           rsWrites,
	"NewPool":                                    rsNoStatement,
	"OpenRequestPool":                            rsRequestPoolMaker,
	"OpenRequestPoolAsOwnerForTest":              rsRequestPoolMaker,
	"OpenRequestPoolForTest":                     rsRequestPoolMaker,
	"(*Pool).Acquire":                            rsRefused,
	"(*Pool).AcquireAllIdle":                     rsRefused,
	"(*Pool).AcquireFunc":                        rsRefused,
	"(*Pool).Close":                              rsSystemOnly,
	"(*Pool).Compaction":                         rsRefused,
	"(*Pool).Config":                             rsNoStatement,
	"(*Pool).CopyFrom":                           rsRefused,
	"(*Pool).Dedicated":                          rsRefused,
	"(*Pool).Healthy":                            rsRefused,
	"(*Pool).HealthyOn":                          rsRefused,
	"(*Pool).HealthyOnBy":                        rsRefused,
	"(*Pool).HealthyWithin":                      rsRefused,
	"(*Pool).Horizon":                            rsRefused,
	"(*Pool).IsRequest":                          rsNoStatement,
	"(*Pool).Leases":                             rsRefused,
	"(*Pool).Listener":                           rsRefused,
	"(*Pool).Outbox":                             rsRefused,
	"(*Pool).RoomAppends":                        rsRefused,
	"(*Pool).RoomPoolStats":                      rsNoStatement,
	"(*Pool).Rooms":                              rsRefused,
	"(*Pool).Stat":                               rsNoStatement,
	"(*Pool).TextTrees":                          rsRefused,
	"(*Pool).Use":                                rsNoStatement,
	"(*RefusedAtCutError).Error":                 rsNoStatement,
	"RewriteRenamedRepositories":                 rsWrites,
	"RepoRenamePass.Err":                         rsNoStatement,
	"RepoRenamePass.LogArgs":                     rsNoStatement,
	"RepoRenamesLeft.LogValue":                   rsNoStatement,
	"NewRepoURLRule":                             rsNoStatement,
	"RepoURLRule.Rewrite":                        rsNoStatement,
	"RepoURLRule.RewriteSQL":                     rsNoStatement,
	"Open":                                       rsSystemOnly,
	"(*Store).EmbeddingProjectKeyFillDone":       rsMachinery,
	"(*Store).FillDocumentSearch":                rsWrites,
	"(*Store).FillEmbeddingProjectKeys":          rsWrites,
	"(*Store).FillSessionTitles":                 rsWrites,
	"(*Store).Migrate":                           rsSystemOnly,
	"(*Store).MigrateThrough":                    rsSystemOnly,
	"(*Store).TextVersionsAt":                    rsReach,
	"(*Store).TextVersionsReach":                 rsReach,
	"(*TextVersionsNotReachedError).Error":       rsNoStatement,
}

// rsStoreAPI is one exported function or method of package store as go/types reads it: its name,
// "Func", "Type.Method" or "(*Type).Method", and whether its signature hands rows back: a result,
// or a parameter of a function it takes, of a type that reads rows (pgx.Rows, pgx.Row,
// pgx.BatchResults, pgx.Tx or store.Queryer).
type rsStoreAPI struct {
	name      string
	handsRows bool
}

// rsStoreAPIOf reads the non-test source of the package in dir with go/types, each import read
// from the export data go list -deps -export writes for it, and answers every exported function
// and every exported method of an exported type, sorted by name.
func rsStoreAPIOf(t *testing.T, dir string) []rsStoreAPI {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	imports := map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		for _, imp := range f.Imports {
			imported, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			imports[imported] = true
		}
	}
	if len(files) == 0 {
		t.Fatalf("UNKNOWN: %s holds no non-test Go file, so no function of package store was read", dir)
	}
	list := exec.Command("go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Export"}, slices.Sorted(maps.Keys(imports))...)...)
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	list.Dir = here
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(list.Args[1:], " "), err, stderr.String())
	}
	exports := map[string]string{}
	decoder := jsontext.NewDecoder(bytes.NewReader(out))
	for {
		var listed struct{ ImportPath, Export string }
		if err := json.UnmarshalDecode(decoder, &listed); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("read go list's answer: %v", err)
		}
		exports[listed.ImportPath] = listed.Export
	}
	lookup := func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("go list -deps -export wrote no export data for %s, which package store imports", path)
		}
		return os.Open(exports[path])
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup), IgnoreFuncBodies: true}
	pkg, err := conf.Check("store", fset, files, nil)
	if err != nil {
		t.Fatalf("type-check package store: %v", err)
	}
	var api []rsStoreAPI
	for _, name := range pkg.Scope().Names() {
		switch object := pkg.Scope().Lookup(name).(type) {
		case *types.Func:
			if object.Exported() {
				api = append(api, rsStoreAPI{name: name, handsRows: rsHandsRows(object.Type().(*types.Signature))})
			}
		case *types.TypeName:
			if !object.Exported() {
				continue
			}
			named, ok := object.Type().(*types.Named)
			if !ok {
				continue
			}
			for method := range named.Methods() {
				if !method.Exported() {
					continue
				}
				signature := method.Type().(*types.Signature)
				receiver := name
				if _, pointer := signature.Recv().Type().(*types.Pointer); pointer {
					receiver = "(*" + name + ")"
				}
				api = append(api, rsStoreAPI{name: receiver + "." + method.Name(), handsRows: rsHandsRows(signature)})
			}
		}
	}
	slices.SortFunc(api, func(a, b rsStoreAPI) int { return strings.Compare(a.name, b.name) })
	return api
}

// rsHandsRows reports whether a signature hands rows back to its caller: a result of a type that
// reads rows (rsReadsRows), or a parameter that is a function taking one.
func rsHandsRows(signature *types.Signature) bool {
	for result := range signature.Results().Variables() {
		if rsReadsRows(result.Type()) {
			return true
		}
	}
	for param := range signature.Params().Variables() {
		if callback, ok := param.Type().Underlying().(*types.Signature); ok {
			for inner := range callback.Params().Variables() {
				if rsReadsRows(inner.Type()) {
					return true
				}
			}
		}
	}
	return false
}

// rsReadsRows reports whether a value of typ reads rows: pgx.Rows, pgx.Row, pgx.BatchResults,
// pgx.Tx or store.Queryer.
func rsReadsRows(typ types.Type) bool {
	named, ok := typ.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	switch named.Obj().Pkg().Path() + "." + named.Obj().Name() {
	case "github.com/jackc/pgx/v5.Rows", "github.com/jackc/pgx/v5.Row", "github.com/jackc/pgx/v5.BatchResults", "github.com/jackc/pgx/v5.Tx", "store.Queryer":
		return true
	}
	return false
}

// rsPathRefusals is every way api, the store package's exported functions and methods, and the
// two lists disagree, sorted: a function neither list names, one both name, a name that names no
// function, and a function whose signature hands rows back classed as no read path for a reason
// other than its refusal on the request pool or its opening of one.
func rsPathRefusals(api []rsStoreAPI) []string {
	var refusals []string
	known := map[string]bool{}
	for _, function := range api {
		known[function.name] = true
		read := slices.Contains(rsReadPaths, function.name)
		reason, notRead := rsNotReadPaths[function.name]
		switch {
		case read && notRead:
			refusals = append(refusals, fmt.Sprintf("%s is both a read path (rsReadPaths) and no read path (rsNotReadPaths): class it once", function.name))
		case !read && !notRead:
			refusals = append(refusals, fmt.Sprintf("%s is a function of package store that neither rsReadPaths nor rsNotReadPaths names: add it to rsReadPaths and to rsReaders if a statement of the request role reads rows through it, else to rsNotReadPaths with the reason", function.name))
		case notRead && function.handsRows && reason != rsRefused && reason != rsRequestPoolMaker && reason != rsHandsTx:
			refusals = append(refusals, fmt.Sprintf("%s hands rows back (a pgx.Rows, pgx.Row, pgx.BatchResults, pgx.Tx or Queryer in its signature), and rsNotReadPaths classes it as no read path (%q): it is a read path", function.name, reason))
		}
	}
	for _, name := range rsReadPaths {
		if !known[name] {
			refusals = append(refusals, fmt.Sprintf("rsReadPaths names %s, which is no exported function or method of package store", name))
		}
	}
	for name := range rsNotReadPaths {
		if !known[name] {
			refusals = append(refusals, fmt.Sprintf("rsNotReadPaths names %s, which is no exported function or method of package store", name))
		}
	}
	slices.Sort(refusals)
	return refusals
}
