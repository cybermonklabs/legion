package testnats

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ShiftTimes passes each time that the server writes of a stream through at: when a message was stored, when the
// stream's first and last ones were, and when the server gave its answer. A client whose clock follows at then agrees
// with the server on the age of each message, however far at runs ahead. Key-value buckets keep the server's times.
func (r *UnansweredRelay) ShiftTimes(at func(time.Time) time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shift = at
}

// AnswerAhead adds ahead to the time of each answer about a stream, and leaves the times of what is stored: the server's
// clock has gone ahead since.
func (r *UnansweredRelay) AnswerAhead(ahead time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answersAhead = ahead
}

type ShiftAnswerTimings struct {
	mu             sync.Mutex
	calls          int
	total, longest time.Duration
}

func (r *UnansweredRelay) TrackShiftAnswerTimings() (*ShiftAnswerTimings, func()) {
	profile := new(ShiftAnswerTimings)
	r.shiftAnswerTiming.Store(profile)
	return profile, func() { r.shiftAnswerTiming.Store(nil) }
}

func (p *ShiftAnswerTimings) record(elapsed time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.total += elapsed
	p.longest = max(p.longest, elapsed)
}

func (p *ShiftAnswerTimings) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("calls=%d total=%s max=%s", p.calls, p.total, p.longest)
}

func (r *UnansweredRelay) shifted(line string, payload []byte) (string, []byte) {
	r.mu.Lock()
	at, ahead := r.shift, r.answersAhead
	r.mu.Unlock()
	if at == nil && ahead == 0 {
		return line, payload
	}
	if at == nil {
		at = func(written time.Time) time.Time { return written }
	}
	fields := strings.Fields(line)
	header, sizes := 0, 1
	if strings.EqualFold(fields[0], "HMSG") {
		header, _ = strconv.Atoi(fields[len(fields)-2])
		sizes = 2
	}
	if len(fields) == 4+sizes {
		fields[3] = shiftDelivery(fields[3], at)
	}
	if data := payload[header : len(payload)-2]; answersOfStream(data) {
		profile := r.shiftAnswerTiming.Load()
		var began time.Time
		if profile != nil {
			began = time.Now()
		}
		data = shiftAnswer(data, at, ahead)
		if profile != nil {
			profile.record(time.Since(began))
		}
		payload = slices.Concat(payload[:header], data, []byte("\r\n"))
		fields[len(fields)-1] = strconv.Itoa(header + len(data))
	}
	return strings.Join(fields, " ") + "\r\n", payload
}

// shiftDelivery shifts the time in the reply subject of a delivered message. The server reads no time from the
// acknowledgement that comes back on it.
func shiftDelivery(reply string, at func(time.Time) time.Time) string {
	tokens := strings.Split(reply, ".")
	if len(tokens) < 9 || tokens[0] != "$JS" || tokens[1] != "ACK" {
		return reply
	}
	stream, stored := 2, 7
	if len(tokens) > 9 {
		stream, stored = 4, 9
	}
	nanos, err := strconv.ParseInt(tokens[stored], 10, 64)
	if err != nil || strings.HasPrefix(tokens[stream], "KV_") {
		return reply
	}
	tokens[stored] = strconv.FormatInt(at(time.Unix(0, nanos)).UnixNano(), 10)
	return strings.Join(tokens, ".")
}

func answersOfStream(data []byte) bool {
	return bytes.HasPrefix(data, []byte(`{"type":"io.nats.jetstream.api.`)) &&
		!slices.ContainsFunc([]string{`"subject":"$KV.`, `"name":"KV_`, `"stream_name":"KV_`}, func(bucket string) bool {
			return bytes.Contains(data, []byte(bucket))
		})
}

var answeredTime = regexp.MustCompile(`"(time|first_ts|last_ts|ts)":"([^"]+)"`)

func shiftAnswer(data []byte, at func(time.Time) time.Time, ahead time.Duration) []byte {
	return answeredTime.ReplaceAllFunc(data, func(found []byte) []byte {
		field := answeredTime.FindSubmatch(found)
		written, err := time.Parse(time.RFC3339Nano, string(field[2]))
		if err != nil || written.IsZero() {
			return found
		}
		written = at(written)
		if string(field[1]) == "ts" {
			written = written.Add(ahead)
		}
		return fmt.Appendf(nil, `"%s":"%s"`, field[1], written.UTC().Format(time.RFC3339Nano))
	})
}
