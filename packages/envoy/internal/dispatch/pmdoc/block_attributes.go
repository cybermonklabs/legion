package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type BlockAttribute struct {
	Name string
	BlockAttributeSchema
}

type BlockAttributes []BlockAttribute

func (a BlockAttributes) Lookup(name string) (BlockAttributeSchema, bool) {
	for _, attribute := range a {
		if attribute.Name == name {
			return attribute.BlockAttributeSchema, true
		}
	}
	return BlockAttributeSchema{}, false
}

func (a BlockAttributes) Get(name string) BlockAttributeSchema {
	attribute, _ := a.Lookup(name)
	return attribute
}

func (a BlockAttributes) Has(name string) bool {
	_, ok := a.Lookup(name)
	return ok
}

func EncodeAuthoredBlockField(kind, name string, value any, held string) (string, error) {
	definitions, ok := BlockTypeAttributes(kind)
	definition, known := definitions.Lookup(name)
	if !ok || !known || definition.Server {
		return "", fmt.Errorf("attribute %q is not writable on %q", name, kind)
	}
	if err := validateAttributeValue(kind, name, definition, value); err != nil {
		return "", err
	}
	encoded, err := encodeTypedAttribute(kind, name, definition, value)
	if err != nil || encoded == held || createStaged.Load() {
		return encoded, err
	}
	manifest := active.Load()
	attribute := Element{Kind: AttributeElement, Block: kind, Name: name}
	if held == "" && manifest.uncreatable[attribute] {
		return "", uncreatableRefusal(attribute, manifest.versions[attribute].CreatableSince)
	}
	if definition.Kind == BlockAttributeEnum {
		choice := Element{Kind: ChoiceElement, Block: kind, Attribute: name, Name: encoded}
		if manifest.uncreatable[choice] {
			return "", uncreatableRefusal(choice, manifest.versions[choice].CreatableSince)
		}
	}
	return encoded, nil
}

func (a *BlockAttributes) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return err
	}
	if opening == nil {
		*a = nil
		return nil
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return fmt.Errorf("block attributes must be a JSON object")
	}
	attributes := BlockAttributes{}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok {
			return fmt.Errorf("block attribute names must be strings")
		}
		if attributes.Has(name) {
			return fmt.Errorf("block attribute %q is declared twice", name)
		}
		var attribute BlockAttributeSchema
		if err := decoder.Decode(&attribute); err != nil {
			return err
		}
		attributes = append(attributes, BlockAttribute{Name: name, BlockAttributeSchema: attribute})
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	*a = attributes
	return nil
}

func (a BlockAttributes) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for index, attribute := range a {
		if index > 0 {
			out.WriteByte(',')
		}
		name, err := json.Marshal(attribute.Name)
		if err != nil {
			return nil, err
		}
		out.Write(name)
		out.WriteByte(':')
		value, err := json.Marshal(attribute.BlockAttributeSchema)
		if err != nil {
			return nil, err
		}
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
