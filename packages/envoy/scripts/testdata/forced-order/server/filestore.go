package server

import "errors"

var errNotFound = errors.New("no message found")

type fileStore struct {
	last map[string]uint64
}

func (fs *fileStore) lastSeqLocked(subj string) (uint64, error) {
	return fs.last[subj], nil
}

// LoadLastSeq answers subject's last sequence.
func (fs *fileStore) LoadLastSeq(subject string) (uint64, error) {
	seq, _ := fs.lastSeqLocked(subject)
	if seq == 0 {
		return 0, errNotFound
	}
	return seq, nil
}
