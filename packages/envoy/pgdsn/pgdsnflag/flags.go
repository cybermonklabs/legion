// Package pgdsnflag checks PostgreSQL connection strings passed as command-line flags.
package pgdsnflag

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/pgdsn"
)

// CheckFlag checks a required DSN without connecting. Errors name the flag, including
// its leading dashes, rather than the store's environment setting.
func CheckFlag(name, dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return fmt.Errorf("%s is required", name)
	}
	if err := pgdsn.Refusal(name, dsn); err != nil {
		return err
	}
	if _, err := pgxpool.ParseConfig(dsn); err != nil {
		return pgdsn.ConnectError(name, dsn, err)
	}
	return nil
}

// FlagRefusal describes a parse error from Go's flag package without quoting the
// refused value. A misspelled flag can also be a DSN, so only flag-shaped names are printed.
func FlagRefusal(command string, err error) string {
	text := err.Error()
	if strings.HasPrefix(text, "invalid value ") || strings.HasPrefix(text, "invalid boolean value ") {
		// The flag package writes the name after the quoted value, which can also contain " for -".
		at := strings.LastIndex(text, " for flag -")
		skip := len(" for flag -")
		if at < 0 {
			at, skip = strings.LastIndex(text, " for -"), len(" for -")
		}
		if at >= 0 {
			name, _, _ := strings.Cut(text[at+skip:], ":")
			if flagNameShape.MatchString(name) {
				return "-" + name + " was given a value it cannot read"
			}
		}
		return "a flag was given a value it cannot read"
	}
	for prefix, why := range map[string]string{
		"flag needs an argument: ":        "needs a value, and none follows it",
		"flag provided but not defined: ": "is no flag " + command + " takes",
		"bad flag syntax: ":               "has no flag's syntax",
	} {
		if word, ok := strings.CutPrefix(text, prefix); ok {
			trimmed := strings.TrimLeft(word, "-")
			name, _, _ := strings.Cut(trimmed, "=")
			if flagNameShape.MatchString(name) {
				return fmt.Sprintf("%q %s", word[:len(word)-len(trimmed)]+name, why)
			}
			return "an argument beginning with \"-\" " + why
		}
	}
	return "an argument cannot be read as a flag"
}

var flagNameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
