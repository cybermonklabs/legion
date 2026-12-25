package keys

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

type link struct {
	Package string `json:"package"`
	Symbol  string `json:"symbol"`
}

type links struct {
	Links       []link   `json:"links"`
	TypeListers []string `json:"type_listers"`
}

var (
	linkname  = regexp.MustCompile(`//go:linkname(?:std)?[ \t]+\S+[ \t]+(\S+)`)
	asmSymbol = regexp.MustCompile(`[^\s(),$<>]+·\w+`)
	asmPath   = strings.NewReplacer("·", ".", "∕", "/")
)

var harmlessLinks = regexp.MustCompile(`^(syscall\.\w+|` +
	`runtime\.(cputicks|entersyscall|exitsyscall|fastrand|getAuxv|memclrNoHeapPointers|memhash|memmove|nanotime|traceAdvance|traceClockNow|vgetrandom)|` +
	`reflect\.(ifaceE2I|makemap|mapaccess|mapassign|mapiterinit|mapiternext|typedmemmove|typedslicecopy|unsafe_New|unsafe_NewArray))$`)

const auditedTypeLister = "github.com/modern-go/reflect2@v1.0.3-0.20250322232337-35a7c28c31ee h1:W5t00kpgFdJifH4BDsTlE89Zl93FEloxaWZfGcifgq8="

var listsTypes = regexp.MustCompile(`TypeByName|TypeByPackageName|discoverTypes|loadGoTypes|typelinks2`)

func (r *run) dependencyReason(ctx context.Context) string {
	const notFollowed = ", and testkeys does not follow the code of a module dependency"
	lists := false
	for _, st := range r.states {
		lists = lists || st.pkg.Module == auditedTypeLister
		if i := slices.IndexFunc(st.pkg.Others, isObject); i >= 0 && !st.pkg.Std {
			return st.pkg.Path + " compiles " + filepath.Base(st.pkg.Others[i]) + ", an object file whose symbols testkeys does not read"
		}
		for _, d := range st.deps {
			if !st.pkg.Own && d.pkg.Own {
				return st.pkg.Path + " imports " + d.pkg.Path + notFollowed
			}
		}
	}
	found, err := r.links(ctx)
	if err != nil {
		return err.Error()
	}
	for _, l := range found.Links {
		slash := strings.LastIndexByte(l.Symbol, '/') + 1
		name, _, _ := strings.Cut(l.Symbol[slash:], ".")
		path := l.Symbol[:slash] + name
		for own := range r.own {
			if path == own || path == linkPrefix(own) || strings.HasPrefix(l.Symbol, own+".") {
				return l.Package + " links to " + l.Symbol + notFollowed
			}
		}
		if first, _, _ := strings.Cut(path, "/"); !strings.Contains(first, ".") && !harmlessLinks.MatchString(l.Symbol) {
			return l.Package + " links to " + l.Symbol + ", through which it might reach code that nothing mentions"
		}
	}
	if !lists {
		return ""
	}
	users := slices.Clone(found.TypeListers)
	for _, st := range r.states {
		for _, f := range st.files {
			if listsTypes.Match(f.Src) {
				users = append(users, st.pkg.Path)
			}
		}
	}
	if len(users) > 0 {
		return users[0] + " can list the binary's types, and so reach code that nothing mentions"
	}
	return ""
}

func isObject(name string) bool { return filepath.Ext(name) == ".syso" }

func (r *run) links(ctx context.Context) (links, error) {
	parts := []string{"links/v1", r.e.Analyser}
	var deps []*pkgState
	for _, st := range r.states {
		if !st.pkg.Own && !st.pkg.Std && st.pkg.Module != auditedTypeLister {
			deps = append(deps, st)
			parts = append(parts, st.pkg.ID, st.pkg.Module)
			for _, name := range slices.Concat(st.pkg.GoFiles, st.pkg.Others) {
				parts = append(parts, filepath.Base(name))
			}
		}
	}
	key := store.Key(parts...)
	var l links
	if b, ok := r.get(ctx, key); ok && json.Unmarshal(b, &l) == nil {
		return l, nil
	}
	l = links{}
	for _, st := range deps {
		for _, name := range slices.Concat(st.pkg.GoFiles, st.pkg.Others) {
			if isObject(name) {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				return links{}, err
			}
			for _, m := range linkname.FindAllSubmatch(src, -1) {
				l.Links = append(l.Links, link{st.pkg.Path, string(m[1])})
			}
			if filepath.Ext(name) != ".go" {
				for _, m := range asmSymbol.FindAll(src, -1) {
					l.Links = append(l.Links, link{st.pkg.Path, asmPath.Replace(string(m))})
				}
			}
			if listsTypes.Match(src) {
				l.TypeListers = append(l.TypeListers, st.pkg.Path)
			}
		}
	}
	if b, err := json.Marshal(l); err == nil {
		r.put(ctx, key, b)
	}
	return l, nil
}
