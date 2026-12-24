package testnats

import (
	"bufio"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const ciImagesFile = "../../../../.github/ci-images.yaml"

type imageRow struct {
	Upstream  string `yaml:"upstream"`
	Built     string `yaml:"built"`
	Tag       string `yaml:"tag"`
	Digest    string `yaml:"digest"`
	Version   string `yaml:"version"`
	GitCommit string `yaml:"git_commit"`
}

func imageRows(t *testing.T) (string, map[string]imageRow) {
	t.Helper()
	data, err := os.ReadFile(ciImagesFile)
	if err != nil {
		t.Fatalf("read the CI images: %v", err)
	}
	var document struct {
		Registry string     `yaml:"registry"`
		Images   []imageRow `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse %s: %v", ciImagesFile, err)
	}
	rows := map[string]imageRow{}
	for _, row := range document.Images {
		rows[row.Digest] = row
	}
	return document.Registry, rows
}

func hubImageRow(t *testing.T) imageRow {
	t.Helper()
	_, rows := imageRows(t)
	_, digest, ok := strings.Cut(HubImage, "@")
	if !ok {
		t.Fatalf("testnats.HubImage is %s, which names no digest", HubImage)
	}
	row, ok := rows[digest]
	if !ok {
		t.Fatalf("testnats.HubImage is %s, and no row of %s holds %s", HubImage, ciImagesFile, digest)
	}
	return row
}

func serverAnnounces(t *testing.T, rawURL string) (version, commit string) {
	t.Helper()
	server, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", rawURL, err)
	}
	ctx := Context(t)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", server.Host)
	if err != nil {
		t.Fatalf("dial %s: %v", server.Host, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("bound the read of %s's INFO: %v", server.Host, err)
		}
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read %s's INFO: %v", server.Host, err)
	}
	payload, ok := strings.CutPrefix(strings.TrimSpace(line), "INFO ")
	if !ok {
		t.Fatalf("%s's first line is %q, not its INFO", server.Host, line)
	}
	var info struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		t.Fatalf("parse %s's INFO %q: %v", server.Host, payload, err)
	}
	return info.Version, info.GitCommit
}
