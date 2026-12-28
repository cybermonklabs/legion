package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestServeAnswersEveryQuestionOnce(t *testing.T) {
	t.Parallel()
	questions := &bytes.Buffer{}
	asked := map[uint64]string{}
	for id := uint64(1); id <= 200; id++ {
		input := strings.Repeat(fmt.Sprintf("q%d ", id), int(id%7)+1)
		asked[id] = input
		var header [13]byte
		binary.BigEndian.PutUint64(header[:8], id)
		header[8] = opSQL
		binary.BigEndian.PutUint32(header[9:], uint32(len(input)))
		questions.Write(header[:])
		questions.WriteString(input)
	}
	answers := &bytes.Buffer{}
	var seen sync.Map
	answer := func(op byte, input string) (byte, []byte) {
		if op != opSQL {
			t.Errorf("operation %q, want %q", op, opSQL)
		}
		if _, repeated := seen.LoadOrStore(input, true); repeated {
			t.Errorf("the input %q was answered twice", input)
		}
		return kindTree, []byte("tree of " + input)
	}
	if err := serve(questions, answers, answer); err != nil {
		t.Fatalf("serve: %v", err)
	}
	read := func(into []byte) {
		t.Helper()
		if _, err := io.ReadFull(answers, into); err != nil {
			t.Fatalf("read an answer: %v", err)
		}
	}
	for range len(asked) {
		var header [13]byte
		read(header[:])
		body := make([]byte, binary.BigEndian.Uint32(header[9:]))
		read(body)
		id := binary.BigEndian.Uint64(header[:8])
		input, awaited := asked[id]
		if !awaited {
			t.Fatalf("an answer carries id %d, which was not asked or was answered twice", id)
		}
		delete(asked, id)
		if header[8] != kindTree || string(body) != "tree of "+input {
			t.Errorf("answer %d: kind %q body %q, want %q and %q", id, header[8], body, kindTree, "tree of "+input)
		}
	}
	if len(asked) != 0 {
		t.Errorf("%d questions have no answer", len(asked))
	}
	if answers.Len() != 0 {
		t.Errorf("%d bytes follow the last answer", answers.Len())
	}
}

func TestServeCarriesAPanicAndAnEmptyInput(t *testing.T) {
	t.Parallel()
	questions := &bytes.Buffer{}
	for id, op := range map[uint64]byte{1: opSQL, 2: opScan} {
		var header [13]byte
		binary.BigEndian.PutUint64(header[:8], id)
		header[8] = op
		questions.Write(header[:])
	}
	answers := &bytes.Buffer{}
	if err := serve(questions, answers, func(op byte, input string) (byte, []byte) {
		if op == opScan {
			panic("the parser fell over")
		}
		return kindTree, nil
	}); err != nil {
		t.Fatalf("serve: %v", err)
	}
	kinds := map[byte]string{}
	for range 2 {
		var header [13]byte
		if _, err := io.ReadFull(answers, header[:]); err != nil {
			t.Fatalf("read an answer: %v", err)
		}
		body := make([]byte, binary.BigEndian.Uint32(header[9:]))
		if _, err := io.ReadFull(answers, body); err != nil {
			t.Fatalf("read an answer's body: %v", err)
		}
		kinds[header[8]] = string(body)
	}
	if body, panicked := kinds[kindPanic]; !panicked || body != "the parser fell over" {
		t.Errorf("the panic answer is %q, want %q", body, "the parser fell over")
	}
	if body, answered := kinds[kindTree]; !answered || body != "" {
		t.Errorf("the empty input's answer is %q, want an empty tree", body)
	}
}

func TestServeStopsWhenItCannotWriteAnAnswer(t *testing.T) {
	t.Parallel()
	questions := &bytes.Buffer{}
	var header [13]byte
	binary.BigEndian.PutUint64(header[:8], 1)
	header[8] = opSQL
	questions.Write(header[:])
	err := serve(questions, refusingWriter{}, func(byte, string) (byte, []byte) { return kindTree, bytes.Repeat([]byte("x"), 1<<21) })
	if err == nil || !strings.Contains(err.Error(), "write an answer") {
		t.Fatalf("serve returned %v, want a write failure", err)
	}
}

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("the pipe is closed") }
