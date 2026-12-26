package capabilitycensus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionArgumentsBindEachSelectedCallSeparately(t *testing.T) {
	t.Parallel()
	for _, unsafe := range []bool{false, true} {
		name := "builtin-calls"
		if unsafe {
			name = "one-unsafe-call"
		}
		t.Run(name, func(t *testing.T) {
			code, owner, _, _ := collectionArgumentsFixture()
			wrapper := code.collections.effects[owner].Calls[0].Callee
			forward := code.collections.effects[wrapper]
			forward.Values[0].Types, forward.Values[0].Complete = nil, false
			forward.Actions = []program.StorageAction{{Kind: program.StorageReturn, From: collectionStoragePath(program.RootParameter, 0), To: collectionStoragePath(program.RootResult, 1)}}
			forward.Values[1].Sources = []program.StoragePath{collectionStoragePath(program.RootParameter, 0)}
			forward.Calls = nil
			effect := code.collections.effects[owner]
			other := program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "other"}}
			effect.Values = append(effect.Values, program.StorageValue{Path: other, Types: []string{"[]string"}, Complete: true})
			call := effect.Calls[0]
			call.Site = 30
			call.Bindings = []program.StorageBinding{{From: other, To: collectionStoragePath(program.RootParameter, 0)}}
			call.Arguments = []program.StorageArgument{{Slot: 0, Types: []string{"[]string"}, Complete: true, Paths: []program.StoragePath{other}}}
			result := program.StoragePath{Root: program.StorageRoot{Kind: program.RootCallResult, Site: 30, Slot: 1}}
			call.Results = []program.StorageBinding{{From: collectionStoragePath(program.RootResult, 1), To: result}}
			effect.Calls = append(effect.Calls, call)
			effect.Values[1].Sources = append(effect.Values[1].Sources, result)
			if unsafe {
				effect.Values[len(effect.Values)-1].Types = []string{owner.Path + ".Named"}
				effect.Values[len(effect.Values)-1].Complete = false
				effect.Calls[len(effect.Calls)-1].Arguments[0].Types = nil
				effect.Calls[len(effect.Calls)-1].Arguments[0].Complete = false
			}
			collectionArgumentsRequirePins(t, code, owner, !unsafe)
		})
	}
}
