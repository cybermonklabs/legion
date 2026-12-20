// Package docs holds no call that can commit into a document.
package docs // want `^livecommits: the non-test files of package docs hold no call that can commit into a document, so the rule holds no commit to a row: where the commit calls were renamed, name the new ones among the rule's commit calls$`

// rewriteRoom rewrites the room under a name that is no commit call.
func rewriteRoom() {}

// repair calls it.
func repair() {
	rewriteRoom() // allowed: a call of a name that is no commit call
}
