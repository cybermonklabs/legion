package conflicts

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type listedPack struct {
	base     string
	info     os.FileInfo
	promisor bool
	objects  int64
}

func (p listedPack) retirable() (bool, error) {
	if _, err := os.Stat(p.base + ".keep"); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	now, err := os.Stat(p.base + ".pack")
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return err == nil && os.SameFile(p.info, now), err
}

var packExtensions = []string{".idx", ".pack", ".rev", ".promisor", ".bitmap", ".mtimes"}

var idxMagic = []byte{0xff, 't', 'O', 'c'}

var tempPackPrefixes = []string{"tmp_pack_", "tmp_idx_", "tmp_rev_"}

func (r *repository) listPacks() ([]listedPack, error) {
	packDir := filepath.Join(r.dir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var packs []listedPack
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "pack-") || !strings.HasSuffix(name, ".pack") {
			continue
		}
		stem := strings.TrimSuffix(name, ".pack")
		if len(stem) == len("pack-") {
			continue
		}
		base := filepath.Join(packDir, stem)
		objects, err := idxObjects(base + ".idx")
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if _, err := os.Stat(base + ".keep"); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		promisor := true
		if _, err := os.Stat(base + ".promisor"); errors.Is(err, os.ErrNotExist) {
			promisor = false
		} else if err != nil {
			return nil, err
		}
		info, err := os.Stat(base + ".pack")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		packs = append(packs, listedPack{base: base, info: info, promisor: promisor, objects: objects})
	}
	return packs, nil
}

func (r *repository) packRemnants() ([]string, error) {
	packDir := filepath.Join(r.dir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var remnants []string
	files := make(map[string][]string)
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if slices.ContainsFunc(tempPackPrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			remnants = append(remnants, filepath.Join(packDir, name))
			continue
		}
		stem, _, ok := strings.Cut(name, ".")
		if ok && strings.HasPrefix(stem, "pack-") {
			files[stem] = append(files[stem], name)
		}
	}
	for stem, names := range files {
		_, owed := r.owedPacks[filepath.Join(packDir, stem)]
		whole := slices.Contains(names, stem+".pack") && slices.Contains(names, stem+".idx")
		if owed || whole || slices.Contains(names, stem+".keep") {
			continue
		}
		for _, name := range names {
			remnants = append(remnants, filepath.Join(packDir, name))
		}
	}
	return remnants, nil
}

func idxObjects(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var header [8 + 256*4]byte
	if _, err := io.ReadFull(f, header[:]); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return -1, nil
	} else if err != nil {
		return 0, err
	}
	if !bytes.Equal(header[:4], idxMagic) || binary.BigEndian.Uint32(header[4:8]) != 2 {
		return -1, nil
	}
	return int64(binary.BigEndian.Uint32(header[len(header)-4:])), nil
}

func rollUp(packs []listedPack) []listedPack {
	var candidates []listedPack
	for _, p := range packs {
		if p.promisor && p.objects >= 0 {
			candidates = append(candidates, p)
		}
	}
	slices.SortStableFunc(candidates, func(a, b listedPack) int { return cmp.Compare(a.objects, b.objects) })
	weights := make([]int64, len(candidates))
	for i, p := range candidates {
		weights[i] = p.objects
	}
	return candidates[:rollCount(weights)]
}

func rollCount(weights []int64) int {
	n := len(weights)
	if n == 0 {
		return 0
	}
	i := n - 1
	for ; i > 0; i-- {
		if weights[i] < 2*weights[i-1] {
			break
		}
	}
	split := i
	if split > 0 {
		split++
	}
	var total int64
	for _, w := range weights[:split] {
		total += w
	}
	for ; split < n && weights[split] < 2*total; split++ {
		total += weights[split]
	}
	if split < 2 {
		return 0
	}
	return split
}
