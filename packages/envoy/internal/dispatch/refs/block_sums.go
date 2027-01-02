package refs

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type blockPlace struct {
	typ      string
	from, to int
}

const emptyBlock = "empty"

func placeOf(typ string, from, to int) blockPlace {
	if to <= from {
		return blockPlace{}
	}
	return blockPlace{typ: typ, from: from, to: to}
}

func blockSums(ctx context.Context, codec doctext.Codec, stored versions.Stored) (map[blockPlace]string, error) {
	_, reading, err := stored.ReadWith(ctx, codec)
	if err != nil {
		return nil, doctext.Unanswered(ctx, err)
	}
	sums := make(map[blockPlace]string, len(reading.Source))
	table := ""
	for _, block := range reading.Source {
		if block.Type == "list_item" || table != "" && strings.HasPrefix(block.Path, table) {
			continue
		}
		if block.Type == "table" {
			table = block.Path + "."
		}
		place := placeOf(block.Type, block.From, block.To)
		if place == (blockPlace{}) {
			sums[place] = emptyBlock
		} else if node := block.Node(reading.Blocks); node != nil {
			sums[place] = pmdoc.BlockSum(node)
		}
	}
	return sums, nil
}

func (v VersionBlocks) codec() doctext.Codec {
	if v.Codec == nil {
		return doctext.Go()
	}
	return v.Codec
}

func (n versionNodes) places(ids []string) []blockPlace {
	at := make(map[string]int, len(ids))
	for index, id := range ids {
		at[id] = index
	}
	places := make([]blockPlace, len(ids))
	for position, block := range n.blocks {
		if index, listed := at[block.ID]; listed && n.node(position) {
			places[index] = placeOf(block.Type, block.From, block.To)
		}
	}
	return places
}
