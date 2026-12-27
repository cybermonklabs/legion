package pmdoc

import (
	"reflect"
	"unsafe"
)

// AddedBytesForTest counts inventory holders, slice capacities and copied ID
// bytes. Layout fields themselves are counted by the layout owner.
func (s StoredTaskIDs) AddedBytesForTest() int {
	return s.AddedBytesExceptForTest()
}

// AddedBytesExceptForTest counts only storage not reachable from previous.
func (s StoredTaskIDs) AddedBytesExceptForTest(previous ...StoredTaskIDs) int {
	seen := taskBytesSeen{holders: map[*storedTaskInventory]bool{}, wholes: map[*storedWholeTaskOutcome]bool{}, stages: map[*storedTaskStages]bool{}, refusals: map[*storedHolderStage]bool{}, blocks: map[*blockTaskIDs]bool{}, ids: map[*string]bool{}, strings: map[*byte]bool{}, errors: map[uintptr]bool{}}
	for _, prior := range previous {
		seen.add(prior.inventory)
	}
	return seen.add(s.inventory)
}

type taskBytesSeen struct {
	holders  map[*storedTaskInventory]bool
	wholes   map[*storedWholeTaskOutcome]bool
	stages   map[*storedTaskStages]bool
	refusals map[*storedHolderStage]bool
	blocks   map[*blockTaskIDs]bool
	ids      map[*string]bool
	strings  map[*byte]bool
	errors   map[uintptr]bool
}

func (s *taskBytesSeen) stringIDs(ids []string) int {
	if cap(ids) == 0 || s.ids[unsafe.SliceData(ids)] {
		return 0
	}
	s.ids[unsafe.SliceData(ids)] = true
	bytes := sliceBytesForTest(ids)
	for _, id := range ids {
		data := unsafe.StringData(id)
		if !s.strings[data] {
			s.strings[data] = true
			bytes += len(id)
		}
	}
	return bytes
}

func (s *taskBytesSeen) add(r *storedTaskInventory) int {
	if r == nil || s.holders[r] {
		return 0
	}
	s.holders[r] = true
	bytes := int(unsafe.Sizeof(*r))
	if r.whole != nil && !s.wholes[r.whole] {
		s.wholes[r.whole] = true
		bytes += int(unsafe.Sizeof(*r.whole)) + s.stringIDs(r.whole.ids) + retainedTaskErrorBytes(reflect.ValueOf(r.whole.refusal), s.errors)
		bytes += s.stageBytes(r.whole.stages)
	}
	if cap(r.blocks) > 0 && !s.blocks[unsafe.SliceData(r.blocks)] {
		s.blocks[unsafe.SliceData(r.blocks)] = true
		bytes += sliceBytesForTest(r.blocks)
		for _, block := range r.blocks {
			bytes += s.stringIDs(block.ids)
		}
	}
	return bytes
}

func (s *taskBytesSeen) stageBytes(stages *storedTaskStages) int {
	if stages == nil || s.stages[stages] {
		return 0
	}
	s.stages[stages] = true
	bytes := int(unsafe.Sizeof(*stages)) + retainedTaskErrorBytes(reflect.ValueOf(stages.global), s.errors)
	if cap(stages.holders) > 0 && !s.refusals[unsafe.SliceData(stages.holders)] {
		s.refusals[unsafe.SliceData(stages.holders)] = true
		bytes += sliceBytesForTest(stages.holders)
		for _, holder := range stages.holders {
			bytes += retainedTaskErrorBytes(reflect.ValueOf(holder.refusal), s.errors)
		}
	}
	return bytes
}

func retainedTaskErrorBytes(value reflect.Value, seen map[uintptr]bool) int {
	if !value.IsValid() {
		return 0
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return 0
		}
		return retainedTaskErrorBytes(value.Elem(), seen)
	case reflect.Pointer:
		if value.IsNil() || seen[value.Pointer()] {
			return 0
		}
		seen[value.Pointer()] = true
		return int(value.Type().Elem().Size()) + retainedTaskErrorBytes(value.Elem(), seen)
	case reflect.Struct:
		bytes := 0
		for index := range value.NumField() {
			bytes += retainedTaskErrorBytes(value.Field(index), seen)
		}
		return bytes
	case reflect.String:
		return value.Len()
	case reflect.Slice:
		bytes := value.Cap() * int(value.Type().Elem().Size())
		for index := range value.Len() {
			bytes += retainedTaskErrorBytes(value.Index(index), seen)
		}
		return bytes
	}
	return 0
}
