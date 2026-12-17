package mergewindow

// CodeOwners is a CODEOWNERS file as GitHub reads it (ParseCodeOwners).
type CodeOwners struct{}

// ParseCodeOwners reads content as GitHub reads a CODEOWNERS file.
func ParseCodeOwners(content string) CodeOwners { return CodeOwners{} }

// Owners is the owners of path.
func (c CodeOwners) Owners(path string) []string { return nil }

// Teams is each team the file names.
func (c CodeOwners) Teams() []string { return nil }

// Sets is, of files, one CodeOwnerSet for each distinct set of owners.
func (c CodeOwners) Sets(files []string, members map[string][]string) ([]CodeOwnerSet, string) {
	return nil, ""
}
