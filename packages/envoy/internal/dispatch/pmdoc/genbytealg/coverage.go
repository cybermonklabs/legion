package genbytealg

var coverageLayout = map[string]string{
	"internal/coverage/defs.go": `package coverage
const NumCtrsOffset = 0
const PkgIdOffset = 1
const FuncIdOffset = 2
const FirstCtrOffset = 3
`,
	"internal/coverage/rtcov/rtcov.go": `package rtcov
type CovCounterBlob struct {
	Counters *uint32
	Len      uint64
}
func AddMeta(p unsafe.Pointer, dlen uint32, hash [16]byte, pkgpath string, pkgid int, cmode uint8, cgran uint8) uint32 {
	slot := len(Meta.List)
	Meta.List = append(Meta.List, CovMetaBlob{
		P:                  (*byte)(p),
		Len:                dlen,
		Hash:               hash,
		PkgPath:            pkgpath,
		PkgID:              pkgid,
		CounterMode:        cmode,
		CounterGranularity: cgran,
	})
	if pkgid != -1 {
		if Meta.PkgMap == nil {
			Meta.PkgMap = make(map[int]int)
		}
		if _, ok := Meta.PkgMap[pkgid]; ok {
			return 0
		}
		Meta.PkgMap[pkgid] = slot
	}
	return uint32(slot + 1)
}
`,
	"internal/coverage/cfile/emit.go": `package cfile
func getCovCounterList() []rtcov.CovCounterBlob
`,
}

func coverageOverlay(root string) (map[string][]byte, error) {
	for path, known := range coverageLayout {
		if _, _, _, err := readKnown(root, path, known); err != nil {
			return nil, err
		}
	}
	return map[string][]byte{
		"internal/coverage/cfile/pmdoc_counted.go": []byte(coverageCountedSource),
		"strings/pmdoc_counted.go":                 []byte(coverageEmptyLoopSource),
	}, nil
}

const coverageEmptyLoopSource = `package strings

import _ "unsafe"

//go:linkname pmdocCountedEmptyLoop
//go:noinline
func pmdocCountedEmptyLoop(s string) int {
	last := -1
	for last = range s {
	}
	return last
}
`

const coverageCountedSource = `package cfile

import (
	"fmt"
	"internal/coverage"
	"internal/coverage/decodemeta"
	"internal/coverage/rtcov"
	"unsafe"
)

type pmdocStatementPackage struct {
	counts  []int
	weights [][]uint32
}

// Preparation must finish before allocation and builtin measurement starts.
var (
	pmdocStatementPackages []pmdocStatementPackage
	pmdocStatementHardIDs  []int
	pmdocStatementSections [][]uint32
)

//go:linkname pmdocPrepareStatements
func pmdocPrepareStatements(selected []string) error {
	wanted := make(map[string]bool, len(selected))
	for _, path := range selected {
		if wanted[path] {
			return fmt.Errorf("the statement window names %s twice", path)
		}
		wanted[path] = true
	}
	packages := make([]pmdocStatementPackage, len(rtcov.Meta.List))
	found := make(map[string]bool, len(selected))
	for slot, meta := range rtcov.Meta.List {
		if meta.PkgPath == "internal/coverage/cfile" {
			return fmt.Errorf("the statement reader's own package is instrumented")
		}
		if found[meta.PkgPath] {
			return fmt.Errorf("%s registered its coverage metadata twice", meta.PkgPath)
		}
		found[meta.PkgPath] = true
		if wanted[meta.PkgPath] && (coverage.CounterMode(meta.CounterMode) != coverage.CtrModeCount || coverage.CounterGranularity(meta.CounterGranularity) != coverage.CtrGranularityPerBlock) {
			return fmt.Errorf("%s counts in mode %s and granularity %s, not count per block", meta.PkgPath,
				coverage.CounterMode(meta.CounterMode), coverage.CounterGranularity(meta.CounterGranularity))
		}
		decoder, err := decodemeta.NewCoverageMetaDataDecoder(unsafe.Slice(meta.P, int(meta.Len)), true)
		if err != nil {
			return fmt.Errorf("%s: %w", meta.PkgPath, err)
		}
		if decoder.PackagePath() != meta.PkgPath {
			return fmt.Errorf("%s registered the coverage metadata of %s", meta.PkgPath, decoder.PackagePath())
		}
		functions := make([][]uint32, decoder.NumFuncs())
		counts := make([]int, decoder.NumFuncs())
		var desc coverage.FuncDesc
		for id := range functions {
			if err := decoder.ReadFunc(uint32(id), &desc); err != nil {
				return fmt.Errorf("%s: %w", meta.PkgPath, err)
			}
			counts[id] = len(desc.Units)
			if wanted[meta.PkgPath] {
				// A text profile leaves out a unit with a parent.
				blocks := make([]uint32, len(desc.Units))
				for i, unit := range desc.Units {
					if unit.Parent == 0 {
						blocks[i] = max(unit.NxStmts, 1)
					}
				}
				functions[id] = blocks
			}
		}
		packages[slot] = pmdocStatementPackage{counts: counts, weights: functions}
	}
	for _, path := range selected {
		if !found[path] {
			return fmt.Errorf("%s registered no coverage metadata", path)
		}
	}
	highest := 0
	for id, slot := range rtcov.Meta.PkgMap {
		if id > -2 || slot < 0 || slot >= len(packages) {
			return fmt.Errorf("hard-coded coverage package ID %d names slot %d of %d", id, slot, len(packages))
		}
		highest = max(highest, -id)
	}
	hardIDs := make([]int, highest+1)
	for id, slot := range rtcov.Meta.PkgMap {
		hardIDs[-id] = slot + 1
	}
	var sections [][]uint32
	for _, blob := range getCovCounterList() {
		sections = append(sections, unsafe.Slice(blob.Counters, int(blob.Len)))
	}
	if len(sections) == 0 {
		return fmt.Errorf("the binary has no coverage counters")
	}
	pmdocStatementPackages, pmdocStatementHardIDs, pmdocStatementSections = packages, hardIDs, sections
	return nil
}

// Status codes defer formatting until outside the window: 1 section overrun, 2 package ID,
// 3 function metadata mismatch, 4 total overflow.
// A function's header is zero until its first call, which may occur inside the window.
// Retaining entire counter sections prevents preparation from omitting those functions.
// cfile is not instrumented; direct loads and integer loops do not count their own collection.
//
//go:linkname pmdocReadStatements
//go:nosplit
func pmdocReadStatements(begin bool) [3]uint64 {
	native := uint64(0)
	if begin {
		native = pmdocNativeGuardRead(true)
	}
	total := uint64(0)
	for _, counters := range pmdocStatementSections {
		for at := 0; at < len(counters); {
			n := int(counters[at+coverage.NumCtrsOffset])
			if n == 0 {
				at++
				continue
			}
			if n > len(counters)-at-coverage.FirstCtrOffset {
				return [3]uint64{0, 1, native}
			}
			id := int32(counters[at+coverage.PkgIdOffset])
			slot := int(id) - 1
			if id < 0 {
				index := -int(id)
				if index >= len(pmdocStatementHardIDs) {
					return [3]uint64{0, 2, native}
				}
				slot = pmdocStatementHardIDs[index] - 1
			}
			if slot < 0 || slot >= len(pmdocStatementPackages) {
				return [3]uint64{0, 2, native}
			}
			pkg := &pmdocStatementPackages[slot]
			function := int(counters[at+coverage.FuncIdOffset])
			if function >= len(pkg.counts) || pkg.counts[function] != n {
				return [3]uint64{0, 3, native}
			}
			if blocks := pkg.weights[function]; blocks != nil {
				for i := range n {
					work := uint64(counters[at+coverage.FirstCtrOffset+i]) * uint64(blocks[i])
					if work > ^uint64(0)-total {
						return [3]uint64{0, 4, native}
					}
					total += work
				}
			}
			at += coverage.FirstCtrOffset + n
		}
	}
	if !begin {
		native = pmdocNativeGuardRead(false)
	}
	return [3]uint64{total, 0, native}
}
`
