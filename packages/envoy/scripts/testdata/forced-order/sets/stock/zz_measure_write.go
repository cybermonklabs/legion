package server

const measureSet = "stock"

/*lastSeqLocked
func (fs *fileStore) lastSeqLocked(subj string) (uint64, error) {
	return fs.last[subj], nil
}
lastSeqLocked*/

func (fs *fileStore) measureLastSeqLocked(subj, point string) (uint64, error) {
	measure(point)
	return fs.lastSeqLocked(subj)
}
