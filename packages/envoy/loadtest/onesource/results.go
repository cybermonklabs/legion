package onesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// InConfigMap keeps the record of a run in ConfigMaps, one for each half.
type InConfigMap struct{ *There }

// A ConfigMap holds at most one MiB, so a longer record stands in parts, which its own ConfigMap names
// only once they are all there. Two sets of parts take turns.
type parts struct {
	Set  int    `json:"set"`
	Many int    `json:"many"`
	Sum  string `json:"sum"`
}

const (
	partMost  = 900 << 10
	wholeKey  = "record"
	partsKey  = "parts"
	beatField = "alive_at"
)

func (p parts) name(of string, i int) string { return fmt.Sprintf("%s-part-%d-%d", of, p.Set, i+1) }

func (c InConfigMap) binary(ctx context.Context, name string) (map[string][]byte, error) {
	raw, err := c.got(ctx, "get", "configmap", name, "-o", "json")
	if err != nil {
		return nil, err
	}
	var object struct {
		BinaryData map[string][]byte `json:"binaryData"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, Fail("the ConfigMap of the result", err)
	}
	return object.BinaryData, nil
}

func (c InConfigMap) load(ctx context.Context, name string) (raw []byte, of parts, err error) {
	data, err := c.binary(ctx, name)
	if err != nil || len(data[partsKey]) == 0 {
		return data[wholeKey], parts{}, err
	}
	if err := json.Unmarshal(data[partsKey], &of); err != nil {
		return nil, parts{}, Fail("the ConfigMap of the result", err)
	}
	for i := range of.Many {
		part, err := c.binary(ctx, of.name(name, i))
		if err != nil {
			return nil, of, err
		}
		raw = append(raw, part[wholeKey]...)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != of.Sum {
		return nil, of, Refuse("the parts of the stored record do not belong together")
	}
	return raw, of, nil
}

func (c InConfigMap) store(ctx context.Context, name string, raw []byte, before parts) (parts, error) {
	var of parts
	content := map[string][]byte{wholeKey: raw}
	if len(raw) > partMost {
		sum := sha256.Sum256(raw)
		of = parts{Set: 3 - max(1, before.Set), Sum: hex.EncodeToString(sum[:])}
		for part := range slices.Chunk(raw, partMost) {
			if err := c.put(ctx, of.name(name, of.Many), map[string][]byte{wholeKey: part}); err != nil {
				return before, err
			}
			of.Many++
		}
		list, err := json.Marshal(of)
		if err != nil {
			return before, err
		}
		content = map[string][]byte{partsKey: list}
	}
	if err := c.put(ctx, name, content); err != nil {
		return before, err
	}
	return of, c.remove(ctx, name, before)
}

func (c InConfigMap) remove(ctx context.Context, name string, of parts) error {
	for i := range of.Many {
		if _, err := c.got(ctx, "delete", "configmap", of.name(name, i), "--ignore-not-found"); err != nil {
			return err
		}
	}
	return nil
}

// Read gives the record, with nothing for a half that has no ConfigMap yet.
func (c InConfigMap) Read(ctx context.Context) (record Record, err error) {
	for i, name := range c.Results {
		var raw []byte
		raw, c.stored[i], err = c.load(ctx, name)
		if notThere(err) && c.stored[i] == (parts{}) {
			continue
		}
		if err != nil {
			return Record{}, Fail("the ConfigMap of the result", err)
		}
		if record[i], err = decode(raw); err != nil {
			return Record{}, err
		}
	}
	return record, nil
}

// Write replaces the record.
func (c InConfigMap) Write(ctx context.Context, record Record) error {
	for i, half := range record {
		if half == nil {
			continue
		}
		raw, err := encode(half)
		if err != nil {
			return err
		}
		if c.stored[i], err = c.store(ctx, c.Results[i], raw, c.stored[i]); err != nil {
			return Fail("the ConfigMap of the result", err)
		}
	}
	return nil
}

// Aside gives the record of a half another name.
func (c InConfigMap) Aside(ctx context.Context, half int, copied string) error {
	name := c.Results[half-1]
	raw, of, err := c.load(ctx, name)
	if err != nil {
		return Fail("the ConfigMap of the result", err)
	}
	if _, err := c.store(ctx, name+"-"+aside(copied), raw, parts{}); err != nil {
		return Fail("the ConfigMap of the result", err)
	}
	if _, err := c.got(ctx, "delete", "configmap", name, "--ignore-not-found"); err != nil {
		return Fail("the ConfigMap of the result", err)
	}
	c.stored[half-1] = parts{}
	return c.remove(ctx, name, of)
}

// Beat writes the time into both ConfigMaps, as a field of its own.
func (c InConfigMap) Beat(ctx context.Context, at time.Time) error {
	field := fmt.Sprintf(`{"data":{%q:%q}}`, beatField, at.UTC().Format(time.RFC3339))
	for _, name := range c.Results {
		if _, err := c.got(ctx, "patch", "configmap", name, "--type", "merge", "-p", field); err != nil && !notThere(err) {
			return Fail("the ConfigMap of the result", err)
		}
	}
	return nil
}

func aside(copied string) string {
	return strings.Trim(strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			return c
		}
		return '-'
	}, strings.ToLower(copied[:min(len(copied), 40)])), "-")
}
