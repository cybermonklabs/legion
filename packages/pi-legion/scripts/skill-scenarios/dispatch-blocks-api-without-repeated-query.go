// This file is the skill-scenario rig's, not Dispatch's: the repeated-query glue form for an
// api package that declares no server.refuseRepeatedQueryKeys. Such a checkout has no generic
// repeated-key refusal; its handlers retain their own reads of each key's first value.
package api

// SkillScenariosRepeatedQuery refuses nothing where the served checkout has no route policy.
func SkillScenariosRepeatedQuery(_, _ string) (int, []byte) {
	return 0, nil
}
