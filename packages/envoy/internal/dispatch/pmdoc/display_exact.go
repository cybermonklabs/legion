package pmdoc

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/bytelru"
)

func DisplayExact(sum [32]byte, markdown string) bool {
	if markdown == "" {
		return true
	}
	if exact, held := HeldDisplayExact(sum); held {
		return exact
	}
	verdict := displayExactNo
	if _, err := parseUnstamped(lineending.ToLF(markdown), NewWriteBudget()); err == nil {
		verdict = displayExactYes
	}
	displayExactCache.PutSize(sum, verdict, displayExactEntryBytes)
	return verdict[0] == displayExactYes[0]
}

func HeldDisplayExact(sum [32]byte) (exact, held bool) {
	verdict, held := displayExactCache.Get(sum)
	return held && verdict[0] == displayExactYes[0], held
}

var (
	displayExactYes = []byte{1}
	displayExactNo  = []byte{0}
)

const displayExactEntryBytes = 128

const displayExactCacheBytes = 1 << 20

var displayExactCache = bytelru.New[[32]byte, []byte](displayExactCacheBytes)
