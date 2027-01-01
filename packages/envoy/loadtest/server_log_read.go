package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	serverLogReadStopped = 3
	serverLogReadDropped = 4
	serverLogReadEnded   = 5
	serverLogPoll        = 100 * time.Millisecond
	serverLogLineFrom    = "0001-01-01T00:00:00Z"
)

type serverLogReadOptions struct {
	dir        string
	since      time.Time
	from       int64
	tail       int64
	limitBytes int64
	follow     bool
	timestamps bool
	positions  bool
}

func runServerLogRead(args []string) error {
	var o serverLogReadOptions
	fs := newCommandFlagSet("server-log-read", "-dir <dir> [-since-time <t> | -from <position> | -tail <n>] [-limit-bytes <n>] [-follow] [-positions] [-timestamps]",
		"Prints the log that loadgen server-log keeps in -dir, of the server's newest start, as the server wrote it.\n"+
			"With -follow it goes on to the server's end and exits "+strconv.Itoa(serverLogReadEnded)+" there, since kubectl exec gives 0 for a dropped\n"+
			"connection too. It exits "+strconv.Itoa(serverLogReadStopped)+" where loadgen server-log stopped the server, and\n"+
			strconv.Itoa(serverLogReadDropped)+" where a part of the log that it was asked for is no longer held; standard error says which.")
	fs.StringVar(&o.dir, "dir", "", "the directory that loadgen server-log was given (required)")
	since := fs.String("since-time", "", "begin at the first line of this time or later, RFC3339; a line that has no time has the one before's")
	fs.Int64Var(&o.from, "from", -1, "begin at this position, as -positions prints it")
	fs.Int64Var(&o.tail, "tail", -1, "begin this many lines before the end")
	fs.Int64Var(&o.limitBytes, "limit-bytes", 0, "end after this many bytes of the log (default: none)")
	fs.BoolVar(&o.follow, "follow", false, "go on with the lines that the server writes, to its end")
	fs.BoolVar(&o.positions, "positions", false, "put each line's position in the log before it")
	fs.BoolVar(&o.timestamps, "timestamps", false, "put each line's time before it")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	begins := 0
	for _, given := range []bool{*since != "", o.from >= 0, o.tail >= 0} {
		if given {
			begins++
		}
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case o.dir == "":
		return errors.New("-dir is required: the directory that loadgen server-log was given")
	case begins > 1:
		return errors.New("-since-time, -from and -tail each say where to begin: give one")
	case o.limitBytes < 0:
		return fmt.Errorf("-limit-bytes must be above 0, not %d", o.limitBytes)
	}
	if *since != "" {
		var err error
		if o.since, err = time.Parse(time.RFC3339Nano, *since); err != nil {
			return fmt.Errorf("-since-time: %w", err)
		}
	}
	return readServerLog(o, os.Stdout)
}

func readServerLog(o serverLogReadOptions, stdout io.Writer) (err error) {
	lives, err := serverLogLives(o.dir)
	if err != nil {
		return err
	}
	if len(lives) == 0 {
		return fmt.Errorf("%s holds no server's log: no server was started with it", o.dir)
	}
	life := serverLogLife(o.dir, lives[len(lives)-1])
	reader, err := openServerLogReader(life, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.close()) }()
	segments, err := serverLogSegments(life)
	if err != nil {
		return err
	}
	if len(segments) == 0 {
		return fmt.Errorf("%s holds no part of the server's log", life)
	}
	at := segments[0].start
	switch {
	case o.from >= 0:
		at = o.from
	case o.tail >= 0:
		at, err = serverLogTail(segments, o.tail)
	case !o.since.IsZero():
		at, err = serverLogSince(segments, o.since)
	}
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(stdout, 1<<18)
	p := &serverLogPrinter{o: o, out: out, at: at, until: segments[len(segments)-1].end(), time: serverLogLineFrom}
	return errors.Join(p.print(life, reader), out.Flush())
}

type serverLogPrinter struct {
	o       serverLogReadOptions
	out     *bufio.Writer
	at      int64
	until   int64
	time    string
	rest    []byte
	printed int64
}

func (p *serverLogPrinter) print(life string, reader *serverLogReader) error {
	buf := make([]byte, 1<<18)
	for {
		if err := reader.at(p.at); err != nil {
			return err
		}
		_, running := os.Stat(filepath.Join(life, serverLogRunning))
		segments, err := serverLogSegments(life)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(segments, func(s serverLogSegment) bool { return p.position() < s.end() })
		switch {
		case i >= 0 && segments[i].start > p.position():
			return exitStatusError{serverLogReadDropped, fmt.Errorf("the server's log from position %d to %d is no longer held", p.position(), segments[i].start)}
		case running == nil && !p.o.follow && p.position() >= p.until:
			return nil
		case i >= 0:
			full, err := p.segment(segments[i], buf, reader)
			if err != nil || full {
				return err
			}
			continue
		case running == nil:
			if err := p.out.Flush(); err != nil {
				return err
			}
			time.Sleep(serverLogPoll)
			continue
		}
		if len(p.rest) > 0 {
			if err := p.line(p.rest); err != nil {
				return err
			}
			p.rest = nil
		}
		if stop := serverLogStopOf(life); stop != nil {
			return exitStatusError{serverLogReadStopped, fmt.Errorf("%w, so the server was stopped", stop)}
		}
		if err := os.WriteFile(filepath.Join(life, serverLogWasRead), nil, 0o600); err != nil || !p.o.follow {
			return err
		}
		return exitStatusError{serverLogReadEnded, errors.New("the server ended, and its log was printed to its end")}
	}
}

func (p *serverLogPrinter) position() int64 { return p.at + int64(len(p.rest)) }

func (p *serverLogPrinter) segment(s serverLogSegment, buf []byte, reader *serverLogReader) (full bool, err error) {
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	for {
		n, err := file.ReadAt(buf, p.position()-s.start)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if n == 0 {
			return false, nil
		}
		p.rest = append(p.rest, buf[:n]...)
		taken := 0
		for {
			end := bytes.IndexByte(p.rest[taken:], '\n')
			if end < 0 {
				break
			}
			line := p.rest[taken : taken+end+1]
			if p.o.limitBytes > 0 && p.printed+int64(len(line)) > p.o.limitBytes {
				return true, nil
			}
			if err := p.line(line); err != nil {
				return false, err
			}
			taken += end + 1
		}
		p.rest = append(p.rest[:0], p.rest[taken:]...)
		if err := reader.at(p.at); err != nil {
			return false, err
		}
	}
}

func (p *serverLogPrinter) line(line []byte) error {
	if p.o.positions {
		_, _ = fmt.Fprintf(p.out, "%d ", p.at)
	}
	if p.o.timestamps {
		if at, ok := serverLineTime(line); ok {
			p.time = at.UTC().Format(time.RFC3339Nano)
		}
		_, _ = p.out.WriteString(p.time + " ")
	}
	p.at += int64(len(line))
	p.printed += int64(len(line))
	_, err := p.out.Write(line)
	return err
}

func serverLogTail(segments []serverLogSegment, lines int64) (int64, error) {
	at := segments[len(segments)-1].end()
	buf := make([]byte, 1<<16)
	for i := len(segments) - 1; i >= 0 && segments[i].end() == at; i-- {
		s := segments[i]
		file, err := os.Open(s.path)
		if err != nil {
			return 0, err
		}
		for at > s.start {
			block := buf[:min(int64(len(buf)), at-s.start)]
			if _, err := file.ReadAt(block, at-int64(len(block))-s.start); err != nil {
				return 0, errors.Join(err, file.Close())
			}
			for end := bytes.LastIndexByte(block, '\n'); end >= 0; end = bytes.LastIndexByte(block[:end], '\n') {
				if lines == 0 {
					return at - int64(len(block)) + int64(end) + 1, file.Close()
				}
				lines--
			}
			at -= int64(len(block))
		}
		if err := file.Close(); err != nil {
			return 0, err
		}
	}
	return at, nil
}

func serverLogSince(segments []serverLogSegment, since time.Time) (int64, error) {
	first := 0
	for i := len(segments) - 1; i > 0; i-- {
		at, found, err := serverLogFirst(segments[i], func(t time.Time) bool { return true })
		if err != nil {
			return 0, err
		}
		if found && at.time.Before(since) {
			first = i
			break
		}
	}
	for i := first; i < len(segments); i++ {
		at, found, err := serverLogFirst(segments[i], func(t time.Time) bool { return !t.Before(since) })
		if err != nil {
			return 0, err
		}
		if !found {
			continue
		}
		if i > 0 && at.position == segments[i].start && segments[i-1].end() != segments[i].start {
			return segments[i-1].end(), nil
		}
		return at.position, nil
	}
	return segments[len(segments)-1].end(), nil
}

type serverLogPlace struct {
	position int64
	time     time.Time
}

func serverLogFirst(s serverLogSegment, wanted func(time.Time) bool) (serverLogPlace, bool, error) {
	file, err := os.Open(s.path)
	if err != nil {
		return serverLogPlace{}, false, err
	}
	defer func() { _ = file.Close() }()
	r, position := bufio.NewReaderSize(file, 1<<18), s.start
	for {
		line, err := r.ReadBytes('\n')
		if t, ok := serverLineTime(line); ok && wanted(t) {
			return serverLogPlace{position: position, time: t}, true, nil
		}
		position += int64(len(line))
		if errors.Is(err, io.EOF) {
			return serverLogPlace{}, false, nil
		}
		if err != nil {
			return serverLogPlace{}, false, err
		}
	}
}

func serverLineTime(line []byte) (time.Time, bool) {
	text := strings.TrimSpace(string(line))
	var value string
	if isJSONLine(text) {
		members, err := jsonFields(text)
		if err != nil {
			return time.Time{}, false
		}
		value = members["time"]
	} else if rest, ok := strings.CutPrefix(text, "time="); ok {
		value, _, _ = strings.Cut(rest, " ")
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, err == nil
}
