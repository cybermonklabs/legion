//go:build !linux && testhooks

package store

func epollWakesOnPeerCloseAlone() (bool, error) { return true, nil }
