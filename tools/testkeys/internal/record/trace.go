package record

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type call struct {
	seq   int
	pid   int
	name  string
	args  []string
	ret   string
	errno string
}

type trace struct {
	calls []call
	lost  string
}

func parseTrace(r io.Reader) (*trace, error) {
	t := &trace{}
	pending := map[int]int{}
	partial := map[int]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 256<<20)
	for sc.Scan() {
		line := sc.Text()
		pidText, rest, ok := strings.Cut(strings.TrimLeft(line, " "), " ")
		pid, err := strconv.Atoi(pidText)
		if !ok || err != nil {
			t.lose(fmt.Sprintf("strace printed a line with no thread: %.200q", line))
			continue
		}
		rest = strings.TrimLeft(rest, " ")
		if strings.HasPrefix(rest, "--- ") || strings.HasPrefix(rest, "+++ ") {
			continue
		}
		if resumed, ok := strings.CutPrefix(rest, "<... "); ok {
			name, tail, ok := strings.Cut(resumed, " resumed>")
			at, started := pending[pid]
			if !ok || !started || t.calls[at].name != name {
				t.lose(fmt.Sprintf("strace resumed a call it never started: %.200q", line))
				continue
			}
			delete(pending, pid)
			text := partial[pid]
			delete(partial, pid)
			if strings.HasSuffix(tail, detached) {
				t.drop(at, text)
				continue
			}
			if err := t.calls[at].parse(text + tail); err != nil {
				t.lose(err.Error())
			}
			continue
		}
		open := strings.IndexByte(rest, '(')
		if open <= 0 {
			t.lose(fmt.Sprintf("strace printed a line that is no call: %.200q", line))
			continue
		}
		body, dropped := strings.CutSuffix(rest, detached)
		if dropped && rest[:open] == "???" {
			continue
		}
		t.calls = append(t.calls, call{seq: len(t.calls), pid: pid, name: rest[:open]})
		at := len(t.calls) - 1
		if dropped {
			t.drop(at, body[open+1:])
			continue
		}
		if body, ok := strings.CutSuffix(rest, " <unfinished ...>"); ok {
			pending[pid] = at
			partial[pid] = body[open+1:]
			continue
		}
		if err := t.calls[at].parse(rest[open+1:]); err != nil {
			t.lose(err.Error())
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for pid, at := range pending {
		t.drop(at, partial[pid])
	}
	return t, nil
}

// detached ends the line of a call whose thread strace lost before the call returned, as when
// exit_group or a kill ends a thread stopped in a call; strace names the call ??? when it could
// no longer read which call it was, and such a call did nothing a record could name.
const detached = " <detached ...>"

// drop keeps a call that never returned, with the arguments strace printed of it and no result.
func (t *trace) drop(at int, args string) {
	t.calls[at].ret = "?"
	if err := t.calls[at].parseArgs(args); err != nil {
		t.lose(err.Error())
	}
}

func (t *trace) lose(why string) {
	if t.lost == "" {
		t.lost = why
	}
}

func (c *call) parse(text string) error {
	end, err := c.scanArgs(text)
	if err != nil {
		return err
	}
	ret := strings.TrimSpace(text[end:])
	ret, ok := strings.CutPrefix(ret, "=")
	if !ok {
		return fmt.Errorf("strace printed no return value for %s: %.200q", c.name, text)
	}
	fields := strings.Fields(ret)
	if len(fields) == 0 {
		return fmt.Errorf("strace printed an empty return value for %s", c.name)
	}
	c.ret = fields[0]
	if len(fields) > 1 && strings.HasPrefix(fields[1], "E") {
		c.errno = fields[1]
	}
	return nil
}

func (c *call) parseArgs(text string) error {
	if !strings.Contains(text, ")") {
		text += ")"
	}
	_, err := c.scanArgs(text)
	return err
}

func (c *call) scanArgs(text string) (int, error) {
	depth, start, inPath := 0, 0, 0
	inString := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case inString:
			if ch == '\\' {
				i++
			} else if ch == '"' {
				inString = false
			}
		case inPath > 0:
			switch ch {
			case '<':
				inPath++
			case '>':
				inPath--
			}
		case ch == '"':
			inString = true
		case ch == '<' && i > 0 && (isDigit(text[i-1]) || strings.HasSuffix(text[:i], "AT_FDCWD")):
			inPath = 1
		case ch == '(' || ch == '[' || ch == '{':
			depth++
		case ch == ']' || ch == '}':
			depth--
		case ch == ')':
			if depth == 0 {
				if arg := strings.TrimSpace(text[start:i]); arg != "" || len(c.args) > 0 {
					c.args = append(c.args, arg)
				}
				return i + 1, nil
			}
			depth--
		case ch == ',' && depth == 0:
			c.args = append(c.args, strings.TrimSpace(text[start:i]))
			start = i + 1
		}
	}
	return 0, fmt.Errorf("strace printed a call of %s with no closing parenthesis: %.200q", c.name, text)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func (c *call) str(i int) (string, bool) {
	if i >= len(c.args) {
		return "", false
	}
	return unquote(c.args[i])
}

func unquote(arg string) (string, bool) {
	if len(arg) < 2 || arg[0] != '"' {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(arg); i++ {
		ch := arg[i]
		if ch == '"' {
			return b.String(), i == len(arg)-1
		}
		if ch != '\\' || i+1 >= len(arg) {
			b.WriteByte(ch)
			continue
		}
		i++
		switch e := arg[i]; e {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'x':
			if i+2 < len(arg) {
				if v, err := strconv.ParseUint(arg[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
			b.WriteByte(e)
		default:
			if e >= '0' && e <= '7' {
				j := i
				for j < len(arg) && j < i+3 && arg[j] >= '0' && arg[j] <= '7' {
					j++
				}
				v, _ := strconv.ParseUint(arg[i:j], 8, 8)
				b.WriteByte(byte(v))
				i = j - 1
				continue
			}
			b.WriteByte(e)
		}
	}
	return b.String(), false
}

func (c *call) strings(i int) ([]string, bool) {
	if i >= len(c.args) {
		return nil, false
	}
	arg := c.args[i]
	if len(arg) < 2 || arg[0] != '[' || arg[len(arg)-1] != ']' {
		return nil, false
	}
	inner := &call{name: "array"}
	if _, err := inner.scanArgs(arg[1:len(arg)-1] + ")"); err != nil {
		return nil, false
	}
	out := make([]string, 0, len(inner.args))
	for _, a := range inner.args {
		s, ok := unquote(a)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func fdPath(arg string) (string, bool) {
	open := strings.IndexByte(arg, '<')
	if open < 0 || !strings.HasSuffix(arg, ">") {
		return "", false
	}
	path := arg[open+1 : len(arg)-1]
	if inner := strings.IndexByte(path, '<'); inner >= 0 {
		path = path[:inner]
	}
	return path, true
}

func (c *call) failed() bool {
	return strings.HasPrefix(c.ret, "-") || c.ret == "?"
}
