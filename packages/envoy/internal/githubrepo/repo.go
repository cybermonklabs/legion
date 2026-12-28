package githubrepo

import (
	"errors"
	"regexp"
)

const repoPattern = `^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`

func CheckRepo(repo string) error {
	_, err := ParseRepo(repo)
	return err
}

func ParseRepo(repo string) (string, error) {
	if !regexp.MustCompile(repoPattern).MatchString(repo) {
		return "", errors.New("must be a GitHub owner/name (owner up to 39 characters, name up to 100), with neither part starting with '.' or '-'")
	}
	return repo, nil
}
