//go:build testhooks

package pmdoc

var writeEachCharacter bool

func writesEachCharacter() bool { return writeEachCharacter }
