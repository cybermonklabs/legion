package natslevel

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Deny is one subject that no grant of a login service at the record's level can publish on, but
// the grants in Exempt: natsgrant.Builders entries and kind:<kind>, sorted. Example marks a deny whose
// consumer name a deployment's settings complete. Such a deny has no first level.
type Deny struct {
	Subject string   `json:"subject"`
	Exempt  []string `json:"exempt,omitempty"`
	Example bool     `json:"example,omitempty"`
}

// Rule is a sign-in rule that a login service at the record's level keeps for every client but
// those in Exempt, sorted: a kind, or a user of a kind.
type Rule struct {
	Name   string   `json:"name"`
	Exempt []string `json:"exempt,omitempty"`
}

// RuleBucketsReleasedOnly is the rule that a login service admits the buckets kind, envoy-infra
// buckets, only while the writer hold's row that it reads is released: while the row reads prepare
// or held, or cannot be read, it refuses the client, so no buckets client signs in with a stream
// create during a hold. A client that signed in before the hold keeps its grant until it ends.
const RuleBucketsReleasedOnly = "buckets-released-only"

// Record is what a login service that answers at Level promises. A record on main never changes,
// and each one holds every deny and rule of the one before it. Accounts is the account of each kind at
// each layout step, by step and then by kind.
type Record struct {
	Level    int                          `json:"level"`
	Denies   []Deny                       `json:"denies"`
	Accounts map[string]map[string]string `json:"accounts,omitempty"`
	Rules    []Rule                       `json:"rules,omitempty"`
}

//go:embed records/*.json
var committed embed.FS

var records = sync.OnceValue(func() []Record {
	loaded, err := load(committed)
	if err != nil {
		panic("natslevel: the committed records: " + err.Error())
	}
	return loaded
})

func load(files fs.FS) ([]Record, error) {
	entries, err := fs.ReadDir(files, "records")
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("no record")
	}
	loaded := make([]Record, 0, len(entries))
	for _, entry := range entries {
		number, isJSON := strings.CutSuffix(entry.Name(), ".json")
		level, ok := ParseNumber(number)
		if !isJSON || !ok || level == 0 {
			return nil, fmt.Errorf("records/%s names no numbered level", entry.Name())
		}
		record, err := decode(files, "records/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("records/%s: %w", entry.Name(), err)
		}
		if record.Level != level {
			return nil, fmt.Errorf("records/%s holds level %d", entry.Name(), record.Level)
		}
		loaded = append(loaded, record)
	}
	slices.SortFunc(loaded, func(a, b Record) int { return a.Level - b.Level })
	return loaded, check(loaded)
}

func decode(files fs.FS, name string) (Record, error) {
	file, err := files.Open(name)
	if err != nil {
		return Record{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var record Record
	if err := decoder.Decode(&record); err != nil {
		return Record{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Record{}, errors.New("data after the record")
	}
	return record, nil
}

func check(records []Record) error {
	for index, record := range records {
		if record.Level != index+1 {
			return fmt.Errorf("no record of level %d", index+1)
		}
		if err := record.consistent(); err != nil {
			return fmt.Errorf("level %d %w", record.Level, err)
		}
		for _, earlier := range records[:index] {
			if err := MayOffer(record, earlier); err != nil {
				return fmt.Errorf("the record of level %d: %w", record.Level, err)
			}
		}
	}
	return nil
}

func (r Record) consistent() error {
	subjects, rules := map[string]bool{}, map[string]bool{}
	for _, deny := range r.Denies {
		if subjects[deny.Subject] {
			return fmt.Errorf("holds the deny %q twice", deny.Subject)
		}
		subjects[deny.Subject] = true
		if !slices.IsSorted(deny.Exempt) {
			return fmt.Errorf("does not list the exempt grants of %q sorted", deny.Subject)
		}
	}
	for _, rule := range r.Rules {
		if rules[rule.Name] {
			return fmt.Errorf("holds the rule %q twice", rule.Name)
		}
		rules[rule.Name] = true
		if !slices.IsSorted(rule.Exempt) {
			return fmt.Errorf("does not list the exempt clients of %q sorted", rule.Name)
		}
	}
	return nil
}

// Records are the committed records, lowest level first. Each call returns lists of its own.
func Records() []Record {
	loaded := slices.Clone(records())
	for index := range loaded {
		loaded[index] = loaded[index].clone()
	}
	return loaded
}

func (r Record) clone() Record {
	r.Denies = slices.Clone(r.Denies)
	for index := range r.Denies {
		r.Denies[index].Exempt = slices.Clone(r.Denies[index].Exempt)
	}
	r.Rules = slices.Clone(r.Rules)
	for index := range r.Rules {
		r.Rules[index].Exempt = slices.Clone(r.Rules[index].Exempt)
	}
	r.Accounts = maps.Clone(r.Accounts)
	for step := range r.Accounts {
		r.Accounts[step] = maps.Clone(r.Accounts[step])
	}
	return r
}

// Has reports whether this release holds a record of level. Level 0 promises nothing and has none.
func Has(level int) bool { return level >= 1 && level <= Newest() }

// Newest is the highest level that this release holds a record of.
func Newest() int { return len(records()) }

// FirstDeny is the lowest level from which every record denies subject to each grant that the
// newest record denies it to. An exemption that a later level ended therefore gives the level that
// ended it. It is false for a subject that no record denies, and for an example.
func FirstDeny(subject string) (int, bool) {
	return FirstCover(func(deny string) bool { return deny == subject })
}

// FirstCover is the lowest level from which every record keeps a subject from each grant that the
// newest record keeps it from. covers says whether a deny's subject covers it. A grant is kept from
// the subject by any one of those denies, so only a grant that all of them exempt may publish it. A
// level that adds a second, narrower deny of the subject is therefore its first. It is false where
// no deny covers the subject, and leaves examples out.
func FirstCover(covers func(deny string) bool) (int, bool) { return firstCover(records(), covers) }

func firstCover(records []Record, covers func(deny string) bool) (int, bool) {
	return first(records, func(record Record) (exempt []string, held bool) {
		for _, deny := range record.Denies {
			if deny.Example || !covers(deny.Subject) {
				continue
			}
			if !held {
				exempt, held = slices.Clone(deny.Exempt), true
				continue
			}
			exempt = slices.DeleteFunc(exempt, func(name string) bool { return !slices.Contains(deny.Exempt, name) })
		}
		return exempt, held
	})
}

// FirstRule is the lowest level from which every record keeps the rule name for each client that
// the newest record keeps it for, and false for a rule that no record holds.
func FirstRule(name string) (int, bool) { return firstRule(records(), name) }

func firstRule(records []Record, name string) (int, bool) {
	return first(records, func(record Record) ([]string, bool) {
		index := slices.IndexFunc(record.Rules, func(rule Rule) bool { return rule.Name == name })
		if index < 0 {
			return nil, false
		}
		return record.Rules[index].Exempt, true
	})
}

func first(records []Record, exemptIn func(Record) ([]string, bool)) (int, bool) {
	level := 0
	var newest []string
	for index, record := range slices.Backward(records) {
		exempt, held := exemptIn(record)
		if !held {
			break
		}
		if index == len(records)-1 {
			newest = exempt
		}
		if slices.ContainsFunc(exempt, func(name string) bool { return !slices.Contains(newest, name) }) {
			break
		}
		level = record.Level
	}
	return level, level > 0
}

// MayOffer is nil where a build that does what code says may answer at record's level: it keeps
// each deny and each rule of the record, and gives each kind in it the same account at each step or
// admits the kind no more. A code that states no accounts at all may not answer at a level that holds
// some: it says nothing of whether it moved a kind. A grant that code exempts beside those of the
// record does not end the level.
func MayOffer(code, record Record) error {
	for _, deny := range record.Denies {
		if !slices.ContainsFunc(code.Denies, func(kept Deny) bool { return kept.Subject == deny.Subject && kept.Example == deny.Example }) {
			return fmt.Errorf("it does not keep level %d's deny of %q", record.Level, deny.Subject)
		}
	}
	for _, rule := range record.Rules {
		if !slices.ContainsFunc(code.Rules, func(kept Rule) bool { return kept.Name == rule.Name }) {
			return fmt.Errorf("it does not keep level %d's rule %q", record.Level, rule.Name)
		}
	}
	if len(record.Accounts) > 0 && len(code.Accounts) == 0 {
		return fmt.Errorf("it states no kind's account, and level %d places kinds in accounts", record.Level)
	}
	for step, kinds := range record.Accounts {
		for kind, account := range kinds {
			if placed, admitted := code.Accounts[step][kind]; admitted && placed != account {
				return fmt.Errorf("it places %s in %s at %s, and level %d places it in %s", kind, placed, step, record.Level, account)
			}
		}
	}
	return nil
}
