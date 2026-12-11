package runtimeinputs

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// compiler hashes named support files, the ordered include roots and the driver's selected link inputs.
func (r *runner) compiler(gcc string) (any, error) {
	if gcc == "" {
		return nil, nil
	}
	inputs := map[string]any{}
	var support []string
	for _, files := range compilerFiles {
		for _, name := range files.names {
			found, err := output(gcc, files.option+name)
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(found) {
				if path := lookPath(found, r.host.Path); path != "" {
					found = path
				}
			}
			if !isRegular(found) {
				inputs[name] = nil
				continue
			}
			inputs[name], err = r.executableInputs(found)
			if err != nil {
				return nil, err
			}
			support = append(support, found)
		}
	}
	probe := func(args ...string) (string, error) {
		_, stderr, err := command("", environmentWith("LC_ALL", "C"), gcc, args...)
		if err != nil {
			return "", inspectionError(err)
		}
		return string(stderr), nil
	}
	headers, err := probe("-E", "-v", "-x", "c", "-")
	if err != nil {
		return nil, err
	}
	var roots []string
	collecting := false
	for line := range strings.SplitSeq(headers, "\n") {
		if strings.HasSuffix(line, "search starts here:") {
			collecting = true
		} else if strings.TrimSpace(line) == "End of search list." {
			collecting = false
			break
		} else if collecting {
			roots = append(roots, strings.TrimSpace(line))
		}
	}
	if len(roots) == 0 || collecting {
		return nil, errors.New("cannot resolve the compiler's system header search payload")
	}
	inputs["headers"], err = r.compilerHeaders(roots)
	if err != nil {
		return nil, err
	}
	link, err := probe("-###", "-x", "c", "/dev/null", "-o", "/dev/null")
	if err != nil {
		return nil, err
	}
	var selected []string
	for line := range strings.SplitSeq(link, "\n") {
		words, err := shellWords(line, false)
		if err != nil {
			return nil, errors.New("cannot parse the compiler-selected linker command")
		}
		if len(words) != 0 {
			switch filepath.Base(words[0]) {
			case "collect2", "ld", "ld.bfd", "ld.gold", "ld.lld":
				selected = words
			}
		}
	}
	if selected == nil {
		return nil, errors.New("cannot resolve the compiler-selected linker command")
	}
	inputs["link_inputs"], err = r.compilerLinks(gcc, selected, support)
	if err != nil {
		return nil, err
	}
	return inputs, nil
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (r *runner) compilerHeaders(paths []string) ([]any, error) {
	roots := make([]string, len(paths))
	for i, path := range paths {
		real, err := resolve(path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(real)
		if err != nil || !info.IsDir() || r.broadRoot(real) {
			return nil, errors.New("compiler headers require dedicated include directories")
		}
		roots[i] = real
	}
	inputs := make([]any, 0, len(roots))
	for _, root := range roots {
		files := map[string]string{}
		ancestors := map[string]bool{}
		var visit func(string, string) error
		visit = func(dir, prefix string) error {
			real, err := resolve(dir)
			if err != nil {
				return err
			}
			allowed := false
			for _, root := range roots {
				allowed = allowed || within(real, root)
			}
			if !allowed || ancestors[real] {
				return errors.New("compiler header directory symlink leaves its include roots or forms a cycle")
			}
			ancestors[real] = true
			defer delete(ancestors, real)
			entries, err := os.ReadDir(dir)
			if err != nil {
				return errors.New("cannot read the complete compiler header payload")
			}
			for _, entry := range entries {
				name := entry.Name()
				if name == "__pycache__" || name == ".cache" || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
					continue
				}
				path := filepath.Join(dir, name)
				info, err := os.Stat(path)
				if err != nil {
					return errors.New("compiler header payload contains an unreadable or unsupported file")
				}
				if info.IsDir() {
					if err := visit(path, prefix+name+"/"); err != nil {
						return err
					}
				} else if info.Mode().IsRegular() {
					digest, err := r.digest(path, info)
					if err != nil {
						return err
					}
					files[prefix+name] = digest.sum
				} else {
					return errors.New("compiler header payload contains an unreadable or unsupported file")
				}
			}
			return nil
		}
		if err := visit(root, ""); err != nil {
			return nil, err
		}
		inputs = append(inputs, map[string]any{"directory": root, "files": files})
	}
	return inputs, nil
}

var linkerComments = regexp.MustCompile(`(?s)/\*.*?\*/`)
var linkerGroup = regexp.MustCompile(`\b(?:GROUP|INPUT)\s*\(`)
var linkerUnsupported = regexp.MustCompile(`\b(?:INCLUDE|SEARCH_DIR)\b`)
var linkerFile = regexp.MustCompile(`\.(?:o|a|so(?:\.[0-9]+)*)$`)

func (r *runner) compilerLinks(gcc string, selected, support []string) (map[string]any, error) {
	inputs := map[string]any{}
	visiting := map[string]bool{}
	lookups := map[string]string{}
	lookup := func(name string) (string, error) {
		if path, ok := lookups[name]; ok {
			return path, nil
		}
		path, err := output(gcc, "-print-file-name="+name)
		if err != nil {
			return "", err
		}
		if !isRegular(path) {
			path = ""
		}
		lookups[name] = path
		return path, nil
	}
	library := func(name string) (string, error) {
		names := []string{"lib" + name + ".so", "lib" + name + ".a"}
		if strings.HasPrefix(name, ":") {
			names = []string{name[1:]}
		}
		for _, name := range names {
			found, err := lookup(name)
			if err != nil || found != "" {
				return found, err
			}
		}
		return "", nil
	}
	var add func(string) error
	add = func(path string) error {
		path, err := resolve(path)
		if err != nil {
			return err
		}
		if visiting[path] {
			return errors.New("compiler runtime linker scripts form a cycle")
		}
		if _, ok := inputs[path]; ok {
			return nil
		}
		visiting[path] = true
		defer delete(visiting, path)
		inputs[path], err = r.executableInputs(path)
		if err != nil {
			return err
		}
		// The digest cache already read the magic; ELF and archives are not linker scripts.
		digest, err := r.digest(path, nil)
		if err != nil {
			return err
		}
		if digest.elf || digest.archive {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := linkerComments.ReplaceAllString(string(data), " ")
		if !linkerGroup.MatchString(text) {
			return nil
		}
		if linkerUnsupported.MatchString(text) {
			return errors.New("compiler runtime linker scripts with INCLUDE or SEARCH_DIR are unsupported")
		}
		tokens, err := shellWords(text, true)
		if err != nil {
			return errors.New("cannot parse compiler runtime linker script")
		}
		for _, token := range tokens {
			var dependency string
			if strings.HasPrefix(token, "-l") {
				dependency, err = library(token[2:])
			} else if filepath.IsAbs(token) || linkerFile.MatchString(token) {
				dependency = token
				if !filepath.IsAbs(dependency) {
					dependency = filepath.Join(filepath.Dir(path), dependency)
				}
				if !isRegular(dependency) {
					dependency, err = lookup(token)
				}
			} else {
				continue
			}
			if err != nil {
				return err
			}
			if dependency == "" {
				inputs[token] = nil
			} else if err := add(dependency); err != nil {
				return err
			}
		}
		return nil
	}
	for _, path := range support {
		if err := add(path); err != nil {
			return nil, err
		}
	}
	for _, token := range selected {
		if strings.HasPrefix(token, "-l") {
			path, err := library(token[2:])
			if err != nil {
				return nil, err
			}
			if path == "" {
				inputs[token] = nil
			} else if err := add(path); err != nil {
				return nil, err
			}
		} else if filepath.IsAbs(token) && isRegular(token) {
			if err := add(token); err != nil {
				return nil, err
			}
		}
	}
	return inputs, nil
}

// shellWords parses the quoting emitted by GCC and GNU linker scripts, without running a shell.
// Script punctuation separates nested GROUP, INPUT and AS_NEEDED arguments.
func shellWords(text string, punctuation bool) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote byte
	active := false
	flush := func() {
		if active {
			words = append(words, word.String())
			word.Reset()
			active = false
		}
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote == '\'' {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\\' {
			if i+1 == len(text) {
				return nil, errors.New("unfinished escape")
			}
			next := text[i+1]
			if quote == '"' && next != '"' && next != '\\' {
				word.WriteByte(c)
			} else {
				i++
				word.WriteByte(next)
			}
			active = true
		} else if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		} else if c == '\'' || c == '"' {
			quote, active = c, true
		} else if strings.IndexByte(" \t\r\n", c) >= 0 || punctuation && strings.IndexByte("(),;", c) >= 0 {
			flush()
		} else if punctuation && c == '#' {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			flush()
		} else {
			word.WriteByte(c)
			active = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unfinished quote")
	}
	flush()
	return words, nil
}
