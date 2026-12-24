package pmdoc

import "sync/atomic"

// wholeRenderHook is what renderDocument calls as a render starts, nil where nothing counts the
// renders, which every process but Dispatch's document service is. It is read once per render,
// one atomic load, so a build that counts nothing pays for nothing.
var wholeRenderHook atomic.Pointer[func()]

// OnWholeRender installs hook, which every render of a whole document this package makes calls
// as it starts (renderDocument), before it reads the tree: Render, RenderWithBlockOffsets,
// RenderWithLayout and the renders the read-back makes of the documents it checks
// (RefuseMisreadWrite). The read-back of one block alone renders a document made to hold that
// block (renderBlockAlone) and is no whole render, so it calls nothing. The hook is called
// before the tree is read, so a render that then fails counts too, and so does a call for a tree
// that is no document, which is a caller's own error. nil takes the hook off.
//
// One hook is installed for the process, by Dispatch's document service, which counts on it the
// whole renders an agent's edit makes (docs.Service's block-work recorder and the `whole_renders`
// of its `dispatch: agent edit` line). It is called on the goroutine that renders, inside
// whatever locks that caller holds, so it must do little and take none of this package's own.
// Counting inside this package also captures read-back renders that the service does not call
// directly, so the edit's work is not undercounted at its callers.
func OnWholeRender(hook func()) {
	if hook == nil {
		wholeRenderHook.Store(nil)
		return
	}
	wholeRenderHook.Store(&hook)
}

// countWholeRender tells the installed hook, where one is, of a render of a document tree
// starting now (OnWholeRender).
func countWholeRender() {
	if hook := wholeRenderHook.Load(); hook != nil {
		(*hook)()
	}
}
