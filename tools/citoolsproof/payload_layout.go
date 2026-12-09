package citoolsproof

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
)

type payloadMemberReader struct {
	io.Reader
	close func() error
}

func (member payloadMemberReader) Close() error { return member.close() }

func payloadOpenMember(archive, member string) (io.ReadCloser, fs.FileMode, error) {
	file, err := os.Open(archive)
	if err != nil {
		return nil, 0, err
	}
	var magic [4]byte
	n, err := file.ReadAt(magic[:], 0)
	if err != nil && err != io.EOF {
		file.Close()
		return nil, 0, err
	}
	if n == 4 && bytes.Equal(magic[:], []byte{'P', 'K', 3, 4}) {
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, 0, err
		}
		reader, err := zip.NewReader(file, info.Size())
		if err != nil {
			file.Close()
			return nil, 0, err
		}
		for _, entry := range reader.File {
			if entry.Name != member {
				continue
			}
			if !entry.Mode().IsRegular() {
				file.Close()
				return nil, 0, fmt.Errorf("%s: %s is not a regular member", archive, member)
			}
			held, err := entry.Open()
			if err != nil {
				file.Close()
				return nil, 0, err
			}
			return payloadMemberReader{Reader: held, close: func() error {
				first := held.Close()
				second := file.Close()
				if first != nil {
					return first
				}
				return second
			}}, entry.Mode(), nil
		}
		file.Close()
		return nil, 0, fmt.Errorf("%s holds no member %s", archive, member)
	}
	var source io.Reader = file
	closeSource := file.Close
	if n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		compressed, err := gzip.NewReader(file)
		if err != nil {
			file.Close()
			return nil, 0, err
		}
		source = compressed
		closeSource = func() error {
			first := compressed.Close()
			second := file.Close()
			if first != nil {
				return first
			}
			return second
		}
	}
	reader := tar.NewReader(source)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			closeSource()
			return nil, 0, fmt.Errorf("%s holds no member %s", archive, member)
		}
		if err != nil {
			closeSource()
			return nil, 0, fmt.Errorf("%s: read %s: %w", archive, member, err)
		}
		if header.Name != member {
			continue
		}
		if !header.FileInfo().Mode().IsRegular() {
			closeSource()
			return nil, 0, fmt.Errorf("%s: %s is not a regular member", archive, member)
		}
		return payloadMemberReader{Reader: reader, close: closeSource}, header.FileInfo().Mode(), nil
	}
}

func payloadPack(source, archive, member string, wheel bool) (err error) {
	if member == "" {
		return fmt.Errorf("%s has no wrapper member", archive)
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	output, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := output.Close(); err == nil {
			err = closeErr
		}
	}()
	if wheel {
		writer := zip.NewWriter(output)
		header := &zip.FileHeader{Name: member, Method: zip.Store}
		header.SetMode(info.Mode().Perm())
		body, err := writer.CreateHeader(header)
		if err == nil {
			_, err = io.Copy(body, input)
		}
		closeErr := writer.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	compressed, err := gzip.NewWriterLevel(output, gzip.BestSpeed)
	if err != nil {
		return err
	}
	writer := tar.NewWriter(compressed)
	err = writer.WriteHeader(&tar.Header{Name: member, Mode: int64(info.Mode().Perm()), Size: info.Size(), Typeflag: tar.TypeReg})
	if err == nil {
		_, err = io.Copy(writer, input)
	}
	closeTar := writer.Close()
	closeGzip := compressed.Close()
	if err != nil {
		return err
	}
	if closeTar != nil {
		return closeTar
	}
	return closeGzip
}

func payloadPackedBack(archive, member, digest string) error {
	reader, _, err := payloadOpenMember(archive, member)
	if err != nil {
		return err
	}
	defer reader.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("%s does not return pinned member %s", archive, member)
	}
	return nil
}
