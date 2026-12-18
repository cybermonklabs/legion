package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

// runRegister registers every session of the sets through the listener's own route, as an agent's
// plugin does: one POST /v1/interests/subscribe each, which writes the interest and, for a
// self-subscribed session, the session record. Each asks for the session's own consumer, as a
// plugin does, since the listener refuses a registration that asks for none (409 not_requested)
// unless it comes from @sjawhar/pi-envoy 14.1.0 or later, which the rig does not name, and writes
// nothing for it. The epoch is the string a plugin mints for one NATS connection, and one run of
// this command is one such connection, so every registration of it sends the same one. The body is
// the listener's own type (listenerwire.SubscribeRequest).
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
	type job struct {
		set   recordSet
		index int
	}
	jobs := make(chan job)
	errs := make(chan error, *workers)
	client := &http.Client{Timeout: 30 * time.Second}
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: fmt.Sprintf("refillrig-%d", os.Getpid())}
	var wg sync.WaitGroup
	for range *workers {
		wg.Go(func() {
			for j := range jobs {
				body, _ := json.Marshal(listenerwire.SubscribeRequest{
					SessionID:      sessionID(j.set.name, j.index),
					Dir:            sessionDir(j.set.name, j.set.variant),
					Title:          sessionTitle(j.set.name, j.index, j.set.variant),
					Topics:         topics(j.index, *role),
					SelfSubscribed: true,
					Delivery:       delivery,
				})
				resp, err := client.Post(*url+"/v1/interests/subscribe", "application/json", bytes.NewReader(body))
				if err == nil {
					answer, _ := redact.ReadAnswer(resp, 64<<10)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("subscribe %s: %d %s", sessionID(j.set.name, j.index), resp.StatusCode, answer.Words())
					}
				}
				if err != nil {
					select {
					case errs <- err:
					default:
					}
				}
			}
		})
	}
	started := time.Now()
	n := 0
	for _, set := range sets {
		for index := range set.count {
			jobs <- job{set, index}
			n++
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errs:
		return err
	default:
	}
	fmt.Printf("registered %d sessions through %s/v1/interests/subscribe in %s\n", n, *url, time.Since(started).Round(time.Millisecond))
	return nil
}
