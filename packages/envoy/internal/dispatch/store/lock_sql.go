package store

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const pullRequestHeadKey = `pg_catalog.hashtextextended('pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower($1::pg_catalog.text) OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0)`

// PullRequestHeadLock locks one repository's pull request head in its transaction.
const PullRequestHeadLock = `select pg_catalog.pg_advisory_xact_lock(` + pullRequestHeadKey + `) from (values ($2::pg_catalog.int8)) pr(number)`

// PullRequestHeadsLock locks one repository's distinct pull request heads in key order.
const PullRequestHeadsLock = `select pg_catalog.pg_advisory_xact_lock(key)
	from (select distinct ` + pullRequestHeadKey + ` as key
		from pg_catalog.unnest($2::pg_catalog.int8[]) as pr(number) order by key offset 0) keys`

// PullRequestHeadRowsLock locks repository and pull request pairs in key order.
const PullRequestHeadRowsLock = `select pg_catalog.pg_advisory_xact_lock(key)
	from (select distinct pg_catalog.hashtextextended('pull-request-link-read:' OPERATOR(pg_catalog.||) pg_catalog.lower(pr.repo) OPERATOR(pg_catalog.||) '#' OPERATOR(pg_catalog.||) number::pg_catalog.text, 0) as key
		from rows from (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.int8[])) as pr(repo, number) order by key offset 0) keys`

// SessionOwnerLock is the namespace for changes to a person's session ownership.
const SessionOwnerLock = "dispatch-session-owner"

// SessionOwnersLock locks distinct session owners in login order before access changes.
const SessionOwnersLock = `select pg_catalog.count(pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('` + SessionOwnerLock + `'), pg_catalog.hashtext(lost.login)))
	from (select distinct tied.login from pg_catalog.unnest($1::pg_catalog.text[]) as tied (login)
		order by tied.login offset 0) as lost`

type lockSQLTokens struct {
	tokens [256]pgmigrate.SQLToken
	n      int
}

func (t *lockSQLTokens) scan(sql string) bool {
	overflow := false
	valid := pgmigrate.ScanTokens(sql, true, func(token pgmigrate.SQLToken) {
		if token.Kind == pgmigrate.SQLSpace || token.Kind == pgmigrate.SQLComment {
			return
		}
		if t.n == len(t.tokens) {
			overflow = true
			return
		}
		t.tokens[t.n] = token
		t.n++
	})
	return valid && !overflow
}

var reviewedLockTemplates = func() [8]lockSQLTokens {
	var templates [8]lockSQLTokens
	for i, sql := range [...]string{ownerLock, ownersLock, ownersLockShared, ownersTryLock,
		PullRequestHeadLock, PullRequestHeadsLock, PullRequestHeadRowsLock, SessionOwnersLock} {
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
		if a.Kind != b.Kind {
			return false
		}
		if b.Kind == pgmigrate.SQLWord && lockSQLKeyword(b.Text) {
			if !lockSQLWord(a, b.Text) {
				return false
			}
		} else if a.Text != b.Text {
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

func lockSQLWord(token pgmigrate.SQLToken, word string) bool {
	if token.Kind != pgmigrate.SQLWord || len(token.Text) != len(word) {
		return false
	}
	for i := range len(word) {
		c := token.Text[i]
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

func lockSQLName(token pgmigrate.SQLToken, name string) bool {
	return lockSQLWord(token, name) || token.Kind == pgmigrate.SQLQuotedIdentifier &&
		len(token.Text) == len(name)+2 && token.Text[0] == '"' &&
		token.Text[len(token.Text)-1] == '"' && token.Text[1:len(token.Text)-1] == name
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
	tokens []pgmigrate.SQLToken
	at     int
}

func (r *lockScalarReader) take(text string) bool {
	if r.at == len(r.tokens) {
		return false
	}
	token := r.tokens[r.at]
	if token.Kind == pgmigrate.SQLWord {
		if !lockSQLWord(token, text) {
			return false
		}
	} else if (token.Kind != pgmigrate.SQLOther && token.Kind != pgmigrate.SQLNumber) || token.Text != text {
		return false
	}
	r.at++
	return true
}

func (r *lockScalarReader) catalogName() (pgmigrate.SQLToken, bool) {
	if r.at == len(r.tokens) || !lockSQLName(r.tokens[r.at], "pg_catalog") {
		return pgmigrate.SQLToken{}, false
	}
	r.at++
	if !r.take(".") || r.at == len(r.tokens) {
		return pgmigrate.SQLToken{}, false
	}
	name := r.tokens[r.at]
	if name.Kind != pgmigrate.SQLWord && name.Kind != pgmigrate.SQLQuotedIdentifier {
		return pgmigrate.SQLToken{}, false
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
	switch token.Kind {
	case pgmigrate.SQLParam:
		r.at++
		return lockScalarParameter
	case pgmigrate.SQLNumber:
		n, err := strconv.ParseInt(token.Text, 10, 64)
		if err != nil {
			return lockScalarInvalid
		}
		r.at++
		if n <= 2147483647 {
			return lockScalarInt4
		}
		return lockScalarInt8
	case pgmigrate.SQLString:
		if len(token.Text) < 2 || token.Text[0] != '\'' || strings.Contains(token.Text, `\`) {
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
