package program

import (
	"bufio"
	"bytes"
	"encoding/gob"
	"fmt"
)

type receiverStoreMetadata struct {
	Function    Ref
	Code        string
	Site        int
	Kind        StorageActionKind
	Callee      Ref
	Slot        int
	Constructed bool
}

var _ = (*CollectionReceiverStore)((*struct {
	Function    Ref
	Code        string
	Site        int
	Kind        StorageActionKind
	From, To    StoragePath
	Callee      Ref
	Slot        int
	Constructed bool
})(nil))

type receiverEncodedPrefix struct{ Parent, Step int }
type receiverEncodedPath struct{ Root, Prefix int }
type receiverEncodedStore struct{ Metadata, From, To int }

type receiverFieldEncoding struct {
	Version             int
	Field               string
	Complete, NilStores bool
	Metadata            []receiverStoreMetadata
	Roots               []StorageRoot
	Steps               []StorageStep
	Prefixes            []receiverEncodedPrefix
	Paths               []receiverEncodedPath
	Stores              []receiverEncodedStore
}

// GobEncode preserves receiver evidence while sharing repeated source metadata and path prefixes.
func (field CollectionReceiverField) GobEncode() ([]byte, error) {
	encoded := receiverFieldEncoding{Version: 1, Field: field.Field, Complete: field.Complete, NilStores: field.Stores == nil}
	metadata := map[receiverStoreMetadata]int{}
	roots := map[StorageRoot]int{}
	steps := map[StorageStep]int{}
	prefixes := map[receiverEncodedPrefix]int{}
	paths := map[receiverEncodedPath]int{}
	pathID := func(path StoragePath) int {
		root, found := roots[path.Root]
		if !found {
			root = len(encoded.Roots)
			roots[path.Root] = root
			encoded.Roots = append(encoded.Roots, path.Root)
		}
		prefix := 0
		if path.Steps == nil {
			prefix = -1
		}
		for _, step := range path.Steps {
			stepID, found := steps[step]
			if !found {
				stepID = len(encoded.Steps)
				steps[step] = stepID
				encoded.Steps = append(encoded.Steps, step)
			}
			key := receiverEncodedPrefix{Parent: prefix, Step: stepID}
			next, found := prefixes[key]
			if !found {
				next = len(encoded.Prefixes) + 1
				prefixes[key] = next
				encoded.Prefixes = append(encoded.Prefixes, key)
			}
			prefix = next
		}
		key := receiverEncodedPath{Root: root, Prefix: prefix}
		id, found := paths[key]
		if !found {
			id = len(encoded.Paths)
			paths[key] = id
			encoded.Paths = append(encoded.Paths, key)
		}
		return id
	}
	for _, store := range field.Stores {
		key := receiverStoreMetadata{Function: store.Function, Code: store.Code, Site: store.Site, Kind: store.Kind, Callee: store.Callee, Slot: store.Slot, Constructed: store.Constructed}
		id, found := metadata[key]
		if !found {
			id = len(encoded.Metadata)
			metadata[key] = id
			encoded.Metadata = append(encoded.Metadata, key)
		}
		encoded.Stores = append(encoded.Stores, receiverEncodedStore{Metadata: id, From: pathID(store.From), To: pathID(store.To)})
	}
	var output bytes.Buffer
	if err := gob.NewEncoder(&output).Encode(encoded); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

// GobDecode validates all references before replacing a receiver field's evidence.
func (field *CollectionReceiverField) GobDecode(data []byte) error {
	input := bytes.NewReader(data)
	if err := validateGob(bufio.NewReaderSize(input, min(len(data), 4096)), false); err != nil {
		return err
	}
	var encoded receiverFieldEncoding
	input.Reset(data)
	decoder := gob.NewDecoder(input)
	if err := decoder.Decode(&encoded); err != nil {
		return err
	}
	if encoded.Version != 1 || encoded.NilStores && len(encoded.Stores) != 0 {
		return fmt.Errorf("receiver field encoding has an invalid version or store inventory")
	}
	depths := make([]int, len(encoded.Prefixes)+1)
	total := 0
	for index, prefix := range encoded.Prefixes {
		if prefix.Parent < 0 || prefix.Parent > index || prefix.Step < 0 || prefix.Step >= len(encoded.Steps) {
			return fmt.Errorf("receiver field encoding has an invalid path prefix")
		}
		depth := depths[prefix.Parent] + 1
		if depth < 1 || total > int(^uint(0)>>1)-depth {
			return fmt.Errorf("receiver field encoding path size overflows")
		}
		depths[index+1] = depth
		total += depth
	}
	for _, path := range encoded.Paths {
		if path.Root < 0 || path.Root >= len(encoded.Roots) || path.Prefix < -1 || path.Prefix > len(encoded.Prefixes) {
			return fmt.Errorf("receiver field encoding has an invalid storage path")
		}
	}
	for _, store := range encoded.Stores {
		if store.Metadata < 0 || store.Metadata >= len(encoded.Metadata) || store.From < 0 || store.From >= len(encoded.Paths) || store.To < 0 || store.To >= len(encoded.Paths) {
			return fmt.Errorf("receiver field encoding has an invalid store reference")
		}
	}
	arena := make([]StorageStep, total)
	prefixes := make([][]StorageStep, len(encoded.Prefixes)+1)
	prefixes[0] = []StorageStep{}
	offset := 0
	for index, prefix := range encoded.Prefixes {
		end := offset + depths[index+1]
		path := arena[offset:end:end]
		copy(path, prefixes[prefix.Parent])
		path[len(path)-1] = encoded.Steps[prefix.Step]
		prefixes[index+1] = path
		offset = end
	}
	paths := make([]StoragePath, len(encoded.Paths))
	for index, path := range encoded.Paths {
		paths[index].Root = encoded.Roots[path.Root]
		if path.Prefix >= 0 {
			paths[index].Steps = prefixes[path.Prefix]
		}
	}
	decoded := CollectionReceiverField{Field: encoded.Field, Complete: encoded.Complete}
	if !encoded.NilStores {
		decoded.Stores = make([]CollectionReceiverStore, len(encoded.Stores))
	}
	for index, store := range encoded.Stores {
		held := encoded.Metadata[store.Metadata]
		decoded.Stores[index] = CollectionReceiverStore{Function: held.Function, Code: held.Code, Site: held.Site, Kind: held.Kind, From: paths[store.From], To: paths[store.To], Callee: held.Callee, Slot: held.Slot, Constructed: held.Constructed}
	}
	*field = decoded
	return nil
}
