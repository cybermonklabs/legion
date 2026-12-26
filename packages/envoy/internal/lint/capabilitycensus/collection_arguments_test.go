package capabilitycensus

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func collectionArgumentsFixture() (*builtCode, program.Ref, program.Ref, program.Ref) {
	const path = "github.com/sjawhar/envoy/internal/argumentproof"
	owner := program.Ref{Path: path, Name: "Read"}
	wrapper := program.Ref{Path: path + "/helper", Name: "Forward"}
	helper := program.Ref{Path: path + "/helper", Name: "Arguments"}
	visibility := program.Ref{Path: path + "/helper", Name: "Visibility"}
	boundary := program.Ref{Path: pgxModule, Name: "Batch.Queue"}
	parameter := collectionStoragePath(program.RootParameter, 0)
	result := collectionStoragePath(program.RootResult, 1)
	ids := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "ids"}}
	arguments := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "arguments"}}
	box := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Site: 7}}
	selected := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 10, Slot: 1}}
	forwarded := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 11, Slot: 1}}
	visible := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 12}}
	element := func(path program.StoragePath, index string) program.StoragePath {
		path.Steps = []program.StorageStep{{Kind: "element", Name: index}}
		return path
	}
	text := program.Text{Kind: program.TextOther, Name: "the checked argument collection", Unpinned: true,
		Obligations: []program.CollectionObligation{{Function: owner, Storage: ids, Role: "actual"}}}
	pkg := &program.Package{Path: path, Texts: []program.TextFunc{{Name: collectionRef(owner), Code: "reader", Built: []program.Text{text}}},
		CollectionEffects: []program.CollectionEffect{{Function: owner, Code: "reader", Complete: true,
			Values:  []program.StorageValue{{Path: ids, Types: []string{"[]string"}, Complete: true}, {Path: arguments, Sources: []program.StoragePath{selected}}},
			Actions: []program.StorageAction{{Kind: program.StorageRetain, From: selected, To: arguments}},
			Calls: []program.StorageCall{
				{Callee: wrapper, Site: 10, Bindings: []program.StorageBinding{{From: ids, To: parameter}},
					Results: []program.StorageBinding{{From: result, To: selected}}, Arguments: []program.StorageArgument{{Slot: 0, Types: []string{"[]string"}, Complete: true, Paths: []program.StoragePath{ids}}}},
				{Callee: boundary, Site: 20, Bindings: []program.StorageBinding{{From: arguments, To: parameter}},
					Arguments: []program.StorageArgument{{Slot: 0, Paths: []program.StoragePath{element(arguments, "*")}}}},
			}},
		}}
	foreign := &program.Package{Path: path + "/helper", CollectionEffects: []program.CollectionEffect{
		{Function: wrapper, Code: "wrapper", Complete: true,
			Values:  []program.StorageValue{{Path: parameter, Types: []string{"[]string"}, Complete: true}, {Path: result, Sources: []program.StoragePath{forwarded}}},
			Actions: []program.StorageAction{{Kind: program.StorageRetain, From: forwarded, To: result}},
			Calls: []program.StorageCall{{Callee: helper, Site: 11, Bindings: []program.StorageBinding{{From: parameter, To: parameter}},
				Results: []program.StorageBinding{{From: result, To: forwarded}}, Arguments: []program.StorageArgument{{Slot: 0, Types: []string{"[]string"}, Complete: true, Paths: []program.StoragePath{parameter}}}}}},
		{Function: helper, Code: "helper", Complete: true,
			Values: []program.StorageValue{
				{Path: parameter, Types: []string{"[]string"}, Complete: true},
				{Path: element(box, "0"), Sources: []program.StoragePath{parameter}},
				{Path: element(box, "0"), Types: []string{"string"}, Complete: true},
				{Path: element(box, "1"), Types: []string{"[]string"}, Complete: true},
				{Path: element(box, "2"), Sources: []program.StoragePath{visible}},
				{Path: result, Sources: []program.StoragePath{box}},
			},
			Actions: []program.StorageAction{{Kind: program.StorageRetain, From: parameter, To: element(box, "0")}, {Kind: program.StorageReturn, From: box, To: result}},
			Calls:   []program.StorageCall{{Callee: visibility, Site: 12, Results: []program.StorageBinding{{From: collectionStoragePath(program.RootResult, 0), To: visible}}}}},
		{Function: visibility, Code: "visibility", Complete: true,
			Values: []program.StorageValue{{Path: collectionStoragePath(program.RootResult, 0), Types: []string{"[]uint8"}, Complete: true},
				{Path: collectionStoragePath(program.RootResult, 0), Types: []string{"nil"}, Complete: true}}},
	}}
	code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg, foreign}})
	code.collections.boundaries = map[string]CollectionBoundary{collectionRef(boundary): {Module: pgxModule, Version: pgxVersion,
		Reason: "the checked boundary accepts only exact builtin argument alternatives", GuardSlot: 0}}
	return code, owner, helper, visibility
}

func collectionArgumentsRequirePins(t *testing.T, code *builtCode, owner program.Ref, want bool) string {
	t.Helper()
	name := collectionRef(owner)
	pin := code.functionCode(name)
	if (pin != "") != want {
		t.Errorf("function pin = %q, want usable = %v", pin, want)
	}
	if got := code.ownCode(name); (got != "") != want {
		t.Errorf("own pin = %q, want usable = %v", got, want)
	}
	got, missing := code.codeOf([]string{name})
	if want {
		if got == "" || len(missing) != 0 {
			t.Errorf("explicit pin = %q, missing = %q", got, missing)
		}
	} else if got != "" || !slices.Equal(missing, []string{name}) {
		t.Errorf("explicit pin = %q, missing = %q, want a hard refusal", got, missing)
	}
	return pin
}

func TestCollectionArgumentsSelectedTupleAndConditionalBoxes(t *testing.T) {
	t.Parallel()
	code, owner, _, visibility := collectionArgumentsFixture()
	pin := collectionArgumentsRequirePins(t, code, owner, true)
	changed, changedOwner, _, _ := collectionArgumentsFixture()
	changed.collections.effects[visibility].Code = "changed visibility supplier"
	if next := collectionArgumentsRequirePins(t, changed, changedOwner, true); next == pin {
		t.Error("an argument-only supplier edit leaves the consumer pin unchanged")
	}
}

func TestCollectionArgumentsEveryAlternativeMustClose(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"missing-tuple-slot", "unknown-tuple-result", "named-value", "unsafe-alternate", "unknown-alternate-with-safe-alias", "recursive-result"} {
		t.Run(variant, func(t *testing.T) {
			code, owner, helper, _ := collectionArgumentsFixture()
			effect := code.collections.effects[helper]
			switch variant {
			case "missing-tuple-slot":
				code.collections.effects[owner].Calls[0].Results[0].From.Root.Slot = 0
			case "unknown-tuple-result":
				effect.Values[len(effect.Values)-1].Sources = []program.StoragePath{{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 99, Slot: 1}}}
			case "named-value":
				effect.Values[1].Types = []string{helper.Path + ".Strings"}
			case "unsafe-alternate":
				effect.Values = append(effect.Values, program.StorageValue{Path: effect.Values[1].Path, Types: []string{helper.Path + ".Named"}})
			case "unknown-alternate-with-safe-alias":
				effect.Values = append(effect.Values, program.StorageValue{Path: effect.Values[1].Path})
			case "recursive-result":
				effect.Values[len(effect.Values)-1].Sources = []program.StoragePath{collectionStoragePath(program.RootResult, 1)}
			}
			collectionArgumentsRequirePins(t, code, owner, false)
		})
	}
}

func TestCollectionArgumentsAppendElementMutationAndClone(t *testing.T) {
	t.Parallel()
	for _, independent := range []bool{false, true} {
		name := "appended-inner-alias"
		if independent {
			name = "independent-clone"
		}
		t.Run(name, func(t *testing.T) {
			code, owner, _, _ := collectionArgumentsFixture()
			effect := code.collections.effects[owner]
			arguments := effect.Values[1].Path
			appended := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "appended"}}
			clone := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "clone"}}
			element := arguments
			element.Steps = []program.StorageStep{{Kind: "element", Name: "*"}}
			effect.Values = append(effect.Values, program.StorageValue{Path: appended, Types: []string{"[]string"}, Complete: true},
				program.StorageValue{Path: element, Sources: []program.StoragePath{appended}})
			effect.Actions = append(effect.Actions, program.StorageAction{Kind: program.StorageRetain, From: appended, To: element})
			written := element
			if independent {
				written = clone
			}
			written.Steps = append(slices.Clone(written.Steps), program.StorageStep{Kind: "element", Name: "0"})
			effect.Actions = append(effect.Actions, program.StorageAction{Kind: program.StorageWrite, From: written, Site: 30})
			collectionArgumentsRequirePins(t, code, owner, independent)
		})
	}
}
