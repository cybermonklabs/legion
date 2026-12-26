package program

import (
	"bufio"
	"fmt"
	"io"
)

type gobWireKind uint8

const (
	gobWireStruct gobWireKind = iota + 1
	gobWireSlice
	gobWireCustom
)

type gobWireField struct {
	id             int32
	receiverFields bool
}

type gobWireSchema struct {
	kind   gobWireKind
	elem   int32
	fields []gobWireField
}

type gobFrame struct {
	reader    *bufio.Reader
	remaining uint64
}

type gobValueContext uint8

const (
	gobOrdinaryValue gobValueContext = iota
	gobPackageValue
	gobReceiverSlice
	gobReceiverValue
)

type gobValueState struct {
	id      int32
	context gobValueContext
	next    int
	left    uint64
	started bool
}

func validateGob(reader *bufio.Reader, packageValue bool) error {
	types := make(map[int32]*gobWireSchema)
	for {
		count, err := gobUnsignedValue(reader)
		if err != nil {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if count == 0 {
			return fmt.Errorf("gob encoding has an empty frame")
		}
		frame := gobFrame{reader: reader, remaining: count}
		id, err := frame.integer()
		if err != nil {
			return err
		}
		if id < 0 {
			if id < -(1<<31-1) || id > -64 || types[int32(-id)] != nil {
				return fmt.Errorf("gob encoding has an invalid or redefined type ID")
			}
			schema, err := frame.descriptor(int32(-id))
			if err != nil {
				return err
			}
			if frame.remaining != 0 {
				return fmt.Errorf("gob type frame has trailing data")
			}
			types[int32(-id)] = schema
			continue
		}
		if id < 64 || id > 1<<31-1 || types[int32(id)] == nil || types[int32(id)].kind != gobWireStruct {
			return fmt.Errorf("gob encoding has no supported top-level struct")
		}
		if err := frame.value(int32(id), types, packageValue); err != nil {
			return err
		}
		if frame.remaining != 0 {
			return fmt.Errorf("gob value frame has trailing data")
		}
		if _, err := reader.ReadByte(); err != io.EOF {
			if err != nil {
				return err
			}
			return fmt.Errorf("gob encoding has trailing data")
		}
		return nil
	}
}

func gobUnsignedValue(reader io.ByteReader) (uint64, error) {
	first, err := reader.ReadByte()
	if err != nil {
		return 0, err
	}
	if first < 128 {
		return uint64(first), nil
	}
	size := -int(int8(first))
	if size > 8 {
		return 0, fmt.Errorf("gob encoding has an invalid unsigned integer")
	}
	var value uint64
	for index := range size {
		digit, err := reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if index == 0 && (digit == 0 || size == 1 && digit < 128) {
			return 0, fmt.Errorf("gob encoding has a nonminimal unsigned integer")
		}
		value = value<<8 | uint64(digit)
	}
	return value, nil
}

func (frame *gobFrame) ReadByte() (byte, error) {
	if frame.remaining == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	value, err := frame.reader.ReadByte()
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, err
	}
	frame.remaining--
	return value, nil
}

func (frame *gobFrame) integer() (int64, error) {
	value, err := gobUnsignedValue(frame)
	if err != nil {
		return 0, err
	}
	integer := int64(value >> 1)
	if value&1 != 0 {
		integer = ^integer
	}
	return integer, nil
}

func (frame *gobFrame) reference() (int32, error) {
	id, err := frame.integer()
	if err != nil {
		return 0, err
	}
	if id < 1 || id > 1<<31-1 || id < 64 && id != 1 && id != 2 && id != 3 && id != 5 && id != 6 {
		return 0, fmt.Errorf("gob encoding has an unsupported type reference")
	}
	return int32(id), nil
}

func (frame *gobFrame) discard(count uint64) error {
	if count > frame.remaining {
		return io.ErrUnexpectedEOF
	}
	for count != 0 {
		n, err := frame.reader.Discard(int(min(count, uint64(frame.reader.Size()))))
		frame.remaining -= uint64(n)
		count -= uint64(n)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func (frame *gobFrame) bytes() error {
	count, err := gobUnsignedValue(frame)
	if err != nil {
		return err
	}
	return frame.discard(count)
}

func (frame *gobFrame) field(next *int, count int) (int, error) {
	delta, err := gobUnsignedValue(frame)
	if err != nil {
		return 0, err
	}
	if delta == 0 {
		return -1, nil
	}
	if delta > uint64(count-*next) {
		return 0, fmt.Errorf("gob encoding has an invalid field delta")
	}
	field := *next + int(delta) - 1
	*next = field + 1
	return field, nil
}

func (frame *gobFrame) common(id int32) error {
	next, found := 0, false
	for {
		field, err := frame.field(&next, 2)
		if err != nil {
			return err
		}
		switch field {
		case -1:
			if !found {
				return fmt.Errorf("gob descriptor has no type ID")
			}
			return nil
		case 0:
			if err := frame.bytes(); err != nil {
				return err
			}
		case 1:
			value, err := frame.integer()
			if err != nil {
				return err
			}
			if value != int64(id) {
				return fmt.Errorf("gob descriptor has a mismatched type ID")
			}
			found = true
		}
	}
}

func (frame *gobFrame) fieldType() (gobWireField, error) {
	var result gobWireField
	next, named := 0, false
	for {
		field, err := frame.field(&next, 2)
		if err != nil {
			return result, err
		}
		switch field {
		case -1:
			if !named || result.id == 0 {
				return result, fmt.Errorf("gob descriptor has an incomplete field")
			}
			return result, nil
		case 0:
			count, err := gobUnsignedValue(frame)
			if err != nil {
				return result, err
			}
			if count == 0 {
				return result, fmt.Errorf("gob descriptor has an unnamed field")
			}
			named = true
			const receiverFields = "CollectionReceiverFields"
			if count != uint64(len(receiverFields)) {
				if err := frame.discard(count); err != nil {
					return result, err
				}
				continue
			}
			result.receiverFields = true
			for index := range receiverFields {
				digit, err := frame.ReadByte()
				if err != nil {
					return result, err
				}
				result.receiverFields = result.receiverFields && digit == receiverFields[index]
			}
		case 1:
			result.id, err = frame.reference()
			if err != nil {
				return result, err
			}
		}
	}
}

func (frame *gobFrame) descriptor(id int32) (*gobWireSchema, error) {
	next := 0
	kind, err := frame.field(&next, 7)
	if err != nil {
		return nil, err
	}
	var result gobWireSchema
	fields := 2
	switch kind {
	case 1:
		result.kind = gobWireSlice
	case 2:
		result.kind = gobWireStruct
	case 4:
		result.kind = gobWireCustom
		fields = 1
	default:
		return nil, fmt.Errorf("gob encoding has an unsupported type descriptor")
	}
	member, common := 0, false
	for {
		field, err := frame.field(&member, fields)
		if err != nil {
			return nil, err
		}
		if field == -1 {
			break
		}
		if field == 0 {
			if err := frame.common(id); err != nil {
				return nil, err
			}
			common = true
			continue
		}
		if result.kind == gobWireSlice {
			result.elem, err = frame.reference()
			if err != nil {
				return nil, err
			}
			continue
		}
		count, err := gobUnsignedValue(frame)
		if err != nil {
			return nil, err
		}
		if count > frame.remaining {
			return nil, io.ErrUnexpectedEOF
		}
		for range count {
			field, err := frame.fieldType()
			if err != nil {
				return nil, err
			}
			result.fields = append(result.fields, field)
		}
	}
	if !common || result.kind == gobWireSlice && result.elem == 0 {
		return nil, fmt.Errorf("gob encoding has an incomplete type descriptor")
	}
	if field, err := frame.field(&next, 7); err != nil {
		return nil, err
	} else if field != -1 {
		return nil, fmt.Errorf("gob encoding has multiple type descriptors for one ID")
	}
	return &result, nil
}

func (frame *gobFrame) value(id int32, types map[int32]*gobWireSchema, packageValue bool) error {
	var initial [16]gobValueState
	stack := append(initial[:0], gobValueState{id: id})
	if packageValue {
		stack[0].context = gobPackageValue
	}
	for len(stack) != 0 {
		state := &stack[len(stack)-1]
		switch state.id {
		case 1, 2, 3:
			if _, err := gobUnsignedValue(frame); err != nil {
				return err
			}
			stack = stack[:len(stack)-1]
			continue
		case 5, 6:
			if err := frame.bytes(); err != nil {
				return err
			}
			stack = stack[:len(stack)-1]
			continue
		}
		schema := types[state.id]
		if schema == nil {
			return fmt.Errorf("gob value has an undefined type")
		}
		switch schema.kind {
		case gobWireStruct:
			field, err := frame.field(&state.next, len(schema.fields))
			if err != nil {
				return err
			}
			if field == -1 {
				stack = stack[:len(stack)-1]
				continue
			}
			context := gobOrdinaryValue
			if state.context == gobPackageValue && schema.fields[field].receiverFields {
				context = gobReceiverSlice
			}
			stack = append(stack, gobValueState{id: schema.fields[field].id, context: context})
		case gobWireSlice:
			if !state.started {
				count, err := gobUnsignedValue(frame)
				if err != nil {
					return err
				}
				if count > frame.remaining {
					return io.ErrUnexpectedEOF
				}
				state.left, state.started = count, true
			}
			if state.left == 0 {
				stack = stack[:len(stack)-1]
				continue
			}
			state.left--
			context := gobOrdinaryValue
			if state.context == gobReceiverSlice {
				context = gobReceiverValue
			}
			stack = append(stack, gobValueState{id: schema.elem, context: context})
		case gobWireCustom:
			if state.context != gobReceiverValue {
				return fmt.Errorf("gob encoding has custom data outside receiver fields")
			}
			if err := frame.bytes(); err != nil {
				return err
			}
			stack = stack[:len(stack)-1]
		default:
			return fmt.Errorf("gob encoding has an unsupported value type")
		}
	}
	return nil
}
