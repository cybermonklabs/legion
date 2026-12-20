package testnats

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// WriteDir retains the server's config, state and unmodified archive. Chunk lengths preserve
// the upload framing as well as the bytes; SHA256 names the concatenated archive, not its JSON.
func (s StreamSnapshot) WriteDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for name, data := range map[string][]byte{"config.json": s.config, "state.json": s.state} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return "", err
		}
	}
	file, err := os.Create(filepath.Join(dir, "archive.s2"))
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	writer := io.MultiWriter(file, hash)
	lengths := make([]int, 0, len(s.chunks))
	for _, chunk := range s.chunks {
		if _, err := writer.Write(chunk); err != nil {
			_ = file.Close()
			return "", err
		}
		lengths = append(lengths, len(chunk))
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	data, err := json.Marshal(lengths)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "chunks.json"), data, 0o644); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	return digest, os.WriteFile(filepath.Join(dir, "SHA256"), []byte(digest+"\n"), 0o644)
}

// ReadSnapshotDir reads only a complete archive whose saved digest still matches. It does not
// decompress, repack or otherwise change the producer's archive.
func ReadSnapshotDir(dir string) (StreamSnapshot, string, error) {
	var snap StreamSnapshot
	config, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return snap, "", err
	}
	state, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return snap, "", err
	}
	if !json.Valid(config) || !json.Valid(state) {
		return snap, "", fmt.Errorf("snapshot %s: invalid config or state", dir)
	}
	snap.config, snap.state = config, state
	data, err := os.ReadFile(filepath.Join(dir, "chunks.json"))
	if err != nil {
		return snap, "", err
	}
	var lengths []int
	if err := json.Unmarshal(data, &lengths); err != nil {
		return snap, "", err
	}
	archive, err := os.ReadFile(filepath.Join(dir, "archive.s2"))
	if err != nil {
		return snap, "", err
	}
	sum := sha256.Sum256(archive)
	digest := hex.EncodeToString(sum[:])
	want, err := os.ReadFile(filepath.Join(dir, "SHA256"))
	if err != nil {
		return snap, "", err
	}
	if string(want) != digest+"\n" {
		return snap, "", fmt.Errorf("snapshot %s: archive SHA256 changed", dir)
	}
	for _, size := range lengths {
		if size <= 0 || size > len(archive) {
			return snap, "", fmt.Errorf("snapshot %s: invalid chunk length %d", dir, size)
		}
		snap.chunks = append(snap.chunks, archive[:size:size])
		archive = archive[size:]
	}
	if len(archive) != 0 || len(snap.chunks) == 0 {
		return snap, "", fmt.Errorf("snapshot %s: incomplete chunk index", dir)
	}
	return snap, digest, nil
}
