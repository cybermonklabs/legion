package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// journalPeopleFile holds a salted digest of the login behind each person-N of the journal. A match finds the login by it
// among those of the database that it reads, so no file of the run holds one.
const journalPeopleFile = "people.jsonl"

type journalPerson struct {
	Person string `json:"person"`
	Salt   string `json:"salt"`
	SHA256 string `json:"sha256"`
}

func (p journalPerson) is(login string) bool { return sha256Hex([]byte(p.Salt+login)) == p.SHA256 }

type journalPeople struct {
	mu    sync.Mutex
	file  *os.File
	names map[string]string
	err   error
}

// name gives each login one person-N for the whole run. The digest is on disk before a write names the person.
func (p *journalPeople) name(login string) string {
	if login == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if name, known := p.names[login]; known {
		return name
	}
	person := journalPerson{Person: fmt.Sprintf("person-%d", len(p.names)+1), Salt: rand.Text()}
	person.SHA256 = sha256Hex([]byte(person.Salt + login))
	p.names[login] = person.Person
	line, err := json.Marshal(person)
	if err == nil {
		_, err = p.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = p.file.Sync()
	}
	if err != nil {
		p.err = errors.Join(p.err, fmt.Errorf("keep the digest of %s: %w", person.Person, err))
	}
	return person.Person
}

func (p *journalPeople) failed() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// hidePeople gives the person who sent the write, and each actor that its answer names, which is the same person, their
// names in the journal.
func (w *journalWrite) hidePeople(login string, name func(string) string) {
	if w.Person = name(login); w.Person == "" {
		return
	}
	rule := failoverRules[w.name()]
	if rule == nil {
		return
	}
	for _, fields := range []map[string]string{rule.Request, rule.Optional, rule.Names} {
		for field, path := range fields {
			if strings.HasSuffix(path, "actor.id") && w.Named[field] != "" {
				w.Named[field] = name(w.Named[field])
			}
		}
	}
}

func (w journalWrite) named(logins map[string]string) map[string]string {
	named := maps.Clone(w.Named)
	for field, value := range named {
		if login, hidden := logins[value]; hidden && w.Person != "" {
			named[field] = login
		}
	}
	return named
}

// journalLogins finds the login of each person of the journal among those that the database holds in the tables of the
// personal writes. A person whom none of them holds has no row there, so each of the person's writes is missing.
func journalLogins(ctx context.Context, tx pgx.Tx, writes []journalWrite) (map[string]string, error) {
	people := map[string]journalPerson{}
	for _, w := range writes {
		for name, person := range w.people {
			people[name] = person
		}
	}
	if len(people) == 0 {
		return nil, nil
	}
	var tables []string
	for _, rule := range failoverRules {
		if table := "select login from public." + rule.Table; rule.Personal && !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	rows, err := tx.Query(ctx, strings.Join(tables, " union "))
	if err != nil {
		return nil, fmt.Errorf("the database's logins: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("the database's logins: %w", err)
	}
	logins := map[string]string{}
	for name, person := range people {
		for _, login := range held {
			// A request can name a person by the part of the login before its @ (failoverPerson).
			short, _, _ := strings.Cut(login, "@")
			for _, sent := range []string{login, short} {
				if person.is(sent) {
					logins[name] = sent
				}
			}
		}
	}
	return logins, nil
}
