package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
)

const seedVerifySample = 200

type seedCount struct {
	Population string `json:"population"`
	Field      string `json:"field"`
	Want       int    `json:"want"`
	Rank       int    `json:"rank,omitempty"`
	Members    int    `json:"members,omitempty"`
}

type askSeedCheck struct {
	Member    string      `json:"member"`
	Path      string      `json:"path"`
	Login     string      `json:"login,omitempty"`
	Largest   bool        `json:"largest,omitempty"`
	Counts    []seedCount `json:"counts"`
	TextBytes int         `json:"text_bytes,omitempty"`
	MinBytes  int         `json:"min_bytes,omitempty"`
}

type seedObservation struct {
	Check     askSeedCheck
	Counts    []int
	Bytes     int
	TextBytes int
}

func checkSeedSample(sample []seedObservation) error {
	if len(sample) == 0 {
		return fmt.Errorf("seed readback: empty sample")
	}
	for _, observed := range sample {
		c := observed.Check
		if len(c.Counts) == 0 || len(observed.Counts) != len(c.Counts) {
			return fmt.Errorf("seed readback %s: missing count expectations or observations", c.Member)
		}
		for i, want := range c.Counts {
			got := observed.Counts[i]
			if got == want.Want {
				continue
			}
			var quantile string
			for _, pct := range censusPercentiles {
				if want.Rank > 0 && rankAt(pct, want.Members) == want.Rank {
					quantile = fmt.Sprintf(" at p%d", pct)
					break
				}
			}
			return fmt.Errorf("%s member %s%s: got %d, want %d", want.Population, c.Member, quantile, got, want.Want)
		}
		if observed.Bytes < c.MinBytes {
			return fmt.Errorf("%s member %s: got %d answer bytes, want at least %d", c.Counts[0].Population, c.Member, observed.Bytes, c.MinBytes)
		}
		if minText := (9*c.TextBytes + 9) / 10; observed.TextBytes < minText {
			return fmt.Errorf("%s member %s: got %d answer text bytes, want at least %d", c.Counts[0].Population, c.Member, observed.TextBytes, minText)
		}
	}
	return nil
}

func verifySeedAsks(ctx context.Context, a *api, checks []askSeedCheck) error {
	if len(checks) == 0 {
		return fmt.Errorf("seed readback: empty sample")
	}
	byPopulation := make(map[string][]int)
	order := make([]string, 0)
	selected := make([]bool, len(checks))
	for i, check := range checks {
		if len(check.Counts) == 0 {
			return fmt.Errorf("seed readback %s: no count expectations", check.Member)
		}
		if check.Largest {
			selected[i] = true
			continue
		}
		for _, c := range check.Counts {
			if _, ok := byPopulation[c.Population]; !ok {
				order = append(order, c.Population)
			}
			byPopulation[c.Population] = append(byPopulation[c.Population], i)
		}
	}
	rng := rand.New(rand.NewPCG(42, 650))
	for _, key := range order {
		indices := byPopulation[key]
		for i := range min(seedVerifySample, len(indices)) {
			j := i + rng.IntN(len(indices)-i)
			indices[i], indices[j] = indices[j], indices[i]
			selected[indices[i]] = true
		}
	}
	// Read the largest cases first. Refuse a short maximum before spending requests on the sample.
	for _, largest := range []bool{true, false} {
		for i, check := range checks {
			if check.Largest != largest || !selected[i] {
				continue
			}
			observation, err := readSeedObservation(ctx, a, check)
			if err != nil {
				return fmt.Errorf("%s member %s: %w", check.Counts[0].Population, check.Member, err)
			}
			if err := checkSeedSample([]seedObservation{observation}); err != nil {
				return err
			}
		}
	}
	return nil
}

func readSeedObservation(ctx context.Context, a *api, c askSeedCheck) (seedObservation, error) {
	obs := seedObservation{Check: c, Counts: make([]int, len(c.Counts))}
	path := c.Path
	if !strings.HasPrefix(path, "/api/v1/") {
		return obs, fmt.Errorf("not a verification route: %q", path)
	}
	for {
		res := a.call(ctx, "GET", path, who{person: c.Login}, nil)
		if !res.ok() {
			return obs, fmt.Errorf("GET %s: %d %s %v", path, res.status, trunc(res.body), res.err)
		}
		obs.Bytes += len(res.body)
		var obj map[string]json.RawMessage
		var rows []json.RawMessage
		body := bytes.TrimSpace(res.body)
		if len(body) != 0 && body[0] == '[' {
			if err := json.Unmarshal(body, &rows); err != nil {
				return obs, err
			}
		} else if err := json.Unmarshal(body, &obj); err != nil {
			return obs, err
		}
		if c.TextBytes > 0 {
			textBytes, err := seedAnswerTextBytes(body)
			if err != nil {
				return obs, err
			}
			obs.TextBytes += textBytes
		}
		for i, want := range c.Counts {
			got, err := seedFieldCount(body, obj, rows, want.Field)
			if err != nil {
				return obs, fmt.Errorf("%s: %w", want.Population, err)
			}
			obs.Counts[i] += got
		}
		if !strings.Contains(c.Path, "state=dismissed") {
			return obs, nil
		}
		var cursor string
		if raw := obj["next_cursor"]; raw != nil {
			if err := json.Unmarshal(raw, &cursor); err != nil {
				return obs, err
			}
		}
		if cursor == "" {
			return obs, nil
		}
		next := c.Path + "&cursor=" + url.QueryEscape(cursor)
		if next == path || obs.Counts[0] > c.Counts[0].Want {
			return obs, fmt.Errorf("unexpected dismissed cursor after %d rows (want %d)", obs.Counts[0], c.Counts[0].Want)
		}
		path = next
	}
}

// Count the text fields the seed wrote, rather than letting fixed JSON fields make a short
// body pass the byte check. A thread read may carry a wording or answer in more than one place.
type seedReadText struct {
	Body      string         `json:"body"`
	Question  string         `json:"question"`
	Subject   string         `json:"subject"`
	FirstLine string         `json:"first_line"`
	Text      string         `json:"text"`
	Answer    *seedReadText  `json:"answer"`
	Ask       *seedReadText  `json:"ask"`
	Comment   *seedReadText  `json:"comment"`
	Previous  *seedReadText  `json:"previous"`
	Reply     *seedReadText  `json:"reply"`
	Thread    *seedReadText  `json:"thread"`
	Replies   []seedReadText `json:"replies"`
	Edits     []seedReadText `json:"edits"`
	Answers   []seedReadText `json:"answers"`
	Rows      []seedReadText `json:"rows"`
}

func (r *seedReadText) size() int {
	if r == nil {
		return 0
	}
	n := len(r.Body) + len(r.Question) + len(r.Subject) + len(r.FirstLine) + len(r.Text)
	n += r.Answer.size() + r.Ask.size() + r.Comment.size() + r.Previous.size() + r.Reply.size() + r.Thread.size()
	for _, list := range [][]seedReadText{r.Replies, r.Edits, r.Answers, r.Rows} {
		for i := range list {
			n += list[i].size()
		}
	}
	return n
}

func seedAnswerTextBytes(body []byte) (int, error) {
	if len(body) > 0 && body[0] == '[' {
		var rows []seedReadText
		if err := json.Unmarshal(body, &rows); err != nil {
			return 0, err
		}
		return (&seedReadText{Rows: rows}).size(), nil
	}
	var read seedReadText
	if err := json.Unmarshal(body, &read); err != nil {
		return 0, err
	}
	return read.size(), nil
}

func seedFieldCount(body []byte, obj map[string]json.RawMessage, rows []json.RawMessage, field string) (int, error) {
	if field == "$" {
		if len(body) != 0 && body[0] == '[' {
			return len(rows), nil
		}
		return 0, fmt.Errorf("expected a JSON list")
	}
	if field == "waiting_on_person" {
		people := make(map[string]struct{})
		for _, raw := range rows {
			var row struct {
				Person string `json:"waiting_on_person"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				return 0, err
			}
			if row.Person == "" {
				return 0, fmt.Errorf("open ask has no waiting_on_person")
			}
			people[row.Person] = struct{}{}
		}
		return len(people), nil
	}
	if turn, ok := strings.CutPrefix(field, "waiting_on:"); ok {
		var got int
		for _, raw := range rows {
			var row struct {
				WaitingOn string `json:"waiting_on"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				return 0, err
			}
			if row.WaitingOn == turn {
				got++
			}
		}
		return got, nil
	}
	if key, ok := strings.CutPrefix(field, "ask."); ok {
		if err := json.Unmarshal(obj["ask"], &obj); err != nil {
			return 0, err
		}
		field = key
	}
	key, kind, byKind := strings.Cut(field, ":")
	raw, ok := obj[key]
	if !ok {
		return 0, fmt.Errorf("missing answer field %s", field)
	}
	if key == "referenced_by_count" {
		var count *int
		if err := json.Unmarshal(raw, &count); err != nil {
			return 0, err
		}
		if count == nil {
			return 0, fmt.Errorf("null referenced_by_count")
		}
		return *count, nil
	}
	if !byKind {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return 0, err
		}
		return len(list), nil
	}
	var edges []struct {
		From struct {
			Kind string `json:"kind"`
		} `json:"from"`
	}
	if err := json.Unmarshal(raw, &edges); err != nil {
		return 0, err
	}
	var count int
	for _, edge := range edges {
		if edge.From.Kind == kind {
			count++
		}
	}
	return count, nil
}
