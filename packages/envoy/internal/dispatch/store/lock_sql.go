package store

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// PullRequestHeadLockKey is the key of the pull request $1, pr.number that each lock of a head takes.
const PullRequestHeadLockKey = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)`

// PullRequestHeadLockKeyOf is PullRequestHeadLockKey for the repository that the SQL expression repo names, as it is
// spelled, in lower case. Every running build and the lock registry (store/advisorystore) take this key, so a trailing
// .git stays in it.
func PullRequestHeadLockKeyOf(repo string) string {
	return strings.Replace(PullRequestHeadLockKey, "$1", repo, 1)
}

// PullRequestHeadLock locks one repository's pull request head in its transaction.
const PullRequestHeadLock = `select pg_advisory_xact_lock(` + PullRequestHeadLockKey + `) from (values ($2::bigint)) pr(number)`

// PullRequestHeadLockOf is the lock of PullRequestHeadLockKey as LockAdvisory takes it, and
// PullRequestHeadAdvisoryKey with PullRequestHeadLockArg as LockAdvisories does.
func PullRequestHeadLockOf(repo string, number int) AdvisoryLock {
	return AdvisoryLock{Key: PullRequestHeadAdvisoryKey, Arg: PullRequestHeadLockArg(repo, number)}
}

const PullRequestHeadAdvisoryKey = `hashtextextended('pull-request-link-read:' || lower($1), 0)`

// PullRequestHeadLockArg is one text for each spelling of repo, since the queue compares it before
// PostgreSQL hashes it.
func PullRequestHeadLockArg(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}

// PullRequestHeadsLock locks one repository's distinct pull request heads in key order.
const PullRequestHeadsLock = `select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

// PullRequestHeadRowsLock locks repository and pull request pairs in key order.
const PullRequestHeadRowsLock = `select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('pull-request-link-read:' || lower(pr.repo) || '#' || number::text, 0) as key
		from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`

// PullRequestWritersMark retains the names whose link-read keys this transaction holds. An item settles in the
// transaction only where its own name is among them.
const PullRequestWritersMark = `
	select set_config('dispatch.pull_request_item_writers',
		coalesce(jsonb_agg(item order by item collate "C"), '[]'::jsonb)::text, true)
	from (
		select jsonb_array_elements_text(
			coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb) as item
		union
		select lower(pr.repo) || '#' || pr.number::text
		from unnest($1::text[], $2::bigint[]) pr(repo, number)
	) items`

// SessionOwnerLock is the namespace for changes to a person's session ownership.
const SessionOwnerLock = "dispatch-session-owner"

// SessionOwnersLock locks distinct session owners in login order before access changes.
const SessionOwnersLock = `select count(pg_advisory_xact_lock(hashtext('` + SessionOwnerLock + `'), hashtext(lost.login)))
	from (select distinct tied.login from unnest($1::text[]) as tied (login)
		order by tied.login offset 0) as lost`

type lockSQLToken struct {
	kind pgmigrate.TokenKind
	text string
}

type lockSQLTokens struct {
	tokens [256]lockSQLToken
	n      int
}

func (t *lockSQLTokens) scan(sql string) bool {
	reader := pgmigrate.Tokens(sql)
	for token := reader.Next(); token.Kind != pgmigrate.TokenEnd; token = reader.Next() {
		if t.n == len(t.tokens) {
			return false
		}
		t.tokens[t.n] = lockSQLToken{kind: token.Kind, text: sql[token.Start:token.End]}
		t.n++
	}
	return reader.FailAt() < 0
}

var reviewedLockTemplates = func() [3]lockSQLTokens {
	var templates [3]lockSQLTokens
	for i, sql := range [...]string{ownersLock, ownersLockShared, ownersTryLock} {
		if !templates[i].scan(sql) {
			panic("reviewed lock SQL exceeds the recognition bound")
		}
	}
	return templates
}()

func mayDependOnRelation(sql string) bool {
	var scanned lockSQLTokens
	if !scanned.scan(sql) {
		return true
	}
	for i := range reviewedLockTemplates {
		if lockSQLMatches(&scanned, &reviewedLockTemplates[i]) {
			return false
		}
	}
	r := lockScalarReader{tokens: scanned.tokens[:scanned.n]}
	if !r.take("select") || r.call(0) != lockScalarVoid {
		return true
	}
	r.take(";")
	return r.at != len(r.tokens)
}

func lockSQLMatches(actual, reviewed *lockSQLTokens) bool {
	if actual.n != reviewed.n {
		return false
	}
	for i := range actual.n {
		a, b := actual.tokens[i], reviewed.tokens[i]
		if a.kind != b.kind {
			return false
		}
		if b.kind == pgmigrate.TokenWord && lockSQLKeyword(b.text) {
			if !lockSQLWord(a, b.text) {
				return false
			}
		} else if a.text != b.text {
			return false
		}
	}
	return true
}

func lockSQLKeyword(text string) bool {
	switch text {
	case "select", "from", "as", "distinct", "order", "by", "offset", "values", "rows", "operator", "OPERATOR":
		return true
	}
	return false
}

func lockSQLWord(token lockSQLToken, word string) bool {
	if token.kind != pgmigrate.TokenWord || len(token.text) != len(word) {
		return false
	}
	for i := range len(word) {
		c := token.text[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		want := word[i]
		if want >= 'A' && want <= 'Z' {
			want += 'a' - 'A'
		}
		if c != want {
			return false
		}
	}
	return true
}

func lockSQLName(token lockSQLToken, name string) bool {
	return lockSQLWord(token, name) || token.kind == pgmigrate.TokenQuoted &&
		len(token.text) == len(name)+2 && token.text[0] == '"' &&
		token.text[len(token.text)-1] == '"' && token.text[1:len(token.text)-1] == name
}

type lockScalarType uint8

const (
	lockScalarInvalid lockScalarType = iota
	lockScalarParameter
	lockScalarText
	lockScalarInt4
	lockScalarInt8
	lockScalarBool
	lockScalarVoid
)

type lockScalarReader struct {
	tokens []lockSQLToken
	at     int
}

func (r *lockScalarReader) take(text string) bool {
	if r.at == len(r.tokens) {
		return false
	}
	token := r.tokens[r.at]
	if token.kind == pgmigrate.TokenWord {
		if !lockSQLWord(token, text) {
			return false
		}
	} else if token.kind == pgmigrate.TokenQuoted || token.kind == pgmigrate.TokenString || token.text != text {
		return false
	}
	r.at++
	return true
}

func (r *lockScalarReader) catalogName() (lockSQLToken, bool) {
	if r.at == len(r.tokens) || !lockSQLName(r.tokens[r.at], "pg_catalog") {
		return lockSQLToken{}, false
	}
	r.at++
	if !r.take(".") || r.at == len(r.tokens) {
		return lockSQLToken{}, false
	}
	name := r.tokens[r.at]
	if name.kind != pgmigrate.TokenWord && name.kind != pgmigrate.TokenQuoted {
		return lockSQLToken{}, false
	}
	r.at++
	return name, true
}

func (r *lockScalarReader) expression(depth int) lockScalarType {
	if depth >= 16 {
		return lockScalarInvalid
	}
	left := r.operand(depth)
	if left == lockScalarInvalid {
		return left
	}
	for r.take("operator") {
		if left != lockScalarText || !r.take("(") || !r.take("pg_catalog") ||
			!r.take(".") || !r.take("||") || !r.take(")") || r.operand(depth) != lockScalarText {
			return lockScalarInvalid
		}
	}
	return left
}

func (r *lockScalarReader) operand(depth int) lockScalarType {
	kind := r.atom(depth)
	for kind != lockScalarInvalid && r.take("::") {
		name, ok := r.catalogName()
		if !ok {
			return lockScalarInvalid
		}
		var target lockScalarType
		switch {
		case lockSQLName(name, "text"):
			target = lockScalarText
		case lockSQLName(name, "int4"):
			target = lockScalarInt4
		case lockSQLName(name, "int8"):
			target = lockScalarInt8
		case lockSQLName(name, "bool"):
			target = lockScalarBool
		default:
			return lockScalarInvalid
		}
		if kind != lockScalarParameter && kind != target && target != lockScalarText &&
			!(kind == lockScalarInt4 && target == lockScalarInt8) {
			return lockScalarInvalid
		}
		if kind == lockScalarVoid {
			return lockScalarInvalid
		}
		kind = target
	}
	if kind == lockScalarParameter {
		return lockScalarInvalid
	}
	return kind
}

func (r *lockScalarReader) atom(depth int) lockScalarType {
	if depth >= 16 || r.at == len(r.tokens) {
		return lockScalarInvalid
	}
	if r.take("(") {
		kind := r.expression(depth + 1)
		if !r.take(")") {
			return lockScalarInvalid
		}
		return kind
	}
	token := r.tokens[r.at]
	switch token.kind {
	case pgmigrate.TokenOther:
		if len(token.text) > 1 && token.text[0] == '$' {
			r.at++
			return lockScalarParameter
		}
		n, err := strconv.ParseInt(token.text, 10, 64)
		if err != nil {
			return lockScalarInvalid
		}
		r.at++
		if n <= 2147483647 {
			return lockScalarInt4
		}
		return lockScalarInt8
	case pgmigrate.TokenString:
		if len(token.text) < 2 || token.text[0] != '\'' || strings.Contains(token.text, `\`) {
			return lockScalarInvalid
		}
		r.at++
		return lockScalarText
	}
	return r.call(depth)
}

func (r *lockScalarReader) call(depth int) lockScalarType {
	if depth >= 16 {
		return lockScalarInvalid
	}
	name, ok := r.catalogName()
	if !ok || !r.take("(") {
		return lockScalarInvalid
	}
	first := r.expression(depth + 1)
	if first == lockScalarInvalid {
		return lockScalarInvalid
	}
	switch {
	case lockSQLName(name, "pg_advisory_lock"), lockSQLName(name, "pg_advisory_lock_shared"),
		lockSQLName(name, "pg_advisory_xact_lock"), lockSQLName(name, "pg_advisory_xact_lock_shared"):
		if r.take(",") {
			if first != lockScalarInt4 || r.expression(depth+1) != lockScalarInt4 {
				return lockScalarInvalid
			}
		} else if first != lockScalarInt4 && first != lockScalarInt8 {
			return lockScalarInvalid
		}
		if r.take(")") {
			return lockScalarVoid
		}
	case lockSQLName(name, "hashtext"):
		if first == lockScalarText && r.take(")") {
			return lockScalarInt4
		}
	case lockSQLName(name, "hashtextextended"):
		if first != lockScalarText || !r.take(",") {
			return lockScalarInvalid
		}
		seed := r.expression(depth + 1)
		if (seed == lockScalarInt4 || seed == lockScalarInt8) && r.take(")") {
			return lockScalarInt8
		}
	case lockSQLName(name, "lower"), lockSQLName(name, "btrim"):
		if first == lockScalarText && r.take(")") {
			return lockScalarText
		}
	}
	return lockScalarInvalid
}
