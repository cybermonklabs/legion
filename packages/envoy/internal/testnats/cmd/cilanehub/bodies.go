package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type setFile struct {
	Name   string    `json:"name"`
	Bodies []setBody `json:"bodies"`
}

// setBody is one body of a set, written as <name>.json. From is the recorded body it starts from,
// a file of -fixtures, or body:<name> for a body of the set listed before it. Then, each in the
// order of its paths (so a parent is set before its children): Set gives a path a JSON value; Copy
// gives a path the value at another path of the same body; Fill gives a path a string of Length
// characters, Text repeated and cut. A path is dot-separated: each token a key of an object, or the
// index of an element of an array; Set makes the objects a path names that are missing.
type setBody struct {
	Name string            `json:"name"`
	From string            `json:"from"`
	Set  map[string]any    `json:"set"`
	Copy map[string]string `json:"copy"`
	Fill map[string]struct {
		Text   string `json:"text"`
		Length int    `json:"length"`
	} `json:"fill"`
}

// bodies writes each body of the set file -set into -out as <name>.json, compact as GitHub sends a
// body, with every number as the recorded body or the set writes it, and prints for each its size
// and how many GitHub-lane envelopes contracts.GithubEnvelopes gives it.
func bodies(args []string) error {
	fs := flag.NewFlagSet("bodies", flag.ExitOnError)
	fixtures := fs.String("fixtures", "", "the directory of recorded GitHub bodies")
	setPath := fs.String("set", "", "the set file")
	out := fs.String("out", "", "the directory the bodies are written to")
	_ = fs.Parse(args)
	set, err := readSet(*setPath)
	if err != nil {
		return err
	}
	made, err := deriveSet(set, *fixtures)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for _, b := range set.Bodies {
		body := made[b.Name]
		if err := os.WriteFile(filepath.Join(*out, b.Name+".json"), body, 0o644); err != nil {
			return err
		}
		fmt.Printf("bodies: %s %s %d bytes, %d GitHub-lane envelopes\n", set.Name, b.Name, len(body), githubLaneEnvelopes(eventOf(b.Name), "d", body))
	}
	return nil
}

func readSet(path string) (setFile, error) {
	var set setFile
	raw, err := os.ReadFile(path)
	if err != nil {
		return set, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&set); err != nil {
		return set, fmt.Errorf("%s: %w", path, err)
	}
	if set.Name == "" || len(set.Bodies) == 0 {
		return set, fmt.Errorf("%s names no set or no body", path)
	}
	return set, nil
}

func deriveSet(set setFile, fixtures string) (map[string][]byte, error) {
	made := map[string][]byte{}
	for _, b := range set.Bodies {
		if b.Name == "" || strings.ContainsAny(b.Name, "/\\") || eventOf(b.Name) == b.Name {
			return nil, fmt.Errorf("body %q: a name is <event>-<rest>, with no path separator", b.Name)
		}
		if _, dup := made[b.Name]; dup {
			return nil, fmt.Errorf("two bodies are named %q", b.Name)
		}
		var raw []byte
		if earlier, ok := strings.CutPrefix(b.From, "body:"); ok {
			if raw, ok = made[earlier]; !ok {
				return nil, fmt.Errorf("body %s: from %s, which no earlier body of the set is", b.Name, b.From)
			}
		} else {
			var err error
			if raw, err = os.ReadFile(filepath.Join(fixtures, b.From)); err != nil {
				return nil, fmt.Errorf("body %s: %w", b.Name, err)
			}
		}
		body, err := derive(raw, b)
		if err != nil {
			return nil, fmt.Errorf("body %s: %w", b.Name, err)
		}
		made[b.Name] = body
	}
	return made, nil
}

// derive applies b's Set, Copy and Fill to raw and returns the body, compact, its HTML characters
// as they are, as GitHub writes them. A body with none of the three is raw compacted, its keys in
// their recorded order; a body with any is encoded again, its keys sorted. A fill counts its Length
// in characters, so a text of several bytes a character stays whole.
func derive(raw []byte, b setBody) ([]byte, error) {
	if len(b.Set) == 0 && len(b.Copy) == 0 && len(b.Fill) == 0 {
		var out bytes.Buffer
		if err := json.Compact(&out, raw); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body any
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	for _, path := range slices.Sorted(maps.Keys(b.Set)) {
		if err := setPath(&body, path, b.Set[path]); err != nil {
			return nil, fmt.Errorf("set %s: %w", path, err)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(b.Copy)) {
		value, err := getPath(body, b.Copy[path])
		if err != nil {
			return nil, fmt.Errorf("copy %s from %s: %w", path, b.Copy[path], err)
		}
		if err := setPath(&body, path, clone(value)); err != nil {
			return nil, fmt.Errorf("copy %s: %w", path, err)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(b.Fill)) {
		fill := b.Fill[path]
		if fill.Text == "" || fill.Length <= 0 {
			return nil, fmt.Errorf("fill %s: a fill needs text and a length above 0", path)
		}
		chars := []rune(strings.Repeat(fill.Text, fill.Length/len([]rune(fill.Text))+1))
		text := string(chars[:fill.Length])
		if err := setPath(&body, path, text); err != nil {
			return nil, fmt.Errorf("fill %s: %w", path, err)
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

func getPath(body any, path string) (any, error) {
	at := body
	for token := range strings.SplitSeq(path, ".") {
		switch node := at.(type) {
		case map[string]any:
			next, ok := node[token]
			if !ok {
				return nil, fmt.Errorf("no key %q", token)
			}
			at = next
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(node) {
				return nil, fmt.Errorf("no element %q of an array of %d", token, len(node))
			}
			at = node[i]
		default:
			return nil, fmt.Errorf("%q is below a value that is neither an object nor an array", token)
		}
	}
	return at, nil
}

func setPath(node *any, path string, value any) error {
	if path == "" {
		return errors.New("an empty path")
	}
	token, rest, more := strings.Cut(path, ".")
	switch n := (*node).(type) {
	case map[string]any:
		if !more {
			n[token] = value
			return nil
		}
		child, ok := n[token]
		if !ok || child == nil {
			child = map[string]any{}
		}
		if err := setPath(&child, rest, value); err != nil {
			return err
		}
		n[token] = child
		return nil
	case []any:
		i, err := strconv.Atoi(token)
		if err != nil || i < 0 || i >= len(n) {
			return fmt.Errorf("no element %q of an array of %d", token, len(n))
		}
		if !more {
			n[i] = value
			return nil
		}
		return setPath(&n[i], rest, value)
	default:
		return fmt.Errorf("%q is below a value that is neither an object nor an array", token)
	}
}

// clone is a deep copy of value, a decoded JSON value, so a later change at the path it is copied
// to leaves the path it was copied from as it was.
func clone(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = clone(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = clone(item)
		}
		return out
	default:
		return v
	}
}
