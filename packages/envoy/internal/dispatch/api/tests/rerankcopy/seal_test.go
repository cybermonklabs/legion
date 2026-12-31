//go:build testhooks

package rerankcopy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

type recordLine struct {
	Search string `json:"search"`
	Arm    string `json:"arm"`
	Hash   string `json:"hash"`
	Body   string `json:"body"`
}

type rerankBody struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type indexLine struct {
	Search string   `json:"search"`
	Hash   string   `json:"hash"`
	Keys   []string `json:"keys"`
}

type sealedLine struct {
	Hash      string `json:"hash"`
	Body      string `json:"body"`
	Documents int    `json:"documents"`
}

type unionRequest struct {
	search string
	body   []byte
	keys   []string
}

func unions(lines []recordLine, skip map[string]bool) ([]unionRequest, error) {
	order, bySearch := []string{}, map[string]*rerankBody{}
	seen := map[string]map[string]bool{}
	for _, line := range lines {
		if skip[line.Search] {
			continue
		}
		var body rerankBody
		if err := json.Unmarshal([]byte(line.Body), &body); err != nil {
			return nil, errors.New("a recorded body does not parse")
		}
		union := bySearch[line.Search]
		if union == nil {
			union = &rerankBody{Model: body.Model, Query: body.Query}
			bySearch[line.Search], seen[line.Search] = union, map[string]bool{}
			order = append(order, line.Search)
		}
		if union.Query != body.Query || union.Model != body.Model {
			return nil, fmt.Errorf("search %s recorded two queries or two models", line.Search)
		}
		for _, document := range body.Documents {
			if !seen[line.Search][document] {
				seen[line.Search][document] = true
				union.Documents = append(union.Documents, document)
			}
		}
	}
	out := make([]unionRequest, 0, len(order))
	for _, search := range order {
		union := bySearch[search]
		union.TopN = len(union.Documents)
		body, err := json.Marshal(union)
		if err != nil {
			return nil, err
		}
		keys := make([]string, len(union.Documents))
		for i, document := range union.Documents {
			keys[i] = textKey(union.Query, document)
		}
		out = append(out, unionRequest{search: search, body: body, keys: keys})
	}
	return out, nil
}

func readPublicKey(path string) (*rsa.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("no PUBLIC KEY block")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok || key.N.BitLen() < 4096 {
		return nil, errors.New("the public key is not RSA of 4096 bits or more")
	}
	return key, nil
}

func seal(public *rsa.PublicKey, requests []unionRequest, out io.Writer) (documents int, err error) {
	var plain bytes.Buffer
	zipped := gzip.NewWriter(&plain)
	for _, request := range requests {
		line, _ := json.Marshal(sealedLine{Hash: hexHash(request.body), Body: string(request.body), Documents: len(request.keys)})
		if _, err := zipped.Write(append(line, '\n')); err != nil {
			return 0, err
		}
		documents += len(request.keys)
	}
	if err := zipped.Close(); err != nil {
		return 0, err
	}
	key := make([]byte, 32)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(key); err != nil {
		return 0, err
	}
	if _, err := rand.Read(iv); err != nil {
		return 0, err
	}
	digest := sha256.Sum256(plain.Bytes())
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, public, append(append([]byte{}, key...), digest[:]...), nil)
	if err != nil {
		return 0, err
	}
	padding := aes.BlockSize - plain.Len()%aes.BlockSize
	padded := append(plain.Bytes(), bytes.Repeat([]byte{byte(padding)}, padding)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		return 0, err
	}
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(padded, padded)
	header := make([]byte, 2)
	binary.BigEndian.PutUint16(header, uint16(len(wrapped)))
	for _, part := range [][]byte{[]byte("DXRR1\n"), header, wrapped, iv, padded} {
		if _, err := out.Write(part); err != nil {
			return 0, err
		}
	}
	return documents, nil
}

type answerLine struct {
	Hash    string       `json:"hash"`
	Status  int          `json:"status"`
	Results [][2]float64 `json:"results"`
}

func replayScores(answers, index string) (scores map[string]float64, answered, failed int, err error) {
	keys := map[string][]string{}
	if err := eachLine(index, false, func(raw []byte) error {
		var line indexLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return err
		}
		keys[line.Hash] = line.Keys
		return nil
	}); err != nil {
		return nil, 0, 0, err
	}
	scores = map[string]float64{}
	err = eachLine(answers, true, func(raw []byte) error {
		var line answerLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return err
		}
		known, found := keys[line.Hash]
		if !found {
			return errors.New("an answer of a request that was not sealed")
		}
		if line.Status != 200 {
			failed++
			return nil
		}
		answered++
		for _, pair := range line.Results {
			at := int(pair[0])
			if at < 0 || at >= len(known) || float64(at) != pair[0] {
				return errors.New("an answer names a text the request did not hold")
			}
			scores[known[at]] = pair[1]
		}
		return nil
	})
	return scores, answered, failed, err
}

func eachLine(path string, zipped bool, each func([]byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var reader io.Reader = file
	if zipped || strings.HasSuffix(path, ".gz") {
		unzipped, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer unzipped.Close()
		reader = unzipped
	}
	lines := bufio.NewScanner(reader)
	lines.Buffer(nil, 1<<28)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		if err := each(lines.Bytes()); err != nil {
			return err
		}
	}
	return lines.Err()
}
