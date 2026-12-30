package main

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

const publicationInfoLimit = 64 << 10

type publicationTrace struct {
	mu   sync.Mutex
	last time.Time
}

func (t *publicationTrace) wrote(at time.Time) {
	t.mu.Lock()
	if !at.Before(t.last) {
		t.last = at
	}
	t.mu.Unlock()
}

func (t *publicationTrace) lastSent() *time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last.IsZero() {
		return nil
	}
	at := t.last
	return &at
}

type publicationParser struct {
	prefix    [5]byte
	used      int
	size      uint64
	digit     bool
	invalid   bool
	remaining uint64
	trailer   int
}

func (p *publicationParser) add(b []byte) bool {
	published := false
	for len(b) > 0 {
		if p.remaining > 0 {
			n := min(uint64(len(b)), p.remaining)
			b = b[n:]
			p.remaining -= n
			if p.remaining == 0 {
				p.trailer = 2
			}
			continue
		}
		if p.trailer > 0 {
			want := byte('\r')
			if p.trailer == 1 {
				want = '\n'
			}
			if b[0] != want {
				p.trailer = 0
				continue
			}
			b = b[1:]
			p.trailer--
			published = published || p.trailer == 0
			continue
		}
		x := b[0]
		b = b[1:]
		if x == '\n' {
			if (string(p.prefix[:4]) == "PUB " || string(p.prefix[:]) == "HPUB ") && p.digit && !p.invalid {
				p.remaining = p.size
				if p.remaining == 0 {
					p.trailer = 2
				}
			}
			p.used, p.size, p.digit, p.invalid = 0, 0, false, false
			p.prefix = [5]byte{}
			continue
		}
		if p.used < len(p.prefix) {
			p.prefix[p.used] = x
			p.used++
		}
		switch {
		case x == ' ':
			p.size, p.digit, p.invalid = 0, false, false
		case x == '\r':
		case x >= '0' && x <= '9':
			digit := uint64(x - '0')
			if p.size > (^uint64(0)-digit)/10 {
				p.invalid = true
			} else {
				p.size = p.size*10 + digit
				p.digit = true
			}
		default:
			p.invalid = true
		}
	}
	return published
}

type publicationConn struct {
	net.Conn
	trace     *publicationTrace
	parser    publicationParser
	websocket bool
	upgraded  bool
	httpEnd   int
	wsHeader  [14]byte
	wsUsed    int
	wsNeed    int
	wsLeft    uint64
	wsOffset  uint64
	wsMask    [4]byte
	wsMasked  bool
	wsData    bool
}

func (c *publicationConn) SetWriteDeadline(time.Time) error { return nil }

func (c *publicationConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	at := time.Now()
	if n > 0 {
		var published bool
		if c.websocket {
			published = c.addWebSocket(b[:n])
		} else {
			published = c.parser.add(b[:n])
		}
		if published {
			c.trace.wrote(at)
		}
	}
	return n, err
}

func (c *publicationConn) addWebSocket(b []byte) bool {
	const end = "\r\n\r\n"
	published := false
	for len(b) > 0 {
		if !c.upgraded {
			x := b[0]
			b = b[1:]
			switch x {
			case end[c.httpEnd]:
				c.httpEnd++
			case '\r':
				c.httpEnd = 1
			default:
				c.httpEnd = 0
			}
			c.upgraded = c.httpEnd == len(end)
			continue
		}
		if c.wsLeft > 0 {
			n := int(min(uint64(len(b)), c.wsLeft))
			chunk := b[:n]
			b = b[n:]
			if c.wsData {
				var unmasked [512]byte
				for len(chunk) > 0 {
					m := copy(unmasked[:], chunk)
					if c.wsMasked {
						for i := range m {
							unmasked[i] ^= c.wsMask[(c.wsOffset+uint64(i))%4]
						}
					}
					published = c.parser.add(unmasked[:m]) || published
					chunk = chunk[m:]
					c.wsOffset += uint64(m)
				}
			} else {
				c.wsOffset += uint64(n)
			}
			c.wsLeft -= uint64(n)
			continue
		}
		c.wsHeader[c.wsUsed] = b[0]
		b = b[1:]
		c.wsUsed++
		if c.wsUsed == 2 {
			c.wsMasked = c.wsHeader[1]&0x80 != 0
			c.wsNeed = 2
			switch c.wsHeader[1] & 0x7f {
			case 126:
				c.wsNeed += 2
			case 127:
				c.wsNeed += 8
			}
			if c.wsMasked {
				c.wsNeed += 4
			}
		}
		if c.wsUsed < 2 || c.wsUsed < c.wsNeed {
			continue
		}
		c.wsLeft, c.wsOffset = uint64(c.wsHeader[1]&0x7f), 0
		at := 2
		switch c.wsLeft {
		case 126:
			c.wsLeft, at = uint64(binary.BigEndian.Uint16(c.wsHeader[2:4])), 4
		case 127:
			c.wsLeft, at = binary.BigEndian.Uint64(c.wsHeader[2:10]), 10
		}
		if c.wsMasked {
			copy(c.wsMask[:], c.wsHeader[at:at+4])
		}
		c.wsData = c.wsHeader[0]&0x0f < 8
		c.wsUsed = 0
	}
	return published
}

type publicationReplayConn struct {
	net.Conn
	reader io.Reader
}

func (c *publicationReplayConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

type publicationDialer struct {
	trace     *publicationTrace
	opts      nats.Options
	websocket bool
	secure    bool
	names     map[string]bool
	tlsName   string
}

func (*publicationDialer) SkipTLSHandshake() bool { return true }

func (d *publicationDialer) Dial(network, address string) (net.Conn, error) {
	dialer := d.opts.CustomDialer
	if dialer == nil {
		dialer = d.opts.Dialer
	}
	conn, err := dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (net.Conn, error) {
		_ = conn.Close()
		return nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(d.opts.Timeout)); err != nil {
		return fail(err)
	}
	secure := d.secure
	var info []byte
	if !d.websocket && !d.opts.TLSHandshakeFirst {
		var one [1]byte
		for len(info) == 0 || info[len(info)-1] != '\n' {
			if len(info) == publicationInfoLimit {
				return fail(errors.New("nats: the server's INFO line is too long"))
			}
			if _, err := io.ReadFull(conn, one[:]); err != nil {
				return fail(err)
			}
			info = append(info, one[0])
		}
		var offered struct {
			Required  bool `json:"tls_required"`
			Available bool `json:"tls_available"`
		}
		rest, ok := bytes.CutPrefix(info, []byte("INFO "))
		rest = bytes.TrimSpace(rest)
		if !ok || len(rest) == 0 || rest[0] != '{' || json.Unmarshal(rest, &offered) != nil {
			return fail(nats.ErrNoInfoReceived)
		}
		if secure && !offered.Required && !offered.Available {
			return fail(nats.ErrSecureConnWanted)
		}
		secure = secure || offered.Required
	}
	if secure {
		config := &tls.Config{}
		if d.opts.TLSConfig != nil {
			config = d.opts.TLSConfig.Clone()
		}
		if d.opts.TLSCertCB != nil {
			cert, err := d.opts.TLSCertCB()
			if err != nil {
				return fail(err)
			}
			config.Certificates = []tls.Certificate{cert}
		}
		if d.opts.RootCAsCB != nil {
			roots, err := d.opts.RootCAsCB()
			if err != nil {
				return fail(err)
			}
			config.RootCAs = roots
		}
		if config.ServerName == "" {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fail(err)
			}
			config.ServerName = host
			if net.ParseIP(host) != nil && !d.names[address] && d.tlsName != "" {
				config.ServerName = d.tlsName
			}
		}
		secured := tls.Client(conn, config)
		if err := secured.Handshake(); err != nil {
			return fail(fmt.Errorf("%w: %w", nats.ErrTLS, err))
		}
		conn = secured
		d.tlsName = config.ServerName
		if rest, ok := bytes.CutPrefix(info, []byte("INFO ")); ok {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(bytes.TrimSpace(rest), &fields); err != nil {
				return fail(err)
			}
			delete(fields, "connect_urls")
			delete(fields, "ws_connect_urls")
			encoded, err := json.Marshal(fields)
			if err != nil {
				return fail(err)
			}
			info = append(append([]byte("INFO "), encoded...), '\r', '\n')
		}
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fail(err)
	}
	if len(info) > 0 {
		conn = &publicationReplayConn{Conn: conn, reader: io.MultiReader(bytes.NewReader(info), conn)}
	}
	return &publicationConn{Conn: conn, trace: d.trace, websocket: d.websocket}, nil
}

func publicationOptions(raw string, trace *publicationTrace, options []nats.Option) (nats.Options, error) {
	opts := nats.GetDefaultOptions()
	for _, option := range options {
		if option != nil {
			if err := option(&opts); err != nil {
				return opts, err
			}
		}
	}
	if opts.Timeout == 0 {
		opts.Timeout = nats.DefaultTimeout
	}
	if opts.Dialer == nil {
		opts.Dialer = &net.Dialer{Timeout: opts.Timeout}
	}
	dialer := &publicationDialer{trace: trace, opts: opts, names: map[string]bool{}}
	opts.Servers = nil
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "://") {
			part = "nats://" + part
		}
		u, err := url.Parse(part)
		if err != nil {
			return opts, err
		}
		websocket := u.Scheme == "ws" || u.Scheme == "wss"
		if len(opts.Servers) > 0 && websocket != dialer.websocket {
			return opts, nats.ErrMixingWebsocketSchemes
		}
		dialer.websocket = websocket
		dialer.secure = dialer.secure || u.Scheme == "tls" || u.Scheme == "wss"
		if u.Port() == "" {
			port := "4222"
			switch u.Scheme {
			case "ws":
				port = "80"
			case "wss":
				port = "443"
			}
			u.Host = net.JoinHostPort(u.Hostname(), port)
		}
		dialer.names[u.Host] = true
		if dialer.tlsName == "" && net.ParseIP(u.Hostname()) == nil {
			dialer.tlsName = u.Hostname()
		}
		if u.Scheme == "wss" {
			u.Scheme = "ws"
		}
		opts.Servers = append(opts.Servers, u.String())
	}
	if len(opts.Servers) == 0 {
		opts.Servers = []string{nats.DefaultURL}
	}
	if dialer.websocket && opts.Compression {
		return opts, errors.New("nats: WebSocket compression hides the publications from the write trace")
	}
	dialer.secure = dialer.secure || opts.Secure || opts.TLSConfig != nil || opts.TLSCertCB != nil || opts.RootCAsCB != nil
	if dialer.secure && dialer.opts.TLSConfig == nil {
		dialer.opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	opts.CustomDialer, opts.SkipHostLookup = dialer, true
	if dialer.websocket {
		opts.Secure, opts.TLSHandshakeFirst = false, false
		opts.TLSConfig, opts.TLSCertCB, opts.RootCAsCB = nil, nil, nil
	}
	return opts, nil
}
