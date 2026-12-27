package program

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

type packageFact struct {
	Packages []encodedPackage
}

type encodedPackage struct {
	Path string
	Gob  []byte
}

func init() {
	for _, each := range []any{new(Package), new(packageFact)} {
		if err := gob.NewEncoder(io.Discard).Encode(each); err != nil {
			panic(err)
		}
	}
}

func (*packageFact) AFact() {}

func (f *packageFact) String() string {
	packages := make([]*Package, len(f.Packages))
	for index, each := range f.Packages {
		pkg, err := each.decode()
		if err != nil {
			return err.Error()
		}
		packages[index] = pkg
	}
	return newProgram(packages).String()
}

func (f *packageFact) add(pkg *Package) error {
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(pkg); err != nil {
		return fmt.Errorf("program: write the summary of package %s: %w", pkg.Path, err)
	}
	f.Packages = append(f.Packages, encodedPackage{Path: pkg.Path, Gob: encoded.Bytes()})
	slices.SortFunc(f.Packages, func(a, b encodedPackage) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

func (e encodedPackage) decode() (*Package, error) {
	pkg := new(Package)
	if err := gob.NewDecoder(bytes.NewReader(e.Gob)).Decode(pkg); err != nil {
		return nil, fmt.Errorf("program: read the summary of package %s: %w", e.Path, err)
	}
	return pkg, nil
}

func carried(pass *analysis.Pass) (map[string]*Package, *packageFact, error) {
	closure, fact := map[string]*Package{}, new(packageFact)
	for _, imported := range pass.Pkg.Imports() {
		var held packageFact
		if !pass.ImportPackageFact(imported, &held) {
			continue
		}
		for _, each := range held.Packages {
			if _, ok := closure[each.Path]; ok {
				continue
			}
			pkg, err := each.decode()
			if err != nil {
				return nil, nil, err
			}
			closure[each.Path] = pkg
			fact.Packages = append(fact.Packages, each)
		}
	}
	return closure, fact, nil
}
