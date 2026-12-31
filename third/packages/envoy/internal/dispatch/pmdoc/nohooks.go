//go:build !testhooks

package pmdoc

func createsStaged() bool { return false }

func countBlockWork(int) {}

func countReadBack(int) {}

func afterSchemaRun() {}
