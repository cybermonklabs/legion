package full

//go:linkname pushed example.com/elsewhere.pushed
//go:linknamestd given

// Both holds two of two types.
type Both[K, V any] struct {
	key K
	val V
}

// Key is a method on a type of two parameters.
func (b *Both[K, V]) Key() K { return b.key }

// Val is a method whose receiver stands in parentheses.
func (b *(Both[K, V])) Val() V { return b.val }

func (b Both[K, V]) pushed() {}

func pushed() {}

func given() {}

//go:nosplit
func (b Both[K, V]) tight() {}
