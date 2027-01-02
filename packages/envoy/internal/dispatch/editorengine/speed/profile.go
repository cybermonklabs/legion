package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

func profile(args []string) error {
	flags := flag.NewFlagSet("profile", flag.ExitOnError)
	path := flags.String("cases", "", "")
	between := flags.Int("between", 5, "")
	form := flags.String("form", "whole", "")
	length := flags.Duration("for", 20*time.Second, "")
	top := flags.Int("top", 30, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	file, err := readCases(*path)
	if err != nil {
		return err
	}
	var sent [][]byte
	for _, c := range file.Cases {
		if c.Between == *between {
			text, _ := file.request(*form, c)
			sent = append(sent, text)
		}
	}
	if len(sent) == 0 {
		return fmt.Errorf("%s has no case with %d between", *path, *between)
	}
	engine, err := engineOf(1)
	if err != nil {
		return err
	}
	defer engine.Close()
	run := func(length time.Duration) int {
		calls := 0
		for began := time.Now(); time.Since(began) < length; calls++ {
			if _, callErr := engine.Call(context.Background(), sent[calls%len(sent)]); callErr != nil {
				err = callErr
			}
		}
		return calls
	}
	run(*length)
	calls := 0
	lines, failed := engine.Profile(func() { calls = run(*length) })
	if failed != nil {
		return failed
	}
	if err != nil {
		return err
	}
	total := 0
	for _, line := range lines {
		total += line.Own
	}
	fmt.Printf("\nprofile: %d blocks, %s, %d between, %d calls in %s, %d samples\n", file.Rows, *form, *between, calls, *length, total)
	show := func(name string, of func(editorengine.Line) int) {
		slices.SortFunc(lines, func(a, b editorengine.Line) int { return cmp.Compare(of(b), of(a)) })
		fmt.Println(name)
		for _, line := range lines[:min(*top, len(lines))] {
			fmt.Printf("  %5.1f%%  %s (line %d)\n", 100*float64(of(line))/float64(total), cmp.Or(line.Name, "(no name)"), line.Row)
		}
	}
	show("own time", func(line editorengine.Line) int { return line.Own })
	show("with what it calls", func(line editorengine.Line) int { return line.All })
	return nil
}
