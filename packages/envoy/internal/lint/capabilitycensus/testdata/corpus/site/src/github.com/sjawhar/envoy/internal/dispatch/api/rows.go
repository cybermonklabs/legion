package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Site stops: each counts two refusals of PROJECT_EXISTS in its function.

// corpus: site/admitted
func (s *server) createProject(name string) error {
	if name == "raced" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	if name == "held" {
		return errorf(apicode.ProjectExists, "a project with the key %s already exists", name)
	}
	return nil
}

// corpus: site/nc8-third-refusal
func (s *server) createProjectFrom(name string) error {
	if name == "raced" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	if name == "held" {
		return errorf(apicode.ProjectExists, "a project with the key %s already exists", name)
	}
	if name == "again" {
		return errorf(apicode.ProjectExists, "a project with this key was made again")
	}
	return nil
}

func (s *server) handleSite(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{s.createProject(r.Method), s.createProjectFrom(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeSite(input string) (*ruleAtCall, error) { return nil, nil }
