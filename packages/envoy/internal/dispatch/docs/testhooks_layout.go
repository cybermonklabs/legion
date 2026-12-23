package docs

import (
	"context"
	"encoding/json"
	"unsafe"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// LayoutFlagsForTest reports the transaction-reader flag of each resident top-level block.
func (s *Service) LayoutFlagsForTest(artifactID string) []byte {
	flags := map[string]bool{}
	if s.srv.GetDoc(artifactID) == nil {
		if err := s.warmLiveDocument(context.Background(), artifactID); err != nil {
			panic("dispatch: load the layout's reader flags: " + err.Error())
		}
	}
	live := s.srv.GetDoc(artifactID)
	room := s.renderingOf(live)
	if live != nil && room != nil {
		live.View(func(*crdt.ApplyView) {
			if room.rendering != nil {
				for _, index := range room.rendering.layout.TransactionReaderFlagsForTest() {
					flags[room.blocks[index].id] = true
				}
				return
			}
			// A schema-refused document may have no rendering. Its live-reader flags still
			// stand on the room's block records, from the same load or commit.
			for _, block := range room.blocks {
				if block.refusesTransaction() != nil {
					flags[block.id] = true
				}
			}
		})
	}
	return encodeLayoutForTest(flags)
}

// LayoutAddedBytesForTest reports the layout's added record storage and the room's re-read
// cache. Slice capacities and retained payloads are counted, not allocator rounding or map slack.
func (s *Service) LayoutAddedBytesForTest(artifactID string) []byte {
	blocks, parts := (*pmdoc.Layout)(nil).AddedBytesForTest()
	live := s.srv.GetDoc(artifactID)
	room := s.renderingOf(live)
	if live != nil && room != nil {
		live.View(func(*crdt.ApplyView) {
			if room.rendering != nil {
				blocks, parts = room.rendering.layout.AddedBytesForTest()
			}
		})
		parts["re-read cache"] = room.reread.addedBytesForTest()
	}
	bytes := 0
	for _, size := range parts {
		bytes += size
	}
	return encodeLayoutForTest(struct {
		Blocks int            `json:"blocks"`
		Bytes  int            `json:"bytes"`
		Parts  map[string]int `json:"parts"`
	}{blocks, bytes, parts})
}

func (c *rereadCache) addedBytesForTest() int {
	c.mu.Lock()
	latest, approved := c.latest, c.approved
	c.mu.Unlock()
	bytes := int(unsafe.Sizeof(*c))
	for index, entry := range []*rereadEntry{latest, approved} {
		if entry == nil || index == 1 && entry == latest {
			continue
		}
		bytes += int(unsafe.Sizeof(*entry)) + len(entry.text) + cap(entry.offsets)*int(unsafe.Sizeof(pmdoc.BlockOffset{}))
		_, parts := entry.layout.AddedBytesForTest()
		for _, size := range parts {
			bytes += size
		}
		typedData := make(map[*byte]struct{}, len(entry.typed))
		for key := range entry.typed {
			bytes += int(unsafe.Sizeof(key)) + len(key)
			typedData[unsafe.StringData(key)] = struct{}{}
		}
		// A check's id is its typed block's id too, read off the same node, so the bytes they
		// share are counted once.
		for key, marks := range entry.checkMarks {
			bytes += int(unsafe.Sizeof(key)) + int(unsafe.Sizeof(marks))
			if _, shared := typedData[unsafe.StringData(key)]; !shared {
				bytes += len(key)
			}
		}
		for key := range entry.closing {
			bytes += int(unsafe.Sizeof(key)) + len(key) + 1
		}
	}
	return bytes
}

// AskWordingDigestForTest reads the production wording metadata used by copied-ask matching.
// Reflection lets job.sh copy the parity tests into checkouts without this method.
func (s *Service) AskWordingDigestForTest(wording []byte) []byte {
	var decoded model.AskEditPrevious
	if err := json.Unmarshal(wording, &decoded); err != nil {
		return nil
	}
	wordingFacts := canonicalAskWording(decoded)
	return wordingFacts.Digest[:]
}

func encodeLayoutForTest(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic("dispatch: encode the layout observation: " + err.Error())
	}
	return encoded
}
