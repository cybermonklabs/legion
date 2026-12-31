package testsocks5

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

type Request struct {
	AddressType byte
	Address     string
}

type Server struct {
	Addr string

	target   string
	accepted atomic.Int64

	mu       sync.Mutex
	reply    byte
	listener net.Listener
	held     *os.File
	requests []Request
	relayed  []net.Conn
}

func Start(t testing.TB, target string) *Server {
	t.Helper()
	return start(t, &Server{target: target})
}

func StartRefusing(t testing.TB, reply byte) *Server {
	t.Helper()
	return start(t, &Server{reply: reply})
}

func StartClosed(t testing.TB, target string) *Server {
	t.Helper()
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("make the socket that holds the closed SOCKS5 test server's port: %v", err)
	}
	server := &Server{target: target, held: os.NewFile(uintptr(fd), "testsocks5 held socket")}
	t.Cleanup(server.Close)
	ip := testport.LoopbackIP()
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte(ip)}); err != nil {
		t.Fatalf("bind a port at %s for the closed SOCKS5 test server: %v", ip, err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("read the closed SOCKS5 test server's port: %v", err)
	}
	server.Addr = net.JoinHostPort(ip.String(), strconv.Itoa(name.(*syscall.SockaddrInet4).Port))
	return server
}

func start(t testing.TB, server *Server) *Server {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the SOCKS5 test server: %v", err)
	}
	server.Addr, server.listener = listener.Addr().String(), listener
	go server.serve(listener)
	t.Cleanup(server.Close)
	return server
}

func (s *Server) Open(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		t.Fatalf("open the SOCKS5 test server at %s: it holds no unopened socket: it was opened or closed already, or StartClosed did not start it", s.Addr)
	}
	if err := syscall.Listen(int(s.held.Fd()), syscall.SOMAXCONN); err != nil {
		t.Fatalf("listen on the closed SOCKS5 test server's socket at %s: %v", s.Addr, err)
	}
	listener, err := net.FileListener(s.held)
	if err != nil {
		t.Fatalf("serve the SOCKS5 test server's socket at %s: %v", s.Addr, err)
	}
	_ = s.held.Close()
	s.held = nil
	s.listener = listener
	go s.serve(listener)
}

func (s *Server) Refuse(reply byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = reply
}

func (s *Server) Relay() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = 0
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) Accepted() int64 {
	return s.accepted.Load()
}

func (s *Server) DropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.relayed {
		_ = conn.Close()
	}
	s.relayed = nil
}

func (s *Server) Close() {
	s.mu.Lock()
	if s.listener != nil {
		_ = s.listener.Close()
	} else if s.held != nil {
		_ = s.held.Close()
		s.held = nil
	}
	s.mu.Unlock()
	s.DropAll()
}

func (s *Server) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		s.accepted.Add(1)
		go s.handle(client)
	}
}

func (s *Server) handle(client net.Conn) {
	_ = client.SetDeadline(time.Now().Add(time.Second))
	request, err := readConnect(client)
	if err != nil {
		_ = client.Close()
		return
	}
	_ = client.SetDeadline(time.Time{})
	s.mu.Lock()
	s.requests = append(s.requests, request)
	reply := s.reply
	s.mu.Unlock()
	if reply != 0 {
		_, _ = client.Write([]byte{0x05, reply, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		_ = client.Close()
		return
	}
	server, err := net.Dial("tcp", s.target)
	if err != nil {
		_ = client.Close()
		return
	}
	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		_ = client.Close()
		_ = server.Close()
		return
	}
	s.mu.Lock()
	s.relayed = append(s.relayed, client, server)
	s.mu.Unlock()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
		_ = client.Close()
	}()
	_, _ = io.Copy(client, server)
	_ = client.Close()
	_ = server.Close()
}

func readConnect(conn net.Conn) (Request, error) {
	greeting := make([]byte, 2)
	if _, err := io.ReadFull(conn, greeting); err != nil {
		return Request{}, err
	}
	if greeting[0] != 0x05 {
		return Request{}, fmt.Errorf("greeting of SOCKS version %d", greeting[0])
	}
	if _, err := io.ReadFull(conn, make([]byte, greeting[1])); err != nil {
		return Request{}, err
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return Request{}, err
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return Request{}, err
	}
	if header[0] != 0x05 || header[1] != 0x01 {
		return Request{}, fmt.Errorf("request %x is not a SOCKS5 CONNECT", header)
	}
	var host string
	switch header[3] {
	case 0x01, 0x04:
		size := net.IPv4len
		if header[3] == 0x04 {
			size = net.IPv6len
		}
		ip := make([]byte, size)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return Request{}, err
		}
		host = net.IP(ip).String()
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return Request{}, err
		}
		name := make([]byte, length[0])
		if _, err := io.ReadFull(conn, name); err != nil {
			return Request{}, err
		}
		host = string(name)
	default:
		return Request{}, fmt.Errorf("address type %#x", header[3])
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(conn, port); err != nil {
		return Request{}, err
	}
	return Request{AddressType: header[3], Address: net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port))))}, nil
}
