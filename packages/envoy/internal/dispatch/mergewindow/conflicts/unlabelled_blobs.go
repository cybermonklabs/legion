package conflicts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"strconv"
)

var (
	conflictLeftPrefix  = []byte("<<<<<<< ")
	conflictRightPrefix = []byte(">>>>>>> ")
	conflictBasePrefix  = []byte("||||||| ")
	conflictLeftMarker  = []byte("<<<<<<<")
	conflictRightMarker = []byte(">>>>>>>")
	conflictBaseMarker  = []byte("|||||||")
)

func stripConflictLabels(blob []byte) []byte {
	if !bytes.Contains(blob, conflictLeftPrefix) &&
		!bytes.Contains(blob, conflictRightPrefix) &&
		!bytes.Contains(blob, conflictBasePrefix) {
		return blob
	}
	var result bytes.Buffer
	result.Grow(len(blob))
	for len(blob) > 0 {
		line, rest, newline := bytes.Cut(blob, []byte{'\n'})
		switch {
		case bytes.HasPrefix(line, conflictLeftPrefix):
			line = conflictLeftMarker
		case bytes.HasPrefix(line, conflictRightPrefix):
			line = conflictRightMarker
		case bytes.HasPrefix(line, conflictBasePrefix):
			line = conflictBaseMarker
		}
		result.Write(line)
		if newline {
			result.WriteByte('\n')
		}
		blob = rest
	}
	return result.Bytes()
}

type catFileHasher struct {
	want   []string
	next   int
	buf    []byte
	hashes map[string][32]byte
	err    error
}

func newCatFileHasher(want []string) *catFileHasher {
	return &catFileHasher{want: want, hashes: make(map[string][32]byte, len(want))}
}

func (h *catFileHasher) Write(p []byte) (int, error) {
	if h.err != nil {
		return len(p), nil
	}
	h.buf = append(h.buf, p...)
	consumed := 0
	for h.err == nil {
		n := h.object(h.buf[consumed:])
		if n == 0 {
			break
		}
		consumed += n
	}
	if consumed > 0 {
		h.buf = append([]byte(nil), h.buf[consumed:]...)
	}
	return len(p), nil
}

func (h *catFileHasher) object(b []byte) int {
	header, afterHeader, ok := bytes.Cut(b, []byte{'\n'})
	if !ok {
		return 0
	}
	if h.next == len(h.want) {
		h.err = fmt.Errorf("git cat-file --batch returned unexpected trailing bytes")
		return 0
	}
	fields := bytes.Fields(header)
	if len(fields) == 2 && string(fields[1]) == "missing" {
		h.err = fmt.Errorf("git cat-file --batch reported a missing blob")
		return 0
	}
	if len(fields) != 3 {
		h.err = fmt.Errorf("git cat-file --batch returned an unread header")
		return 0
	}
	gotOID := string(fields[0])
	kind := string(fields[1])
	size, err := strconv.ParseInt(string(fields[2]), 10, 64)
	if err != nil || size < 0 {
		h.err = fmt.Errorf("git cat-file --batch returned an unread object size")
		return 0
	}
	if gotOID != h.want[h.next] {
		h.err = fmt.Errorf("git cat-file --batch returned an unexpected object")
		return 0
	}
	if kind != "blob" {
		h.err = fmt.Errorf("git cat-file --batch returned non-blob object type %q", kind)
		return 0
	}
	if size >= int64(len(afterHeader)) {
		return 0
	}
	if afterHeader[size] != '\n' {
		h.err = fmt.Errorf("git cat-file --batch missing trailing newline after blob")
		return 0
	}
	h.hashes[gotOID] = sha256.Sum256(stripConflictLabels(afterHeader[:size]))
	h.next++
	return len(header) + 1 + int(size) + 1
}

func (h *catFileHasher) result() (map[string][32]byte, error) {
	switch {
	case h.err != nil:
		return nil, h.err
	case h.next < len(h.want) && !bytes.Contains(h.buf, []byte{'\n'}):
		return nil, fmt.Errorf("git cat-file --batch output truncated")
	case h.next < len(h.want):
		return nil, fmt.Errorf("git cat-file --batch output truncated reading blob")
	case len(h.buf) != 0:
		return nil, fmt.Errorf("git cat-file --batch returned unexpected trailing bytes")
	}
	return h.hashes, nil
}

func (r *repository) unlabelledBlobHashes(ctx context.Context, g *gitRunner, oids []string) (map[string][32]byte, error) {
	hashes, missing := r.unlabelledHashes.lookupBatch(oids)
	if len(missing) == 0 {
		return hashes, nil
	}
	var stdin bytes.Buffer
	for _, oid := range missing {
		stdin.WriteString(oid)
		stdin.WriteByte('\n')
	}
	hasher := newCatFileHasher(missing)
	if err := g.runTo(ctx, stdin.Bytes(), hasher, "cat-file", "--batch"); err != nil {
		return nil, err
	}
	fetched, err := hasher.result()
	if err != nil {
		return nil, err
	}
	r.unlabelledHashes.putBatch(fetched)
	maps.Copy(hashes, fetched)
	return hashes, nil
}
