package program

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"weak"
)

type packageWire Package

type packageRecord struct {
	payload []byte
	value   packageWire
}

type packageRecordCleanup struct {
	digest [sha256.Size]byte
	entry  weak.Pointer[packageRecord]
}

var packageRecords = struct {
	sync.Mutex
	values map[[sha256.Size]byte][]weak.Pointer[packageRecord]
}{values: make(map[[sha256.Size]byte][]weak.Pointer[packageRecord])}

// GobEncode encodes every package field; decoded facts and their nested records must remain immutable.
func (pkg *Package) GobEncode() ([]byte, error) {
	if pkg.encoding != nil {
		return bytes.Clone(pkg.encoding.payload), nil
	}
	var output bytes.Buffer
	output.WriteByte(1)
	stream, err := zlib.NewWriterLevel(&output, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	if err := gob.NewEncoder(stream).Encode((*packageWire)(pkg)); err != nil {
		stream.Close()
		return nil, err
	}
	if err := stream.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

// GobDecode validates a complete package before replacing the destination with immutable fact records.
func (pkg *Package) GobDecode(data []byte) error {
	if len(data) == 0 || data[0] != 1 {
		return fmt.Errorf("package encoding has an invalid version")
	}
	digest := sha256.Sum256(data)
	packageRecords.Lock()
	defer packageRecords.Unlock()
	entries := packageRecords.values[digest]
	live := entries[:0]
	var matched *packageRecord
	for _, entry := range entries {
		record := entry.Value()
		if record == nil {
			continue
		}
		live = append(live, entry)
		if matched == nil && bytes.Equal(record.payload, data) {
			matched = record
		}
	}
	clear(entries[len(live):])
	if len(live) == 0 {
		delete(packageRecords.values, digest)
	} else {
		packageRecords.values[digest] = live
	}
	if matched != nil {
		*pkg = Package(matched.value)
		pkg.encoding = matched
		return nil
	}
	input := bytes.NewReader(data[1:])
	stream, err := zlib.NewReader(input)
	if err != nil {
		return err
	}
	reader := bufio.NewReader(stream)
	scanErr := validateGob(reader, true)
	closeErr := stream.Close()
	if scanErr != nil {
		return scanErr
	}
	if closeErr != nil {
		return closeErr
	}
	if input.Len() != 0 {
		return fmt.Errorf("package encoding has trailing compressed data")
	}
	input.Reset(data[1:])
	if err := stream.(zlib.Resetter).Reset(input, nil); err != nil {
		return err
	}
	defer stream.Close()
	reader.Reset(stream)
	record := new(packageRecord)
	if err := gob.NewDecoder(reader).Decode(&record.value); err != nil {
		return err
	}
	record.payload = bytes.Clone(data)
	entry := weak.Make(record)
	packageRecords.values[digest] = append(live, entry)
	runtime.AddCleanup(record, removePackageRecord, packageRecordCleanup{digest: digest, entry: entry})
	*pkg = Package(record.value)
	pkg.encoding = record
	return nil
}

func removePackageRecord(expired packageRecordCleanup) {
	packageRecords.Lock()
	defer packageRecords.Unlock()
	entries := packageRecords.values[expired.digest]
	for index, entry := range entries {
		if entry != expired.entry {
			continue
		}
		entries = slices.Delete(entries, index, index+1)
		if len(entries) == 0 {
			delete(packageRecords.values, expired.digest)
		} else {
			packageRecords.values[expired.digest] = entries
		}
		return
	}
}
