// Package docs holds commits in files the build leaves out.
package docs

// rewriteLive rewrites the room.
func rewriteLive() {}

// repair commits into the room.
func repair() {
	rewriteLive() // allowed: a commit call in a function a row exercises
}
