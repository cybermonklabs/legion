// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the schema glue
// through which dispatch-blocks.go reads every request under the block schema the case's bundle
// holds, the form for a commit whose pmdoc package declares Install(value BlockSchema) error, the
// install of a block schema read from the store. dispatch-blocks.ts reads that declaration in the
// checkout it builds the program in (dispatch-blocks-glue.ts schemaGlue) and adds this form to the
// pmdoc package (`go build -overlay`); dispatch-blocks-pmdoc-without-install.go is the other form.
// It holds the call of Dispatch's own function alone.

package pmdoc

// SkillScenariosInstall makes schema, the case's, the installed manifest (Install).
func SkillScenariosInstall(schema BlockSchema) error {
	return Install(schema)
}
