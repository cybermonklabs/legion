package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: systemroots <bundle.pem>")
		os.Exit(1)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var certs []*x509.Certificate
	for rest := data; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse a certificate of %s: %v\n", os.Args[1], err)
			os.Exit(1)
		}
		certs = append(certs, cert)
	}
	system, err := x509.SystemCertPool()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load the system root pool: %v\n", err)
		os.Exit(1)
	}
	bundle := x509.NewCertPool()
	bundle.AppendCertsFromPEM(data)
	report := struct {
		System int `json:"system"`
		Bundle int `json:"bundle"`
		Total  int `json:"total"`
	}{
		System: holds(system, certs),
		Bundle: holds(bundle, certs),
		Total:  len(certs),
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "write the certificate counts: %v\n", err)
		os.Exit(1)
	}
}

func holds(pool *x509.CertPool, certs []*x509.Certificate) int {
	n := 0
	for _, cert := range certs {
		grown := pool.Clone()
		grown.AddCert(cert)
		if grown.Equal(pool) {
			n++
		}
	}
	return n
}
