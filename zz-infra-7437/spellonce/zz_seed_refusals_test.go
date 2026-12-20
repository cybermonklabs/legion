package pmdoc

// Throwaway for INFRA-7437: which export versions a write's parse (ParseForWrite) refuses, and the
// refusal's category, the pmdoc sentinels it wraps. Never committed. It prints ids, sentinel names
// and counts, never a document's text or an error's words.

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestZZSeedRefusals(t *testing.T) {
	file, err := os.Open(os.Getenv("ZZ_EXPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	sentinels := map[string]error{
		"ErrAttributeValue": ErrAttributeValue, "ErrBlockHTML": ErrBlockHTML, "ErrBlockPointer": ErrBlockPointer,
		"ErrHoldsNoBlocks": ErrHoldsNoBlocks, "ErrListItemContent": ErrListItemContent, "ErrMarkNotAllowed": ErrMarkNotAllowed,
		"ErrMisreadRendering": ErrMisreadRendering, "ErrPanic": ErrPanic, "ErrRenderingRefused": ErrRenderingRefused,
		"ErrSchema": ErrSchema, "ErrTablePadding": ErrTablePadding, "ErrTableWidth": ErrTableWidth,
		"ErrTooManyElements": ErrTooManyElements, "ErrUnknownBlockType": ErrUnknownBlockType, "ErrUnknownElement": ErrUnknownElement,
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	versions, refused := 0, 0
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		versions++
		if _, err := ParseForWrite(record.MD, nil); err != nil {
			refused++
			var names []string
			for name, sentinel := range sentinels {
				if errors.Is(err, sentinel) {
					names = append(names, name)
				}
			}
			_, readErr := ParseRendering(record.MD)
			fmt.Printf("ZZREFUSED %s bytes=%d sentinels=[%s] type=%T renderingReads=%v\n", record.ID, len(record.MD), strings.Join(names, ","), errors.Unwrap(err), readErr == nil)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ZZSEEDS versions=%d refused=%d\n", versions, refused)
}
