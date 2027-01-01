package advisorystore

func LockProjectArtifacts(project string) Take {
	return take(&ProjectArtifacts, Exclusive, Transaction, project, project)
}
