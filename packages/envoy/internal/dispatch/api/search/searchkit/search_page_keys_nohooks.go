//go:build !testhooks

package searchkit

func (*Server) searchPageInOne() bool { return false }
