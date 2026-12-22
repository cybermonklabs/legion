package identity

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// credentialClass is what one writer does to a credential. It decides what the process that runs
// the writer owes its identity cache once the write commits (credentialCensusRule).
type credentialClass int

const (
	// A writer can end a cookie's generation, a sign-in, a personal token's authority, or an enrollment link.
	endsACredential credentialClass = iota + 1
	// makesOrConfirms is a writer that makes a credential, or confirms or extends one, so that
	// nothing that resolved before it stops resolving.
	makesOrConfirms
)

// credentialWriter is one entry of the census: the writer's class, and why it has that class.
type credentialWriter struct {
	class credentialClass
	why   string
}

// credentialCensusRule is what an unlisted writer is told: the rule its class carries, and where
// that rule is proved, since this census proves only that the writer is named.
const credentialCensusRule = "Every function that writes a credential is on the census (credentialWriters) with its class.\n" +
	"A writer that ends a cached credential (endsACredential) drops the writing process's identity-cache\n" +
	"entry once its transaction commits (ForgetLogin for a login, ForgetToken for a personal token).\n" +
	"TestARevocationOnTheSameProcessIsRefusedAtTheNextRequest checks the existing sign-in and token\n" +
	"revocations; the passkey deletion and recheck tests check passkey sessions. Enrollment links are not\n" +
	"cached. A writer that makes or confirms a credential (makesOrConfirms) drops nothing.\n" +
	"This census reads names; those tests prove the behavior."

// credentialWriters is the census: every function of the Dispatch server (internal/dispatch and
// cmd/dispatch) that holds a statement writing a credential, by the file it is declared in (a path
// within the module) and its name (credentialFunction), with its class. A credential write is one
// of user_sessions, of the refresh_token, confirmed_at or sub columns of people, or of agent_tokens
// or agent_read_tokens in any column but last_used_at alone. Passkey credentials, accounts and
// enrollment links are credential tables too. A missing or stale census entry fails the test.
//
// A function is listed for the statement it holds, not for the writes of the functions it calls:
// the handlers that call revokeAgentTokenOf, and retirePlainBeforeSignIn and
// RetirePlainRefreshTokens, which call retire, hold no credential write of their own and are not
// listed. PgPeopleStore.Record is not listed either: it inserts an email alone, and the columns of
// a sign-in are left null.
//
// The reason beside each entry is for the reader. Nothing here compares it with the code.
var credentialWriters = map[string]map[string]credentialWriter{
	"internal/dispatch/api/agent_tokens.go": {
		"server.createAgentTokenFrom": {makesOrConfirms, "the mint: a new row of agent_tokens or " +
			"agent_read_tokens, a token that no request has presented yet"},
		"server.revokeAgentTokenOf": {endsACredential, "sets revoked_at, after which the token is " +
			"refused 401 TOKEN_REVOKED (personalTokenActor)"},
		"server.updateAgentTokenScopesFrom": {endsACredential, "sets the token's whole set of scopes, " +
			"which can take away a scope the token held, so a scope its bearer acted under stops resolving"},
	},
	"internal/dispatch/store/peoplestore/people.go": {
		"PgPeopleStore.Confirm": {makesOrConfirms, "a refresh the issuer answered: the membership is " +
			"confirmed again, with the refresh token to use next"},
		"PgPeopleStore.ConfirmSubject": {makesOrConfirms, "the same confirmation in domain mode, written " +
			"only while the row still records the Google account the refresh read"},
		"PgPeopleStore.End": {endsACredential, "forgets the refresh token and the confirmation, so the " +
			"person's cookies stop resolving at the next membership check (identity.Membership)"},
		"PgPeopleStore.EndSubject": {endsACredential, "advances the session generation " +
			"(RevokeBrowserSessionsIn) and forgets the refresh token and the confirmation"},
		"PgPeopleStore.signIn": {endsACredential, "the write every sign-in shares (SignIn, SignInSubject " +
			"and their principal forms): a new refresh token, confirmed now; a sign-in through a Cognito " +
			"pool leaves the session generation as it is, and a domain sign-in under another Google " +
			"account than the row records advances it (RevokeBrowserSessionsIn), which ends every cookie of the " +
			"address, so the class is the stronger"},
		"PgPeopleStore.retire": {endsACredential, "forgets a refresh token stored in plain text with its " +
			"confirmation, which ends a sign-in an earlier release confirmed within the hour. The leased " +
			"boot repair (RetirePlainRefreshTokens) runs it on a process that serves, and drops each " +
			"retired login there (ForgetLogin through its forget). Before a sign-in replaces the row " +
			"(retirePlainBeforeSignIn), the sign-in's callback drops the login whatever its write answered"},
	},
	"internal/dispatch/store/browser_sessions.go": {
		"EnsureSessionIn":         {makesOrConfirms, "creates a login's first session generation, or keeps the one it has"},
		"RevokeBrowserSessionsIn": {endsACredential, "ends every earlier browser session after logout, a failed membership check or a passkey deletion"},
	},
	"internal/dispatch/store/passkeys.go": {
		"MakeLinkTx":                 {endsACredential, "replaces earlier unused links, which are never cached"},
		"PgPasskeys.EnrollTx":        {endsACredential, "spends the uncached enrollment link and records the new credential"},
		"PgPasskeys.SignInTx":        {makesOrConfirms, "records the credential's accepted use and confirms the account"},
		"confirmPasskeySignInTx":     {makesOrConfirms, "records the account's confirmation at sign-in"},
		"PgPasskeys.ConfirmLockedTx": {makesOrConfirms, "renews confirmation after a successful listing recheck"},
		"deletePasskeysTx":           {endsACredential, "removes keys, clears confirmation and advances the browser session generation; the callers drop the login cache entry after commit"},
	},
}

// envoyModuleRoot is the envoy module's root, from this package.
const envoyModuleRoot = "../../.."

// TestEveryStatementThatWritesACredentialIsListedWithItsClass holds the names half of the rule the
// identity cache rests on (credentialCensusRule): every writer of a credential is on the census,
// with the class that says whether it must drop the writing process's cache entry. A writer added
// tomorrow - a `delete from user_sessions`, a second revoke of a personal token - reds here until
// its function is on the census with its class. What this test does not prove is the drop itself:
// TestARevocationOnTheSameProcessIsRefusedAtTheNextRequest holds a row for each writer that ends a
// credential.
//
// Its reach is the statement as the scan can assemble it: a literal, or a chain of literals and
// package-level constants (credentialStringConstants), read by table name. A statement whose table
// a runtime value fills names no table and is outside it; the census of item-row writers, the
// code rule itemwriters (internal/lint/itemwriters, its unspelledTableWrites), refuses that shape
// across the module, so such a write reaches neither census unnamed. Migration SQL is not Go and
// is not read.
func TestEveryStatementThatWritesACredentialIsListedWithItsClass(t *testing.T) {
	unlisted, stale, err := credentialCensusFindings(credentialWriters,
		filepath.Join(envoyModuleRoot, "internal", "dispatch"), filepath.Join(envoyModuleRoot, "cmd", "dispatch"))
	if err != nil {
		t.Fatal(err)
	}
	if len(unlisted) > 0 {
		t.Errorf("a writer of a credential is on no census entry (credentialWriters):\n\t%s\n%s",
			strings.Join(unlisted, "\n\t"), credentialCensusRule)
	}
	if len(stale) > 0 {
		t.Errorf("a census entry answers no writer of a credential, so it says nothing:\n\t%s\n"+
			"Delete it, or name the function that writes the credential now.", strings.Join(stale, "\n\t"))
	}
	var classless []string
	for file, functions := range credentialWriters {
		for function, writer := range functions {
			if writer.class != endsACredential && writer.class != makesOrConfirms {
				classless = append(classless, file+" "+function)
			}
		}
	}
	slices.Sort(classless)
	if len(classless) > 0 {
		t.Errorf("a census entry has no class:\n\t%s\nGive it endsACredential or makesOrConfirms (credentialCensusRule).",
			strings.Join(classless, "\n\t"))
	}
}

// TestTheCredentialCensusNamesAnUnlistedWriterByItsFunction requires the scan to name each
// unlisted writer of a token, passkey, account or link, but not a token last-use update.
func TestTheCredentialCensusNamesAnUnlistedWriterByItsFunction(t *testing.T) {
	census := map[string]map[string]credentialWriter{
		"credential_census/writers.go": {
			"forgetEverySignIn": {endsACredential, "a writer the fixture does not hold"},
		},
	}
	unlisted, stale, err := credentialCensusFindings(census, filepath.Join("testdata", "credential_census"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"testdata/credential_census/writers.go dropPasskey: delete from passkeys where email = $1",
		"testdata/credential_census/writers.go revokeEveryAgentToken: update agent_tokens set revoked_at = now()",
		"testdata/credential_census/writers.go spendPasskeyLink: update passkey_links set used_at = now()",
		"testdata/credential_census/writers.go unconfirmPasskeyAccount: update passkey_accounts set confirmed_at = null",
	}
	if !slices.Equal(unlisted, want) {
		t.Errorf("the scan named the unlisted writers %q, want %q (excluding the last-use update)", unlisted, want)
	}
	t.Logf("the scan names the fixture's unlisted writer: %s", strings.Join(unlisted, "; "))
	if want := []string{"credential_census/writers.go forgetEverySignIn"}; !slices.Equal(stale, want) {
		t.Errorf("the scan named the entries no writer answers %q, want %q", stale, want)
	}
}

// credentialCensusFindings scans roots (credentialWrites) and holds what it finds to census: each
// writer that no entry names, as "<path> <function>: <statement>", and each entry that no writer
// answers, as "<file> <function>", both sorted. An entry's file is a path within the module and is
// matched by suffix, so an entry reads the same whichever directory the scan starts from.
func credentialCensusFindings(census map[string]map[string]credentialWriter, roots ...string) (unlisted, stale []string, err error) {
	writes, err := credentialWrites(roots...)
	if err != nil {
		return nil, nil, err
	}
	answered := map[string]map[string]bool{}
	for _, write := range writes {
		file := censusFileOf(census, write.path, write.function)
		if file == "" {
			unlisted = append(unlisted, fmt.Sprintf("%s %s: %s", write.path, write.function, write.statement))
			continue
		}
		if answered[file] == nil {
			answered[file] = map[string]bool{}
		}
		answered[file][write.function] = true
	}
	for file, functions := range census {
		for function := range functions {
			if !answered[file][function] {
				stale = append(stale, file+" "+function)
			}
		}
	}
	slices.Sort(unlisted)
	slices.Sort(stale)
	return slices.Compact(unlisted), stale, nil
}

// censusFileOf is the file key of the census entry that names function, declared in the file at
// path, and empty when no entry does.
func censusFileOf(census map[string]map[string]credentialWriter, path, function string) string {
	for file, functions := range census {
		if _, listed := functions[function]; listed && strings.HasSuffix(path, "/"+file) {
			return file
		}
	}
	return ""
}

// credentialWrite is one statement the scan finds that writes a credential: the path of its file
// as the walk reached it, the function that holds it (credentialFunction), and its text.
type credentialWrite struct {
	path      string
	function  string
	statement string
}

// credentialWrites parses every Go file under roots that a build compiles - no test file, and
// nothing under a directory named testdata or starting with _ or ., which go build passes over -
// and answers each statement inside a function that writes a credential (writesACredential). A
// statement outside any function is a declaration, such as a package-level SQL constant, and is passed over:
// each function that runs it names the constant, and the constant map puts its text in that
// function's statement.
func credentialWrites(roots ...string) ([]credentialWrite, error) {
	type source struct {
		path string
		file *ast.File
	}
	var sources []source
	fileSet := token.NewFileSet()
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if name := entry.Name(); path != root && (name == "testdata" || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			sources = append(sources, source{path: filepath.ToSlash(path), file: file})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	files := make([]*ast.File, len(sources))
	for index, source := range sources {
		files[index] = source.file
	}
	constants, err := credentialStringConstants(files)
	if err != nil {
		return nil, err
	}
	var writes []credentialWrite
	for _, source := range sources {
		for _, declared := range source.file.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := credentialFunction(function)
			ast.Inspect(function, func(node ast.Node) bool {
				expression, ok := node.(ast.Expr)
				if !ok {
					return true
				}
				text, ok := credentialLiteralText(expression, source.file.Name.Name, constants)
				if !ok {
					return true
				}
				statement := credentialSQLWhitespace.ReplaceAllString(strings.ToLower(text), " ")
				if writesACredential(statement) {
					writes = append(writes, credentialWrite{path: source.path, function: name, statement: statement})
				}
				// The whole concatenation is one statement; its parts are not statements of their own.
				return false
			})
		}
	}
	return writes, nil
}

// credentialFunction is the name the census gives a function: its own name, or for a method its
// receiver's type and its name (PgPeopleStore.End), since one file may declare two methods of one
// name on different types.
func credentialFunction(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	if name, ok := receiver.(*ast.Ident); ok {
		return name.Name + "." + function.Name.Name
	}
	return function.Name.Name
}

var (
	// credentialSQLWhitespace collapses the whitespace of a statement, so a clause written across
	// lines of a raw string reads as one line.
	credentialSQLWhitespace = regexp.MustCompile(`\s+`)
	// credentialTableWrite matches each write of a credential table in a statement, wherever it
	// sits: a data-modifying common table expression writes one as a top-level statement does.
	// Its groups are the verb and the table.
	credentialTableWrite = regexp.MustCompile(`\b(insert into|update|delete from|merge into|truncate(?: table)?|copy) ` +
		`(?:only )?(?:public\.)?(user_sessions|agent_tokens|agent_read_tokens|people|passkeys|passkey_accounts|passkey_links)\b`)
	// copyIn matches what follows the table of a copy that writes it (`copy t (a, b) from`); a
	// copy to a file or a program reads the table.
	copyIn = regexp.MustCompile(`^(?: ?\([^()]*\))? from\b`)
	// updateSet matches what follows the table of an update up to its set clause, past an alias.
	updateSet = regexp.MustCompile(`^ (?:(?:as )?\w+ )?set `)
	// conflictSet matches the set clause an insert's `on conflict ... do update` writes.
	conflictSet = regexp.MustCompile(`\bdo update set `)
	// insertColumns matches the column list that follows the table of an insert or a copy, past
	// an alias.
	insertColumns = regexp.MustCompile(`^(?: as \w+)? ?\(([^()]*)\)`)
	// setClauseEnd matches where a set clause ends at its own depth.
	setClauseEnd = regexp.MustCompile(`^ (?:where|returning|from)\b`)
)

// writesACredential reports whether a normalised statement writes a credential: user_sessions in
// any way, the refresh_token, confirmed_at or sub column of people, or agent_tokens or
// agent_read_tokens in any column but last_used_at alone, which a token's use writes
// (agentTokenUse) and which ends no credential and makes none. A delete, a truncate or a merge of
// a credential table writes one whatever its columns, and so does a write whose columns the scan
// cannot read: an insert with no column list, or a set clause it cannot split.
func writesACredential(statement string) bool {
	matches := credentialTableWrite.FindAllStringSubmatchIndex(statement, -1)
	for index, match := range matches {
		// Each write reads up to the next one, so a statement of several writes is read one by one.
		end := len(statement)
		if index+1 < len(matches) {
			end = matches[index+1][0]
		}
		verb, table, rest := statement[match[2]:match[3]], statement[match[4]:match[5]], statement[match[1]:end]
		if writesCredentialColumns(verb, table, rest) {
			return true
		}
	}
	return false
}

// writesCredentialColumns reports whether one write, its verb and table, with rest the text that
// follows the table, writes a credential (writesACredential).
func writesCredentialColumns(verb, table, rest string) bool {
	switch {
	case verb == "copy" && !copyIn.MatchString(rest):
		return false
	case table == "user_sessions", table == "passkeys", table == "passkey_accounts", table == "passkey_links",
		verb == "delete from", verb == "merge into", strings.HasPrefix(verb, "truncate"):
		return true
	}
	var columns []string
	known := false
	if verb == "update" {
		columns, known = assignedColumns(rest, updateSet)
	} else {
		columns, known = insertedColumns(rest)
		if updated, upserts := assignedColumns(rest, conflictSet); upserts {
			columns = append(columns, updated...)
		}
	}
	switch {
	case !known:
		return true
	case table == "people":
		return slices.ContainsFunc(columns, func(column string) bool {
			return column == "refresh_token" || column == "confirmed_at" || column == "sub"
		})
	case verb != "update":
		// A new token is a credential whatever columns its insert names.
		return true
	}
	return slices.ContainsFunc(columns, func(column string) bool { return column != "last_used_at" })
}

// insertedColumns is the column list of the insert or copy whose text after its table is rest, and
// false when it names none, which is every column.
func insertedColumns(rest string) ([]string, bool) {
	list := insertColumns.FindStringSubmatch(rest)
	if list == nil {
		return nil, false
	}
	var columns []string
	for column := range strings.SplitSeq(list[1], ",") {
		columns = append(columns, strings.Trim(strings.TrimSpace(column), `"`))
	}
	return columns, true
}

// assignedColumns is the columns a set clause assigns, the clause starting where opener matches in
// rest, and false when rest holds no such clause or the scan cannot split it.
func assignedColumns(rest string, opener *regexp.Regexp) ([]string, bool) {
	at := opener.FindStringIndex(rest)
	if at == nil {
		return nil, false
	}
	var columns []string
	for _, assignment := range setItems(rest[at[1]:]) {
		target, _, assigns := strings.Cut(assignment, "=")
		if !assigns {
			return nil, false
		}
		// A row of columns, `(a, b) = (...)`, assigns each.
		for column := range strings.SplitSeq(strings.Trim(strings.TrimSpace(target), "()"), ",") {
			columns = append(columns, strings.Trim(strings.TrimSpace(column), `"`))
		}
	}
	return columns, len(columns) > 0
}

// setItems splits a set clause at its commas of its own depth, up to where the clause ends: a
// where, a returning or a from of its own depth, a parenthesis that closes around it (a common
// table expression's), a semicolon, or the end of the statement.
func setItems(clause string) []string {
	var items []string
	depth, start, quoted := 0, 0, false
	for index := range len(clause) {
		character := clause[index]
		switch {
		case character == '\'':
			quoted = !quoted
		case quoted:
		case character == '(':
			depth++
		case character == ')' && depth == 0:
			return append(items, clause[start:index])
		case character == ')':
			depth--
		case depth > 0:
		case character == ',':
			items = append(items, clause[start:index])
			start = index + 1
		case character == ';', character == ' ' && setClauseEnd.MatchString(clause[index:]):
			return append(items, clause[start:index])
		}
	}
	return append(items, clause[start:])
}

// credentialStringConstants maps every package-level string constant of files - and every `var`
// bound to the same shapes - to its value, keyed `<package>.<name>`, so a statement assembled from
// a shared piece (`insert into agent_tokens ` + agentTokenInsert) is read with the piece in place.
// The item-row census, the code rule itemwriters, reads a constant's value from go/types through
// the fold of internal/lint/internal/sqltext; a test of this package parses files with no types,
// so it resolves them itself: to a fixpoint, since a constant is written from another, and a key
// two packages of one name declare with different values is dropped, so it renders as a gap
// rather than as either value.
func credentialStringConstants(files []*ast.File) (map[string]string, error) {
	type declaration struct {
		pkg   string
		key   string
		value ast.Expr
	}
	var declarations []declaration
	for _, file := range files {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					declarations = append(declarations, declaration{
						pkg: file.Name.Name, key: file.Name.Name + "." + name.Name, value: value.Values[index],
					})
				}
			}
		}
	}
	constants := map[string]string{}
	for range len(declarations) + 1 {
		resolved := map[string]string{}
		dropped := map[string]bool{}
		for _, declared := range declarations {
			text, ok := credentialLiteralText(declared.value, declared.pkg, constants)
			if !ok || dropped[declared.key] {
				continue
			}
			if existing, clash := resolved[declared.key]; clash && existing != text {
				dropped[declared.key] = true
				delete(resolved, declared.key)
				continue
			}
			resolved[declared.key] = text
		}
		if maps.Equal(resolved, constants) {
			return constants, nil
		}
		constants = resolved
	}
	return nil, fmt.Errorf("string constants did not settle in %d passes", len(declarations)+1)
}

// credentialLiteralText renders a string literal, or a `+` chain of literals and constants, as its
// text, as sqltext's fold (Result.Text, internal/lint/internal/sqltext) does for the code rule
// itemwriters. A bare identifier resolves in pkg, its own package; a qualified one resolves in the
// package it names. Inside a `+` chain an operand that resolves to nothing renders as the string
// literals it holds, padded with spaces, so a query built around a runtime value is still read for
// the parts that are known; on its own it is not text at all, so the expression holding it keeps
// being walked.
func credentialLiteralText(expression ast.Expr, pkg string, constants map[string]string) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		return text, err == nil
	case *ast.Ident:
		text, known := constants[pkg+"."+node.Name]
		return text, known
	case *ast.SelectorExpr:
		qualifier, ok := node.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		text, known := constants[qualifier.Name+"."+node.Sel.Name]
		return text, known
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := credentialLiteralText(node.X, pkg, constants)
		right, rightOK := credentialLiteralText(node.Y, pkg, constants)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = " " + literalsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + literalsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

// literalsWithin renders every string literal inside an expression the scan could not resolve,
// joined by spaces, so the words of a clause built at run time still reach the statement.
func literalsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}
