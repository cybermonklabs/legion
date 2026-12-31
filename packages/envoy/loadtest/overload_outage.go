package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	outageAnswerWithin = 10 * time.Second
	outageReplayRate   = 150
)

// outageSecond counts the deliveries that were due in one second. A refused one has no 2xx within the
// limit, whether the listener refused it, did not answer it, or the sender left it out because it had
// too many requests open. GitHub's own deliveries have no such cap, so one left out is one lost.
type outageSecond struct {
	At      time.Time `json:"at"`
	Due     int       `json:"due"`
	Sent    int       `json:"sent"`
	OK      int       `json:"answered_2xx"`
	Refused int       `json:"refused"`
	LeftOut int       `json:"left_out_at_the_cap"`
}

// outageRefusal names one delivery that got no 2xx in time: its X-GitHub-Delivery, when it was due, and
// the answer it got, or that the sender left it out.
type outageRefusal struct {
	Due      time.Time `json:"due"`
	Delivery string    `json:"delivery"`
	Event    string    `json:"event"`
	Answer   string    `json:"answer"`
	Ms       int64     `json:"ms"`
}

const outageLeftOut = "left out at the sender's cap"

type outageFile struct {
	Seconds []outageSecond  `json:"seconds"`
	Refused []outageRefusal `json:"refused"`
}

type outageRecord struct {
	mu      sync.Mutex
	from    time.Time
	seconds []outageSecond
	refused []outageRefusal
}

func newOutageRecord(from, to time.Time) *outageRecord {
	r := &outageRecord{from: from.UTC(), seconds: make([]outageSecond, int(to.Sub(from)/time.Second)+1)}
	for i := range r.seconds {
		r.seconds[i].At = r.from.Add(time.Duration(i) * time.Second)
	}
	return r
}

func (r *outageRecord) second(due time.Time) *outageSecond {
	i := int(due.Sub(r.from) / time.Second)
	return &r.seconds[min(max(i, 0), len(r.seconds)-1)]
}

func (r *outageRecord) refuse(d webhookDraw, answer string, took time.Duration) {
	r.refused = append(r.refused, outageRefusal{Due: d.at.UTC(), Delivery: d.guid(), Event: d.event + " " + d.action, Answer: answer, Ms: took.Milliseconds()})
}

func (r *outageRecord) leftOut(d webhookDraw) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.second(d.at)
	s.Due, s.Refused, s.LeftOut = s.Due+1, s.Refused+1, s.LeftOut+1
	r.refuse(d, outageLeftOut, 0)
}

func (r *outageRecord) answered(d webhookDraw, answer string, took time.Duration) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.second(d.at)
	s.Due, s.Sent = s.Due+1, s.Sent+1
	if len(answer) == 3 && answer[0] == '2' && took <= outageAnswerWithin {
		s.OK++
		return
	}
	s.Refused++
	r.refuse(d, answer, took)
}

// outageReport is what the loss of one receiver costs GitHub's deliveries.
type outageReport struct {
	Target        string    `json:"target"`
	DeletedAt     time.Time `json:"deleted_at"`
	Due           int       `json:"due"`
	RefusedBefore int       `json:"refused_before"`
	Refused       int       `json:"refused"`
	LeftOut       int       `json:"left_out_at_the_cap"`
	OneIn         float64   `json:"one_refused_in"`
	FirstAnswerS  *float64  `json:"seconds_to_the_first_2xx"`
	LastRefusalS  *float64  `json:"seconds_to_the_last_refusal"`
	QuietS        float64   `json:"seconds_without_a_refusal_at_the_end"`
	HoursToReplay float64   `json:"hours_to_make_them_good"`
}

// report counts from the second of the deletion on. The first 2xx is that of a second after the first
// refusal, since the receiver that goes still answers in the second in which it goes.
func (r *outageRecord) report(target string, deleted time.Time) outageReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := outageReport{Target: target, DeletedAt: deleted.UTC()}
	since := func(s outageSecond) *float64 { return new(max(0, s.At.Sub(deleted).Seconds())) }
	begun := false
	last := deleted
	for _, s := range r.seconds {
		out.Due += s.Due
		if !s.At.Add(time.Second).After(deleted) {
			out.RefusedBefore += s.Refused
			continue
		}
		out.Refused, out.LeftOut = out.Refused+s.Refused, out.LeftOut+s.LeftOut
		if begun && out.FirstAnswerS == nil && s.OK > 0 {
			out.FirstAnswerS = since(s)
		}
		if s.Refused > 0 {
			begun = true
			out.LastRefusalS, last = since(s), s.At
		}
	}
	if !begun {
		out.FirstAnswerS = new(0.0)
	}
	out.QuietS = r.seconds[len(r.seconds)-1].At.Sub(last).Seconds()
	out.HoursToReplay = float64(out.Refused) / outageReplayRate / 60
	if out.Refused > 0 {
		out.OneIn = float64(out.Due) / float64(out.Refused)
	}
	return out
}

func (r outageReport) text() string {
	number := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return strconv.FormatFloat(*v, 'f', 0, 64) + " s"
	}
	return fmt.Sprintf("%s deleted at %s: first 2xx after %s, last refusal after %s, %d refused (%d of them left out at the sender's cap) of %d due, 1 in %.0f, %.1f hours to make them good at %d a minute; %d were refused before; %.0f s without a refusal at the end",
		r.Target, r.DeletedAt.Format(time.TimeOnly), number(r.FirstAnswerS), number(r.LastRefusalS), r.Refused, r.LeftOut, r.Due, r.OneIn, r.HoursToReplay, outageReplayRate, r.RefusedBefore, r.QuietS)
}

func (r *outageRecord) write(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, err := json.Marshal(outageFile{Seconds: r.seconds, Refused: r.refused})
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

func runOutageReport(args []string) error {
	fs := newCommandFlagSet("outage-report", "-seconds <file> -deleted-at <time> -target <name> -out <dir>",
		"Reads what the loss of one receiver of GitHub's deliveries cost: the seconds to the first 2xx and to the last refusal,\n"+
			"the number refused, and the hours to make them good. The seconds are those of loadgen webhooks -outage-out.")
	seconds := fs.String("seconds", "", "the file of loadgen webhooks -outage-out (required)")
	deleted := fs.String("deleted-at", "", "RFC 3339 time at which the receiver was deleted (required)")
	target := fs.String("target", "listener", "the receiver that was deleted")
	out := fs.String("out", "", "directory for outage.json (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *seconds == "" || *deleted == "" || *out == "" || fs.NArg() > 0 {
		return errors.New("-seconds, -deleted-at and -out are required")
	}
	at, err := time.Parse(time.RFC3339Nano, *deleted)
	if err != nil {
		return fmt.Errorf("-deleted-at: %w", err)
	}
	var file outageFile
	if err := readJSONFile(*seconds, &file); err != nil {
		return err
	}
	r := &outageRecord{seconds: file.Seconds, refused: file.Refused}
	if len(r.seconds) == 0 {
		return fmt.Errorf("%s holds no second", *seconds)
	}
	report := r.report(*target, at)
	raw, err := json.MarshalIndent(report, "", " ")
	if err != nil {
		return err
	}
	fmt.Println(report.text())
	return os.WriteFile(filepath.Join(*out, "outage.json"), append(raw, '\n'), 0o644)
}

func postWithin(ctx context.Context, p webhookPoster, d webhookDraw, limited bool) (answer string, sent time.Time, took time.Duration) {
	if limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, outageAnswerWithin)
		defer cancel()
	}
	began := time.Now()
	answer, sent = p.post(ctx, d)
	return answer, sent, time.Since(began)
}
