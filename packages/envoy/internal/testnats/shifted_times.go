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
	r.shift, r.shiftsBuckets = at, false
}

// ShiftAllTimes does what ShiftTimes does, and does it for key-value buckets too. A value that a server reads for a
// client directly, without the stream's leader, keeps its time.
func (r *UnansweredRelay) ShiftAllTimes(at func(time.Time) time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shift, r.shiftsBuckets = at, true
}

// Strides is a clock that goes ahead of the real one in strides. Its At fits ShiftTimes and ShiftAllTimes.
type Strides struct {
	mu    sync.Mutex
	taken []stride
}

type stride struct {
	from  time.Time
	ahead time.Duration
}

// Take says that the clock is ahead of the real one by ahead, from the real time from on.
func (s *Strides) Take(from time.Time, ahead time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taken = append(s.taken, stride{from, ahead})
}

// At is what the clock showed at the time real.
func (s *Strides) At(real time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, last := range slices.Backward(s.taken) {
		if !real.Before(last.from) {
			return real.Add(last.ahead)
		}
	}
	return real
}

// AnswerAhead adds ahead to the time of each answer about a stream, and leaves the times of what is stored: the server's
// clock has gone ahead since.
func (r *UnansweredRelay) AnswerAhead(ahead time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answersAhead = ahead
}

// ShiftDeliveredTimes passes the stored time in the reply subject of each delivered message of a stream through at,
// with the message's stream sequence, and leaves each answer about the stream as the server wrote it.
func (r *UnansweredRelay) ShiftDeliveredTimes(at func(seq uint64, stored time.Time) time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = at
}

func (r *UnansweredRelay) shifted(line string, payload []byte) (string, []byte) {
	r.mu.Lock()
	at, buckets, ahead, delivered := r.shift, r.shiftsBuckets, r.answersAhead, r.delivered
	r.mu.Unlock()
	answers := at != nil || ahead != 0
	if !answers && delivered == nil {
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
		fields[3] = shiftDelivery(fields[3], func(seq uint64, stored time.Time) time.Time {
			if stored = at(stored); delivered != nil {
				stored = delivered(seq, stored)
			}
			return stored
		}, buckets)
	}
	if data := payload[header : len(payload)-2]; answers && isAnswer(data) && (buckets || !namesBucket(data)) {
		data = shiftAnswer(data, at, ahead)
		payload = slices.Concat(payload[:header], data, []byte("\r\n"))
		fields[len(fields)-1] = strconv.Itoa(header + len(data))
	}
	return strings.Join(fields, " ") + "\r\n", payload
}

// shiftDelivery shifts the time in the reply subject of a delivered message. The server reads no time from the
// acknowledgement that comes back on it.
func shiftDelivery(reply string, at func(seq uint64, stored time.Time) time.Time, buckets bool) string {
	tokens := strings.Split(reply, ".")
	if len(tokens) < 9 || tokens[0] != "$JS" || tokens[1] != "ACK" {
		return reply
	}
	stream, stored := 2, 7
	if len(tokens) > 9 {
		stream, stored = 4, 9
	}
	nanos, err := strconv.ParseInt(tokens[stored], 10, 64)
	seq, seqErr := strconv.ParseUint(tokens[stored-2], 10, 64)
	if err != nil || seqErr != nil || !buckets && strings.HasPrefix(tokens[stream], "KV_") {
		return reply
	}
	tokens[stored] = strconv.FormatInt(at(seq, time.Unix(0, nanos)).UnixNano(), 10)
	return strings.Join(tokens, ".")
}

func isAnswer(data []byte) bool {
	return bytes.HasPrefix(data, []byte(`{"type":"io.nats.jetstream.api.`))
}

func namesBucket(data []byte) bool {
	return slices.ContainsFunc([]string{`"subject":"$KV.`, `"name":"KV_`, `"stream_name":"KV_`}, func(bucket string) bool {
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
