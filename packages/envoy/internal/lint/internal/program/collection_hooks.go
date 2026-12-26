package program

import (
	"go/ast"
	"slices"
)

func (r *collectionReader) hookTarget(target ast.Expr, node ast.Node) {
	switch target := ast.Unparen(target).(type) {
	case *ast.IndexExpr:
		r.hookTarget(target.X, node)
	case *ast.SliceExpr:
		r.hookTarget(target.X, node)
	case *ast.StarExpr:
		r.hookTarget(target.X, node)
	case *ast.SelectorExpr:
		if collectionHookName(target.Sel.Name) {
			r.hooks = append(r.hooks, CollectionHook{Kind: target.Sel.Name, Site: r.sites[node]})
		}
	}
}

func (r *collectionReader) recordHookStorage() {
	for _, seed := range r.hookSlices {
		name := seed.Steps[len(seed.Steps)-1].Name
		queue := []StoragePath{seed}
		seen := map[string]bool{}
		found := false
		for len(queue) > 0 && !found {
			path := receiverLedgerPath(queue[0])
			queue = queue[1:]
			key := storagePathKey(path)
			if seen[key] {
				continue
			}
			seen[key] = true
			if r.left <= 0 || len(path.Steps) > 16 {
				r.effect.Complete = false
				r.hooks = append(r.hooks, CollectionHook{Kind: name})
				break
			}
			r.left--
			overlaps := func(other StoragePath) bool {
				_, contains := receiverLedgerTransfer(path, StoragePath{}, other)
				_, element := receiverLedgerTransfer(other, StoragePath{}, path)
				return contains || element
			}
			switch path.Root.Kind {
			case RootResult, RootUnknown:
				found = true
			case RootPackageVar:
				found = len(path.Steps) == 0
			}
			if slices.ContainsFunc(path.Steps, func(step StorageStep) bool { return step.Kind == "capture" }) {
				found = true
			}
			for _, unknown := range r.effect.Unknown {
				if overlaps(unknown.Path) {
					found = true
					break
				}
			}
			for _, action := range r.effect.Actions {
				switch action.Kind {
				case StorageWrite, StorageEscape, StorageReturn:
					if overlaps(action.From) {
						r.hooks = append(r.hooks, CollectionHook{Kind: name, Site: action.Site})
						found = true
					}
				case StorageRetain:
					if next, ok := receiverLedgerTransfer(action.From, action.To, path); ok {
						queue = append(queue, next)
					}
					if next, ok := receiverLedgerTransfer(action.To, action.From, path); ok {
						queue = append(queue, next)
					}
				}
				if found {
					break
				}
			}
			if !found {
				for _, call := range r.effect.Calls {
					if slices.ContainsFunc(call.Bindings, func(binding StorageBinding) bool { return overlaps(binding.From) }) {
						r.hooks = append(r.hooks, CollectionHook{Kind: name, Site: call.Site})
						found = true
						break
					}
				}
			}
			if found && !slices.ContainsFunc(r.hooks, func(hook CollectionHook) bool { return hook.Kind == name }) {
				r.hooks = append(r.hooks, CollectionHook{Kind: name})
			}
		}
	}
}

func collectionHookName(name string) bool {
	return slices.Contains([]string{"Tracer", "TryWrapEncodePlanFuncs", "AfterConnect", "BeforeConnect", "PrepareConn", "BeforeAcquire", "AfterRelease", "ShouldPing"}, name)
}
