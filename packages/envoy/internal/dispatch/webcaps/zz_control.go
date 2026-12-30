package webcaps

import "github.com/sjawhar/envoy/internal/bus"

func zzControl(c *bus.Client) any { return c.Connection() }
