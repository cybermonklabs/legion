package tools

import (
	"context"
	"path/filepath"
)

// configIn is an Env.ConfigSource that finds each configuration file in dir, as the base's copy.
func configIn(dir string) func(context.Context, string) (string, bool, error) {
	return func(_ context.Context, name string) (string, bool, error) {
		return filepath.Join(dir, name), false, nil
	}
}

// configAt is an Env.ConfigSource that gives path for every configuration file.
func configAt(path string) func(context.Context, string) (string, bool, error) {
	return func(context.Context, string) (string, bool, error) { return path, false, nil }
}

// classesAs is an Env.Classes that gives every path of a batch the class class.
func classesAs(class string) func(context.Context, string, []string) (map[string]string, error) {
	return func(_ context.Context, _ string, paths []string) (map[string]string, error) {
		out := make(map[string]string, len(paths))
		for _, p := range paths {
			out[p] = class
		}
		return out, nil
	}
}
