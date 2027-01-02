package main

import (
	"fmt"
	"os"
	"strings"
)

func parentCommand() (string, error) {
	file := fmt.Sprintf("/proc/%d/stat", os.Getppid())
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	stat := string(data)
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return "", fmt.Errorf("%s has no comm", file)
	}
	return stat[open+1 : end], nil
}
