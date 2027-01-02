package onesource

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	writtenMigration = regexp.MustCompile(`[0-9]{14}_[a-z0-9_]{1,120}`)
	sqlState         = regexp.MustCompile(`\(SQLSTATE ([0-9A-Z]{5})\)`)
	namedRelation    = regexp.MustCompile(`(?:relation|constraint)(?: "| = ')(?:public\.)?([a-z][a-z0-9_]{0,62})(?:"|'::regclass)`)
	namedHolder      = regexp.MustCompile(`, application "([a-z][a-z0-9_.-]{0,62})"`)
	brokenOff        = regexp.MustCompile(`migration ([0-9]{14}_[a-z0-9_]{1,120})\S* was broken off after (\S+) and applied nothing: a read or a save \(pid [0-9]+\) had waited (\S+) for it on (?:public\.)?([a-z][a-z0-9_]{0,62})\b`)
	refusedLock      = regexp.MustCompile(`\Apgmigrate: a migration (?:was refused a lock|gave up waiting for a lock|lost a deadlock|could not serialize|stepped aside for a read or a save)`)
	namedSetting     = regexp.MustCompile(`\b(?:DISPATCH|ENVOY|NATS)_[A-Z0-9_]{2,60}\b`)
	copyStep         = regexp.MustCompile(`\A[a-z][a-z0-9_]{0,62}\z`)
)

const (
	ranMigration = "pgmigrate: a migration's statements ran"
	copiedStep   = "dispatch: a step of the copy of the moved posts has ended"
	copiedAll    = "dispatch: every step of the copy of the moved posts has ended"
)

type migrateLine struct {
	Severity, Message, Migration, Took, Step, Duration, Spent, Reason string
	LongestWait                                                       string `json:"longest_wait"`
	LongestHold                                                       string `json:"longest_hold"`
	Batches, Rows                                                     int
}

func lasted(key Word, said string) Field {
	took, err := time.ParseDuration(said)
	if err != nil {
		return Name(key, heldBack)
	}
	return Millis(key, took)
}

func foundIn(said string, form *regexp.Regexp) Word {
	var all []string
	for _, match := range form.FindAllStringSubmatch(said, -1) {
		all = append(all, match[len(match)-1])
	}
	return Word(strings.Join(slices.Compact(slices.Sorted(slices.Values(all))), " "))
}

// Told repeats what the migrate step of a build says of itself: how long the statements of each migration ran, which
// tables refused it a lock, and how long the copying of the old messages took. Of one that failed it gives the codes and the
// names of migrations, tables, constraints and settings in its errors. All the rest of that log can hold values of a
// row and stays where it is.
func Told(log *Log, build Build, said io.Reader, failed bool) {
	of := Name("build", Word(build))
	refused, tables := map[string]int{}, map[string]string{}
	var last []string
	for _, raw := range linesWith(said, "") {
		var line migrateLine
		if json.Unmarshal(raw, &line) != nil || line.Severity == "ERROR" {
			last = append(last, string(raw))
			continue
		}
		name := writtenMigration.FindString(line.Migration)
		switch {
		case line.Message == ranMigration:
			log.Say("the statements of a migration ran", of, Name("migration", Word(name)), lasted("took", line.Took), lasted("longest_wait", line.LongestWait), Count("refused_locks", refused[name]), Name("refused_by", foundIn(tables[name], namedRelation)), Name("held_by", foundIn(tables[name], namedHolder)))
			delete(refused, name)
		case refusedLock.MatchString(line.Message):
			refused[name]++
			tables[name] += line.Reason
		case line.Message == copiedStep && copyStep.MatchString(line.Step):
			log.Say("a step of the copying of the old messages has ended", of, Name("step", Word(line.Step)), Count("batches", line.Batches), lasted("longest_hold", line.LongestHold))
		case line.Message == copiedAll:
			log.Say("the copying of the old messages has ended", of, Count("batches", line.Batches), Count("rows", line.Rows), lasted("took", line.Duration))
		}
	}
	if !failed {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(refused)) {
		log.Say("a migration never got its locks", of, Name("migration", Word(name)), Count("refused_locks", refused[name]), Name("refused_by", foundIn(tables[name], namedRelation)), Name("held_by", foundIn(tables[name], namedHolder)))
	}
	errs := strings.Join(last, "")
	if off := brokenOff.FindStringSubmatch(errs); off != nil {
		log.Say("the runner broke a migration off, since a read or a save waited too long for it", of, Name("migration", Word(off[1])), lasted("after", off[2]), lasted("waited", off[3]), Name("for", Word(off[4])))
	}
	lastWords(log, "the migrations of a build failed", build, errs)
}

func lastWords(log *Log, what Word, build Build, said string) {
	said = strings.ReplaceAll(said, `\"`, `"`)
	log.Say(what, Name("build", Word(build)), Name("codes", foundIn(said, sqlState)), Name("migrations", foundIn(said, writtenMigration)), Name("names", foundIn(said, namedRelation)), Name("settings", foundIn(said, namedSetting)))
}

func (s *Station) unready(build Build, name Word, from int64) {
	var said []string
	for _, raw := range s.logged(name, from, "") {
		var line migrateLine
		if json.Unmarshal(raw, &line) != nil || line.Severity == "ERROR" {
			said = append(said, string(raw))
		}
	}
	lastWords(s.Log, "a server was not ready", build, strings.Join(said, ""))
}

func (s *Station) told(build Build, name Word, from int64, failed bool) (refused bool) {
	said := bytes.Join(s.logged(name, from, ""), nil)
	Told(s.Log, build, bytes.NewReader(said), failed)
	return failed && onlyRefused(string(said))
}

func onlyRefused(said string) bool { return foundIn(said, sqlState) == "55P03" }
