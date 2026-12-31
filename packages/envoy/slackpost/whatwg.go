package slackpost

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

func parseURL(value string) (scheme, hostname string, ok bool) {
	input := urlInput(value)
	colon := strings.IndexByte(input, ':')
	if colon < 1 || !asciiAlpha(input[0]) {
		return "", "", false
	}
	for i := 1; i < colon; i++ {
		if c := input[i]; !asciiAlpha(c) && !asciiDigit(c) && c != '+' && c != '-' && c != '.' {
			return "", "", false
		}
	}
	scheme, rest := strings.ToLower(input[:colon]), input[colon+1:]
	switch scheme {
	case "http", "https", "ws", "wss", "ftp":
		rest = strings.TrimLeft(rest, `/\`)
		hostname, ok = authorityHost(rest, true)
		return scheme, hostname, ok
	case "file":
		if len(rest) < 2 || !slashLike(rest[0]) || !slashLike(rest[1]) {
			return scheme, "", true
		}
		hostname, ok = fileHost(rest[2:])
		return scheme, hostname, ok
	}
	if !strings.HasPrefix(rest, "//") {
		return scheme, "", true
	}
	hostname, ok = authorityHost(rest[2:], false)
	return scheme, hostname, ok
}

func urlInput(value string) string {
	value = strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
	return strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(value)
}

func apiBase(value string) (string, bool) {
	input := urlInput(value)
	scheme, rest, hasScheme := strings.Cut(input, ":")
	scheme = strings.ToLower(scheme)
	if !hasScheme || (scheme != "https" && scheme != "http") || strings.ContainsAny(rest, "?#") {
		return "", false
	}
	rest = strings.ReplaceAll(strings.TrimLeft(rest, `/\`), `\`, "/")
	authority, _, _ := strings.Cut(rest, "/")
	if strings.Contains(authority, "@") {
		return "", false
	}
	host, ok := authorityHost(authority, true)
	if !ok || scheme == "http" && host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		return "", false
	}
	port := ""
	if colon := strings.LastIndexByte(authority, ':'); colon > strings.LastIndexByte(authority, ']') && colon+1 < len(authority) {
		digits := strings.TrimLeft(authority[colon+1:], "0")
		if digits == "" {
			digits = "0"
		}
		port = ":" + digits
	}
	base, err := url.Parse(scheme + "://" + host + port + apiPath(rest[len(authority):]))
	if err != nil {
		return "", false
	}
	return base.String(), true
}

func apiPath(path string) string {
	segments := strings.Split(strings.TrimRight(path, "/"), "/")
	kept := segments[:1]
	for _, segment := range segments[1:] {
		switch strings.ToLower(segment) {
		case ".", "%2e":
		case "..", ".%2e", "%2e.", "%2e%2e":
			if len(kept) > 1 {
				kept = kept[:len(kept)-1]
			}
		default:
			kept = append(kept, segment)
		}
	}
	return strings.Join(kept, "/")
}

func asciiAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func asciiDigit(c byte) bool { return c >= '0' && c <= '9' }

func slashLike(c byte) bool { return c == '/' || c == '\\' }

func authorityHost(rest string, special bool) (string, bool) {
	end := strings.IndexFunc(rest, func(r rune) bool {
		return r == '/' || r == '?' || r == '#' || special && r == '\\'
	})
	if end < 0 {
		end = len(rest)
	}
	authority := rest[:end]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
		if authority == "" {
			return "", false
		}
	}
	host, port, colon := authority, "", false
	inside := false
	for i := range len(authority) {
		if c := authority[i]; c == '[' {
			inside = true
		} else if c == ']' {
			inside = false
		} else if c == ':' && !inside {
			host, port, colon = authority[:i], authority[i+1:], true
			break
		}
	}
	if host == "" && (special || colon) {
		return "", false
	}
	if strings.Trim(port, "0123456789") != "" {
		return "", false
	}
	if digits := strings.TrimLeft(port, "0"); len(digits) > 5 {
		return "", false
	} else if n, _ := strconv.Atoi(digits); n > 65535 {
		return "", false
	}
	if host == "" {
		return "", true
	}
	return parseHost(host, !special)
}

func fileHost(rest string) (string, bool) {
	end := strings.IndexAny(rest, `/\?#`)
	if end < 0 {
		end = len(rest)
	}
	buffer := rest[:end]
	if buffer == "" || len(buffer) == 2 && asciiAlpha(buffer[0]) && (buffer[1] == ':' || buffer[1] == '|') {
		return "", true
	}
	host, ok := parseHost(buffer, false)
	if !ok {
		return "", false
	}
	if host == "localhost" {
		host = ""
	}
	return host, true
}

const forbiddenHost = "\x00\t\n\r #/:<>?@[\\]^|"

func parseHost(input string, opaque bool) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return "", false
		}
		address, ok := parseIPv6(input[1 : len(input)-1])
		if !ok {
			return "", false
		}
		return "[" + serializeIPv6(address) + "]", true
	}
	if opaque {
		if strings.ContainsAny(input, forbiddenHost) {
			return "", false
		}
		var b strings.Builder
		for i := range len(input) {
			if c := input[i]; c < 0x20 || c > 0x7e {
				const upperHex = "0123456789ABCDEF"
				b.WriteByte('%')
				b.WriteByte(upperHex[c>>4])
				b.WriteByte(upperHex[c&0xf])
			} else {
				b.WriteByte(c)
			}
		}
		return b.String(), true
	}
	domain := decodeUTF8WithBOM(percentDecode(input))
	ascii, ok := domainToASCII(domain)
	if !ok || strings.ContainsFunc(ascii, func(r rune) bool {
		return r < 0x20 || r == '%' || r == 0x7f || strings.ContainsRune(forbiddenHost, r)
	}) {
		return "", false
	}
	if endsInNumber(ascii) {
		address, ok := parseIPv4(ascii)
		if !ok {
			return "", false
		}
		return strconv.FormatUint(uint64(address>>24), 10) + "." + strconv.FormatUint(uint64(address>>16&0xff), 10) + "." +
			strconv.FormatUint(uint64(address>>8&0xff), 10) + "." + strconv.FormatUint(uint64(address&0xff), 10), true
	}
	return ascii, true
}

func percentDecode(input string) []byte {
	out := make([]byte, 0, len(input))
	for i := 0; i < len(input); i++ {
		if input[i] == '%' && i+2 < len(input) {
			if n, err := strconv.ParseUint(input[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(n))
				i += 2
				continue
			}
		}
		out = append(out, input[i])
	}
	return out
}

func decodeUTF8WithBOM(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	if strings.HasPrefix(string(data), "\ufeff") {
		return "\ufeff" + decodeUTF8(data[3:])
	}
	return decodeUTF8(data)
}

var uts46 = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.CheckHyphens(false), idna.CheckJoiners(true),
	idna.BidiRule(), idna.StrictDomainName(false), idna.VerifyDNSLength(false))

func domainToASCII(domain string) (string, bool) {
	ascii := true
	for i := range len(domain) {
		if domain[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		punycode := false
		for _, label := range strings.Split(domain, ".") {
			if len(label) >= 4 && strings.EqualFold(label[:4], "xn--") {
				punycode = true
			}
		}
		if !punycode {
			return strings.ToLower(domain), true
		}
	}
	result, err := uts46.ToASCII(domain)
	if err != nil || result == "" {
		return "", false
	}
	return result, true
}

func endsInNumber(host string) bool {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, ok := parseIPv4Number(last)
	return ok
}

func parseIPv4(host string) (uint32, bool) {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return 0, false
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok || i < len(parts)-1 && n > 255 {
			return 0, false
		}
		numbers[i] = n
	}
	last := numbers[len(numbers)-1]
	if last >= 1<<(8*(5-len(numbers))) {
		return 0, false
	}
	address := last
	for i, n := range numbers[:len(numbers)-1] {
		address += n << (8 * (3 - i))
	}
	return uint32(address), true
}

func parseIPv4Number(part string) (uint64, bool) {
	if part == "" {
		return 0, false
	}
	radix := uint64(10)
	switch {
	case len(part) >= 2 && (part[:2] == "0x" || part[:2] == "0X"):
		part, radix = part[2:], 16
	case len(part) >= 2 && part[0] == '0':
		part, radix = part[1:], 8
	}
	var n uint64
	for i := range len(part) {
		digit := uint64(0xff)
		switch c := part[i]; {
		case asciiDigit(c):
			digit = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			digit = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = uint64(c-'A') + 10
		}
		if digit >= radix {
			return 0, false
		}
		n = min(n*radix+digit, 1<<32)
	}
	return n, true
}

func parseIPv6(input string) ([8]uint16, bool) {
	var address [8]uint16
	piece, compress, p := 0, -1, 0
	at := func(i int) int {
		if i < len(input) {
			return int(input[i])
		}
		return -1
	}
	hex := func(c int) (int, bool) {
		switch {
		case c >= '0' && c <= '9':
			return c - '0', true
		case c >= 'a' && c <= 'f':
			return c - 'a' + 10, true
		case c >= 'A' && c <= 'F':
			return c - 'A' + 10, true
		}
		return 0, false
	}
	if at(p) == ':' {
		if at(p+1) != ':' {
			return address, false
		}
		p += 2
		piece++
		compress = piece
	}
	for at(p) != -1 {
		if piece == 8 {
			return address, false
		}
		if at(p) == ':' {
			if compress != -1 {
				return address, false
			}
			p++
			piece++
			compress = piece
			continue
		}
		value, length := 0, 0
		for length < 4 {
			digit, ok := hex(at(p))
			if !ok {
				break
			}
			value = value*16 + digit
			p++
			length++
		}
		if at(p) == '.' {
			if length == 0 {
				return address, false
			}
			p -= length
			if piece > 6 {
				return address, false
			}
			seen := 0
			for at(p) != -1 {
				part := -1
				if seen > 0 {
					if at(p) != '.' || seen >= 4 {
						return address, false
					}
					p++
				}
				if c := at(p); c < '0' || c > '9' {
					return address, false
				}
				for c := at(p); c >= '0' && c <= '9'; c = at(p) {
					switch part {
					case -1:
						part = c - '0'
					case 0:
						return address, false
					default:
						part = part*10 + c - '0'
					}
					if part > 255 {
						return address, false
					}
					p++
				}
				address[piece] = address[piece]<<8 | uint16(part)
				seen++
				if seen == 2 || seen == 4 {
					piece++
				}
			}
			if seen != 4 {
				return address, false
			}
			break
		}
		if at(p) == ':' {
			p++
			if at(p) == -1 {
				return address, false
			}
		} else if at(p) != -1 {
			return address, false
		}
		address[piece] = uint16(value)
		piece++
	}
	if compress != -1 {
		swaps := piece - compress
		piece = 7
		for piece != 0 && swaps > 0 {
			address[piece], address[compress+swaps-1] = address[compress+swaps-1], address[piece]
			piece--
			swaps--
		}
	} else if piece != 8 {
		return address, false
	}
	return address, true
}

func serializeIPv6(address [8]uint16) string {
	compress, best := -1, 1
	for i := 0; i < 8; {
		if address[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && address[j] == 0 {
			j++
		}
		if j-i > best {
			compress, best = i, j-i
		}
		i = j
	}
	var b strings.Builder
	ignore := false
	for i, piece := range address {
		if ignore && piece == 0 {
			continue
		}
		ignore = false
		if i == compress {
			if i == 0 {
				b.WriteString("::")
			} else {
				b.WriteString(":")
			}
			ignore = true
			continue
		}
		b.WriteString(strconv.FormatUint(uint64(piece), 16))
		if i != 7 {
			b.WriteString(":")
		}
	}
	return b.String()
}
