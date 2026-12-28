package routefile

import (
	"fmt"
	"strings"
)

func Name(method, pattern string) (string, error) {
	if method == "" || strings.TrimFunc(method, func(r rune) bool { return r >= 'A' && r <= 'Z' }) != "" {
		return "", fmt.Errorf("the method %q is no upper-case HTTP method", method)
	}
	trimmed, rooted := strings.CutPrefix(pattern, "/")
	if !rooted {
		return "", fmt.Errorf("the pattern %q does not start with /", pattern)
	}
	var name strings.Builder
	name.WriteString("route_")
	inBraces := false
	for _, character := range []byte(trimmed) {
		switch {
		case character >= 'a' && character <= 'z', character >= '0' && character <= '9', character == '-':
			name.WriteByte(character)
		case character == '{':
			if inBraces {
				return "", fmt.Errorf("the pattern %q opens a wildcard inside a wildcard", pattern)
			}
			inBraces = true
			name.WriteByte(character)
		case character == '}':
			if !inBraces {
				return "", fmt.Errorf("the pattern %q closes a wildcard it did not open", pattern)
			}
			inBraces = false
			name.WriteByte(character)
		case character == '/':
			if inBraces {
				return "", fmt.Errorf("the pattern %q holds a / inside a wildcard", pattern)
			}
			name.WriteByte('_')
		case character == '_' && inBraces:
			name.WriteByte('_')
		case character == '_':
			name.WriteByte('~')
		default:
			fmt.Fprintf(&name, "=%02x", character)
		}
	}
	if inBraces {
		return "", fmt.Errorf("the pattern %q leaves a wildcard open", pattern)
	}
	return name.String() + "+" + strings.ToLower(method) + ".go", nil
}

func Is(name string) bool {
	return strings.HasPrefix(name, "route_") && strings.HasSuffix(name, ".go") && strings.Contains(name, "+")
}
