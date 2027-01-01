package advisorystore

import "strings"

var spell = func(t Take, _ string) Take { return t }

func LockMachineLoginApprovals(email string, mode Mode) Take {
	return spell(take(&MachineLoginApprovals, mode, Transaction, strings.ToLower(strings.Trim(email, " ")), email), email)
}

func LockProjectArtifacts(project string) Take {
	return take(&ProjectArtifacts, Exclusive, Transaction, project, project)
}

func LockSpecTerms(root string) Take { return take(&SpecTerms, Exclusive, Transaction, root, root) }

func LockPersonMarks(login string, mode Mode) Take {
	return take(&PersonMarks, mode, Transaction, login, PersonMarksNamespace, login)
}
