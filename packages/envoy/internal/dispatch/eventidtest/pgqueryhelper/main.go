// Command pgqueryhelper answers eventidtest's PostgreSQL parse questions in a process built without the race
// detector. A question is an 8-byte id, a 1-byte operation and a 4-byte length, then that many bytes of input; an
// answer is the question's id, a 1-byte kind and a 4-byte length, then that many bytes. Answers come in any order.
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"

	pgparser "github.com/wasilibs/go-pgquery/parser"
)

const (
	opSQL     = 's'
	opPLpgSQL = 'p'
	opScan    = 'c'

	kindTree    = 't'
	kindScan    = 'c'
	kindError   = 'e'
	kindFailure = 'f'
	kindPanic   = 'p'
)

func main() {
	if err := serve(os.Stdin, os.Stdout, answerOf); err != nil {
		fmt.Fprintf(os.Stderr, "pgqueryhelper: %v\n", err)
		os.Exit(1)
	}
}

func serve(in io.Reader, out io.Writer, answer func(op byte, input string) (kind byte, body []byte)) error {
	questions := bufio.NewReaderSize(in, 1<<20)
	answers := bufio.NewWriterSize(out, 1<<20)
	var mu sync.Mutex
	var failed error
	var running sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for {
		var header [13]byte
		if _, err := io.ReadFull(questions, header[:]); err != nil {
			running.Wait()
			if errors.Is(err, io.EOF) {
				return failed
			}
			return fmt.Errorf("read a question: %w", err)
		}
		input := make([]byte, binary.BigEndian.Uint32(header[9:]))
		if _, err := io.ReadFull(questions, input); err != nil {
			return fmt.Errorf("read a question's input: %w", err)
		}
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			kind, body := answerSafely(answer, header[8], string(input))
			mu.Lock()
			defer mu.Unlock()
			var frame [13]byte
			copy(frame[:8], header[:8])
			frame[8] = kind
			binary.BigEndian.PutUint32(frame[9:], uint32(len(body)))
			_, err := answers.Write(frame[:])
			if err == nil {
				_, err = answers.Write(body)
			}
			if err == nil {
				err = answers.Flush()
			}
			if err != nil && failed == nil {
				failed = fmt.Errorf("write an answer: %w", err)
			}
		})
	}
}

func answerSafely(answer func(op byte, input string) (kind byte, body []byte), op byte, input string) (kind byte, body []byte) {
	defer func() {
		if value := recover(); value != nil {
			kind, body = kindPanic, []byte(fmt.Sprint(value))
		}
	}()
	return answer(op, input)
}

func answerOf(op byte, input string) (kind byte, body []byte) {
	var err error
	switch op {
	case opSQL:
		var tree string
		tree, err = pgparser.ParseToJSON(input)
		kind, body = kindTree, []byte(tree)
	case opPLpgSQL:
		var tree string
		tree, err = pgparser.ParsePlPgSqlToJSON(input)
		kind, body = kindTree, []byte(tree)
	case opScan:
		body, err = pgparser.ScanToProtobuf(input)
		kind = kindScan
	default:
		err = fmt.Errorf("no operation %q", op)
	}
	if parseError, ok := err.(*pgparser.Error); ok {
		var encoded bytes.Buffer
		if encodeErr := gob.NewEncoder(&encoded).Encode(parseError); encodeErr != nil {
			return kindFailure, []byte(encodeErr.Error())
		}
		return kindError, encoded.Bytes()
	}
	if err != nil {
		return kindFailure, []byte(err.Error())
	}
	return kind, body
}
