//go:build privacyharness

package testprivacy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"time"
)

// A process restart is not a new run: clients may already hold these roots.
func (p *Peer) certificateAuthority() (*ecdsa.PrivateKey, *x509.Certificate, error) {
	der, err := os.ReadFile(p.ready.CAFile)
	if err == nil {
		block, _ := pem.Decode(der)
		if block == nil {
			return nil, nil, errors.New("invalid saved fixture CA")
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, err
		}
		body, err := os.ReadFile(p.ready.CAKeyFile)
		if err != nil {
			return nil, nil, err
		}
		block, _ = pem.Decode(body)
		if block == nil {
			return nil, nil, errors.New("invalid saved fixture CA key")
		}
		key, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, nil, err
		}
		public, ok := ca.PublicKey.(*ecdsa.PublicKey)
		if !ok || !public.Equal(&key.PublicKey) || !ca.IsCA || !ca.NotAfter.After(time.Now()) {
			return nil, nil, errors.New("saved fixture CA is expired or does not match its key")
		}
		return key, ca, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "disposable privacy fixture CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(8 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err = x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	if err = os.WriteFile(p.ready.CAKeyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), 0600); err != nil {
		return nil, nil, err
	}
	if err = os.WriteFile(p.ready.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		return nil, nil, err
	}
	return key, ca, nil
}
