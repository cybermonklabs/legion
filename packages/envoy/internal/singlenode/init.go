// Package singlenode is `envoy-infra single-node`, the first step of Envoy's one-machine setup
// (packages/envoy/deploy/compose/single-node.compose.yml).
package singlenode

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nats-io/nkeys"
)

const usageText = `usage: envoy-infra single-node init --user <service>:<number> [--user ...] --passwd <file> --image-tag <tag> --stores-seed <dir> --hub-logins <dir> [--directory <service>:<dir> ...]
  init makes the login with which the setup makes its hub's stores. Run it before the hub starts, at
  each start of the setup: a later run keeps that login.
  --user is the number that a service of the setup runs under, its user and its group alike. init
    makes nothing where two services have one number, or where --passwd, the machine's /etc/passwd,
    gives one of the numbers to a user of the machine. It sees no user that only a directory service
    knows.
  --image-tag is the release of the setup's listener. init refuses latest.
  --stores-seed gets stores.seed, the seed of that login, mode 0600 and owned by the number of the
    service stores. Where the file is there and holds no seed of a user, init ends with an error and
    changes nothing.
  --hub-logins gets logins.conf, which the hub's settings file includes. It names two users: the
    login above by its public key, and the one that every connection with no credential gets. Both
    may do everything. init writes the file again where its text differs from that.
  --directory is a directory that a service keeps its files in. init gives it to the service's
    number, mode 0755, and changes nothing that it holds.
  Exit codes: 0 done; 1 init refused the machine or the tag, or could not read or write a file; 2
    usage.
`

const (
	storesService = "stores"

	seedFile   = "stores.seed"
	loginsFile = "logins.conf"
)

// Command runs `envoy-infra single-node` with args, the words after "single-node", and returns its
// exit code.
func Command(args []string, stdout, stderr io.Writer) int {
	usage := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node: %s\n%s", problem, usageText)
		return 2
	}
	if len(args) == 0 {
		return usage("name a command: init")
	}
	if args[0] == "-h" || args[0] == "-help" || args[0] == "--help" {
		_, _ = io.WriteString(stdout, usageText)
		return 0
	}
	if args[0] != "init" {
		return usage(fmt.Sprintf("unknown command %q", args[0]))
	}
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	services := users{}
	flags.Func("user", "", services.add)
	passwd := flags.String("passwd", "", "")
	tag := flags.String("image-tag", "", "")
	seedDir := flags.String("stores-seed", "", "")
	loginsDir := flags.String("hub-logins", "", "")
	var directories []directory
	flags.Func("directory", "", func(value string) error {
		service, path, _ := strings.Cut(value, ":")
		if service == "" || path == "" {
			return fmt.Errorf("%q is not <service>:<dir>", value)
		}
		directories = append(directories, directory{service, path})
		return nil
	})
	switch err := flags.Parse(args[1:]); {
	case errors.Is(err, flag.ErrHelp):
		_, _ = io.WriteString(stdout, usageText)
		return 0
	case err != nil:
		return usage(err.Error())
	case flags.NArg() > 0:
		return usage(fmt.Sprintf("unexpected argument %q", flags.Arg(0)))
	case *passwd == "" || *tag == "" || *seedDir == "" || *loginsDir == "":
		return usage("--passwd, --image-tag, --stores-seed and --hub-logins are required")
	case services[storesService] == 0:
		return usage("--user names no number for " + storesService)
	}
	for _, kept := range directories {
		if services[kept.service] == 0 {
			return usage("--user names no number for " + kept.service)
		}
	}
	err := errors.Join(fixedRelease(*tag), services.free(*passwd))
	if err == nil {
		err = start(services, *seedDir, *loginsDir, directories, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node init: %v\n", err)
		return 1
	}
	return 0
}

type (
	owner     struct{ uid, gid int }
	directory struct{ service, path string }
)

func start(services users, seedDir, loginsDir string, directories []directory, log io.Writer) error {
	for _, kept := range directories {
		if err := own(kept.path, owner{services[kept.service], services[kept.service]}, 0o755); err != nil {
			return err
		}
	}
	o := owner{services[storesService], services[storesService]}
	if err := own(seedDir, o, 0o700); err != nil {
		return err
	}
	public, err := storesLogin(filepath.Join(seedDir, seedFile), o, log)
	if err != nil {
		return err
	}
	logins := filepath.Join(loginsDir, loginsFile)
	content := []byte(hubLogins(public))
	kept, err := os.ReadFile(logins)
	if err == nil && bytes.Equal(kept, content) {
		_, _ = fmt.Fprintf(log, "kept %s\n", logins)
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return write(logins, content, owner{os.Geteuid(), os.Getegid()}, 0o644, log)
}

func hubLogins(public string) string {
	return `authorization {
  users: [
    { user: anyone }
    { nkey: ` + public + ` }
  ]
}
no_auth_user: anyone
`
}

func storesLogin(path string, o owner, log io.Writer) (string, error) {
	kept, err := os.ReadFile(path)
	if err == nil {
		public, err := publicKey(kept)
		if err != nil {
			return "", fmt.Errorf("%s: %w; for a new login, delete it, run init again and restart the hub", path, err)
		}
		_, _ = fmt.Fprintf(log, "kept %s\n", path)
		return public, own(path, o, 0o600)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	pair, err := nkeys.CreateUser()
	if err != nil {
		return "", fmt.Errorf("make a key: %w", err)
	}
	seed, err := pair.Seed()
	if err != nil {
		return "", fmt.Errorf("make a key: %w", err)
	}
	public, err := publicKey(seed)
	if err != nil {
		return "", fmt.Errorf("make a key: %w", err)
	}
	return public, write(path, seed, o, 0o600, log)
}

func publicKey(seed []byte) (string, error) {
	seed = bytes.TrimSpace(seed)
	prefix, _, err := nkeys.DecodeSeed(seed)
	if err != nil || prefix != nkeys.PrefixByteUser {
		return "", errors.New("holds no seed of a user")
	}
	pair, err := nkeys.FromSeed(seed)
	if err != nil {
		return "", errors.New("holds no seed of a user")
	}
	return pair.PublicKey()
}

func own(path string, o owner, mode fs.FileMode) error {
	if err := os.Chown(path, o.uid, o.gid); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func write(path string, content []byte, o owner, mode fs.FileMode, log io.Writer) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	_, err = temporary.Write(content)
	if err == nil {
		err = own(temporary.Name(), o, mode)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if err = errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(log, "wrote %s\n", path)
	return nil
}
