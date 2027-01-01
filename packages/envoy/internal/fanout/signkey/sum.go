package signkey

import (
	"encoding/binary"
	"fmt"
	"hash/crc64"
)

var sumTable = crc64.MakeTable(crc64.ECMA)

// Sum is the checksum of a stretch of the log that a slice's place holds as look_sum. Whoever forms it
// gives it every message of the stretch in the order of the numbers. Its zero value is the sum of none.
type Sum uint64

// With is the sum of the stretch and of the message above it: its number, and when the log stored it, in
// nanoseconds since 1970, of which whole milliseconds count.
func (s Sum) With(seq uint64, storedAt int64) Sum {
	var message [16]byte
	binary.BigEndian.PutUint64(message[:8], seq)
	binary.BigEndian.PutUint64(message[8:], uint64(storedAt/1e6))
	return Sum(crc64.Update(uint64(s), sumTable, message[:]))
}

// String is the sum as a place and a note hold it.
func (s Sum) String() string { return fmt.Sprintf("%016x", uint64(s)) }
