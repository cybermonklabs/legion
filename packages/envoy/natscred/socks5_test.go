package natscred

import (
	"strings"
	"testing"
)

// A host:port whose host is an IP address without a zone, or a DNS name as Go's resolver reads one
// (underscores allowed, as in a Compose service name), passes the check, as does a port written
// with leading zeros or the highest port.
func TestAWellFormedProxyIsAccepted(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"127.0.0.1:1055", "[::1]:1055", "localhost:1055", "localhost.:1055",
		"127.0.0.1:01055", "127.0.0.1:65535", "proxy.example.test:1080", "tailscale-sidecar:1055",
		"proxy_sidecar:1055", strings.Repeat("a", 63) + ".example:1055",
		strings.Repeat("abcdefg.", 30) + "example.test:1055",
	} {
		if err := CheckSOCKS5Proxy(value); err != nil {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want it accepted", value, err)
		}
	}
}

func TestAProxyPortIsInRange(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:99999999999999999999999"} {
		if err := CheckSOCKS5Proxy(value); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want the port refused as out of range", value, err)
		}
	}
}

func TestAProxyRefusalNeverPrintsTheValue(t *testing.T) {
	t.Parallel()
	const secret = "hunter2"
	for _, value := range []string{
		"socks5://user:" + secret + "@proxy.example:1080", "user:" + secret + "@127.0.0.1:1055",
		secret + "@127.0.0.1:1055", "[::1%u:" + secret + "@x]:1055", "[fe80::1%a " + secret + "]:1055",
	} {
		if err := CheckSOCKS5Proxy(value); err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want a refusal that does not print the value", value, err)
		}
	}
}

func TestAProxyHoldingAnNkeySeedIsRefused(t *testing.T) {
	t.Parallel()
	const user = "SUAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD43IZY"
	const account = "SAAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD443AI"
	lower := strings.ToLower
	for _, row := range []struct{ name, value, seed string }{
		{"the whole value", user, user},
		{"the host", user + ":1055", user},
		{"a label", user + ".example.test:1055", user},
		{"a lower-case label", "sidecar." + lower(user) + ".example.test:1055", user},
		{"an account seed", account + ":1055", account},
		{"a label with a base32 letter after the seed", user + "A.example.test:1055", user},
		{"a label with a base32 letter before an account seed", "x" + account + ".example.test:1055", account},
		{"a lower-case label with a letter after the seed", lower(user) + "b.example.test:1055", user},
		{"split across labels", user[:29] + "." + user[29:] + ":1055", user},
		{"split by a hyphen", user[:20] + "-" + user[20:] + ".example.test:1055", user},
		{"split by an underscore", user[:40] + "_" + user[40:] + ":1055", user},
		{"an account seed split across labels", account[:30] + "." + account[30:] + ":1055", account},
		{"lower case, split across labels", "sidecar." + lower(user[:25]) + "." + lower(user[25:]) + ".example.test:1055", user},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := CheckSOCKS5Proxy(row.value)
			if err == nil || !strings.Contains(err.Error(), "nkey seed") {
				t.Fatalf("CheckSOCKS5Proxy(%q) = %v, want a refusal saying it holds an nkey seed", row.value, err)
			}
			for _, seed := range []string{row.seed, lower(row.seed)} {
				for i := 0; i+8 <= len(seed); i++ {
					if strings.Contains(err.Error(), seed[i:i+8]) {
						t.Fatalf("refusal %q prints part of the seed", err)
					}
				}
			}
		})
	}
	label := user[:30] + "A" + user[31:]
	for _, value := range []string{
		label + ".example.test:1055",
		label[:29] + "." + label[29:] + ".example.test:1055",
	} {
		if err := CheckSOCKS5Proxy(value); err != nil {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want the label with a changed checksum accepted", value, err)
		}
	}
}
