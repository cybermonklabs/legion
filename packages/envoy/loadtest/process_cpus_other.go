//go:build !linux

package main

func processCPUs(int) int { return 0 }
