// This file is the skill-scenario rig's, not Dispatch's: the renderer-stamp glue form for a
// build whose pmdoc package declares RendererVersion and whose docs package declares neither
// rendererVersionOf nor RendererVersionFor. Those served builds store pmdoc.RendererVersion in
// their version rows. The overlay adds this form to docs by declaration (dispatch-blocks-glue.ts
// rendererStampGlue).
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// SkillScenariosRendererVersion is this build's stamp for a version storing a text.
func SkillScenariosRendererVersion(_ *pmdoc.Node) *int {
	return SkillScenariosRenderingVersion(false)
}

// SkillScenariosRenderingVersion is this build's stamp for its base-grammar rendering.
func SkillScenariosRenderingVersion(_ bool) *int {
	renderer := pmdoc.RendererVersion
	return &renderer
}
