package onesource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Restored is the file that repairs the rights on functions in a database that came from a restore
// without rights. There everybody may run each function, and a migration that checks this stops.
type Restored struct {
	Sum        string
	statements []onFunction
}

type onFunction struct {
	sql, name, arguments string
	closes               bool
}

var rightOnFunction = regexp.MustCompile(`(?i)\A(revoke|grant) (?:execute|all) on function (?:public\.)?([a-z_][a-z0-9_]{0,62})(\([a-z0-9_ ,."\[\]]*\)) (?:from|to) ([a-z_]+(?:, [a-z_]+)*);\z`)

// ReadRestored reads the file, of which sum is the SHA-256.
func ReadRestored(path, sum string) (*Restored, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, Fail("the file of -rights-file", err)
	}
	if is := sha256.Sum256(raw); hex.EncodeToString(is[:]) != sum {
		return nil, Refuse("-rights-sha256 is not the SHA-256 of -rights-file")
	}
	restored := &Restored{Sum: sum}
	for line := range bytes.Lines(raw) {
		text := strings.TrimSpace(string(line))
		if text == "" || strings.HasPrefix(text, "--") {
			continue
		}
		parts := rightOnFunction.FindStringSubmatch(text)
		if parts == nil {
			return nil, Refuse("-rights-file holds a line that neither gives nor takes the right to run a function")
		}
		restored.statements = append(restored.statements, onFunction{
			sql: text, name: strings.ToLower(parts[2]), arguments: strings.ToLower(strings.Trim(parts[3], "()")),
			closes: strings.EqualFold(parts[1], "revoke") && slices.Contains(strings.Split(strings.ToLower(parts[4]), ", "), "public"),
		})
	}
	if len(restored.statements) == 0 {
		return nil, Refuse("-rights-file holds no statement")
	}
	return restored, nil
}

// Shut runs each statement by itself and passes over those of a function that is not there. Afterwards
// everybody may run none of the functions from which the file takes that, or no server may start.
func (r *Restored) Shut(ctx context.Context, log *Log, db *pgx.Conn) error {
	if r == nil {
		return nil
	}
	var names, arguments []string
	var gone int
	for _, one := range r.statements {
		_, err := db.Exec(ctx, one.sql)
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code == pgerrcode.UndefinedFunction {
			log.Say("the rights name a function that is not there", Name("function", Word(one.name)))
			gone++
			continue
		}
		if err != nil {
			return Fail("the rights of the function "+Word(one.name), err)
		}
		if one.closes {
			names, arguments = append(names, one.name), append(arguments, one.arguments)
		}
	}
	open, err := column(ctx, db, `select distinct c.name from unnest($1::text[], $2::text[]) c (name, arguments), lateral (select coalesce(
			(select p.oid from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = c.name and pg_get_function_identity_arguments(p.oid) = c.arguments),
			to_regprocedure('public.' || c.name || '(' || c.arguments || ')')) as id) f
		where f.id is null or has_function_privilege('public', f.id, 'execute') order by 1`, names, arguments)
	if err != nil {
		return Fail("the rights on the functions", err)
	}
	log.Say("the rights that a restore leaves out", Name("file", Word(r.Sum)), Count("statements", len(r.statements)), Count("functions_that_are_not_there", gone), Count("still_open_to_everybody", len(open)))
	if len(open) > 0 {
		return Refuse("everybody may still run a function that the file closes: " + Word(strings.Join(open, " ")))
	}
	return nil
}
