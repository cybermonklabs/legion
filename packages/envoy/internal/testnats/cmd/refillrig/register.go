package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	registerRetryWindow = 10 * time.Second
	registerRetryWait   = time.Second
)

func runRegister(args []string) error {
	flags := flag.NewFlagSet("register", flag.ContinueOnError)
	url := flags.String("url", "", "listener URL")
	spec := flags.String("sets", "", "record sets, name=count[:variant],...")
	role := flags.String("role", "", "role the first session of each set holds")
	workers := flags.Int("concurrency", 8, "requests in flight")
	if err := flags.Parse(args); err != nil {
		return err
	}
	sets, err := parseSets(*spec)
	if err != nil {
		return err
	}
	jobs := make(chan registerJob)
	client := &http.Client{Timeout: 30 * time.Second}
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: fmt.Sprintf("refillrig-%d", os.Getpid())}
	var (
		mu        sync.Mutex
		failure   error
		refused   int
		firstSeen string
	)
	stop := make(chan struct{})
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if failure == nil {
			failure = err
			close(stop)
		}
	}
	onRefused := func(answer string) {
		mu.Lock()
		refused++
		if firstSeen == "" {
			firstSeen = answer
		}
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for range *workers {
		wg.Go(func() {
			registerJobs(jobs, stop, func(j registerJob) {
				body, _ := json.Marshal(listenerwire.SubscribeRequest{
					SessionID:      sessionID(j.set.name, j.index),
					Dir:            sessionDir(j.set.name, j.set.variant),
					Title:          sessionTitle(j.set.name, j.index, j.set.variant),
					Topics:         topics(j.index, *role),
					SelfSubscribed: true,
					Delivery:       delivery,
				})
				if err := registerOne(client, *url, sessionID(j.set.name, j.index), body, time.Now, time.Sleep, onRefused); err != nil {
					fail(err)
				}
			})
		})
	}
	started := time.Now()
	n := 0
send:
	for _, set := range sets {
		for index := range set.count {
			select {
			case jobs <- registerJob{set, index}:
				n++
			case <-stop:
				break send
			}
		}
	}
	close(jobs)
	wg.Wait()
	if failure != nil {
		return failure
	}
	fmt.Printf("registered %d sessions through %s/v1/interests/subscribe in %s\n", n, *url, time.Since(started).Round(time.Millisecond))
	if refused > 0 {
		fmt.Printf("%d of them were refused with an answer that says to ask again and registered on a later send; the first such answer: %s\n", refused, firstSeen)
	}
	return nil
}

type registerJob struct {
	set   recordSet
	index int
}

func registerJobs(jobs <-chan registerJob, stop <-chan struct{}, register func(registerJob)) {
	for j := range jobs {
		select {
		case <-stop:
			continue
		default:
		}
		register(j)
	}
}

func registerOne(client *http.Client, url, id string, body []byte, now func() time.Time, pause func(time.Duration), onRefused func(string)) error {
	var first time.Time
	for {
		resp, err := client.Post(url+"/v1/interests/subscribe", "application/json", bytes.NewReader(body))
		if err != nil {
			return err
		}
		answer, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		err = fmt.Errorf("subscribe %s: %d %s", id, resp.StatusCode, bytes.TrimSpace(answer))
		if !askAgain(resp, answer) {
			return err
		}
		if first.IsZero() {
			first = now()
			onRefused(err.Error())
		}
		wait := retryAfter(resp.Header.Get("Retry-After"))
		if now().Add(wait).Sub(first) > registerRetryWindow {
			return fmt.Errorf("%w (refused since %s, past the %s the rig sends a registration again for)", err, now().Sub(first).Round(time.Millisecond), registerRetryWindow)
		}
		pause(wait)
	}
}

func askAgain(resp *http.Response, answer []byte) bool {
	if resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	if resp.Header.Get("Retry-After") != "" {
		return true
	}
	var refusal listenerwire.DeliveryRefusal
	return json.Unmarshal(answer, &refusal) == nil && (refusal.Code == listenerwire.CodeConsumerError || refusal.Reason == listenerwire.CodeConsumerError)
}

func retryAfter(header string) time.Duration {
	if seconds, err := strconv.Atoi(header); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return registerRetryWait
}
