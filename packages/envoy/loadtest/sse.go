package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"time"
)

const ssePath = "/api/v1/events"

func readSSE(body io.Reader, nonce int64, now func() time.Time, onFrame func(liveFrame)) (int64, error) {
	br := bufio.NewReaderSize(body, 64<<10)
	var n int64
	var data []byte
	var idField int64
	fr := liveFrames{nonce: nonce}
	hasData := false
	for {
		line, err := br.ReadBytes('\n')
		n += int64(len(line))
		if err != nil {
			return n, err
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if len(line) == 0 {
			if hasData {
				onFrame(fr.frame(now().UnixNano(), idField, data, true))
			}
			data, idField, hasData = data[:0], 0, false
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "data":
			if hasData {
				data = append(data, '\n')
			}
			data = append(data, value...)
			hasData = true
		case "id":
			idField, _ = strconv.ParseInt(string(value), 10, 64)
		}
	}
}

func followSSE(ctx context.Context, client *http.Client, url string, header http.Header, nonce int64, retry time.Duration, onFrame func(liveFrame), onBytes func(int64)) {
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return
		}
		req.Header = header
		if resp, err := client.Do(req); err == nil {
			n, _ := readSSE(resp.Body, nonce, time.Now, onFrame)
			_ = resp.Body.Close()
			onBytes(n)
		}
		sleepUntil(ctx, time.Now().Add(retry))
	}
}
