package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// deflate is `measure deflate` (dispatch://INFRA-2918, D25 step 1): what each message the live
// socket sends takes on the wire, for tab/paint.ts's first payload. The socket is
// gorilla/websocket's with permessage-deflate (api/live_socket.go's upgrader, EnableCompression and
// no level set), which compresses each message alone, with no context takeover, at gorilla's
// default level, flate.BestSpeed (wireLevel), and sends the raw deflate stream up to its flush
// without the flush's last four bytes, 00 00 ff ff (compression.go's compressNoContextTakeover,
// truncWriter and flateWriteWrapper at v1.5.3). Go's flate at BestSpeed is another encoder than
// zlib's level 1, and the bytes differ: on the 1.28 MB OpenAPI document of packages/contracts, Go's
// flate at BestSpeed takes about 186 KB and zlib's level 1, as Bun's gzipSync runs it, about 235 KB,
// so a gzip of the text counts what the socket does not send.
//
// It reads frames from its standard input, each its byte count in decimal, a newline, then that
// many bytes, and prints for each frame in order one line: its bytes (raw_bytes), the message's
// payload as the socket sends it at level 1, BestSpeed (wire_l1_bytes), and the same at level 6,
// flate's default (deflate_l6_bytes), what a higher level would send. The headers of the
// WebSocket frames a message is sent in are not counted.
func deflate(in io.Reader, out io.Writer) error {
	read := bufio.NewReaderSize(in, 1<<16)
	written := bufio.NewWriter(out)
	wire, err := newMessageDeflater(wireLevel)
	if err != nil {
		return err
	}
	level6, err := newMessageDeflater(flate.DefaultCompression)
	if err != nil {
		return err
	}
	var message []byte
	for place := 1; ; place++ {
		header, err := read.ReadString('\n')
		switch {
		case errors.Is(err, io.EOF) && header == "":
			return written.Flush()
		case errors.Is(err, io.EOF):
			return fmt.Errorf("frame %d: the input ends in its byte count, before a newline: %q", place, header)
		case err != nil:
			return fmt.Errorf("frame %d: %w", place, err)
		}
		size, err := strconv.Atoi(strings.TrimSpace(header))
		if err != nil || size < 0 {
			return fmt.Errorf("frame %d: its byte count is a decimal number, not %q", place, strings.TrimSpace(header))
		}
		message = growTo(message, size)
		if _, err := io.ReadFull(read, message); err != nil {
			return fmt.Errorf("frame %d: %d bytes named, and the input ends before them: %w", place, size, err)
		}
		wireBytes, err := wire.payload(message)
		if err != nil {
			return fmt.Errorf("frame %d: %w", place, err)
		}
		level6Bytes, err := level6.payload(message)
		if err != nil {
			return fmt.Errorf("frame %d: %w", place, err)
		}
		fmt.Fprintf(written, "raw_bytes=%d wire_l1_bytes=%d deflate_l6_bytes=%d\n", size, wireBytes, level6Bytes)
	}
}

// wireLevel is the level the live socket compresses each message at: gorilla/websocket's
// defaultCompressionLevel, which the server's upgrader leaves as it is.
const wireLevel = flate.BestSpeed

// flushTail is what a flush ends a deflate stream with, which permessage-deflate leaves off a
// message (RFC 7692, 7.2.1) and gorilla's truncWriter holds back.
var flushTail = []byte{0x00, 0x00, 0xff, 0xff}

// messageDeflater compresses one message at a time as gorilla's compressNoContextTakeover does:
// a flate writer at level reset for each message, the message written, then flushed, the
// compressed bytes kept in packed for the next message.
type messageDeflater struct {
	writer *flate.Writer
	packed bytes.Buffer
}

func newMessageDeflater(level int) (*messageDeflater, error) {
	d := &messageDeflater{}
	writer, err := flate.NewWriter(&d.packed, level)
	if err != nil {
		return nil, fmt.Errorf("a flate writer at level %d: %w", level, err)
	}
	d.writer = writer
	return d, nil
}

// payload is how many bytes message takes as a permessage-deflate payload: compressed alone, with
// no context takeover, flushed, and the flush's last four bytes taken off.
func (d *messageDeflater) payload(message []byte) (int, error) {
	d.packed.Reset()
	d.writer.Reset(&d.packed)
	if _, err := d.writer.Write(message); err != nil {
		return 0, fmt.Errorf("compress: %w", err)
	}
	if err := d.writer.Flush(); err != nil {
		return 0, fmt.Errorf("flush: %w", err)
	}
	if !bytes.HasSuffix(d.packed.Bytes(), flushTail) {
		return 0, errors.New("the flushed stream does not end with 00 00 ff ff")
	}
	return d.packed.Len() - len(flushTail), nil
}

// growTo is buffer at length size, its array reused where it holds size bytes.
func growTo(buffer []byte, size int) []byte {
	if cap(buffer) < size {
		return make([]byte, size)
	}
	return buffer[:size]
}
