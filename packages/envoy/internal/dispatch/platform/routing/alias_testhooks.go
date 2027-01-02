//go:build testhooks

package routing

import (
	"fmt"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Alias makes r read proxy in place of t, and names proxy's schema name. A proxy stands for one type
// under one name in every registry, since Huma gives the namer the proxy and never the type it
// stands for; it panics on a second one.
func Alias(r huma.Registry, t, proxy reflect.Type, name string) {
	if held, loaded := proxies.LoadOrStore(proxy, proxied{of: t, name: name}); loaded && held != (proxied{of: t, name: name}) {
		panic(fmt.Sprintf("proxy %s stands for %s as %s, not for %s as %s",
			GoTypeName(proxy), GoTypeName(held.(proxied).of), held.(proxied).name, GoTypeName(t), name))
	}
	r.RegisterTypeAlias(t, proxy)
}
