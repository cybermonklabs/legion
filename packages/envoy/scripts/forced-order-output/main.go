package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

type event struct {
	Output             string
	ForcedOrderVerdict string
}

type lineWriter struct {
	output io.Writer
	lock   *os.File
	prefix string
	buffer []byte
}

func flock(file *os.File, operation int) error {
	for {
		err := syscall.Flock(int(file.Fd()), operation)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func (w *lineWriter) write(line string) error {
	w.buffer = append(w.buffer[:0], w.prefix...)
	w.buffer = append(w.buffer, line...)
	w.buffer = append(w.buffer, '\n')
	if err := flock(w.lock, syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock log: %w", err)
	}
	n, err := w.output.Write(w.buffer)
	unlockErr := flock(w.lock, syscall.LOCK_UN)
	if err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	if n != len(w.buffer) {
		return io.ErrShortWrite
	}
	if unlockErr != nil {
		return fmt.Errorf("unlock log: %w", unlockErr)
	}
	return nil
}

func render(input io.Reader, output io.Writer, lock *os.File, prefix string) error {
	decoder := json.NewDecoder(input)
	writer := lineWriter{output: output, lock: lock, prefix: prefix}
	var pending strings.Builder
	flush := func() error {
		if pending.Len() == 0 {
			return nil
		}
		err := writer.write(pending.String())
		pending.Reset()
		return err
	}
	for {
		var ev event
		if err := decoder.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return flush()
			}
			_ = flush()
			return fmt.Errorf("decode test2json event: %w", err)
		}
		text := ev.Output
		for {
			line, rest, complete := strings.Cut(text, "\n")
			if !complete {
				pending.WriteString(text)
				break
			}
			if pending.Len() == 0 {
				if err := writer.write(line); err != nil {
					return err
				}
			} else {
				pending.WriteString(line)
				if err := writer.write(pending.String()); err != nil {
					return err
				}
				pending.Reset()
			}
			text = rest
		}
		if ev.ForcedOrderVerdict != "" {
			if err := flush(); err != nil {
				return err
			}
			if err := writer.write(ev.ForcedOrderVerdict); err != nil {
				return err
			}
		}
	}
}

func main() {
	lockPath := flag.String("lock", "", "Shared lock file for complete log lines")
	prefix := flag.String("prefix", "", "Prefix for each complete log line")
	line := flag.String("line", "", "Write this serialized line instead of reading test2json")
	flag.Parse()
	if *lockPath == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: forced-order-output -lock <file> [-prefix <case>] [-line <text>]")
		os.Exit(2)
	}
	lock, err := os.OpenFile(*lockPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "forced-order-output:", err)
		os.Exit(1)
	}
	defer lock.Close()
	writer := lineWriter{output: os.Stdout, lock: lock, prefix: *prefix}
	if *line != "" {
		err = writer.write(*line)
	} else {
		err = render(os.Stdin, os.Stdout, lock, *prefix)
	}
	if err != nil {
		message := fmt.Sprintf("FAIL forced-order-output (%v)", err)
		if writeErr := writer.write(message); writeErr != nil {
			fmt.Fprintln(os.Stderr, message)
			fmt.Fprintln(os.Stderr, "forced-order-output:", writeErr)
		}
		os.Exit(1)
	}
}
