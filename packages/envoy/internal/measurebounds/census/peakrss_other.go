//go:build !linux

package main

// rssWatch reports no peak resident set size off Linux, where the census does not run.
type rssWatch struct{}

func watchRSS() *rssWatch { return &rssWatch{} }

func (*rssWatch) peak() (int64, bool) { return 0, false }
