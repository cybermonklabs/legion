package server

const measureSet = "stock"

// lastSeqLocked as the fixture module declares it, which forced-order.sh compares with the copied
// module's own before it applies this set.
/*lastSeqLocked
func (fs *fileStore) lastSeqLocked(subj string) (uint64, error) {
	return fs.last[subj], nil
}
lastSeqLocked*/

func (fs *fileStore) measureLastSeqLocked(subj, point string) (uint64, error) {
	measure(point)
	return fs.lastSeqLocked(subj)
}
