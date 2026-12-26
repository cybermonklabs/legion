package capabilitycensus

import (
	"bytes"
	"encoding/gob"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func collectionReceiverFixture() (*builtCode, *program.CollectionEffect, program.StorageCall) {
	const path = "github.com/sjawhar/envoy/internal/receiverproof"
	store := dispatchPath + "/store"
	reader := program.Ref{Path: path, Name: "Read"}
	opened := program.Ref{Path: store, Name: "open"}
	pool := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 1}}
	private := pool
	private.Steps = []program.StorageStep{{Kind: "field", Name: "pool", Field: store + ".Pool.pool"}}
	created := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 2, Slot: 0}}
	result := collectionStoragePath(program.RootResult, 0)
	data := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 3}}
	send := program.StorageCall{Callee: program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.SendBatch"}, Site: 4,
		Bindings: []program.StorageBinding{{From: private, To: collectionStoragePath(program.RootReceiver, -1)}, {From: data, To: collectionStoragePath(program.RootParameter, 1)}}}
	owner := program.CollectionEffect{Function: reader, Code: "reader", Complete: true,
		Actions: []program.StorageAction{{Kind: program.StorageRetain, From: program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 5, Slot: 0}}, To: pool}},
		Calls:   []program.StorageCall{{Callee: opened, Site: 5, Results: []program.StorageBinding{{From: result, To: program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 5, Slot: 0}}}}}, send}}
	construction := program.CollectionEffect{Function: opened, Code: collectionConfiguration[collectionRef(opened)], Complete: true,
		Values:  []program.StorageValue{{Path: pool, Concrete: store + ".Pool"}},
		Actions: []program.StorageAction{{Kind: program.StorageRetain, From: created, To: private}, {Kind: program.StorageReturn, From: pool, To: result}},
		Calls:   []program.StorageCall{{Callee: program.Ref{Path: pgxModule + "/pgxpool", Name: "NewWithConfig"}, Site: 2, Results: []program.StorageBinding{{From: result, To: created}}}}}
	pkg := &program.Package{Path: path, CollectionEffects: []program.CollectionEffect{owner}}
	configured := &program.Package{Path: store, CollectionEffects: []program.CollectionEffect{construction},
		CollectionReceiverFields: []program.CollectionReceiverField{{Field: store + ".Pool.pool", Complete: true,
			Stores: []program.CollectionReceiverStore{{Function: opened, Code: construction.Code, Site: 3, Kind: program.StorageRetain, From: created, To: private, Constructed: true}}}}}
	code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg, configured}})
	return code, code.collections.effects[reader], send
}

func TestCollectionReceiverConfiguredSourceAndFieldStores(t *testing.T) {
	t.Parallel()
	code, owner, call := collectionReceiverFixture()
	lines := map[string]bool{}
	if faults := code.collectionConfiguredReceiver(owner, call, lines); len(faults) != 0 || linesHash(lines) == "" {
		t.Fatalf("configured private pool receiver refuses: %v", faults)
	}
	baseline := linesHash(lines)
	for _, row := range []struct {
		name   string
		change func(*builtCode, *program.CollectionEffect, *program.StorageCall)
	}{
		{"arbitrary-source", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			for _, effect := range code.collections.effects {
				if effect.Function.Name == "open" {
					effect.Calls[0].Callee.Name = "New"
				}
			}
		}},
		{"changed-open", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			for _, effect := range code.collections.effects {
				if effect.Function.Name == "open" {
					effect.Code = "edited"
				}
			}
		}},
		{"missing-receiver", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			call.Bindings = call.Bindings[1:]
		}},
		{"unbound-parameter", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			call.Bindings[0].From = collectionStoragePath(program.RootParameter, 0)
		}},
		{"extra-field-store", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			field := &code.program.Packages[1].CollectionReceiverFields[0]
			field.Stores = append(field.Stores, program.CollectionReceiverStore{Function: owner.Function, Code: owner.Code, Site: 10, Kind: program.StorageRetain, From: collectionStoragePath(program.RootParameter, 0), To: field.Stores[0].To})
		}},
		{"open-field", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			code.program.Packages[1].CollectionReceiverFields[0].Complete = false
		}},
		{"unknown-hook", func(code *builtCode, owner *program.CollectionEffect, call *program.StorageCall) {
			code.collections.hooks = append(code.collections.hooks, program.CollectionHook{Kind: "AfterConnect", Function: owner.Function, Code: owner.Code})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, owner, call := collectionReceiverFixture()
			row.change(code, owner, &call)
			lines := map[string]bool{}
			if faults := code.collectionConfiguredReceiver(owner, call, lines); len(faults) == 0 || linesHash(lines) != "" {
				t.Errorf("unsafe receiver supplies a pin %q with faults %v (baseline %q)", linesHash(lines), faults, baseline)
			}
		})
	}
}

func TestCollectionReceiverNewPoolChecksActualInput(t *testing.T) {
	t.Parallel()
	for _, safe := range []bool{true, false} {
		code, owner, call := collectionReceiverFixture()
		store := dispatchPath + "/store"
		wrap := program.Ref{Path: store, Name: "NewPool"}
		parameter := collectionStoragePath(program.RootParameter, 0)
		result := collectionStoragePath(program.RootResult, 0)
		fresh := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 1}}
		field := fresh
		field.Steps = []program.StorageStep{{Kind: "field", Name: "pool", Field: store + ".Pool.pool"}}
		effect := program.CollectionEffect{Function: wrap, Code: collectionConfiguration[collectionRef(wrap)], Complete: true,
			Values:  []program.StorageValue{{Path: fresh, Concrete: store + ".Pool"}},
			Actions: []program.StorageAction{{Kind: program.StorageRetain, From: parameter, To: field}, {Kind: program.StorageReturn, From: fresh, To: result}}}
		code.program.Packages[1].CollectionEffects = append(code.program.Packages[1].CollectionEffects, effect)
		code.program.Packages[1].CollectionReceiverFields[0].Stores = append(code.program.Packages[1].CollectionReceiverFields[0].Stores,
			program.CollectionReceiverStore{Function: wrap, Code: effect.Code, Site: 1, Kind: program.StorageRetain, From: parameter, To: field, Constructed: true})
		input := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 5, Slot: 0}}
		if !safe {
			input = collectionStoragePath(program.RootParameter, 0)
		}
		wrapped := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 6, Slot: 0}}
		owner.Calls = append(owner.Calls, program.StorageCall{Callee: wrap, Site: 6, Bindings: []program.StorageBinding{{From: input, To: parameter}}, Results: []program.StorageBinding{{From: result, To: wrapped}}})
		call.Bindings[0].From = wrapped
		code.collections = newCollectionProofs(code.program, code.collections.boundaries)
		owner = code.collections.effects[owner.Function]
		lines := map[string]bool{}
		faults := code.collectionConfiguredReceiver(owner, call, lines)
		if safe && (len(faults) != 0 || linesHash(lines) == "") {
			t.Errorf("configured NewPool input refuses: %v", faults)
		}
		if !safe && (len(faults) == 0 || linesHash(lines) != "") {
			t.Errorf("arbitrary NewPool input supplies pin %q: %v", linesHash(lines), faults)
		}
	}
}

func TestCollectionReceiverTargetsKeepExactTransactionWrapper(t *testing.T) {
	t.Parallel()
	code, owner, call := collectionReceiverFixture()
	store := dispatchPath + "/store"
	opened := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 5, Slot: 0}}
	tx := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 7, Slot: 0}}
	owner.Calls = append(owner.Calls, program.StorageCall{Callee: program.Ref{Path: pgxModule + "/pgxpool", Name: "Pool.BeginTx"}, Site: 7,
		Bindings: []program.StorageBinding{{From: opened, To: collectionStoragePath(program.RootReceiver, -1)}}, Results: []program.StorageBinding{{From: collectionStoragePath(program.RootResult, 0), To: tx}}})
	wrapper := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 8}}
	embedded := wrapper
	embedded.Steps = []program.StorageStep{{Kind: "field", Name: "Tx", Field: store + ".cutTx.Tx"}}
	owner.Function = program.Ref{Path: store, Name: "Pool.begin"}
	owner.Code = collectionReceiverConfiguration[collectionRef(owner.Function)]
	owner.Values = append(owner.Values, program.StorageValue{Path: wrapper, Concrete: store + ".cutTx"})
	owner.Actions = append(owner.Actions, program.StorageAction{Kind: program.StorageRetain, From: tx, To: embedded})
	code.program.Packages[1].CollectionReceiverFields = append(code.program.Packages[1].CollectionReceiverFields, program.CollectionReceiverField{Field: store + ".cutTx.Tx", Complete: true,
		Stores: []program.CollectionReceiverStore{{Function: owner.Function, Code: owner.Code, Site: 8, Kind: program.StorageRetain, From: tx, To: embedded, Constructed: true}}})
	code.collections = newCollectionProofs(code.program, code.collections.boundaries)
	call.Callee, call.Dynamic = program.Ref{Path: pgxModule, Name: "Tx.Query"}, true
	call.Bindings[0].From = wrapper
	lines := map[string]bool{}
	targets, faults := code.collectionReceiverTargets(owner, call, lines)
	if len(faults) != 0 || !slices.Equal(targets, []program.Ref{{Path: store, Name: "cutTx.Query"}}) {
		t.Fatalf("exact cut wrapper targets %v, faults %v", targets, faults)
	}
	query := program.Ref{Path: store, Name: "cutTx.Query"}
	queryReceiver := collectionStoragePath(program.RootReceiver, -1)
	underlying := queryReceiver
	underlying.Steps = slices.Clone(embedded.Steps)
	queryCall := program.StorageCall{Callee: program.Ref{Path: pgxModule, Name: "Tx.Query"}, Site: 12, Dynamic: true,
		Bindings: []program.StorageBinding{{From: underlying, To: queryReceiver}}}
	queryEffect := program.CollectionEffect{Function: query, Code: collectionReceiverConfiguration[collectionRef(query)], Complete: true, Calls: []program.StorageCall{queryCall}}
	code.program.Packages[1].CollectionEffects = append(code.program.Packages[1].CollectionEffects, queryEffect)
	code.collections = newCollectionProofs(code.program, code.collections.boundaries)
	frame := collectionCallbackFrame{Owner: owner.Function, Call: program.StorageCall{Callee: query, Site: 13,
		Bindings: []program.StorageBinding{{From: wrapper, To: queryReceiver}}}}
	targets, faults = code.collectionReceiverTargets(&queryEffect, queryCall, map[string]bool{}, frame)
	if len(faults) != 0 || !slices.Equal(targets, []program.Ref{{Path: pgxModule, Name: "Tx.Query"}}) {
		t.Errorf("the exact active wrapper receiver re-enters itself: targets %v, faults %v", targets, faults)
	}
	baseline := linesHash(lines)
	changed := maps.Clone(lines)
	owner.Code = "edited wrapper construction"
	_, faults = code.collectionReceiverTargets(owner, call, changed)
	if len(faults) == 0 || linesHash(changed) != "" || baseline == "" {
		t.Errorf("changed wrapper construction remains usable: %v", faults)
	}
}

func TestCollectionReceiverBoundaryProofConsumer(t *testing.T) {
	t.Parallel()
	makeCode := func() (*builtCode, string, *program.CollectionEffect) {
		code, owner, call := collectionReceiverFixture()
		name := collectionRef(owner.Function)
		data := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 3}}
		code.program.Packages[0].Texts = []program.TextFunc{{Name: name, Code: owner.Code, Built: []program.Text{{
			Kind: program.TextOther, Name: "configured batch", Unpinned: true,
			Obligations: []program.CollectionObligation{{Function: owner.Function, Storage: data, Role: "actual"}},
		}}}}
		code = newBuiltCode(code.program)
		code.collections.boundaries = map[string]CollectionBoundary{collectionRef(call.Callee): {
			Module: pgxModule, Version: pgxVersion, Reason: "the fixture checks configured receiver evidence at the actual proof consumer",
			GuardSlot: -1, RequiresConfiguredReceiver: true,
		}}
		return code, name, code.collections.effects[owner.Function]
	}
	code, name, _ := makeCode()
	if code.functionCode(name) == "" || code.ownCode(name) == "" {
		t.Fatal("configured receiver supplies no function or own pin")
	}
	if got, missing := code.codeOf([]string{name}); got == "" || len(missing) != 0 {
		t.Fatalf("configured receiver supplies explicit pin %q, missing %q", got, missing)
	}
	for _, row := range []struct {
		name   string
		change func(*builtCode, *program.CollectionEffect)
	}{
		{"changed-open", func(code *builtCode, _ *program.CollectionEffect) {
			code.collections.effects[program.Ref{Path: dispatchPath + "/store", Name: "open"}].Code = "changed"
		}},
		{"arbitrary-receiver", func(_ *builtCode, owner *program.CollectionEffect) {
			owner.Calls[1].Bindings[0].From = collectionStoragePath(program.RootParameter, 0)
		}},
		{"extra-store", func(code *builtCode, owner *program.CollectionEffect) {
			field := &code.program.Packages[1].CollectionReceiverFields[0]
			field.Stores = append(field.Stores, program.CollectionReceiverStore{Function: owner.Function, Code: owner.Code,
				Site: 99, Kind: program.StorageRetain, From: collectionStoragePath(program.RootParameter, 0), To: field.Stores[0].To})
		}},
		{"unknown-hook", func(code *builtCode, owner *program.CollectionEffect) {
			code.collections.hooks = append(code.collections.hooks, program.CollectionHook{Kind: "AfterConnect", Function: owner.Function, Code: owner.Code})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, name, owner := makeCode()
			row.change(code, owner)
			if got := code.functionCode(name); got != "" {
				t.Errorf("unsafe receiver supplies function pin %q", got)
			}
			if got := code.ownCode(name); got != "" {
				t.Errorf("unsafe receiver supplies own pin %q", got)
			}
			if got, missing := code.codeOf([]string{name}); got != "" || !slices.Equal(missing, []string{name}) {
				t.Errorf("unsafe receiver supplies explicit pin %q, missing %q", got, missing)
			}
		})
	}
}

func TestCollectionReceiverSendBatchResultKeepsConfiguredSource(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"configured", "arbitrary-source", "missing-send-boundary", "missing-close-boundary"} {
		t.Run(variant, func(t *testing.T) {
			code, owner, send := collectionReceiverFixture()
			result := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: send.Site}}
			owner.Calls[1].Results = []program.StorageBinding{{From: collectionStoragePath(program.RootResult, 0), To: result}}
			closeCall := program.StorageCall{Callee: program.Ref{Path: pgxModule, Name: "BatchResults.Close"}, Site: 8, Dynamic: true, Interface: 1, Method: 1,
				Bindings: []program.StorageBinding{{From: result, To: collectionStoragePath(program.RootReceiver, -1)}}}
			owner.Calls = append(owner.Calls, closeCall)
			name := collectionRef(owner.Function)
			code.program.Packages[0].Texts = []program.TextFunc{{Name: name, Code: owner.Code, Built: []program.Text{{
				Kind: program.TextOther, Unpinned: true,
				Obligations: []program.CollectionObligation{{Function: owner.Function, Storage: send.Bindings[1].From, Role: "actual"}},
			}}}}
			sendBoundary := collectionBoundaries[collectionRef(send.Callee)]
			sendBoundary.Configuration, sendBoundary.Hooks, sendBoundary.Callbacks = nil, nil, nil
			closeBoundary := collectionBoundaries[collectionRef(closeCall.Callee)]
			closeBoundary.Configuration, closeBoundary.Hooks = nil, nil
			boundaries := map[string]CollectionBoundary{collectionRef(send.Callee): sendBoundary, collectionRef(closeCall.Callee): closeBoundary}
			switch variant {
			case "arbitrary-source":
				code.collections.effects[program.Ref{Path: dispatchPath + "/store", Name: "open"}].Calls[0].Callee.Name = "New"
			case "missing-send-boundary":
				delete(boundaries, collectionRef(send.Callee))
			case "missing-close-boundary":
				delete(boundaries, collectionRef(closeCall.Callee))
			}
			code = newBuiltCodeWithBoundaries(code.program, boundaries)
			collectionArgumentsRequirePins(t, code, owner.Function, variant == "configured")
			if variant == "configured" {
				targets, faults := code.collectionReceiverTargets(code.collections.effects[owner.Function], closeCall, map[string]bool{})
				if len(faults) != 0 || !slices.Equal(targets, []program.Ref{closeCall.Callee}) {
					t.Errorf("configured SendBatch result targets %v, faults %v", targets, faults)
				}
			}
		})
	}
}

func TestCollectionReceiverSummaryRoundTripPreservesConfiguredProof(t *testing.T) {
	t.Parallel()
	code, owner, call := collectionReceiverFixture()
	baseline := map[string]bool{}
	if faults := code.collectionConfiguredReceiver(owner, call, baseline); len(faults) != 0 {
		t.Fatal(faults)
	}
	for _, unsafe := range []bool{false, true} {
		t.Run(map[bool]string{false: "configured", true: "extra-store"}[unsafe], func(t *testing.T) {
			code, owner, call := collectionReceiverFixture()
			if unsafe {
				field := &code.program.Packages[1].CollectionReceiverFields[0]
				field.Stores = append(field.Stores, program.CollectionReceiverStore{Function: owner.Function, Code: owner.Code,
					Site: 99, Kind: program.StorageRetain, From: collectionStoragePath(program.RootParameter, 0), To: field.Stores[0].To})
			}
			var encoded bytes.Buffer
			if err := gob.NewEncoder(&encoded).Encode(&program.Summary{Packages: code.program.Packages}); err != nil {
				t.Fatal(err)
			}
			var decoded program.Summary
			if err := gob.NewDecoder(&encoded).Decode(&decoded); err != nil {
				t.Fatal(err)
			}
			code = newBuiltCode(&program.Program{Packages: decoded.Packages})
			lines := map[string]bool{}
			faults := code.collectionConfiguredReceiver(code.collections.effects[owner.Function], call, lines)
			if unsafe {
				if len(faults) == 0 || linesHash(lines) != "" {
					t.Errorf("decoded unsafe store supplies proof %q, faults %v", linesHash(lines), faults)
				}
			} else if len(faults) != 0 || linesHash(lines) == "" || linesHash(lines) != linesHash(baseline) {
				t.Errorf("decoded configured proof %q differs from %q, faults %v", linesHash(lines), linesHash(baseline), faults)
			}
		})
	}
}
