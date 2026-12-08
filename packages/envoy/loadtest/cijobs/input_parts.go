package cijobs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// answerParts appends the same bounded gzip/tar records for collection, population and census.
// Input-command manifests keep their own cursor and retain older single-answer parts unchanged.
type answerParts struct {
	dir, prefix string
	parts       *[]Part
	open        **Part
	rollover    func() error
}

func (w answerParts) restore() error {
	for _, p := range *w.parts {
		if err := verifyPart(w.dir, p); err != nil {
			return err
		}
	}
	if p := *w.open; p != nil {
		if filepath.Base(p.Name) != p.Name {
			return errors.New("invalid open input part name")
		}
		path := filepath.Join(w.dir, p.Name+".open")
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			// A close can reach disk before its manifest. Restore the saved open frontier.
			if err = os.Rename(filepath.Join(w.dir, p.Name), path); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Size() < p.Size {
			return errors.New("open input part is shorter than its saved frontier")
		}
		return os.Truncate(path, p.Size)
	}
	return nil
}
func (w answerParts) append(a Answer) error {
	b, err := compressedAnswer(a)
	if err != nil {
		return err
	}
	if int64(len(b)+len(partEnd)) > MaxPartBytes {
		return fmt.Errorf("answer %d exceeds the %d-byte part bound", a.Seq, MaxPartBytes)
	}
	if p := *w.open; p != nil && p.Size+int64(len(b)+len(partEnd)) > MaxPartBytes {
		closePart := w.close
		if w.rollover != nil {
			closePart = w.rollover
		}
		if err = closePart(); err != nil {
			return err
		}
	}
	if *w.open == nil {
		*w.open = &Part{Name: fmt.Sprintf("%s-%05d.tar.gz", w.prefix, len(*w.parts)+1), First: a.Seq}
	}
	p := *w.open
	if err = appendSynced(filepath.Join(w.dir, p.Name+".open"), b, p.Size); err != nil {
		return err
	}
	p.Size += int64(len(b))
	p.Last = a.Seq
	return nil
}
func (w answerParts) close() error {
	if *w.open == nil {
		return nil
	}
	p := **w.open
	open, path := filepath.Join(w.dir, p.Name+".open"), filepath.Join(w.dir, p.Name)
	if _, err := os.Stat(open); err == nil {
		if err = appendSynced(open, partEnd, p.Size); err != nil {
			return err
		}
		if err = os.Rename(open, path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	size, hash, err := partDigest(path)
	if err != nil {
		return err
	}
	if size != p.Size+int64(len(partEnd)) || size > MaxPartBytes {
		return errors.New("closed input part differs from its saved close frontier or exceeds 25 MiB")
	}
	p.Size = size
	p.SHA256 = hash
	*w.parts = append(*w.parts, p)
	*w.open = nil
	return nil
}
func (w answerParts) closeAtThreshold() error {
	if p := *w.open; p != nil && p.Size >= DefaultPartBytes {
		return w.close()
	}
	return nil
}
