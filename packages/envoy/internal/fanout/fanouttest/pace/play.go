package pace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

// PlayConfig is a play of a window beside services that run already: real servers, fan-out and the read
// service, whose sessions a load driver plays. Log and Mailboxes are connections to the servers of each, which
// can be one. Out takes BeganFile, by which the driver's sessions change their topics when they did on the day, and
// Lists reads the entries by which the read service then writes their lists.
type PlayConfig struct {
	Arrangement               fanouttest.Arrangement
	Log, Mailboxes            *nats.Conn
	Lists                     route.ListDecoder
	Replay, Out               string
	Ends                      time.Time
	secondWithin, againWithin time.Duration
}

// Play loads the arrangement's window into a log that others write to as well, and waits for fan-out's copies.
// It starts no server and no replica, and changes nothing but the log. It records what the log and the mailboxes
// then hold, and judges nothing. Where a reading fails it goes on with the others, so that a play of hours can still
// be judged by what it read: the record counts as read once it has the lists and the copies.
func Play(ctx context.Context, cfg PlayConfig, rec *Record) {
	if err := playBeside(ctx, cfg, rec); err != nil {
		rec.Result.Ended = err.Error()
	}
}

// RequirePlayable says why a load cannot be played beside services that run already: it is nil where it can.
func RequirePlayable(a fanouttest.Arrangement) error {
	switch {
	case !a.Paced:
		return fmt.Errorf("%s does not keep the day's pace: services that run already take a message as soon as the log has it", a.Name)
	case a.ReadBar > 0 || a.Bars == fanouttest.BurstBars:
		return fmt.Errorf("%s is judged by when fan-out read each message, which only the harness's replica tells", a.Name)
	case a.OldBlocks:
		return fmt.Errorf("%s is judged by the old blocks that its copies need, which only the harness's own servers tell", a.Name)
	}
	return nil
}

func playBeside(ctx context.Context, cfg PlayConfig, rec *Record) (err error) {
	a, r := cfg.Arrangement, &rec.Result
	r.NotPlayed, r.StoresOnly, r.Arrangement = true, true, a
	if err := RequirePlayable(a); err != nil {
		return err
	}
	if r.Replay, err = fanouttest.HashFile(cfg.Replay); err != nil {
		return err
	}
	w, err := readWindow(cfg.Replay, a)
	if err != nil {
		return err
	}
	rec.window, r.From, r.End = w, w.From, w.To
	if err := (Config{Arrangement: a, Ends: cfg.Ends}).requireTime("the play", a.Lead+a.Span+2*fanouttest.LostAfter+fanouttest.SecondWithin+readWithin); err != nil {
		return err
	}
	starting, stopStarting := context.WithTimeout(ctx, startWithin)
	defer stopStarting()
	beside, err := fanouttest.OpenBeside(starting, cfg.Log, cfg.Mailboxes)
	if err != nil {
		return err
	}
	stopClocks, err := beside.WatchClocks(ctx)
	if err != nil {
		return err
	}
	r.Servers.Apart = true
	defer func() {
		var clocksErr error
		r.Servers.Clocks, clocksErr = stopClocks()
		err = errors.Join(err, clocksErr)
	}()
	var toldBegan error
	before, lastOfLog := uint64(0), uint64(0)
	loaded, loadErr := fanouttest.Load(ctx, cfg.Log, w, fanouttest.LoadConfig{Shared: true, Began: tellsBegan(cfg.Out, &toldBegan), Standing: func(ctx context.Context, last uint64) (err error) {
		lastOfLog = last
		before, err = beside.LastCopy(ctx)
		r.NotPlayed = err != nil
		return err
	}})
	if loaded == nil {
		return fmt.Errorf("load the window: %w", loadErr)
	}
	rec.Loaded = loaded
	r.noteLoad(w, loaded, loadErr)
	if toldBegan != nil {
		return fmt.Errorf("say when the play began: %w", toldBegan)
	}
	r.Run.Started, r.Run.TimesFrom = loaded.Began, loaded.FirstSeq
	r.noteEnd(ctx, loadErr)
	reading, stopReading := context.WithCancel(context.WithoutCancel(ctx))
	defer stopReading()
	waiting, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	if loadErr != nil {
		stopWaiting()
	}
	defer context.AfterFunc(waiting, func() { time.AfterFunc(readWithin, stopReading) })()
	var listsErr, copiesErr error
	if loaded.FirstSeq != 0 {
		rec.Lists, listsErr = beside.ListsStood(reading, cfg.Lists, w, loaded, lastOfLog)
	}
	rec.Stored, copiesErr = beside.AwaitCopies(reading, waiting, w, loaded, before, nil)
	r.noteEnd(ctx, nil)
	if loaded.FirstSeq == 0 {
		rec.Read = copiesErr == nil
		return notRead("the copies", copiesErr)
	}
	second := time.After(cmp.Or(cfg.secondWithin, fanouttest.SecondWithin))
	times, timesErr := beside.LogTimes(reading, loaded.FirstSeq, loaded.LastSeq)
	for _, at := range times {
		r.Run.LogTimes = append(r.Run.LogTimes, at-loaded.Began.UnixNano())
	}
	select {
	case <-second:
	case <-waiting.Done():
	}
	r.noteEnd(ctx, nil)
	var laterListsErr error
	again, stopAgain := context.WithTimeout(waiting, cmp.Or(cfg.againWithin, fanouttest.LostAfter))
	defer stopAgain()
	for {
		stood := len(rec.Lists)
		if rec.Lists, _, laterListsErr = beside.MoreLists(reading, cfg.Lists, w, loaded, lastOfLog, rec.Lists); laterListsErr == nil {
			listsErr = nil
		}
		if len(rec.Lists) == stood || again.Err() != nil {
			break
		}
		rec.Stored, copiesErr = beside.AwaitCopies(reading, again, w, loaded, before, rec.Stored)
		r.noteEnd(ctx, nil)
	}
	r.noteEnd(ctx, nil)
	if len(rec.Stored) > 0 {
		before = rec.Stored[len(rec.Stored)-1].Seq
	}
	later, laterErr := beside.CopiesPast(reading, before)
	rec.Stored = append(rec.Stored, later...)
	if laterErr == nil {
		copiesErr = nil
	}
	rec.Read, rec.LogRead = listsErr == nil && copiesErr == nil, timesErr == nil
	return errors.Join(notRead("the lists", listsErr), notRead("the copies", copiesErr), notRead("the log's times", timesErr), notRead("the lists once more", laterListsErr), notRead("the copies once more", laterErr))
}

func notRead(what string, err error) error {
	if err != nil {
		err = fmt.Errorf("read %s: %w", what, err)
	}
	return err
}

func (r *Result) noteEnd(ctx context.Context, ended error) {
	if r.Run.Stopped != "" {
		return
	}
	if ended == nil {
		ended = context.Cause(ctx)
	}
	if signal, byHand := signalOf(ctx); byHand {
		r.Signal, ended = signal, *signal
	}
	if ended != nil {
		r.Run.Stopped, r.Run.StoppedOutside = ended.Error(), time.Now()
	}
}
