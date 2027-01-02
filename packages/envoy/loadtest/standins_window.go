package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const standInsServedStartFile = "stand-ins-served-start.json"

const standInServedWait = 5 * time.Second

type standInAddress struct {
	key, url string
}

func parseStandIns(value string) ([]standInAddress, error) {
	if value == "" {
		return nil, nil
	}
	var out []standInAddress
	for pair := range strings.SplitSeq(value, ",") {
		key, base, _ := strings.Cut(pair, "=")
		at, err := url.Parse(base)
		if key == "" || err != nil || at.Host == "" || (at.Scheme != "http" && at.Scheme != "https") {
			return nil, fmt.Errorf("-stand-ins names %q, which is no KEY=URL", pair)
		}
		out = append(out, standInAddress{key: key, url: strings.TrimSuffix(base, "/")})
	}
	return out, nil
}

// standInsClient trusts any certificate: a stand-in that serves TLS signs its own.
func standInsClient() *http.Client {
	return &http.Client{Timeout: standInServedWait, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
}

// readStandInsServedAt reads what each stand-in had served when the window opened. A stand-in counts a
// call at its answer or when its caller leaves, so the warm-up's calls are in this reading, and a call
// that began in the warm-up and was left in the window is not. One that does not answer is not alive.
func readStandInsServedAt(ctx context.Context, client *http.Client, standIns []standInAddress, from time.Time, until func(context.Context, time.Time) bool) map[string]json.RawMessage {
	served := make(map[string]json.RawMessage, len(standIns))
	for _, s := range standIns {
		served[s.key] = json.RawMessage(`{"alive":false}`)
	}
	if !until(ctx, from) {
		return served
	}
	keys := map[string][]string{}
	for _, s := range standIns {
		keys[s.url] = append(keys[s.url], s.key)
	}
	var mu sync.Mutex
	var reads sync.WaitGroup
	for base, asked := range keys {
		reads.Go(func() {
			body, err := getOK(ctx, client, base+standInServedRoute)
			if err != nil {
				return
			}
			defer func() { _ = body.Close() }()
			var answer map[string]json.RawMessage
			if json.NewDecoder(body).Decode(&answer) != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, key := range asked {
				if counts, ok := answer[key]; ok {
					served[key] = counts
				}
			}
		})
	}
	reads.Wait()
	return served
}
