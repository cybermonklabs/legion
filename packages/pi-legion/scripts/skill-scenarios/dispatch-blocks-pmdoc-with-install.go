package pmdoc

// SkillScenariosInstall makes schema, the case's, the installed manifest (Install).
func SkillScenariosInstall(schema BlockSchema) error {
	return Install(schema)
}
