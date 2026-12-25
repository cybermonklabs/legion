package testtransport

import "net/http"

type shared struct{ http.RoundTripper }

func Install() { http.DefaultTransport = shared{http.DefaultTransport} }
