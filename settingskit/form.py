import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy/internal/cipher/natscallout"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
swap("programs.go", [
('''	if err != nil && !errors.Is(err, program.ErrSharedAccount) {
		return false
	}
	if strings.HasPrefix(''', '''	return (err == nil || errors.Is(err, program.ErrSharedAccount)) && isOfItsKind(account)
}

// isOfItsKind reports whether the address has the form of the accounts that the issuer signs for: a cluster signs for
// its own service accounts alone, and Google for none of a cluster.
func isOfItsKind(account identity.Account) bool {
	if strings.HasPrefix('''),
('''		return "", refused("names no program").because(err)
''', '''		return "", refused("names no program").because(err)
	case !isOfItsKind(account):
		return "", refused("is no account that its issuer signs for")
'''),
])
name = next(p.name for p in root.glob("*_test.go") if "func TestWhoeverIsNoProgramOfOursGetsNoProgramsName" in p.read_text())
swap(name, [('''		{"a role of AWS", inAWS(''', '''		{"a cluster's token with the address of a program of Google", inCluster(googleProgram), none, "program_not_admitted"},
		{"a role of AWS", inAWS(''')])
