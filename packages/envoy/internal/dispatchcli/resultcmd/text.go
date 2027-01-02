package resultcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/runnerlog"
)

const commandBarAgent = "command-bar"

func printable(s string) string { return runnerlog.Printable(s) }

func printableLine(s string) string {
	s = printable(s)
	rest := strings.TrimLeftFunc(s, jsSpace)
	if !strings.HasPrefix(rest, "::") {
		return s
	}
	lead := s[:len(s)-len(rest)]
	return lead + `\x3a` + rest[1:]
}

func jsSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func actorText(actor issues.Actor) string {
	kind, id := printable(actor.Kind), printable(actor.ID)
	if actor.Kind == "user" {
		return actorActText("user "+id, actor.Act)
	}
	if actor.Kind != "session" || actor.Service == nil {
		return kind + " " + id
	}
	return kind + " " + id + " (as " + serviceSubjectLabel(printable(*actor.Service)) + ")"
}

func actorActText(person string, act *issues.ActorAct) string {
	switch {
	case act == nil:
		return person
	case act.Agent == commandBarAgent && act.TokenName != "":
		return person + ", through the command bar with token " + printable(act.TokenName)
	case act.Agent == commandBarAgent:
		return person + ", through the command bar"
	case act.Session != "":
		return person + ", acting through session " + printable(act.Session)
	case act.TokenName != "":
		return person + ", acting through token " + printable(act.TokenName)
	}
	return person
}

func serviceSubjectLabel(subject string) string {
	parts := strings.Split(subject, ":")
	if len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
		return parts[2] + "/" + parts[3]
	}
	return subject
}

func jsonText(raw []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out strings.Builder
	if err := writeJSONValue(&out, decoder, ""); err != nil {
		return "", err
	}
	return out.String(), nil
}

func writeJSONValue(out *strings.Builder, decoder *json.Decoder, indent string) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch value := token.(type) {
	case json.Delim:
		closer := "]"
		if value == '{' {
			closer = "}"
		}
		inner := indent + "  "
		count := 0
		for decoder.More() {
			if count == 0 {
				out.WriteString(value.String() + "\n")
			} else {
				out.WriteString(",\n")
			}
			out.WriteString(inner)
			if value == '{' {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				writeJSONString(out, fmt.Sprint(key))
				out.WriteString(": ")
			}
			if err := writeJSONValue(out, decoder, inner); err != nil {
				return err
			}
			count++
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
		if count == 0 {
			out.WriteString(value.String() + closer)
		} else {
			out.WriteString("\n" + indent + closer)
		}
	case string:
		writeJSONString(out, value)
	case json.Number:
		out.WriteString(jsNumber(value))
	case bool:
		out.WriteString(strconv.FormatBool(value))
	default:
		out.WriteString("null")
	}
	return nil
}

func writeJSONString(out *strings.Builder, s string) {
	out.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(out, `\u%04x`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
}

func jsNumber(n json.Number) string {
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil {
		return string(n)
	}
	if f == 0 {
		return "0"
	}
	if abs := math.Abs(f); abs >= 1e21 || abs < 1e-6 {
		mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
		return mantissa + "e" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func printableJSON(s string) string {
	var out strings.Builder
	for _, r := range s {
		if (r >= 0x7f && r <= 0x9f) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			if r > 0xffff {
				high, low := utf16.EncodeRune(r)
				fmt.Fprintf(&out, `\u%04x\u%04x`, high, low)
			} else {
				fmt.Fprintf(&out, `\u%04x`, r)
			}
			continue
		}
		out.WriteRune(r)
	}
	return strings.ReplaceAll(out.String(), "##[", `##\u005b`)
}
