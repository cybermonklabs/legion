// This file is the skill-scenario rig's, not Dispatch's: the renderer-stamp glue form for a
// build declaring none of docs.rendererVersionOf, docs.RendererVersionFor and
// pmdoc.RendererVersion. Such a build stores no renderer stamp. The overlay adds this form to docs
// by declaration (dispatch-blocks-glue.ts rendererStampGlue).
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// SkillScenariosRendererVersion gives no stamp: this build stamps no version it writes.
func SkillScenariosRendererVersion(_ *pmdoc.Node) *int {
	return nil
}

// SkillScenariosRenderingVersion gives no stamp for this build's rendering either.
func SkillScenariosRenderingVersion(_ bool) *int {
	return nil
}
