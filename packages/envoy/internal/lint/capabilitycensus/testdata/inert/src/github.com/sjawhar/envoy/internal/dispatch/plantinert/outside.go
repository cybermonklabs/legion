package plantinert

import "example.com/hold"

// Kept calls the function hold.Keep answers for a value of any type, which can be a type of the
// module with methods: the census reports it.
func Kept(value any) {
	release := hold.Keep(value)
	release()
}

// modReleaser implements hold.Releaser: what its Hold answers runs releaseHeld, which calls
// heldStep, a variable no non-test file stores.
type modReleaser struct{}

func (modReleaser) Hold() func() { return releaseHeld }

var heldStep func()

func releaseHeld() { heldStep() }

func NewReleaser() hold.Releaser { return modReleaser{} }

// HeldOutside calls the function a hold.Releaser's Hold answers, which modReleaser's is.
func HeldOutside(r hold.Releaser) {
	release := r.Hold()
	release()
}
