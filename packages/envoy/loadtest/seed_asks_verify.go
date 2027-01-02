package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strconv"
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
	for _, largest := range []bool{true, false} {
		var phase []int
		for i, check := range checks {
			if check.Largest == largest && selected[i] {
				phase = append(phase, i)
			}
		}
		if err := parallelSeedWrites(ctx, len(phase), func(ctx context.Context, i int) error {
			check := checks[phase[i]]
			observation, err := readSeedObservation(ctx, a, check)
			if err != nil {
				return fmt.Errorf("%s member %s: %w", check.Counts[0].Population, check.Member, err)
			}
			return checkSeedSample([]seedObservation{observation})
		}); err != nil {
			return err
		}
	}
	return nil
}

func readSeedObservation(ctx context.Context, a *api, c askSeedCheck) (seedObservation, error) {
	obs := seedObservation{Check: c, Counts: make([]int, len(c.Counts))}
	base, err := url.Parse(c.Path)
	if err != nil || !strings.HasPrefix(base.Path, "/api/v2/") {
		return obs, fmt.Errorf("not a verification route: %q", c.Path)
	}
	answer, err := obs.read(ctx, a, c.Path)
	if err != nil {
		return obs, err
	}
	if _, isList := answer["items"].([]any); isList {
		query := base.Query()
		query.Set("limit", strconv.Itoa(listPageLimit(c.Path)))
		rows, err := wholeList(func(held int) (page listPage[any], err error) {
			if held > 0 {
				if answer, err = obs.read(ctx, a, base.Path+"?"+query.Encode()); err != nil {
					return page, err
				}
			}
			page.Items, _ = answer["items"].([]any)
			read := held + len(page.Items)
			if total, counted := answer["total"].(json.Number); counted {
				query.Set("offset", strconv.Itoa(read))
				count, err := strconv.Atoi(total.String())
				page.Total = &count
				return page, err
			}
			page.Total = &read
			if len(page.Items) == 0 {
				return page, nil
			}
			read++
			last, _ := page.Items[len(page.Items)-1].(map[string]any)
			at, _ := last["dismissed_at"].(string)
			id, _ := last["thread_id"].(string)
			before := at + "," + id
			if at == "" || id == "" || query.Get("before") == before {
				return page, fmt.Errorf("a list with no total, whose last row has no new position: %q", before)
			}
			query.Set("before", before)
			return page, nil
		})
		if err != nil {
			return obs, fmt.Errorf("the list %s: %w", c.Path, err)
		}
		answer["items"] = rows
	}
	for i, want := range c.Counts {
		got, err := seedFieldCount(answer, want.Field)
		if err != nil {
			return obs, fmt.Errorf("%s: %w", want.Population, err)
		}
		obs.Counts[i] = got
	}
	return obs, nil
}

func (o *seedObservation) read(ctx context.Context, a *api, path string) (map[string]any, error) {
	res := a.call(ctx, "GET", path, who{person: o.Check.Login}, nil)
	if !res.ok() {
		return nil, fmt.Errorf("GET %s: %d %s %v", path, res.status, trunc(res.body), res.err)
	}
	o.Bytes += len(res.body)
	dec := json.NewDecoder(bytes.NewReader(res.body))
	dec.UseNumber()
	var answer map[string]any
	if err := dec.Decode(&answer); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(res.body[dec.InputOffset():])) != 0 {
		return nil, fmt.Errorf("unexpected data after JSON answer")
	}
	if o.Check.TextBytes > 0 {
		o.TextBytes += seedAnswerTextBytes(answer)
	}
	return answer, nil
}

func seedAnswerTextBytes(value any) int {
	var n int
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			n += seedAnswerTextBytes(item)
		}
	case map[string]any:
		for field, item := range value {
			switch field {
			case "body", "question", "subject", "first_line", "text":
				text, _ := item.(string)
				n += len(text)
			case "answer", "previous", "reply", "thread", "replies", "edits", "answers", "items":
				n += seedAnswerTextBytes(item)
			}
		}
	}
	return n
}

func seedFieldCount(answer map[string]any, field string) (int, error) {
	turn, byTurn := strings.CutPrefix(field, "waiting_on:")
	if field == "waiting_on_person" || byTurn {
		rows, ok := answer["items"].([]any)
		if !ok {
			return 0, fmt.Errorf("expected a list for %s", field)
		}
		var count int
		people := make(map[string]struct{})
		for _, item := range rows {
			row, _ := item.(map[string]any)
			if byTurn {
				if row["waiting_on"] == turn {
					count++
				}
				continue
			}
			person, _ := row["waiting_on_person"].(string)
			if person == "" {
				return 0, fmt.Errorf("open ask has no waiting_on_person")
			}
			people[person] = struct{}{}
		}
		if byTurn {
			return count, nil
		}
		return len(people), nil
	}
	obj := answer
	if key, ok := strings.CutPrefix(field, "thread."); ok {
		obj, _ = obj["thread"].(map[string]any)
		field = key
	}
	key, kind, byKind := strings.Cut(field, ":")
	value, ok := obj[key]
	if !ok {
		return 0, fmt.Errorf("missing answer field %s", field)
	}
	if key == "referenced_by_count" {
		number, ok := value.(json.Number)
		if !ok {
			return 0, fmt.Errorf("expected an integer %s", field)
		}
		return strconv.Atoi(number.String())
	}
	if value == nil {
		return 0, nil
	}
	list, ok := value.([]any)
	if !ok {
		return 0, fmt.Errorf("expected a JSON list for %s", field)
	}
	if !byKind {
		return len(list), nil
	}
	var count int
	parentKind, itemBlock := strings.CutSuffix(kind, "_block")
	for _, item := range list {
		edge, _ := item.(map[string]any)
		node, _ := edge["node"].(map[string]any)
		nodeKind, _ := node["kind"].(string)
		if nodeKind == kind {
			count++
		} else if itemBlock && nodeKind == "block" {
			parent, _ := node["parent"].(map[string]any)
			if parent["kind"] == parentKind {
				count++
			}
		}
	}
	return count, nil
}
