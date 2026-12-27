// Package platform provides filesystem and identity adapters for desktop clients.
package platform

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

func Identity(dir string) (tls.Certificate, error) {
	var empty tls.Certificate
	if err := os.MkdirAll(dir, 0700); err != nil {
		return empty, err
	}
	path := filepath.Join(dir, "identity.pem")
	if data, err := os.ReadFile(path); err == nil {
		return tls.X509KeyPair(data, data)
	} else if !os.IsNotExist(err) {
		return empty, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return empty, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return empty, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "MiniSend"}, NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return empty, err
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})...)
	tmp, err := os.CreateTemp(dir, "key-*")
	if err != nil {
		return empty, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	if err != nil {
		return empty, err
	}
	if closeErr != nil {
		return empty, closeErr
	}
	if err = publishIdentity(tmp.Name(), path); os.IsExist(err) {
		return tls.LoadX509KeyPair(path, path)
	} else if err != nil {
		return empty, err
	}
	return tls.X509KeyPair(data, data)
}
