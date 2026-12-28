package testwait

import "reflect"

var packagePrefix = reflect.TypeFor[Stream[struct{}]]().PkgPath() + "."
