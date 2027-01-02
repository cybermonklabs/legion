// Package writeoutcome judges the outcome of one call of the envoy command to the listener or to
// the agent socket, for the listener client and the socket client alike, by the one retry rule of
// R13: the first byte of the request that goes out on the connection divides the cases. It imports
// only the standard library.
package writeoutcome

// Refusal is the write permit's refusal of one attempt, made before any byte of the attempt went
// out: the attempt sent nothing, it is not tried again, and when an earlier attempt of the same
// write ended unknown the write stays unknown. Code is the refusal's stable code (for example
// SESSION_CHANGED or turn_over), which the caller's problem carries; Status is the HTTP status of
// the socket's refusal (409 for turn_over), or 0 when the refusal has none; Err is the permit's own
// error, which Unwrap gives. A transport returns it from RoundTrip, and the client finds it with
// errors.As through the errors that wrap it.
type Refusal struct {
	Code   string
	Status int
	Err    error
}

func (r *Refusal) Error() string {
	if r.Err != nil {
		return r.Err.Error()
	}
	return "the write permit refused the attempt: " + r.Code
}

// Unwrap gives the permit's own error.
func (r *Refusal) Unwrap() error { return r.Err }

// Bytes is how much of an attempt's request went out on its connection, as far as the client can
// tell: none (proven, a failed dial included), some (a prefix or the whole request), or unknown
// (the client cannot count them).
type Bytes int

// The values of Bytes.
const (
	BytesNone Bytes = iota
	BytesSome
	BytesUnknown
)

// Attempt is what one attempt of a call showed. Write is a call that changes state (a POST), not a
// read; Keyed is a write that carries an idempotency key; Local is a call to the agent socket, whose
// every refusal is final and which gives a write with a lost answer as unknown. Refused is the write
// permit's refusal before any byte (a Refusal). Bytes is the request's bytes on the connection.
// Status is the final status, 0 when none came. Complete is a body read to its end. Unreadable is a
// complete 2xx body that is not the answer the call needs (for a send or a publish, a receipt that
// names no event_id). KeyTaken is an answer that another sender's message holds the key: a 2xx
// with that message scrubbed, or a 409 whose code says so. Definite is a complete 408 or 5xx whose
// stable code says that nothing was stored. Cancelled is a call whose caller's context ended
// during the attempt.
type Attempt struct {
	Write      bool
	Keyed      bool
	Local      bool
	Refused    bool
	Bytes      Bytes
	Status     int
	Complete   bool
	Unreadable bool
	KeyTaken   bool
	Definite   bool
	Cancelled  bool
}

// Outcome is the class of an attempt's outcome, or of a call's.
type Outcome int

// The outcomes. Done is a call that did what it asked. Kept is a 202: the listener stored the
// message and no live session took it. Failed is a definite refusal, a call whose request never went
// out, or a read that got no usable answer: nothing of a write applies. Conflict is a key that
// another message holds. Unknown is a write that may have landed. AnswerLost is a write the listener
// took (a 2xx) whose answer cannot be read.
const (
	Done Outcome = iota
	Kept
	Failed
	Conflict
	Unknown
	AnswerLost
)

// Verdict is the outcome of an attempt, and Again says whether the call may make another attempt.
// Retryable says whether another attempt would be allowed if the caller had not cancelled.
type Verdict struct {
	Outcome   Outcome
	Again     bool
	Retryable bool
}

// Applied is the problem's applied value of the outcome: yes, no, unknown, answer_lost or
// conflict, and empty for Done.
func (v Verdict) Applied() string {
	switch v.Outcome {
	case Kept:
		return "yes"
	case Failed:
		return "no"
	case Conflict:
		return "conflict"
	case Unknown:
		return "unknown"
	case AnswerLost:
		return "answer_lost"
	}
	return ""
}

// Judge is the outcome of one attempt. An attempt whose request never went out can be made again,
// with a key or with no key. After bytes went out, a read and a keyed write can be made again when
// no answer came or the answer is 408 or 5xx, and an unkeyed write never: with no answer its outcome
// is unknown. A 408 or 5xx of the listener leaves a write unknown unless its stable code says that
// nothing was stored. A 202 is kept whatever its body; a 2xx whose body was lost is answer_lost at
// the listener and unknown at the socket. A 429, another refusal and a lost 2xx body end the call. A
// cancelled call makes no other attempt and keeps the outcome its bytes and answer give.
func Judge(a Attempt) Verdict {
	v := judge(a)
	v.Retryable = v.Again
	if a.Cancelled {
		v.Again = false
	}
	return v
}

func judge(a Attempt) Verdict {
	switch {
	case a.Refused:
		return Verdict{Outcome: Failed}
	case a.Status == 0 && (a.Bytes == BytesNone || !a.Write):
		return Verdict{Outcome: Failed, Again: true}
	case a.Status == 0:
		return Verdict{Outcome: Unknown, Again: a.Keyed}
	case a.Status == 202 && a.Write:
		return Verdict{Outcome: Kept}
	case a.Status/100 == 2:
		return success(a)
	case a.KeyTaken:
		return Verdict{Outcome: Conflict}
	case (a.Status == 408 || a.Status >= 500) && !a.Local:
		return ambiguous(a)
	}
	return Verdict{Outcome: Failed}
}

func success(a Attempt) Verdict {
	switch {
	case !a.Write && !a.Complete:
		return Verdict{Outcome: Failed, Again: true}
	case !a.Write && a.Unreadable:
		return Verdict{Outcome: Failed}
	case !a.Write:
		return Verdict{Outcome: Done}
	case a.Local && (!a.Complete || a.Unreadable):
		return Verdict{Outcome: Unknown}
	case !a.Complete:
		return Verdict{Outcome: AnswerLost}
	case a.KeyTaken:
		return Verdict{Outcome: Conflict}
	case a.Unreadable:
		return Verdict{Outcome: AnswerLost}
	}
	return Verdict{Outcome: Done}
}

func ambiguous(a Attempt) Verdict {
	again := a.Keyed || !a.Write
	if !a.Write || a.Complete && a.Definite {
		return Verdict{Outcome: Failed, Again: again}
	}
	return Verdict{Outcome: Unknown, Again: again}
}

// After is the outcome of a call whose earlier attempt ended earlier and whose last attempt ended
// last. A write whose earlier attempt is unknown stays unknown when the last attempt was refused,
// was not made or sent nothing, or met a key another message holds: that attempt cannot settle the
// earlier one. Any other last outcome is the call's.
func After(earlier, last Verdict) Verdict {
	if earlier.Outcome == Unknown && (last.Outcome == Failed || last.Outcome == Conflict) {
		return Verdict{Outcome: Unknown}
	}
	return last
}
