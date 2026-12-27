package pmdoc

import (
	"reflect"
	"slices"
	"unsafe"
	"weak"
)

type schemaMemoryRange struct {
	start uintptr
	end   uintptr
}

type schemaMemoryKey struct {
	address uintptr
	typeOf  reflect.Type
}

type schemaMemory struct {
	seen      map[schemaMemoryKey]bool
	ranges    []schemaMemoryRange
	maps      int
	installed *compiledManifest
}

// SchemaRetentionBytesForTest counts live rendering facts, their pending counterparts,
// retained source payloads and old manifests once, including slice capacities.
// The installed and embedded manifests are process baseline; map allocation slack is excluded.
func SchemaRetentionBytesForTest(cells []*SchemaRendering, retained ...any) int {
	memory := schemaMemory{seen: make(map[schemaMemoryKey]bool), installed: active.Load()}
	var pending []*SchemaRenderingFacts
	schemaLifecycle.Lock()
	for _, cell := range cells {
		if cell == nil {
			continue
		}
		pending = append(pending, cell.facts.Load())
		if transition := schemaLifecycle.current; transition != nil {
			if held, ok := transition.prepared[weak.Make(cell)]; ok {
				pending = append(pending, held.before, held.after)
			}
		}
	}
	schemaLifecycle.Unlock()
	for _, cell := range cells {
		memory.visit(reflect.ValueOf(cell))
	}
	for _, facts := range pending {
		memory.visit(reflect.ValueOf(facts))
	}
	for _, value := range retained {
		memory.visit(reflect.ValueOf(value))
	}
	return memory.bytes()
}

// SchemaLifecycleBytesForTest counts coordinator entries and one announced candidate,
// without following weak owners into documents or services.
func SchemaLifecycleBytesForTest() int {
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	memory := schemaMemory{seen: make(map[schemaMemoryKey]bool), installed: active.Load()}
	memory.visit(reflect.ValueOf(schemaLifecycle.current))
	memory.visit(reflect.ValueOf(schemaLifecycle.participants))
	memory.visit(reflect.ValueOf(schemaLifecycle.uses))
	memory.visit(reflect.ValueOf(schemaLifecycle.texts))
	return memory.bytes()
}

func (memory *schemaMemory) allocation(start, size uintptr) {
	if start != 0 && size != 0 {
		memory.ranges = append(memory.ranges, schemaMemoryRange{start: start, end: start + size})
	}
}

func (memory *schemaMemory) visit(value reflect.Value) {
	if !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Interface:
		if !value.IsNil() {
			memory.visit(value.Elem())
		}
	case reflect.Pointer:
		if value.IsNil() {
			return
		}
		address := value.Pointer()
		if value.Type() == reflect.TypeOf((*compiledManifest)(nil)) && (address == uintptr(unsafe.Pointer(memory.installed)) || address == uintptr(unsafe.Pointer(embedded))) {
			return
		}
		key := schemaMemoryKey{address: address, typeOf: value.Type()}
		if memory.seen[key] {
			return
		}
		memory.seen[key] = true
		memory.allocation(address, value.Type().Elem().Size())
		switch value.Type() {
		case reflect.TypeOf((*layoutRecords)(nil)):
			records := (*layoutRecords)(value.UnsafePointer())
			memory.visit(reflect.ValueOf(records.measured.Load()))
			memory.visit(reflect.ValueOf(records.witness.Load()))
		case reflect.TypeOf((*SchemaRendering)(nil)):
			cell := (*SchemaRendering)(value.UnsafePointer())
			memory.visit(reflect.ValueOf(cell.facts.Load()))
		}
		memory.visit(value.Elem())
	case reflect.Struct:
		for index := range value.NumField() {
			memory.visit(value.Field(index))
		}
	case reflect.Array:
		for index := range value.Len() {
			memory.visit(value.Index(index))
		}
	case reflect.String:
		memory.allocation(uintptr(value.UnsafePointer()), uintptr(value.Len()))
	case reflect.Slice:
		if value.IsNil() || value.Cap() == 0 {
			return
		}
		address := uintptr(value.UnsafePointer())
		memory.allocation(address, uintptr(value.Cap())*value.Type().Elem().Size())
		key := schemaMemoryKey{address: address, typeOf: value.Type()}
		if memory.seen[key] {
			return
		}
		memory.seen[key] = true
		all := value.Slice(0, value.Cap())
		for index := range all.Len() {
			memory.visit(all.Index(index))
		}
	case reflect.Map:
		if value.IsNil() {
			return
		}
		key := schemaMemoryKey{address: uintptr(value.UnsafePointer()), typeOf: value.Type()}
		if memory.seen[key] {
			return
		}
		memory.seen[key] = true
		memory.maps += value.Len() * int(value.Type().Key().Size()+value.Type().Elem().Size())
		entries := value.MapRange()
		for entries.Next() {
			memory.visit(entries.Key())
			memory.visit(entries.Value())
		}
	}
}

func (memory *schemaMemory) bytes() int {
	slices.SortFunc(memory.ranges, func(left, right schemaMemoryRange) int {
		if left.start < right.start {
			return -1
		}
		if left.start > right.start {
			return 1
		}
		return 0
	})
	bytes := memory.maps
	var end uintptr
	for _, span := range memory.ranges {
		if span.end > end {
			bytes += int(span.end - max(end, span.start))
			end = span.end
		}
	}
	return bytes
}
