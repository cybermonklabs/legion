package testwait

import "reflect"

var packagePrefix = reflect.TypeFor[clockBox]().PkgPath() + "."
