package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// createProject's site stop counts one refusal of PROJECT_EXISTS, and it makes two; retryWrite's
// literal stop counts one refusal of PARENT_CONTENDED, and the literal makes two.

func (s *server) createProject(name string) error {
	if name == "raced" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	if name == "held" {
		return errorf(apicode.ProjectExists, "a project with the key %s already exists", name)
	}
	return nil
}

func (s *server) retryWrite(name string) error {
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		if name == "gone" {
			return errorf(apicode.ParentContended, "the row moved away")
		}
		return nil
	})
}

func attempt(try func() error) error { return try() }
