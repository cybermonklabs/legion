package capabilitycensus

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// CollectionBoundary is an audited external storage contract, independent of row-write stops.
type CollectionBoundary struct {
	Module, Version, Reason    string
	Transfers                  []program.StorageBinding
	GuardSlot                  int
	Configuration              map[string]string
	Hooks                      map[string][]string
	Callbacks                  []CollectionBoundaryCallback
	CallbackWrapper            *CollectionCallbackWrapper
	RequiresConfiguredReceiver bool
}

// CollectionBoundaryCallback binds tracked storage to a checked module callback parameter.
type CollectionBoundaryCallback struct {
	Function string
	From, To program.StoragePath
}

func collectionStoragePath(kind program.StorageRootKind, slot int, fields ...string) program.StoragePath {
	path := program.StoragePath{Root: program.StorageRoot{Kind: kind, Slot: slot}}
	for _, field := range fields {
		step := program.StorageStep{Kind: "field", Name: field}
		if field == "*" {
			step.Kind = "element"
		}
		path.Steps = append(path.Steps, step)
	}
	return path
}

var collectionConfiguration = map[string]string{
	dispatchPath + "/store.Open":                          "66367ff9fd674b27",
	dispatchPath + "/store.open":                          "ea6e0f6e305b58c5",
	dispatchPath + "/store.PoolConfig":                    "6746160626e87781",
	dispatchPath + "/store.ConnConfig":                    "63e89b76c61f4d8c",
	dispatchPath + "/store.scanTimestampsInUTC":           "1d49b8e9041336c4",
	dispatchPath + "/store.recordDefaultStatementTimeout": "0a6cef4c4ec1817f",
	dispatchPath + "/store.withArgumentRelease":           "e27a68177f451cfb",
	dispatchPath + "/store.withRequestTime":               "ca3c7d167ea758d0",
	dispatchPath + "/store.NewPool":                       "122fd75118d9b15d",
	dispatchPath + "/store.Pool.pgxFor":                   "174a568bec5106d9",
	dispatchPath + "/store.Pool.SendBatch":                "69e012ebdcd01bed",
	dispatchPath + "/store.Pool.beginCurrent":             "fe96a2154d390d27",
	dispatchPath + "/store.Pool.queryAtCut":               "a30d6559a9f63bd7",
	dispatchPath + "/store.Pool.queryRowAtCut":            "97ef77374ac79820",
	dispatchPath + "/store.Pool.sendBatchAtCut":           "90874bce8181afe9",
	dispatchPath + "/store.cutTx.SendBatch":               "8a96088399e3ea9c",
	dispatchPath + "/store.bindBatch":                     "20fa09950cae74f3",
	dispatchPath + "/store.boundArgs":                     "39bd0c17c22cf99b",
}

var collectionHookInventory = map[string][]string{
	"Tracer":                        {dispatchPath + "/store.open"},
	"TypeMap.RegisterTypes":         {dispatchPath + "/store.scanTimestampsInUTC"},
	"TypeMap.RegisterType":          {},
	"TypeMap.RegisterDefaultPgType": {},
	"TryWrapEncodePlanFuncs":        {},
	"QueryRewriter":                 {},
	"AfterConnect":                  {dispatchPath + "/store.PoolConfig", dispatchPath + "/store.ConnConfig"},
	"BeforeConnect":                 {},
	"PrepareConn":                   {},
	"BeforeAcquire":                 {},
	"AfterRelease":                  {},
	"ShouldPing":                    {dispatchPath + "/store.Pool.healthPool"},
}

var collectionBoundaries = makeCollectionBoundaries()

func makeCollectionBoundaries() map[string]CollectionBoundary {
	parameter := func(slot int, fields ...string) program.StoragePath {
		return collectionStoragePath(program.RootParameter, slot, fields...)
	}
	receiver := func(fields ...string) program.StoragePath {
		return collectionStoragePath(program.RootReceiver, -1, fields...)
	}
	result := func(slot int, fields ...string) program.StoragePath {
		return collectionStoragePath(program.RootResult, slot, fields...)
	}
	base := func(reason string, guard int, transfers ...program.StorageBinding) CollectionBoundary {
		return CollectionBoundary{Module: pgxModule, Version: pgxVersion, Reason: reason, GuardSlot: guard, Transfers: transfers, Configuration: collectionConfiguration, Hooks: collectionHookInventory}
	}
	reads := map[string]CollectionBoundary{
		pgxModule + ".Batch.Queue": base("batch.go Queue retains the variadic arguments unchanged in both QueuedQuery.Arguments and Batch.QueuedQueries; builtin arguments exclude QueryRewriter and value methods under the pinned native codec configuration", 1,
			program.StorageBinding{From: parameter(1), To: result(0, "Arguments")},
			program.StorageBinding{From: parameter(1), To: receiver("QueuedQueries", "*", "Arguments")}),
		pgxModule + ".Batch.Len":            base("batch.go Len reads only the queue length", -1),
		pgxModule + ".QueuedQuery.Query":    base("batch.go Query stores the supplied row callback without releasing Arguments; the existing statement callback graph and module effect check retain every callback obligation", -1),
		pgxModule + ".QueuedQuery.QueryRow": base("batch.go QueryRow stores the row callback and preserves Arguments", -1),
		pgxModule + ".QueuedQuery.Exec":     base("batch.go Exec stores the command callback and preserves Arguments", -1),
	}
	for _, method := range []string{"Query", "QueryRow", "Exec"} {
		name := pgxModule + ".QueuedQuery." + method
		boundary := reads[name]
		boundary.CallbackWrapper = &CollectionCallbackWrapper{Slot: 0, Field: "Fn", Method: method}
		reads[name] = boundary
	}
	for _, recv := range []string{"Conn", "Tx", "pgxpool.Pool", "pgxpool.Conn", "pgxpool.Tx"} {
		path, name := pgxModule, recv
		if strings.HasPrefix(recv, "pgxpool.") {
			path, name = pgxModule+"/pgxpool", strings.TrimPrefix(recv, "pgxpool.")
		}
		batch := base("conn.go SendBatch and pgxpool/tx delegations retain the batch through results and rows; pinned store configuration fixes native string/text-array/JSONB/bytea encoders in every execution mode and checked tracer callbacks only read the argument storage", -1,
			program.StorageBinding{From: parameter(1), To: result(0, "batch")})
		batch.RequiresConfiguredReceiver = true
		for _, tracer := range []string{"requestTimer", "argumentReleaser"} {
			for _, method := range []string{"TraceBatchStart", "TraceBatchQuery", "TraceBatchEnd"} {
				from, to := parameter(1), parameter(2, "Batch")
				if method == "TraceBatchQuery" {
					from, to = parameter(1, "QueuedQueries", "*", "Arguments"), parameter(2, "Args")
				}
				if method == "TraceBatchEnd" {
					continue
				}
				batch.Callbacks = append(batch.Callbacks, CollectionBoundaryCallback{Function: dispatchPath + "/store." + tracer + "." + method, From: from, To: to})
			}
		}
		reads[path+"."+name+".SendBatch"] = batch
		for _, method := range []string{"Query", "QueryRow", "Exec"} {
			query := base("conn.go query/exec consumes exact builtin arguments through the pinned native encoders; rows may retain arguments, and query tracers are checked separately; no arbitrary codec or rewriter is admitted", 2,
				program.StorageBinding{From: parameter(2), To: result(0, "arguments")})
			query.RequiresConfiguredReceiver = true
			for _, tracer := range []string{"requestTimer", "argumentReleaser"} {
				query.Callbacks = append(query.Callbacks, CollectionBoundaryCallback{Function: dispatchPath + "/store." + tracer + ".TraceQueryStart", From: parameter(2), To: parameter(2, "Args")})
			}
			reads[path+"."+name+"."+method] = query
		}
	}
	for recv, methods := range map[string][]string{
		"BatchResults": {"Close", "Exec", "Query", "QueryRow", "Tx"},
		"Rows":         {"Close", "Err", "Next", "Scan", "CommandTag", "FieldDescriptions", "RawValues", "Values", "Conn", "TypeMap"},
		"Row":          {"Scan"},
	} {
		for _, method := range methods {
			reads[pgxModule+"."+recv+"."+method] = base("batch.go/rows.go consumes retained arguments without exposing them through this interface; Close is not alias release, and caller/result/receiver uses remain checked", -1)
		}
	}
	return reads
}

func collectionBuiltinArguments(arguments []program.StorageArgument, slot int) bool {
	found := false
	for _, argument := range arguments {
		if argument.Slot != slot {
			continue
		}
		if !argument.Complete || len(argument.Types) == 0 {
			return false
		}
		found = true
		for _, name := range argument.Types {
			if !slices.Contains([]string{"string", "[]string", "[]uint8", "[]byte", "nil", "bool", "int", "int32", "int64", "uint", "uint32", "uint64", "float32", "float64"}, name) {
				return false
			}
		}
	}
	return found
}

func (code *builtCode) collectionBoundary(owner *program.CollectionEffect, call program.StorageCall, storage program.StoragePath, builtin bool, conditions []program.ProofCondition, lines map[string]bool, frames ...collectionCallbackFrame) ([]program.StoragePath, []string, bool) {
	name := collectionRef(call.Callee)
	boundary, found := code.collections.boundaries[name]
	if !found {
		return nil, []string{"no declared collection boundary for " + name}, false
	}
	if boundary.Module == "" || boundary.Version != pgxVersion && boundary.Module == pgxModule || boundary.Reason == "" {
		return nil, []string{"invalid or changed version of collection boundary " + name}, false
	}
	var faults []string
	if boundary.RequiresConfiguredReceiver {
		faults = append(faults, code.collectionConfiguredReceiver(owner, call, lines, frames...)...)
	}
	for function, pin := range boundary.Configuration {
		ref := collectionFullRef(function)
		effect := code.collections.effects[ref]
		if effect == nil || effect.Code != pin {
			faults = append(faults, "collection boundary "+name+" requires unchanged configuration "+function)
			continue
		}
		lines["collection configuration "+function+" "+pin] = true
	}
	for _, hook := range code.collections.hooks {
		if !code.collections.inProduction(hook.Function.Path) {
			continue
		}
		if !slices.Contains(boundary.Hooks[hook.Kind], collectionRef(hook.Function)) {
			faults = append(faults, "collection boundary "+name+" has an unpinned "+hook.Kind+" hook in "+collectionRef(hook.Function))
		}
	}
	guarded := builtin
	if boundary.GuardSlot >= 0 {
		arguments := slices.Clone(call.Arguments)
		for index := range arguments {
			argument := &arguments[index]
			if argument.Slot != boundary.GuardSlot || argument.Complete || len(argument.Types) > 0 {
				continue
			}
			argument.Types, argument.Complete = code.collectionArgumentTypes(owner.Function, argument.Paths, lines)
		}
		guarded = collectionBuiltinArguments(arguments, boundary.GuardSlot)
		if !guarded {
			faults = append(faults, "collection boundary "+name+" lacks exact builtin arguments in declaration slot "+fmt.Sprint(boundary.GuardSlot))
		}
	}
	lines["collection boundary "+name+" "+collectionKey(boundary)] = true
	walk := &collectionWalk{code: code, conditions: conditions, active: map[string]bool{}, memo: map[string]collectionProofResult{}, left: 1 << 16}
	for _, callback := range boundary.Callbacks {
		if bound, applies := collectionTransfer(callback.From, callback.To, storage); applies {
			checked := walk.function(collectionFullRef(callback.Function), bound, nil, guarded, 0)
			mapsCopyCollection(lines, checked.lines)
			faults = append(faults, checked.faults...)
			for _, exit := range checked.exits {
				if exit.Root.Kind != program.RootParameter && exit.Root.Kind != program.RootReceiver {
					faults = append(faults, "collection boundary callback "+callback.Function+" retains its argument storage")
				}
			}
		}
	}
	var transfers []program.StoragePath
	for _, transfer := range boundary.Transfers {
		if path, applies := collectionTransfer(transfer.From, transfer.To, storage); applies {
			transfers = append(transfers, path)
		}
	}
	callbackTransfers, callbackFaults := code.collectionBoundaryCallbacks(owner, call, storage, guarded, conditions, lines, frames...)
	transfers = append(transfers, callbackTransfers...)
	faults = append(faults, callbackFaults...)
	return transfers, faults, guarded
}

func mapsCopyCollection(to, from map[string]bool) {
	for line := range from {
		to[line] = true
	}
}

func collectionFullRef(name string) program.Ref {
	lastSlash := strings.LastIndex(name, "/")
	if dot := strings.Index(name[lastSlash+1:], "."); dot >= 0 {
		at := lastSlash + 1 + dot
		return program.Ref{Path: name[:at], Name: name[at+1:]}
	}
	return program.Ref{Name: name}
}

func (code *builtCode) collectionArgumentTypes(function program.Ref, paths []program.StoragePath, lines map[string]bool) ([]string, bool) {
	walk := &collectionArgumentWalk{code: code, lines: lines, active: map[string]bool{},
		memo: map[string]collectionArgumentResult{}, dependencies: map[program.Ref]bool{}, left: 1 << 14}
	result := walk.sources(function, paths, nil, 0)
	slices.Sort(result.types)
	return slices.Compact(result.types), result.complete && len(result.types) > 0
}
