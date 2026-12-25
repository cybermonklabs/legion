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
	Output string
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
	return w.flush()
}

func (w *lineWriter) flush() error {
	w.buffer = append(w.buffer, '\n')
	if err := flock(w.lock, syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock log: %w", err)
	}
	n, err := w.output.Write(w.buffer)
	written := len(w.buffer)
	w.buffer = w.buffer[:0]
	unlockErr := flock(w.lock, syscall.LOCK_UN)
	if err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	if n != written {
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
	flush := func() error {
		if len(writer.buffer) == 0 {
			return nil
		}
		return writer.flush()
	}
	for {
		var ev event
		if err := decoder.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return flush()
			}
			return errors.Join(fmt.Errorf("decode test2json event: %w", err), flush())
		}
		text := ev.Output
		for text != "" {
			line, rest, complete := strings.Cut(text, "\n")
			if len(writer.buffer) == 0 {
				writer.buffer = append(writer.buffer, writer.prefix...)
			}
			writer.buffer = append(writer.buffer, line...)
			if complete {
				if err := writer.flush(); err != nil {
					return err
				}
			}
			text = rest
		}
	}
}

func main() {
	lockPath := flag.String("lock", "", "Shared lock file for complete log lines")
	prefix := flag.String("prefix", "", "Prefix for each complete log line")
	line := flag.String("line", "", "Write this serialized line instead of reading test2json")
	flag.Parse()
	writeLine := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "line" {
			writeLine = true
		}
	})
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
	if writeLine {
		err = writer.write(*line)
	} else {
		err = render(os.Stdin, os.Stdout, lock, *prefix)
	}
	if err != nil {
		message := fmt.Sprintf("FAIL forced-order-output (%v)", err)
		if writeErr := writer.write(message); writeErr != nil {
			fmt.Fprintf(os.Stderr, "%s%s\n", *prefix, message)
			fmt.Fprintf(os.Stderr, "%sforced-order-output: %v\n", *prefix, writeErr)
		}
		os.Exit(1)
	}
}
