package via

import "github.com/sjawhar/envoy/internal/faults/deep"

func Get() deep.Logger { return deep.Logger{} }

var Hidden = deep.Hidden()

type Holder struct{ L deep.Logger }

type Embeds struct{ deep.Logger }

var Generic deep.Generic[int]

type inner struct{ L *deep.Logger }

func Inner() *inner { return &inner{L: &deep.Logger{}} }

type Alias = deep.Alias

func Callback(func(deep.Logger)) {}

func Zed() deep.Zed { return deep.NewZed() }

// Small is inlined, so the compiler's export data names what only its body names.
func Small(x any) bool { _, ok := x.(deep.Outer); return ok }
