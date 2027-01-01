package pmdoc

import "unsafe"

//go:linkname stdCountedStart runtime.pmdocCountedStart
func stdCountedStart()

// The counts come back by value: a pointer through these function variables would move the
// caller's array to the heap inside the measured window, which the bytes allocated would count.
//
//go:linkname stdCountedRead runtime.pmdocCountedRead
func stdCountedRead() [7]uint64

//go:linkname stdCountedStop runtime.pmdocCountedStop
func stdCountedStop() [7]uint64

//go:linkname stdStatementsPrepare internal/coverage/cfile.pmdocPrepareStatements
func stdStatementsPrepare(selected []string) error

//go:linkname stdStatementsRead internal/coverage/cfile.pmdocReadStatements
func stdStatementsRead(begin bool) [3]uint64

//go:linkname stdNativePrepare internal/coverage/cfile.pmdocNativeGuardPrepare
func stdNativePrepare(expected []string) error

//go:linkname stdNativeName internal/coverage/cfile.pmdocNativeGuardName
func stdNativeName(id uint64) string

//go:linkname stdForceCodecComparison internal/runtime/maps.pmdocForceCodecComparison
func stdForceCodecComparison(table unsafe.Pointer, forceText bool)

func init() {
	countedForceCodecComparison = stdForceCodecComparison
	countedBuiltinStart = stdCountedStart
	countedBuiltinRead = stdCountedRead
	countedBuiltinStop = stdCountedStop
	countedStatementsPrepare = stdStatementsPrepare
	countedStatementsRead = stdStatementsRead
	countedNativePrepare = stdNativePrepare
	countedNativeName = stdNativeName
}
