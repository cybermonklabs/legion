// Package hubend ends a pod or an account at each program that stores a half of the end, and says which halves
// stand.
package hubend

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/natscred"
)

// The halves of an end. By Broker the secrets broker's own routes refuse the ended one, and by Hub the NATS hub
// refuses it and its connections are cut.
const (
	Broker = "broker"
	Hub    = "hub"
)

// The exit codes of the command.
const (
	ExitOut     = 0
	ExitRefused = 1
	ExitUsage   = 2
	ExitNotYet  = 75
)

const (
	answerWait    = 10 * time.Second
	longestAnswer = 1 << 20
)

// End names the pod or the account that ends, and why.
type End struct {
	PodUID, Account, Reason string
	WithoutCipher           bool // the stack has no secrets broker, so the hub's half is the whole end
}

// Programs are the addresses that take the end. An empty one is not asked.
type Programs struct{ Cipher, Login string }

// Heard is what one program answered.
type Heard struct {
	Halves        []string  // each half that the answer proves
	At            time.Time // when the end counts from, zero where the answer does not say it
	Ended         []string  // what ended with it, in words
	GoOn          []string  // the panes of an ended account that go on
	Code, Message string    // of a refusal
	Elsewhere     string    // the address that it names for the other half, for a person to read
	Again         bool      // the same call can still change something
}

// Report is what each program answered, nil for one that was not asked, and the halves that none has proven.
type Report struct {
	Cipher, Login *Heard
	Missing       []string
}

// CheckAddress says why base may not get the operator's token, and nothing where it may.
func CheckAddress(base string) error {
	parsed, err := url.Parse(base)
	if err != nil || !cipherclient.TrustedBrokerURL(base) || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("the URL must be https, or http on a loopback host, with no credential and no query")
	}
	return nil
}

// Run sends the end once to each program, at the same time, and gives each 10 seconds for its answer.
func Run(ctx context.Context, end End, at Programs, token natscred.TokenReader) Report {
	var report Report
	var asked sync.WaitGroup
	ask := func(base string, cipher bool) *Heard {
		if base == "" {
			return nil
		}
		heard := &Heard{}
		asked.Go(func() { *heard = askOne(ctx, end, base, cipher, token) })
		return heard
	}
	report.Cipher, report.Login = ask(at.Cipher, true), ask(at.Login, false)
	asked.Wait()
	needed := []string{Broker, Hub}
	if end.WithoutCipher && (report.Login == nil || report.Login.Elsewhere == "") {
		needed = []string{Hub}
	}
	for _, half := range needed {
		if !report.Cipher.proves(half) && !report.Login.proves(half) {
			report.Missing = append(report.Missing, half)
		}
	}
	return report
}

func (h *Heard) proves(half string) bool { return h != nil && slices.Contains(h.Halves, half) }

func askOne(ctx context.Context, end End, base string, cipher bool, token natscred.TokenReader) Heard {
	bearer, err := token.Read()
	if err != nil {
		return Heard{Message: err.Error()}
	}
	body, err := json.Marshal(struct {
		PodUID  string `json:"pod_uid,omitempty"`
		Account string `json:"account,omitempty"`
		Reason  string `json:"reason"`
	}{end.PodUID, end.Account, end.Reason})
	if err != nil {
		return Heard{Message: err.Error()}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/nats/ends", bytes.NewReader(body))
	if err != nil {
		return Heard{Message: "the request could not be made"}
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout:       answerWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		if failed := (*url.Error)(nil); errors.As(err, &failed) {
			err = failed.Err
		}
		return Heard{Message: "no answer: " + err.Error(), Again: true}
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, longestAnswer))
	if err != nil {
		return Heard{Message: "no whole answer: " + err.Error(), Again: true}
	}
	return read(response.StatusCode, raw, end, cipher)
}

type answer struct {
	PodUID      string    `json:"pod_uid"`
	Account     string    `json:"account"`
	EndedAt     time.Time `json:"ended_at"`
	Confirms    []string  `json:"confirms"`
	Logins      *int      `json:"machine_logins_ended"`
	Enrollments *int      `json:"enrollments_ended"`
	Panes       []string  `json:"panes_that_go_on"`
	OtherHalf   *struct {
		URL string `json:"url"`
	} `json:"other_half"`
	Code    string `json:"code"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

func read(status int, raw []byte, end End, cipher bool) Heard {
	var said answer
	if json.Unmarshal(raw, &said) != nil {
		said = answer{}
	}
	if status == http.StatusOK && (said.EndedAt.IsZero() || said.PodUID != end.PodUID || said.Account != strings.TrimPrefix(end.Account, "google:")) {
		return Heard{Message: "its 200 is not the answer to this end"}
	}
	heard := Heard{
		At: said.EndedAt, GoOn: said.Panes, Code: said.Code, Message: said.Error,
		Again: status == http.StatusTooManyRequests || status >= http.StatusInternalServerError,
	}
	if said.OtherHalf != nil {
		heard.Elsewhere = cmp.Or(said.OtherHalf.URL, "no address")
	}
	if heard.Code == "" {
		heard.Code, heard.Message = said.Error, said.Message
	}
	if heard.Code == "" && status != http.StatusOK {
		heard.Code = "http_" + strconv.Itoa(status)
	}
	both := said.Logins != nil && said.Enrollments != nil
	if both {
		heard.Ended = []string{counted(*said.Logins, "machine login"), counted(*said.Enrollments, "enrollment")}
	}
	switch confirmed := status == http.StatusOK || status == http.StatusConflict || status == http.StatusServiceUnavailable; {
	case confirmed && said.Confirms != nil:
		for _, half := range []string{Broker, Hub} {
			if slices.Contains(said.Confirms, half) {
				heard.Halves = append(heard.Halves, half)
			}
		}
	case status != http.StatusOK:
	case !cipher:
		heard.Message = "its answer does not say which half stands"
	case both:
		heard.Halves = []string{Broker, Hub}
	default:
		heard.Halves, heard.Message = []string{Hub}, "its release stores no end for the broker's own routes"
	}
	return heard
}

func counted(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// Told is what the command says about the report of end at those programs, and the code that it ends with.
func (r Report) Told(end End, at Programs) (text string, code int) {
	var said strings.Builder
	var since time.Time
	for _, program := range []struct {
		address string
		heard   *Heard
	}{{at.Cipher, r.Cipher}, {at.Login, r.Login}} {
		heard := program.heard
		if heard == nil {
			continue
		}
		said.WriteString(heard.told(program.address))
		if !heard.At.IsZero() && (since.IsZero() || heard.At.Before(since)) {
			since = heard.At
		}
	}
	ended, otherwise := "pod "+end.PodUID, "delete the pod"
	if end.Account != "" {
		ended, otherwise = "account "+end.Account, "take away the key or the credentials that make its tokens, and they run out within an hour"
	}
	if len(r.Missing) == 0 {
		refuse := "the broker's routes and the hub refuse"
		if end.WithoutCipher {
			refuse = "the hub refuses"
		}
		fmt.Fprintf(&said, "out: %s %s%s\n", refuse, ended, sinceWhen(since))
		return said.String(), ExitOut
	}
	missing := halves(r.Missing) + " missing"
	switch {
	case end.WithoutCipher && slices.Contains(r.Missing, Broker):
		fmt.Fprintf(&said, "NOT OUT YET: %s. This stack has a secrets broker (the answer names %s). Leave out --without-cipher and add --cipher-url with its address.\n", missing, plain(r.Login.Elsewhere))
		return said.String(), ExitNotYet
	case r.againHelps():
		fmt.Fprintf(&said, "NOT OUT YET: %s. Send the same command again.\n", missing)
		return said.String(), ExitNotYet
	case r.Login == nil && r.Cipher != nil && slices.Contains(r.Missing, Hub) && (r.Cipher.Code == "cut_off" || r.Cipher.Elsewhere != ""):
		named := ""
		if r.Cipher.Elsewhere != "" {
			named = " (the answer names " + plain(r.Cipher.Elsewhere) + ")"
		}
		fmt.Fprintf(&said, "NOT OUT YET: %s. Add --login-url with the address of this stack's login%s. A stack that has no such program cannot cut: %s.\n", missing, named, otherwise)
		return said.String(), ExitNotYet
	}
	fmt.Fprintf(&said, "NOT OUT: %s, and the same command again does not change that.", missing)
	if r.Cipher != nil && r.Cipher.Code == "cut_off" || r.Login != nil && r.Login.Code == "cut_off" {
		fmt.Fprintf(&said, " Switch the cut on with the settings that the answer names, or %s.", otherwise)
	}
	said.WriteString("\n")
	return said.String(), ExitRefused
}

func (r Report) againHelps() bool {
	return r.Cipher != nil && r.Cipher.Again || r.Login != nil && r.Login.Again && slices.Contains(r.Missing, Hub)
}

func (h *Heard) told(address string) string {
	var said strings.Builder
	stands := "it confirms no half"
	if len(h.Halves) > 0 {
		stands = halves(h.Halves) + " stored" + sinceWhen(h.At)
	}
	fmt.Fprintf(&said, "%s: %s\n", address, stands)
	if why := slices.DeleteFunc([]string{plain(h.Code), plain(h.Message)}, func(word string) bool { return word == "" }); len(why) > 0 {
		fmt.Fprintf(&said, "  %s\n", strings.Join(why, ": "))
	}
	if len(h.Ended) > 0 {
		fmt.Fprintf(&said, "  ended with it: %s\n", strings.Join(h.Ended, ", "))
	}
	for _, pane := range h.GoOn {
		fmt.Fprintf(&said, "  this pane goes on: %s\n", plain(pane))
	}
	return said.String()
}

func halves(named []string) string {
	if len(named) == 1 {
		return "the " + named[0] + "'s half is"
	}
	return "the broker's half and the hub's half are"
}

func sinceWhen(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return " since " + at.UTC().Format(time.RFC3339)
}

func plain(text string) string {
	if strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) {
		return strconv.QuoteToASCII(text)
	}
	return text
}
