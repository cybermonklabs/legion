package tables

import (
	"io/fs"
	"slices"
	"strings"
)

type ClaimKind uint8

const (
	DirectoryClaim  = ClaimKind(directoryClaim)
	FileClaim       = ClaimKind(fileClaim)
	GlobClaim       = ClaimKind(globClaim)
	AbsentFileClaim = ClaimKind(absentFileClaim)
)

type ModuleClaim struct {
	Module string
	Note   string
	Path   string
	Kind   ClaimKind
}

func ReadModules(repo fs.FS) (*Set, error) {
	model, err := readArchitectureNotes(repo)
	if err != nil {
		return nil, err
	}
	set := &Set{}
	if err := set.setModules(repo, model); err != nil {
		return nil, err
	}
	return set, nil
}

func (s *Set) ModuleClaims() []ModuleClaim {
	claims := make([]ModuleClaim, 0, len(s.claims))
	for _, c := range s.claims {
		claims = append(claims, ModuleClaim{Module: c.module, Note: c.note, Path: c.path, Kind: ClaimKind(c.kind)})
	}
	return claims
}

func (s *Set) NotePaths(id string) []string {
	return slices.Clone(s.notePaths[id])
}

func (s *Set) TreePackages() ([]Package, error) {
	var pkgs []Package
	if err := walkPackages(s.repo, EnvoyTree, map[string]bool{}, &pkgs); err != nil {
		return nil, err
	}
	slices.SortFunc(pkgs, func(a, b Package) int { return strings.Compare(a.Dir, b.Dir) })
	return pkgs, nil
}
