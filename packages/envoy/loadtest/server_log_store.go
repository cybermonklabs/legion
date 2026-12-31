package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	serverLogSuffix     = ".log"
	serverLogReaders    = "readers"
	serverLogReaderNew  = "new-"
	serverLogReaderLive = "reader-"
	serverLogRunning    = "running"
	serverLogEnded      = "ended"
	serverLogWasRead    = "read"
	serverLogStopped    = "stopped-"
	serverLogStopDisk   = "disk"
	serverLogStopLimit  = "limit"
	serverLogStopForm   = "form"
	serverLogStopOut    = "output"
	serverLogStopStuck  = "stuck"
)

const serverLogReaderSilent = 2 * time.Minute

var serverLogStops = map[string]string{
	serverLogStopDisk:  "the server's log could not be written",
	serverLogStopLimit: "the server's log reached its limit before it was read",
	serverLogStopForm:  "the server wrote a request line in a form that this program does not know",
	serverLogStopOut:   "the container's output could not be written",
	serverLogStopStuck: "neither the server's log nor the container's output took a line for too long",
}

type serverLogStop struct {
	word  string
	cause error
}

func (s *serverLogStop) Error() string {
	if s.cause != nil {
		return serverLogStops[s.word] + " (" + s.cause.Error() + ")"
	}
	return serverLogStops[s.word]
}

func (s *serverLogStop) Unwrap() error { return s.cause }

type serverLogSegment struct {
	path        string
	start, size int64
}

func (s serverLogSegment) end() int64 { return s.start + s.size }

func serverLogLives(root string) ([]int64, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var lives []int64
	for _, entry := range entries {
		if start, err := strconv.ParseInt(entry.Name(), 10, 64); err == nil && entry.IsDir() {
			lives = append(lives, start)
		}
	}
	slices.Sort(lives)
	return lives, nil
}

func serverLogLife(root string, start int64) string {
	return filepath.Join(root, strconv.FormatInt(start, 10))
}

func serverLogSegments(life string) ([]serverLogSegment, error) {
	entries, err := os.ReadDir(life)
	if err != nil {
		return nil, err
	}
	var segments []serverLogSegment
	for _, entry := range entries {
		digits, ok := strings.CutSuffix(entry.Name(), serverLogSuffix)
		if !ok {
			continue
		}
		start, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the server's log holds a file of another name: %w", err)
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		segments = append(segments, serverLogSegment{path: filepath.Join(life, entry.Name()), start: start, size: info.Size()})
	}
	slices.SortFunc(segments, func(a, b serverLogSegment) int { return cmp.Compare(a.start, b.start) })
	return segments, nil
}

func serverLogStopOf(life string) *serverLogStop {
	for _, word := range sortedKeys(serverLogStops) {
		if _, err := os.Stat(filepath.Join(life, serverLogStopped+word)); err == nil {
			return &serverLogStop{word: word}
		}
	}
	return nil
}

type serverLogStore struct {
	root, life          string
	start               int64
	segmentBytes, limit int64
	create              func(string) (*os.File, error)
	file                *os.File
	segments            []serverLogSegment
	earlier             []serverLogSegment
	held                int64
	lines, bytes        int64
}

func createServerLogFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

func openServerLogStore(root string, now time.Time, segmentBytes, limit int64, create func(string) (*os.File, error)) (*serverLogStore, error) {
	lives, err := serverLogLives(root)
	if err != nil {
		return nil, err
	}
	s := &serverLogStore{root: root, start: now.Unix(), segmentBytes: segmentBytes, limit: limit, create: create}
	for i, start := range lives {
		life := serverLogLife(root, start)
		if stop := serverLogStopOf(life); stop != nil {
			return nil, stop
		}
		if i < len(lives)-1 {
			if err := os.RemoveAll(life); err != nil {
				return nil, err
			}
			continue
		}
		s.start = max(s.start, start+1)
		if s.earlier, err = serverLogSegments(life); err != nil {
			return nil, err
		}
		for _, segment := range s.earlier {
			s.held += segment.size
		}
	}
	s.life = serverLogLife(root, s.start)
	if err := os.MkdirAll(filepath.Join(s.life, serverLogReaders), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(s.life, serverLogRunning), nil, 0o600); err != nil {
		return nil, err
	}
	return s, s.next()
}

func (s *serverLogStore) next() error {
	if s.file != nil {
		if err := s.file.Close(); err != nil {
			return err
		}
		s.file = nil
	}
	path := filepath.Join(s.life, fmt.Sprintf("%020d%s", s.bytes, serverLogSuffix))
	file, err := s.create(path)
	if err != nil {
		return err
	}
	s.file = file
	s.segments = append(s.segments, serverLogSegment{path: path, start: s.bytes})
	return nil
}

func (s *serverLogStore) append(b []byte) error {
	for len(b) > 0 {
		part := b
		if left := s.segmentBytes - s.segments[len(s.segments)-1].size; int64(len(part)) > left {
			from := int(max(left-1, 0))
			if end := bytes.IndexByte(part[from:], '\n'); end >= 0 {
				part = part[:from+end+1]
			}
		}
		if err := s.makeRoom(int64(len(part))); err != nil {
			return err
		}
		n, err := s.file.Write(part)
		current := &s.segments[len(s.segments)-1]
		current.size += int64(n)
		s.bytes += int64(n)
		s.held += int64(n)
		s.lines += int64(bytes.Count(part[:n], []byte{'\n'}))
		if err != nil {
			return &serverLogStop{word: serverLogStopDisk, cause: err}
		}
		b = b[len(part):]
		if current.size >= s.segmentBytes && part[len(part)-1] == '\n' {
			if err := s.next(); err != nil {
				return &serverLogStop{word: serverLogStopDisk, cause: err}
			}
		}
	}
	return nil
}

func (s *serverLogStore) makeRoom(n int64) error {
	if s.held+n <= s.limit {
		return nil
	}
	for len(s.earlier) > 0 && s.held+n > s.limit {
		if err := os.Remove(s.earlier[0].path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &serverLogStop{word: serverLogStopDisk, cause: err}
		}
		s.held -= s.earlier[0].size
		s.earlier = s.earlier[1:]
	}
	if s.held+n <= s.limit {
		return nil
	}
	_, err := liveServerLogReaders(s.life)
	readers := []int64(nil)
	if err != nil {
		return &serverLogStop{word: serverLogStopDisk, cause: err}
	}
	for s.held+n > s.limit {
		if len(s.segments) < 3 || slices.ContainsFunc(readers, func(at int64) bool { return at < s.segments[1].end() }) {
			return &serverLogStop{word: serverLogStopLimit}
		}
		if err := os.Remove(s.segments[1].path); err != nil {
			return &serverLogStop{word: serverLogStopDisk, cause: err}
		}
		s.held -= s.segments[1].size
		s.segments = slices.Delete(s.segments, 1, 2)
	}
	return nil
}

func (s *serverLogStore) stop(word string) error {
	return os.Rename(filepath.Join(s.life, serverLogRunning), filepath.Join(s.life, serverLogStopped+word))
}

func (s *serverLogStore) end() error {
	if err := s.file.Close(); err != nil {
		return err
	}
	return os.Rename(filepath.Join(s.life, serverLogRunning), filepath.Join(s.life, serverLogEnded))
}

type serverLogReader struct {
	life, path string
	mark       *os.File
}

func openServerLogReader(life string, at int64) (*serverLogReader, error) {
	dir := filepath.Join(life, serverLogReaders)
	mark, err := os.CreateTemp(dir, serverLogReaderNew+"*")
	if err != nil {
		return nil, err
	}
	r := &serverLogReader{life: life, mark: mark, path: mark.Name()}
	if err := errors.Join(syscall.Flock(int(mark.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), r.at(at)); err != nil {
		return nil, errors.Join(err, r.close())
	}
	path := filepath.Join(dir, serverLogReaderLive+strings.TrimPrefix(filepath.Base(r.path), serverLogReaderNew))
	if err := os.Rename(r.path, path); err != nil {
		return nil, errors.Join(err, r.close())
	}
	r.path = path
	return r, nil
}

func (r *serverLogReader) at(position int64) error {
	_, err := r.mark.WriteAt(fmt.Appendf(nil, "%020d", position), 0)
	return err
}

func (r *serverLogReader) close() error {
	return errors.Join(os.Remove(r.path), r.mark.Close())
}

func liveServerLogReaders(life string) ([]int64, error) {
	dir := filepath.Join(life, serverLogReaders)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var live []int64
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), serverLogReaderLive) {
			continue
		}
		at, alive, err := serverLogReaderAt(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if alive {
			live = append(live, at)
		}
	}
	return live, nil
}

func serverLogReaderAt(path string) (at int64, alive bool, err error) {
	mark, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = mark.Close() }()
	err = syscall.Flock(int(mark.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
		return 0, false, nil
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return 0, false, err
	}
	info, err := mark.Stat()
	if err != nil {
		return 0, false, err
	}
	if time.Since(info.ModTime()) > serverLogReaderSilent {
		return 0, false, nil
	}
	b, err := io.ReadAll(mark)
	if err != nil {
		return 0, false, err
	}
	at, err = strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0, true, nil
	}
	return at, true, nil
}
