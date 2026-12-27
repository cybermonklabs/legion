package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"unicode"
)

var defaultReaders = [...]string{"person-0", "person-1", "person-2", "person-3", "person-4", "person-5", "person-6"}

func readReaders(path string) ([]string, error) {
	if path == "" {
		return defaultReaders[:], nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read --readers: %w", err)
	}
	var readers []string
	seen := make(map[string]bool)
	for line, raw := range strings.Split(string(b), "\n") {
		login := strings.TrimSpace(raw)
		if login == "" {
			continue
		}
		if strings.IndexFunc(login, unicode.IsSpace) >= 0 {
			return nil, fmt.Errorf("--readers %s line %d: want one login", path, line+1)
		}
		if seen[login] {
			return nil, fmt.Errorf("--readers %s line %d: repeats login %q", path, line+1, login)
		}
		seen[login] = true
		readers = append(readers, login)
	}
	if len(readers) == 0 {
		return nil, fmt.Errorf("--readers %s: no logins", path)
	}
	return readers, nil
}

func (r route) reader(readers []string, rng *rand.Rand) who {
	switch {
	case r.Identity != identityPerson:
		return who{}
	case r.person != "":
		return who{person: r.person}
	}
	if len(readers) == 0 {
		readers = defaultReaders[:]
	}
	return who{person: readers[rng.IntN(len(readers))]}
}
