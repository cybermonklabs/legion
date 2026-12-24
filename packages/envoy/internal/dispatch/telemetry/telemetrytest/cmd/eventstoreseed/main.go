//envoyboundary:allow import github.com/sjawhar/envoy/internal/testport dispatch://INFRA-9752
package main

import (
	"archive/tar"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testport"
)

var seedDirs = []string{"data", "access", "keeper"}

func main() {
	server := flag.String("server", "", "the script that runs one ClickHouse server, bazel/clickhouse/run-clickhouse.sh")
	out := flag.String("out", "", "the tar file to write the migrated server's directories to")
	wait := flag.Duration("wait", 2*time.Minute, "how long each start of the server has to answer /ping and to start its replica, and to stop")
	unpack := flag.String("unpack", "", "a tar file this tool wrote, to unpack into -into instead of making one")
	into := flag.String("into", "", "the server directory to unpack -unpack into")
	flag.Parse()
	var err error
	switch {
	case *unpack != "" && *into != "" && *server == "" && *out == "":
		err = readTar(*unpack, *into)
	case *server != "" && *out != "" && *unpack == "" && *into == "":
		err = seed(*server, *out, *wait)
	default:
		fmt.Fprintln(os.Stderr, "eventstoreseed: give -server and -out to make a seed, or -unpack and -into to unpack one")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "eventstoreseed:", err)
		os.Exit(1)
	}
}

func seed(server, out string, wait time.Duration) error {
	tmp, err := os.MkdirTemp("", "eventstoreseed")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	ports, release, err := reservePorts(5)
	if err != nil {
		return err
	}
	defer release()
	httpPort, native, interserver, keeper, raft := ports[0], ports[1], ports[2], ports[3], ports[4]
	log, err := os.Create(filepath.Join(tmp, "clickhouse.log"))
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	env := append(os.Environ(),
		"TEST_TMPDIR="+tmp,
		"CLICKHOUSE_HTTP_PORT="+strconv.Itoa(httpPort),
		"CLICKHOUSE_NATIVE_PORT="+strconv.Itoa(native),
		"CLICKHOUSE_INTERSERVER_PORT="+strconv.Itoa(interserver),
		"CLICKHOUSE_KEEPER_PORT="+strconv.Itoa(keeper),
		"CLICKHOUSE_RAFT_PORT="+strconv.Itoa(raft),
	)
	url := "http://127.0.0.1:" + strconv.Itoa(httpPort)
	for _, step := range []func(context.Context, string) error{migrate, awaitReplica} {
		if err := runServer(server, env, log, url, wait, step); err != nil {
			return fmt.Errorf("%w\nthe server's log:\n%s", err, tail(log.Name()))
		}
	}
	return writeTar(out, filepath.Join(tmp, "clickhouse-"+strconv.Itoa(httpPort)))
}

func runServer(server string, env []string, log *os.File, url string, wait time.Duration, step func(context.Context, string) error) error {
	cmd := exec.Command(server)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", server, err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var waited error
	ended := make(chan struct{})
	go func() {
		waited = cmd.Wait()
		cause := errors.New("the server ended")
		if waited != nil {
			cause = fmt.Errorf("the server ended: %w", waited)
		}
		cancel(cause)
		close(ended)
	}()
	bounded, stop := context.WithTimeoutCause(ctx, wait, fmt.Errorf("the server took longer than %s", wait))
	defer stop()
	err := answering(bounded, url)
	if err == nil {
		err = step(bounded, url)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		<-ended
		return err
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop the server: %w", err)
	}
	select {
	case <-ended:
		if waited != nil {
			return fmt.Errorf("the server did not stop cleanly on SIGTERM: %w", waited)
		}
		return nil
	case <-time.After(wait):
		_ = cmd.Process.Kill()
		<-ended
		return fmt.Errorf("the server did not stop within %s of SIGTERM", wait)
	}
}

func answering(ctx context.Context, url string) error {
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/ping", nil)
		if err != nil {
			return err
		}
		if response, err := http.DefaultClient.Do(request); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the server did not answer /ping: %w", context.Cause(ctx))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func migrate(_ context.Context, url string) error {
	work := context.Background()
	if err := telemetrytest.PrepareClickHouse(work, url, []helper.Server{{Name: "clickhouse", URL: url}}); err != nil {
		return err
	}
	applied, err := telemetry.Migrate(work, telemetry.NewClient(url, telemetrytest.Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	if err != nil {
		return fmt.Errorf("apply the event store's migrations: %w", err)
	}
	if err := telemetrytest.GrantReaderLogins(work, telemetry.NewClient(url, telemetrytest.Admin)); err != nil {
		return err
	}
	fmt.Printf("eventstoreseed: applied %d migrations\n", len(applied))
	return nil
}

func awaitReplica(ctx context.Context, url string) error {
	for {
		active, err := telemetrytest.ActiveReplica(ctx, url)
		if err == nil && active {
			return nil
		}
		state := "not active"
		if err != nil {
			state = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the events database did not mark its replica active after a restart; its last read: %s: %w", state, context.Cause(ctx))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func reservePorts(n int) ([]int, func(), error) {
	var socks []int
	release := func() {
		for _, sock := range socks {
			_ = syscall.Close(sock)
		}
	}
	ports := make([]int, 0, n)
	for range n {
		sock, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			release()
			return nil, nil, err
		}
		socks = append(socks, sock)
		ports = append(ports, port)
	}
	return ports, release, nil
}

func writeTar(out, root string) error {
	file, err := os.Create(out)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(file)
	for _, dir := range seedDirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			link := ""
			switch {
			case info.Mode()&fs.ModeSymlink != 0:
				if link, err = relativeLink(root, path); err != nil {
					return err
				}
			case !info.Mode().IsDir() && !info.Mode().IsRegular():
				return fmt.Errorf("%s is neither a file, a directory nor a link", path)
			}
			header, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(name)
			if err := archive.WriteHeader(header); err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			source, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = source.Close() }()
			_, err = io.Copy(archive, source)
			return err
		})
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("pack %s: %w", dir, err)
		}
	}
	if err := archive.Close(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func relativeLink(root, path string) (string, error) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	if inside, err := filepath.Rel(root, target); err != nil || !filepath.IsLocal(inside) {
		return "", fmt.Errorf("%s links to %s, outside the server's directory", path, target)
	}
	return filepath.Rel(filepath.Dir(path), target)
}

func readTar(path, dir string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	archive := tar.NewReader(file)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		name := filepath.FromSlash(header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, header.FileInfo().Mode().Perm())
		case tar.TypeSymlink:
			link := filepath.FromSlash(header.Linkname)
			if filepath.IsAbs(link) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), link)) {
				err = fmt.Errorf("%s holds %s, a link to %s, outside the server's directory", path, header.Name, header.Linkname)
			} else {
				err = root.Symlink(link, name)
			}
		case tar.TypeReg:
			err = writeFile(root, name, header, archive)
		default:
			err = fmt.Errorf("%s holds %s of type %q, neither a file, a directory nor a link", path, header.Name, header.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

func writeFile(root *os.Root, name string, header *tar.Header, content io.Reader) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, header.FileInfo().Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return root.Chtimes(name, header.ModTime, header.ModTime)
}

func tail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	const most = 8 << 10
	if len(data) > most {
		data = data[len(data)-most:]
	}
	return string(data)
}
