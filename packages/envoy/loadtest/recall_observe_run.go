package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func recallObserveBounded(ctx context.Context, r recallObserveRequest, limit time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(limit)
	if r.ApprovedUntil.Before(deadline) {
		deadline = r.ApprovedUntil
	}
	return context.WithDeadline(ctx, deadline)
}

func recallObserveManagerBounded(ctx context.Context, r recallObserveRequest, limit time.Duration, recovery bool) (context.Context, context.CancelFunc) {
	if recovery {
		return context.WithTimeout(ctx, limit)
	}
	return recallObserveBounded(ctx, r, limit)
}

func recallObserveRun(ctx context.Context, dir string, request recallObserveRequest, resume bool, cluster recallObserveCluster, out io.Writer) (rec recallObserveReceipt, result error) {
	var journal recallObserveJournal
	path := filepath.Join(dir, "journal.json")
	if resume {
		if _, err := readRecallDispositionJSON(path, &journal); err != nil || journal.Schema != "recall-observe-journal-v1" {
			return rec, errors.New("cannot recover the same observation journal")
		}
		request = journal.Request
	} else if err := request.validate(time.Now()); err != nil {
		return rec, err
	}
	if err := privateRecallOutsideRepo(dir, request.Repo); err != nil {
		return rec, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return rec, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return rec, err
	}
	held, err := os.OpenFile(filepath.Join(dir, "manager.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return rec, err
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return rec, errors.New("another manager owns this observation attempt")
	}
	defer syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
	if resume {
		if _, err := readRecallDispositionJSON(path, &journal); err != nil {
			return rec, err
		}
		request = journal.Request
		if journal.Collected && journal.Receipt.Collection == nil {
			return rec, errors.New("observation journal lost collection receipt")
		}
		journal.Receipt.HostResumePermitted = false
		for name, actual := range journal.Receipt.Intervals {
			if actual.Status == "running" {
				actual.Status = "incomplete"
				journal.Receipt.Intervals[name] = actual
			}
		}
	} else {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return rec, errors.New("observation state exists; recover with -resume, never start a second writer")
		}
		journal = recallObserveJournal{Schema: "recall-observe-journal-v1", Receipt: recallObserveReceipt{Schema: "recall-observation-v1", Attempt: request.Attempt, Claim: request.claim(), Outcome: "incomplete", ContentVersion: request.ContentVersion, FileVersion: request.FileVersion, Image: request.Image, GOARCH: request.GOARCH, ApprovedUntil: request.ApprovedUntil, ClaimRetained: true, BackendsUnknown: 1, Intervals: newRecallObserveIntervals(request.Bounds)}}
	}
	save := func() error { journal.Request = request; return writeRecallDispositionJSON(path, journal) }
	if err := save(); err != nil {
		return rec, err
	}
	defer func() {
		if result != nil {
			var status exitStatusError
			if !errors.As(result, &status) {
				journal.Receipt.HostResumePermitted = false
			}
		}
		rec = journal.Receipt
		rec.PrivateDirectory, rec.StateDirectory = filepath.Join(dir, "private"), dir
		result = errors.Join(result, save(), writeRecallDispositionJSON(filepath.Join(dir, "observation.json"), journal.Receipt))
	}()
	verify := func(c context.Context) error {
		if request.ClaimUID == "" {
			return errors.New("original claim UID was not pinned; recovery cannot adopt a same-name claim")
		}
		uid, err := cluster.claimUID(c, request)
		if err != nil || uid != request.ClaimUID {
			return errors.New("original claim identity or UID changed; replacement is not this observation")
		}
		return nil
	}
	invoke := func(c context.Context, name string) error {
		if request.ClaimUID != "" {
			if err := verify(c); err != nil {
				return err
			}
		}
		event, err := cluster.phase(c, name, &request)
		if event.ClaimUID != "" {
			if request.ClaimUID != "" && event.ClaimUID != request.ClaimUID {
				return errors.New("original claim UID changed")
			}
			request.ClaimUID = event.ClaimUID
			journal.Receipt.ClaimUID = event.ClaimUID
			if saveErr := save(); saveErr != nil {
				return saveErr
			}
		}
		if event.Stage != "" {
			request.Stage, request.BinarySHA256 = event.Stage, event.BinarySHA256
		}
		if event.Terminal != nil {
			if e := event.Terminal.validate(request); e != nil {
				return e
			}
			journal.Receipt.Terminal = event.Terminal
		}
		return err
	}
	interval := func(name string, work func(context.Context) error) error {
		actual := journal.Receipt.Intervals[name]
		started := time.Now().UTC()
		actual.StartedAt, actual.EndedAt, actual.Status, actual.Source = &started, nil, "running", "manager"
		if resume {
			actual.Source = "manager_recovery"
		}
		journal.Receipt.Intervals[name] = actual
		if err := save(); err != nil {
			return err
		}
		bounded, cancel := recallObserveManagerBounded(ctx, request, time.Duration(actual.Limit), resume)
		defer cancel()
		err := work(bounded)
		ended := time.Now().UTC()
		actual.EndedAt = &ended
		actual.Status = "completed"
		if err != nil {
			actual.Status = "failed"
		}
		if bounded.Err() != nil || ended.Sub(started) > time.Duration(actual.Limit) || !resume && ended.After(request.ApprovedUntil) {
			actual.Status = "bound_exceeded"
		}
		journal.Receipt.Intervals[name] = actual
		return errors.Join(err, bounded.Err(), save())
	}
	if !resume {
		if err := interval("staging_build", func(c context.Context) error { return invoke(c, "staging_build") }); err != nil {
			return rec, err
		}
		journal.Receipt.BinarySHA256 = request.BinarySHA256
		if err := interval("transfer", func(c context.Context) error {
			journal.ClaimIntent = true
			if err := save(); err != nil {
				return err
			}
			if err := invoke(c, "create_claim"); err != nil {
				return err
			}
			if request.ClaimUID == "" {
				return errors.New("created original claim UID was not returned")
			}
			journal.Submitted = true
			if err := save(); err != nil {
				return err
			}
			if err := invoke(c, "submit"); err != nil {
				return err
			}
			return invoke(c, "transfer")
		}); err != nil {
			return rec, err
		}
		if err := interval("readiness", func(c context.Context) error { return invoke(c, "readiness") }); err != nil {
			return rec, err
		}
	} else if !journal.Submitted || request.ClaimUID == "" {
		return rec, errors.New("observation stopped before a pinned writer submission; recovery cannot create or adopt one")
	}
	if journal.Receipt.Terminal == nil {
		bounded, cancel := recallObserveManagerBounded(ctx, request, time.Duration(request.Bounds.Work+request.Bounds.CooperativeStop+request.Bounds.Escalation+request.Bounds.BackendConfirmation+request.Bounds.TerminalPersistence), resume)
		err := invoke(bounded, "recover")
		cancel()
		if err != nil {
			return rec, err
		}
		if journal.Receipt.Terminal == nil {
			return rec, errors.New("same observation has no terminal receipt; claim and host remain held")
		}
	}
	if !journal.TerminalPersisted {
		if err := interval("terminal_persistence", func(c context.Context) error { return invoke(c, "terminal_persistence") }); err != nil {
			return rec, err
		}
		journal.TerminalPersisted = true
		if err := save(); err != nil {
			return rec, err
		}
	}
	if !journal.WriterCleaned {
		if err := interval("cleanup", func(c context.Context) error { return invoke(c, "cleanup") }); err != nil {
			return rec, err
		}
		journal.WriterCleaned = true
		if err := save(); err != nil {
			return rec, err
		}
	}
	if !journal.Collected {
		if err := interval("collection", func(c context.Context) error {
			if err := verify(c); err != nil {
				return err
			}
			collection, err := cluster.collect(c, request, filepath.Join(dir, "private"))
			if err != nil {
				return fmt.Errorf("observation collection failed; retain original claim and retry collection only: %w", err)
			}
			if err := verify(c); err != nil {
				return err
			}
			if collection.Schema != "recall-observation-collection-v1" || collection.Claim != request.claim() || collection.ClaimUID != request.ClaimUID || !collection.Retained {
				return errors.New("collection receipt is not this original retained observation")
			}
			if err := verifyRecallObserveFiles(filepath.Join(dir, "private"), collection.Files); err != nil {
				return err
			}
			journal.Receipt.Collection = &collection
			return nil
		}); err != nil {
			return rec, err
		}
		journal.Collected = true
		if err := save(); err != nil {
			return rec, err
		}
	}
	check, cancel := recallObserveManagerBounded(ctx, request, time.Duration(request.Bounds.TerminalPersistence), resume)
	err = verify(check)
	cancel()
	if err != nil {
		return rec, err
	}
	private := filepath.Join(dir, "private")
	if err := verifyRecallObserveFiles(private, journal.Receipt.Collection.Files); err != nil {
		return rec, err
	}
	actual := map[string]recallCollectedFile{}
	var overhead int64
	for _, file := range journal.Receipt.Collection.Files {
		actual[file.Name] = file
		if file.Name != "output/evidence.jsonl" {
			overhead += file.Bytes
		}
	}
	evidence, present := actual["output/evidence.jsonl"]
	journal.Receipt.EvidenceAbsent = !present
	journal.Receipt.BackendsUnknown = 1
	if evidence.Bytes > request.EvidenceBytes || overhead > 1<<30 {
		return rec, errors.New("observation exceeds retained evidence or overhead allowance")
	}
	if _, exists := actual["outcome/intervals.json"]; exists {
		if err := mergeRecallObserveWriterIntervals(private, request, journal.Receipt.Intervals); err != nil {
			return rec, err
		}
	}
	var evidenceBackends []recallObserveBackend
	var evidenceErr error
	if present {
		evidenceBackends, evidenceErr = readRecallObserveEvidence(filepath.Join(private, "output/evidence.jsonl"), request)
	}
	if _, exists := actual["outcome/monitor.json"]; exists && evidenceErr == nil {
		confirmation, err := recallObserveMonitorFromCollection(private, request, evidenceBackends, present)
		if err != nil {
			return rec, err
		}
		journal.Receipt.BackendsTerminal, journal.Receipt.BackendsUnknown = confirmation.Terminal, confirmation.Unknown
	}
	if err := writeRecallDispositionJSON(filepath.Join(dir, "observation-collection.json"), journal.Receipt.Collection); err != nil {
		return rec, err
	}
	if journal.Receipt.Terminal.Condition == "Lost" || journal.Receipt.Terminal.ExitStatus == nil || evidenceErr != nil {
		return rec, exitStatusError{5, errors.New("lost or partial observation collected; unconfirmed backends remain unknown and no second observation starts")}
	}
	stdout, err := os.Open(filepath.Join(private, "outcome/stdout"))
	if err != nil {
		return rec, exitStatusError{5, errors.New("observation producer never ran or output was lost; setup receipts retained")}
	}
	defer stdout.Close()
	processExit, err := os.ReadFile(filepath.Join(private, "outcome/exit"))
	if err != nil {
		return rec, exitStatusError{5, errors.New("producer exit absent; readiness/setup failure is not a producer result")}
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(processExit)))
	if err != nil {
		return rec, errors.New("observation producer exit is invalid")
	}
	if code < 0 || code > 255 {
		return rec, errors.New("observation producer exit is outside its valid range")
	}
	protocol, err := parseRecallObserveProtocol(stdout, request.ContentVersion, &code)
	if err != nil {
		return rec, err
	}
	if !present && code == 0 {
		return rec, errors.New("finished observation is missing its private manifest")
	}
	if !present && !observationOneOf(protocol.Outcome, "input_refused", "setup_failed") {
		return rec, exitStatusError{5, errors.New("observation manifest absent without a preread refusal; host remains held")}
	}
	if protocol.Outcome == "input_refused" && present {
		return rec, errors.New("preread refusal contradicts retained observation evidence")
	}
	journal.Receipt.Protocol, journal.Receipt.Outcome = protocol, protocol.Outcome
	journal.Receipt.HostResumePermitted = journal.Receipt.BackendsUnknown == 0 && time.Now().Before(request.ApprovedUntil)
	for _, line := range protocol.Lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return rec, err
		}
	}
	if !journal.Receipt.HostResumePermitted || protocol.Outcome == "incomplete" {
		return rec, exitStatusError{5, errors.New("observation incomplete or backend state unknown; retained host hold does not extend lifetime")}
	}
	if protocol.Outcome == "input_refused" {
		return rec, exitStatusError{3, errors.New("observation refused input before any evidence")}
	}
	if protocol.Outcome == "setup_failed" {
		return rec, exitStatusError{2, errors.New("observation identity or output setup failed")}
	}
	return rec, nil
}
