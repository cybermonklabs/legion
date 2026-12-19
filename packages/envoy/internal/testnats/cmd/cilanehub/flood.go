package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

type floodResult struct {
	Subject   string  `json:"subject"`
	Size      int     `json:"size"`
	Rate      float64 `json:"rate"`
	Scheduled int     `json:"scheduled"`
	Published int     `json:"published"`
	Acked     int     `json:"acked"`
	Failed    int     `json:"failed"`
	InWindow  int     `json:"in_window"`
	Late      int     `json:"late"`
	MaxLateMS int64   `json:"max_late_ms"`
	Achieved  float64 `json:"achieved"`
	Behind    string  `json:"behind,omitempty"`
	FirstErr  string  `json:"first_err,omitempty"`
}

// flood publishes, as the admin user, envelopes of exactly -size bytes on the lane subject
// -subject at -rate a second for -duration, so the CI stream and its servers' disks carry a kind's
// bytes before the listener publishes that kind. Each message id is flood.<uuid>, which no
// delivery GUID can equal, and which verify counts apart from deliveries. The messages follow
// schedule, as replay's sends do: one reached after its due time is published late, never
// dropped, up to the schedule's issueDeadline, after which it publishes nothing more. It prints
// one summary line, with the messages published within the window, those published more than
// lateAfter late and the largest lateness, writes floodResult to -out, and fails when the stream
// acknowledged fewer messages than the schedule asked for or the schedule fell behind
// (scheduleResult.behind).
func flood(args []string) error {
	fs := flag.NewFlagSet("flood", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	subject := fs.String("subject", "", "the lane subject, notifications.ci.<owner>.<repo>.<kind>")
	rate := fs.Float64("rate", 0, "messages a second")
	size := fs.Int("size", 0, "each envelope's bytes")
	duration := fs.Duration("duration", 0, "how long to publish")
	out := fs.String("out", "", "the result file (optional)")
	_ = fs.Parse(args)
	if !strings.HasPrefix(*subject, contracts.CITopicPrefix) || strings.Count(*subject, ".") != 4 {
		return fmt.Errorf("-subject %q is no lane subject %s<owner>.<repo>.<kind>", *subject, contracts.CITopicPrefix)
	}
	if *rate <= 0 || *duration <= 0 {
		return errors.New("-rate and -duration must be above 0")
	}
	env := contracts.Envelope{Source: "flood", Topic: *subject, PayloadSummary: "flood", Payload: "x"}
	envelope := func(id string) ([]byte, error) {
		env.SourceEventID, env.DedupeKey = id, id
		return json.Marshal(env)
	}
	oneByte, err := envelope(floodPrefix + uuid.NewString())
	if err != nil {
		return err
	}
	pad := *size - len(oneByte) + 1
	if pad < 1 {
		return fmt.Errorf("-size %d is below the %d bytes of an envelope", *size, len(oneByte))
	}
	env.Payload = strings.Repeat("x", pad)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(4096), jetstream.WithPublishAsyncTimeout(30*time.Second))
	if err != nil {
		return err
	}
	result := floodResult{Subject: *subject, Size: *size, Rate: *rate}
	futures := make(chan jetstream.PubAckFuture, 65536)
	collected := make(chan struct{})
	var acked, failed int
	var firstErr string
	go func() {
		defer close(collected)
		for f := range futures {
			select {
			case <-f.Ok():
				acked++
			case err := <-f.Err():
				failed++
				if firstErr == "" {
					firstErr = err.Error()
				}
			}
		}
	}()
	publishErrs := 0
	s := schedule(context.Background(), time.Now(), *rate, *duration, func(int) bool {
		id := floodPrefix + uuid.NewString()
		data, err := envelope(id)
		if err == nil {
			var f jetstream.PubAckFuture
			if f, err = js.PublishMsgAsync(&natsgo.Msg{Subject: *subject, Data: data}, jetstream.WithMsgID(id)); err == nil {
				result.Published++
				futures <- f
				return true
			}
		}
		publishErrs++
		if result.FirstErr == "" {
			result.FirstErr = err.Error()
		}
		return true
	})
	close(futures)
	<-collected
	result.Scheduled, result.InWindow, result.Late, result.MaxLateMS, result.Behind = s.scheduled, s.inWindow, s.late, s.maxLate.Milliseconds(), s.behind()
	result.Acked, result.Failed = acked, failed+publishErrs
	if result.FirstErr == "" {
		result.FirstErr = firstErr
	}
	result.Achieved = float64(result.Acked) / duration.Seconds()
	fmt.Printf("flood: %s size=%d rate=%.4f scheduled=%d published=%d acked=%d failed=%d in_window=%d late=%d max_late_ms=%d achieved=%.4f/s behind=%q %s\n",
		result.Subject, result.Size, result.Rate, result.Scheduled, result.Published, result.Acked, result.Failed, result.InWindow, result.Late, result.MaxLateMS, result.Achieved, result.Behind, result.FirstErr)
	if *out != "" {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			return err
		}
	}
	if result.Scheduled == 0 || result.Acked < result.Scheduled {
		return fmt.Errorf("flood: the stream acknowledged %d of %d scheduled messages", result.Acked, result.Scheduled)
	}
	if result.Behind != "" {
		return fmt.Errorf("flood: the schedule %s", result.Behind)
	}
	return nil
}
