package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// runRelease ends the relay's hold of a read (refillrig readhold) on its observation, and never
// after a set time: it follows a poll's file from its start, complete lines only, as runAwait
// follows a log, and at the first answer that began inside the read (startedInsideRead), which the
// poll writes once that answer has ended, it creates the release file at once and prints the
// answer's end and the file's creation time, in Unix nanoseconds. The poll starts only once the
// listener has continued, so it waits for the poll's file to exist. At the timeout it creates
// nothing.
func runRelease(args []string) error { return releaseWhenObserved(args, os.Stdout) }

func releaseWhenObserved(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("release", flag.ContinueOnError)
	path := flags.String("obs", "", "the recreated list's poll file")
	after := flags.Int64("after-ns", 0, "the read's install line's time, Unix nanoseconds")
	releasePath := flags.String("release", "", "the relay's release file, created on the observation")
	timeout := flags.Duration("timeout", time.Minute, "how long to wait")
	if err := flags.Parse(args); err != nil {
		return err
	}
	deadline := time.Now().Add(*timeout)
	expired := func() error {
		return fmt.Errorf("no 200 answer in %s that began at least 1ms after the install line at %d within %s", *path, *after, *timeout)
	}
	file, err := os.Open(*path)
	for errors.Is(err, os.ErrNotExist) {
		if time.Now().After(deadline) {
			return expired()
		}
		time.Sleep(2 * time.Millisecond)
		file, err = os.Open(*path)
	}
	if err != nil {
		return err
	}
	defer file.Close()
	var pending []byte
	buffer := make([]byte, 1<<16)
	for {
		n, readErr := file.Read(buffer)
		pending = append(pending, buffer[:n]...)
		for {
			end := bytes.IndexByte(pending, '\n')
			if end < 0 {
				break
			}
			line := pending[:end]
			pending = pending[end+1:]
			var o observation
			if err := json.Unmarshal(line, &o); err != nil {
				return fmt.Errorf("%s: %w", *path, err)
			}
			if !startedInsideRead(o, *after) {
				continue
			}
			if err := os.WriteFile(*releasePath, nil, 0o600); err != nil {
				return fmt.Errorf("create the release file: %w", err)
			}
			_, err := fmt.Fprintf(out, "%d %d\n", o.End, time.Now().UnixNano())
			return err
		}
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if n == 0 {
			if time.Now().After(deadline) {
				return expired()
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
}
