package cijobs

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Each answer is a gzip member containing one padded tar entry, without an end marker.
// Concatenated members decompress to one tar stream, so a closed batch can be appended
// without recompressing its predecessors. Only a closed part receives the tar end marker.
func compressedAnswer(a Answer) ([]byte, error) {
	var body bytes.Buffer
	if err := EncodeAnswer(&body, a); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	g := gzip.NewWriter(&out)
	t := tar.NewWriter(g)
	if err := t.WriteHeader(&tar.Header{Name: fmt.Sprintf("%020d.json", a.Seq), Mode: 0600, Size: int64(body.Len())}); err != nil {
		return nil, err
	}
	if _, err := body.WriteTo(t); err != nil {
		return nil, err
	}
	if err := t.Flush(); err != nil {
		return nil, err
	}
	if err := g.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

var partEnd = func() []byte {
	var b bytes.Buffer
	g := gzip.NewWriter(&b)
	_, _ = g.Write(make([]byte, 1024))
	_ = g.Close()
	return b.Bytes()
}()

func appendSynced(path string, b []byte, offset int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() < offset {
		return errors.New("raw part is shorter than its saved frontier")
	}
	if err = f.Truncate(offset); err != nil {
		return err
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	return f.Sync()
}
func (e *Engine) appendAnswer(ctx context.Context, o Options, s *State, a Answer) error {
	writer := answerParts{dir: o.Dir, prefix: s.partPrefix(), parts: &s.Parts, open: &s.OpenPart, rollover: func() error {
		return e.closePart(ctx, o, s)
	}}
	return writer.append(a)
}
func partDigest(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}
func (e *Engine) closePart(ctx context.Context, o Options, s *State) error {
	if s.OpenPart != nil {
		p := *s.OpenPart
		open := filepath.Join(o.Dir, p.Name+".open")
		path := filepath.Join(o.Dir, p.Name)
		if _, err := os.Stat(open); err == nil {
			if err = appendSynced(open, partEnd, p.Size); err != nil {
				return err
			}
			if err = os.Rename(open, path); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if info, err := os.Stat(path); err != nil || info.Size() != p.Size+int64(len(partEnd)) {
			return errors.New("closed raw part does not match its unsaved close frontier")
		}
		size, hash, err := partDigest(path)
		if err != nil {
			return err
		}
		p.Size = size
		p.SHA256 = hash
		if size > MaxPartBytes {
			return errors.New("closed part exceeds 25 MiB")
		}
		s.Parts = append(s.Parts, p)
		s.OpenPart = nil
	}
	s.CheckpointPending = true
	if err := e.saveState(o, s); err != nil {
		return err
	}
	return atomicJSON(filepath.Join(o.Dir, s.fileName()+".checkpoint"), s)
}
func (e *Engine) uploadCheckpoint(ctx context.Context, o Options, s *State) error {
	if e.Uploader == nil {
		return errors.New("set a Dispatch uploader")
	}
	for i := range s.Parts {
		p := &s.Parts[i]
		if p.Uploaded {
			continue
		}
		if err := verifyPart(o.Dir, *p); err != nil {
			return err
		}
		if err := e.Uploader.Put(ctx, p.Name, filepath.Join(o.Dir, p.Name), false); err != nil {
			return err
		}
		p.Uploaded = true
		if err := e.saveState(o, s); err != nil {
			return err
		}
	}
	if !s.CheckpointPending {
		return nil
	}
	path := filepath.Join(o.Dir, StateName(s.Installation)+".checkpoint")
	checkpoint, err := LoadState(path)
	if errors.Is(err, os.ErrNotExist) {
		// Older local states did not save close snapshots. Wait for a close or flush.
		return nil
	}
	if err != nil {
		return err
	}
	if checkpoint.Installation != s.Installation || checkpoint.Version != s.Version || checkpoint.OpenPart != nil || len(checkpoint.Parts) > len(s.Parts) {
		return errors.New("checkpoint does not match the closed answer frontier")
	}
	for i := range checkpoint.Parts {
		p, local := &checkpoint.Parts[i], s.Parts[i]
		if !local.Uploaded || p.Name != local.Name || p.Size != local.Size || p.SHA256 != local.SHA256 || p.First != local.First || p.Last != local.Last {
			return errors.New("checkpoint names a part outside the uploaded frontier")
		}
		p.Uploaded = true
	}
	if len(checkpoint.Parts) == 0 && checkpoint.Seq != 0 || len(checkpoint.Parts) > 0 && checkpoint.Seq != checkpoint.Parts[len(checkpoint.Parts)-1].Last {
		return errors.New("checkpoint cursor extends the uploaded answer frontier")
	}
	checkpoint.CheckpointPending = false
	if err := atomicJSON(path, &checkpoint); err != nil {
		return err
	}
	if err := e.Uploader.Put(ctx, StateName(s.Installation), path, true); err != nil {
		return err
	}
	s.CheckpointPending = false
	return e.saveState(o, s)
}
func verifyPart(dir string, p Part) error {
	if filepath.Base(p.Name) != p.Name || p.Name == "." {
		return errors.New("invalid part name")
	}
	if p.Size < 0 || p.Size > MaxPartBytes || p.SHA256 == "" {
		return errors.New("invalid part size or sha256")
	}
	n, sum, err := partDigest(filepath.Join(dir, p.Name))
	if err != nil {
		return err
	}
	if n != p.Size || sum != p.SHA256 {
		return fmt.Errorf("part %s size or sha256 differs from the checkpoint", p.Name)
	}
	return nil
}
func atomicJSON(path string, v any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ci-save-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		err = json.NewEncoder(f).Encode(v)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// atomicStreamedJSON writes v as atomicJSON does, byte for byte: encoding/json's own options and
// its trailing newline, to a temporary file synced and renamed into place. Its encoder writes to
// the file through a buffer as it goes, where atomicJSON's builds the whole document in memory
// first, so it suits a value whose document runs to hundreds of megabytes, such as a paused
// stream pass's progress with its compressed records as base64.
func atomicStreamedJSON(path string, v any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ci-save-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		w := bufio.NewWriterSize(f, 1<<20)
		err = jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1())
		if err == nil {
			err = w.WriteByte('\n')
		}
		if err == nil {
			err = w.Flush()
		}
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func walkRawPart(path string, visit func(Answer) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	g, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer g.Close()
	reader := tar.NewReader(g)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			return errors.New("raw part has a non-record tar entry")
		}
		var answer Answer
		if err = json.NewDecoder(reader).Decode(&answer); err != nil {
			return err
		}
		if err = visit(answer); err != nil {
			return err
		}
	}
}
