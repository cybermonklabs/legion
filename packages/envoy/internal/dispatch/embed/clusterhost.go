package embed

import (
	"net"
	"strings"
)

// ClusterLocalHost reports whether host is this machine or a Service of the cluster.
// This machine is localhost or a loopback address exactly as net/http takes them: it sends any other spelling to HTTP_PROXY.
func ClusterLocalHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	service := strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "localhost" || strings.HasSuffix(service, ".svc") || strings.HasSuffix(service, ".cluster.local")
}
