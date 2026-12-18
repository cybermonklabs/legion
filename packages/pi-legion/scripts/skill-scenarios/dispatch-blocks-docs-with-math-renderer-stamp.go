// This file is the skill-scenario rig's, not Dispatch's: the renderer-stamp glue form for a
// build whose docs package declares rendererVersionOf and RendererVersionFor and whose pmdoc
// package declares RendererVersion, MathRendererVersion and WritesMath. The overlay adds it to
// docs, chosen by those declarations (dispatch-blocks-glue.ts rendererStampGlue), never by a
// commit's date.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// SkillScenariosRendererVersion is the stamp this build gives a version storing tree's text: the
// stamp its own version writer gives that tree (rendererVersionOf).
func SkillScenariosRendererVersion(tree *pmdoc.Node) *int {
	renderer := rendererVersionOf(tree)
	return &renderer
}

// SkillScenariosRenderingVersion stamps a rendering in the grammar its renderer reported.
func SkillScenariosRenderingVersion(math bool) *int {
	renderer := RendererVersionFor(math)
	return &renderer
}
