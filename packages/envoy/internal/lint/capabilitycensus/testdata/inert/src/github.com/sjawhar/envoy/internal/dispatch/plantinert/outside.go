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

// Chimer's one implementation is chime, a generic type of the module: a call of Chime runs its
// method, which calls tone, a field no non-test file stores.
type Chimer interface {
	Chime()
}

type chime[T any] struct {
	tone func()
	held T
}

func (c chime[T]) Chime() { c.tone() }

func NewChime() Chimer { return chime[int]{} }

// Chimed calls Chime on the Chimer it is given.
func Chimed(c Chimer) { c.Chime() }
