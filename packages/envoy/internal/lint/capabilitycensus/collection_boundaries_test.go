package capabilitycensus

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionBoundaryRefusesMissingVersionConfigHooksAndTypes(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/boundaryproof"
	owner := program.Ref{Path: path, Name: "Read"}
	config := program.Ref{Path: path, Name: "configure"}
	callback := program.Ref{Path: path, Name: "observe"}
	parameter := collectionStoragePath(program.RootParameter, 0)
	local := collectionStoragePath(program.RootFresh, 0)
	callee := program.Ref{Path: pgxModule, Name: "Conn.Exec"}
	entry := CollectionBoundary{Module: pgxModule, Version: pgxVersion, Reason: "the checked fixture's exact builtin storage is observed by the pinned callback",
		GuardSlot: 0, Configuration: map[string]string{collectionRef(config): "configuration"}, Hooks: map[string][]string{"Tracer": {collectionRef(config)}},
		Callbacks: []CollectionBoundaryCallback{{Function: collectionRef(callback), From: parameter, To: parameter}}}
	makeCode := func() *builtCode {
		text := program.Text{Kind: program.TextOther, Name: "a collection call", Unpinned: true,
			Obligations: []program.CollectionObligation{{Function: owner, Storage: local, Role: "actual"}}}
		pkg := &program.Package{Path: path, Texts: []program.TextFunc{{Name: collectionRef(owner), Code: "reader", Built: []program.Text{text}}},
			CollectionEffects: []program.CollectionEffect{
				{Function: owner, Code: "reader", Complete: true, Calls: []program.StorageCall{{Callee: callee, Site: 1,
					Bindings: []program.StorageBinding{{From: local, To: parameter}}, Arguments: []program.StorageArgument{{Slot: 0, Types: []string{"[]string"}, Complete: true}}}}},
				{Function: config, Code: "configuration", Complete: true},
				{Function: callback, Code: "callback", Complete: true, Actions: []program.StorageAction{{Kind: program.StorageRead, From: parameter}}},
			}, CollectionHooks: []program.CollectionHook{{Kind: "Tracer", Function: config, Code: "configuration"}}}
		code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg}})
		code.collections.boundaries = map[string]CollectionBoundary{collectionRef(callee): entry}
		return code
	}
	if hash := makeCode().functionCode(collectionRef(owner)); hash == "" {
		t.Fatal("the exact checked collection boundary supplies no function pin")
	}
	for _, row := range []struct {
		name   string
		mutate func(*builtCode)
	}{
		{"missing-entry", func(code *builtCode) { delete(code.collections.boundaries, collectionRef(callee)) }},
		{"changed-version", func(code *builtCode) {
			changed := entry
			changed.Version = "v0.0.1"
			code.collections.boundaries[collectionRef(callee)] = changed
		}},
		{"edited-config", func(code *builtCode) { code.collections.effects[config].Code = "changed" }},
		{"added-hook", func(code *builtCode) {
			code.collections.hooks = append(code.collections.hooks, program.CollectionHook{Kind: "TypeMap.RegisterType", Function: owner})
		}},
		{"named-value", func(code *builtCode) {
			code.collections.effects[owner].Calls[0].Arguments[0].Types = []string{path + ".Strings"}
		}},
		{"unknown-box", func(code *builtCode) { code.collections.effects[owner].Calls[0].Arguments[0].Complete = false }},
		{"retaining-callback", func(code *builtCode) {
			code.collections.effects[callback].Actions = append(code.collections.effects[callback].Actions,
				program.StorageAction{Kind: program.StorageRetain, From: parameter, To: program.StoragePath{Root: program.StorageRoot{Kind: program.RootPackageVar, Name: path + ".held"}}})
		}},
		{"receiver-retaining-callback", func(code *builtCode) {
			code.collections.effects[callback].Actions = append(code.collections.effects[callback].Actions,
				program.StorageAction{Kind: program.StorageRetain, From: parameter, To: collectionStoragePath(program.RootReceiver, -1, "saved")})
		}},
		{"other-parameter-retaining-callback", func(code *builtCode) {
			code.collections.effects[callback].Actions = append(code.collections.effects[callback].Actions,
				program.StorageAction{Kind: program.StorageRetain, From: parameter, To: collectionStoragePath(program.RootParameter, 1)})
		}},
		{"reentrant-callback", func(code *builtCode) {
			code.collections.effects[callback].Calls = []program.StorageCall{{Callee: callee, Site: 2,
				Bindings:  []program.StorageBinding{{From: parameter, To: parameter}},
				Arguments: []program.StorageArgument{{Slot: 0, Types: []string{"[]string"}, Complete: true}}}}
		}},
		{"mutating-callback", func(code *builtCode) {
			write := parameter
			write.Steps = []program.StorageStep{{Kind: "element", Name: "0"}}
			code.collections.effects[callback].Actions = append(code.collections.effects[callback].Actions, program.StorageAction{Kind: program.StorageWrite, From: write})
		}},
		{"ordinary-package-replacement", func(code *builtCode) {
			target := program.StoragePath{Root: program.StorageRoot{Kind: program.RootPackageVar, Name: path + ".stored"}}
			effect := code.collections.effects[owner]
			effect.Actions = append(effect.Actions,
				program.StorageAction{Kind: program.StorageRetain, From: local, To: target}, program.StorageAction{Kind: program.StorageWrite, From: target, Reason: "backing-storage assignment"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := makeCode()
			row.mutate(code)
			if got := code.functionCode(collectionRef(owner)); got != "" {
				t.Errorf("invalid collection boundary supplies function pin %q", got)
			}
			if got := code.ownCode(collectionRef(owner)); got != "" {
				t.Errorf("invalid collection boundary supplies own pin %q", got)
			}
			if got, missing := code.codeOf([]string{collectionRef(owner)}); got != "" || !slices.Equal(missing, []string{collectionRef(owner)}) {
				t.Errorf("invalid boundary supplies explicit pin %q, missing %q", got, missing)
			}
		})
	}
}

func TestCollectionBoundaryVersionsUseExistingThirdPartyCheck(t *testing.T) {
	t.Parallel()
	reads := map[string]ThirdPartyRead{}
	for name, entry := range Stops.CollectionBoundaries {
		reads[name] = ThirdPartyRead{Module: entry.Module, Version: entry.Version, Reason: entry.Reason}
	}
	if faults := thirdPartyFaults("Census.CollectionBoundaries", reads, "module example\nrequire "+pgxModule+" "+pgxVersion+"\n"); len(faults) > 0 {
		t.Fatal(faults)
	}
	bumped := maps.Clone(reads)
	for name, entry := range bumped {
		entry.Version = "v0.0.1"
		bumped[name] = entry
	}
	if faults := thirdPartyFaults("Census.CollectionBoundaries", bumped, "module example\nrequire "+pgxModule+" "+pgxVersion+"\n"); len(faults) != len(reads) || len(faults) == 0 || !strings.Contains(faults[0], pgxModule) {
		t.Errorf("changed collection boundary versions supply faults %q", faults)
	}
}

func TestCollectionBoundarySuppliedTableSurvivesConditionedViews(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/suppliedboundaries"
	owner := program.Ref{Path: path, Name: "Read"}
	local := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "values"}}
	callee := program.Ref{Path: pgxModule, Name: "Batch.Len"}
	prog := &program.Program{Packages: []*program.Package{{Path: path,
		Texts: []program.TextFunc{{Name: collectionRef(owner), Code: "reader", Built: []program.Text{{
			Kind: program.TextOther, Unpinned: true, Obligations: []program.CollectionObligation{{Function: owner, Storage: local, Role: "actual"}},
		}}}},
		CollectionEffects: []program.CollectionEffect{{Function: owner, Code: "reader", Complete: true,
			Calls: []program.StorageCall{{Callee: callee, Site: 1, Bindings: []program.StorageBinding{{From: local, To: collectionStoragePath(program.RootReceiver, -1)}}}},
		}},
	}}}
	for _, supplied := range []bool{false, true} {
		boundaries := map[string]CollectionBoundary{}
		if supplied {
			entry := collectionBoundaries[collectionRef(callee)]
			entry.Configuration, entry.Hooks = nil, nil
			boundaries[collectionRef(callee)] = entry
		}
		code := newBuiltCodeWithBoundaries(prog, boundaries)
		collectionArgumentsRequirePins(t, code, owner, supplied)
		conditioned := code.underConditions([]program.ProofCondition{{Key: "an unrelated scoped condition"}})
		collectionArgumentsRequirePins(t, conditioned, owner, supplied)
		collectionArgumentsRequirePins(t, conditioned.underConditions(nil), owner, supplied)
	}
}
