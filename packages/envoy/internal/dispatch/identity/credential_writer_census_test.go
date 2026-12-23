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

type credentialClass int

const (
	endsACredential credentialClass = iota + 1
	makesOrConfirms
)

type credentialWriter struct {
	class credentialClass
	why   string
}

const credentialCensusRule = "Every function that writes a credential is on the census (credentialWriters) with its class.\n" +
	"A writer that ends a credential (endsACredential: after it, a cookie, a sign-in or a personal token that\n" +
	"resolved stops resolving) drops the writing process's identity-cache entry once its transaction commits\n" +
	"(ForgetLogin for a login, ForgetToken for a personal token), and has a row in\n" +
	"TestARevocationOnTheSameProcessIsRefusedAtTheNextRequest, which proves that the next request on that\n" +
	"process is refused. A writer that makes or confirms one (makesOrConfirms) drops nothing.\n" +
	"This census reads names; that table proves the drop."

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
			"(revokeSessionsSQL) and forgets the refresh token and the confirmation"},
		"PgPeopleStore.signIn": {endsACredential, "the write every sign-in shares (SignIn, SignInSubject " +
			"and their principal forms): a new refresh token, confirmed now; a sign-in through a Cognito " +
			"pool leaves the session generation as it is, and a domain sign-in under another Google " +
			"account than the row records advances it (revokeSessionsSQL), which ends every cookie of the " +
			"address, so the class is the stronger"},
		"PgPeopleStore.retire": {endsACredential, "forgets a refresh token stored in plain text with its " +
			"confirmation, which ends a sign-in an earlier release confirmed within the hour. The leased " +
			"boot repair (RetirePlainRefreshTokens) runs it on a process that serves, and drops each " +
			"retired login there (ForgetLogin through its forget). Before a sign-in replaces the row " +
			"(retirePlainBeforeSignIn), the sign-in's callback drops the login whatever its write answered"},
	},
	"internal/dispatch/store/peoplestore/sessions.go": {
		"PgSessionStore.EnsureSession": {makesOrConfirms, "creates a login's first session generation, " +
			"or keeps the one it has"},
		"PgSessionStore.RevokeSessions": {endsACredential, "advances the login's session generation, so " +
			"every cookie signed under an earlier one stops resolving (authLogout's sign-out, GroupRule.End)"},
	},
}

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

// TestTheCredentialCensusNamesAnUnlistedWriterByItsFunction is the census's control. The scan of
// testdata/credential_census names revokeEveryAgentToken, whose `update agent_tokens set
// revoked_at = now()` no entry lists, by its function; it passes over recordAgentTokenUse, which
// writes a token's last use alone; and it names the entry that no writer of the fixture answers.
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
	want := []string{"testdata/credential_census/writers.go revokeEveryAgentToken: update agent_tokens set revoked_at = now()"}
	if !slices.Equal(unlisted, want) {
		t.Errorf("the scan named the unlisted writers %q, want %q: revokeEveryAgentToken by its function, "+
			"and not recordAgentTokenUse, which writes last_used_at alone", unlisted, want)
	}
	t.Logf("the scan names the fixture's unlisted writer: %s", strings.Join(unlisted, "; "))
	if want := []string{"credential_census/writers.go forgetEverySignIn"}; !slices.Equal(stale, want) {
		t.Errorf("the scan named the entries no writer answers %q, want %q", stale, want)
	}
}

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

func censusFileOf(census map[string]map[string]credentialWriter, path, function string) string {
	for file, functions := range census {
		if _, listed := functions[function]; listed && strings.HasSuffix(path, "/"+file) {
			return file
		}
	}
	return ""
}

type credentialWrite struct {
	path      string
	function  string
	statement string
}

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
				return false
			})
		}
	}
	return writes, nil
}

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
	credentialSQLWhitespace = regexp.MustCompile(`\s+`)
	credentialTableWrite    = regexp.MustCompile(`\b(insert into|update|delete from|merge into|truncate(?: table)?|copy) ` +
		`(?:only )?(?:public\.)?(user_sessions|agent_tokens|agent_read_tokens|people)\b`)
	copyIn        = regexp.MustCompile(`^(?: ?\([^()]*\))? from\b`)
	updateSet     = regexp.MustCompile(`^ (?:(?:as )?\w+ )?set `)
	conflictSet   = regexp.MustCompile(`\bdo update set `)
	insertColumns = regexp.MustCompile(`^(?: as \w+)? ?\(([^()]*)\)`)
	setClauseEnd  = regexp.MustCompile(`^ (?:where|returning|from)\b`)
)

func writesACredential(statement string) bool {
	matches := credentialTableWrite.FindAllStringSubmatchIndex(statement, -1)
	for index, match := range matches {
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

func writesCredentialColumns(verb, table, rest string) bool {
	switch {
	case verb == "copy" && !copyIn.MatchString(rest):
		return false
	case table == "user_sessions", verb == "delete from", verb == "merge into", strings.HasPrefix(verb, "truncate"):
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
		return true
	}
	return slices.ContainsFunc(columns, func(column string) bool { return column != "last_used_at" })
}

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
		for column := range strings.SplitSeq(strings.Trim(strings.TrimSpace(target), "()"), ",") {
			columns = append(columns, strings.Trim(strings.TrimSpace(column), `"`))
		}
	}
	return columns, len(columns) > 0
}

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
