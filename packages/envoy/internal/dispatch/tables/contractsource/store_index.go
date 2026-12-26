package contractsource

import (
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type storeShape struct {
	kind  uint8
	field int
}

func addressStoreShape(address ssa.Value) storeShape {
	switch address := address.(type) {
	case *ssa.FieldAddr:
		return storeShape{kind: 1, field: address.Field}
	case *ssa.IndexAddr:
		return storeShape{kind: 2}
	}
	return storeShape{}
}

func (flow *valueFlow) indexStores() {
	flow.storeShapes = map[storeShape][]*ssa.Store{}
	flow.indexStoresByBase = map[ssa.Value][]*ssa.Store{}
	flow.storeTypes = typeutil.Map{}
	for _, store := range flow.stores {
		shape := addressStoreShape(store.Addr)
		flow.storeShapes[shape] = append(flow.storeShapes[shape], store)
		typ := store.Addr.Type()
		stores, _ := flow.storeTypes.At(typ).([]*ssa.Store)
		flow.storeTypes.Set(typ, append(stores, store))
		if address, ok := store.Addr.(*ssa.IndexAddr); ok {
			flow.indexStoresByBase[address.X] = append(flow.indexStoresByBase[address.X], store)
		}
	}
}

func (flow *valueFlow) candidateStores(address ssa.Value) []*ssa.Store {
	shape := addressStoreShape(address)
	if shape.kind == 0 {
		return flow.stores
	}
	result := append([]*ssa.Store(nil), flow.storeShapes[shape]...)
	result = append(result, flow.storeShapes[storeShape{}]...)
	stores, _ := flow.storeTypes.At(address.Type()).([]*ssa.Store)
	for _, store := range stores {
		other := addressStoreShape(store.Addr)
		if other.kind != 0 && other != shape {
			result = append(result, store)
		}
	}
	return result
}
