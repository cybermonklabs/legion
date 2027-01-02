package compiled

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Read reads the files in a list for the linker, and holds them against the program.
func Read(list, program string, own func(pkg string) bool) (*Program, error) {
	p, err := read(list, own)
	if err != nil {
		return nil, err
	}
	l, err := open(program)
	if err != nil {
		return nil, err
	}
	return p, p.hold(l, own, false)
}

// Counts says how much was compared.
func (p *Program) Counts() string {
	v := p.proof
	return fmt.Sprintf("%d functions, %d and %d other symbols, %d bytes, %d places, %d tables", v.Functions, v.Named, v.Unnamed, v.Bytes, v.Places, v.Tables)
}

// why writes for each symbol that counts what it is by itself and what it names, for the script that looks for the first that changed.
func (w *walk) why(path string, homes [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(f)
	label := func(node int) string {
		o, i := w.p.at(node)
		if at := w.p.of[node]; at > 0 {
			return "func " + w.p.functions[at-1].label
		}
		// Thousands of symbols differ in their number alone. What tells them apart from one build to another is what they come to.
		if name := unnumbered(o.called(i)); !bytes.Equal(name, o.called(i)) {
			return o.pkg + " | " + string(name) + "#" + hex.EncodeToString(w.digests[node][:4])
		}
		return o.pkg + " | " + string(o.called(i))
	}
	line := func(node int, ids []string, all sum) error {
		o, i := w.p.at(node)
		content := sumOf(o.content(i))
		attributes := sumOf(append([]byte{o.symbol(i)[10]}, o.symbol(i)[13:]...))
		var places []byte
		to := []string{}
		for what, r := range o.lines(i) {
			n := o.node(r)
			switch {
			case n < 0:
				places = append(append(append(places, what...), 'o'), o.calls(r)...)
			case w.known[n] == ran:
				places = append(places, 'r')
			case w.p.of[n] > 0 && len(homes[w.p.of[n]-1]) > 0:
				places = append(append(append(places, what...), 'f'), label(n)...)
			default:
				places = append(append(append(places, what...), 's'), label(n)...)
				to = append(to, label(n))
			}
		}
		where := sumOf(places)
		return json.NewEncoder(out).Encode(map[string]any{
			"label": label(node), "ids": ids, "sum": hex.EncodeToString(all[:6]), "content": hex.EncodeToString(content[:6]),
			"attributes": hex.EncodeToString(attributes[:6]), "places": hex.EncodeToString(where[:6]), "size": len(o.content(i)), "to": to,
		})
	}
	for i, ids := range homes {
		if len(ids) > 0 {
			if err := line(w.p.functions[i].node, ids, w.sum(w.p.functions[i].node, nil)); err != nil {
				return err
			}
		}
	}
	for node, known := range w.known {
		if at := w.p.of[node]; known == done && (at == 0 || len(homes[at-1]) == 0) {
			if err := line(node, nil, w.digests[node]); err != nil {
				return err
			}
		}
	}
	if err := errors.Join(out.Flush(), f.Close()); err != nil {
		return err
	}
	if path := os.Getenv("DIG"); path != "" {
		return w.dig(path, homes)
	}
	return nil
}
