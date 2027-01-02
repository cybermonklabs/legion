package advisorystore

func LockProjectArtifacts(project string) Take {
	return take(&ProjectArtifacts, Exclusive, Transaction, project, project)
}

func LockSpecTerms(root string) Take { return take(&SpecTerms, Exclusive, Transaction, root, root) }

func LockPersonMarks(login string, mode Mode) Take {
	return take(&PersonMarks, mode, Transaction, login, PersonMarksNamespace, login)
}
