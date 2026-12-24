/*
 * Copyright (c) 2025 LoxiLB Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
package restapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-openapi/loads"
	"github.com/jessevdk/go-flags"

	"github.com/loxilb-io/loxilb/api/restapi/operations"
	opts "github.com/loxilb-io/loxilb/options"
)

func writeSelfSignedCert(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "loxilb-rest-api-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

// TestTLSServerOffersX25519 checks the key exchanges the REST API's TLS
// listener offers: a client restricted to X25519, to P-256, or to the
// X25519MLKEM768 hybrid must each complete the handshake on its own curve.
func TestTLSServerOffersX25519(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeSelfSignedCert(t, dir)

	prevTLS := opts.Opts.TLS
	opts.Opts.TLS = true
	defer func() { opts.Opts.TLS = prevTLS }()

	swaggerSpec, err := loads.Embedded(SwaggerJSON, FlatSwaggerJSON)
	if err != nil {
		t.Fatalf("load embedded spec: %v", err)
	}
	api := operations.NewLoxilbRestAPIAPI(swaggerSpec)
	s := NewServer(api)
	s.ConfigureAPI()

	s.TLSCertificate = flags.Filename(certPath)
	s.TLSCertificateKey = flags.Filename(keyPath)
	s.TLSHost = "127.0.0.1"
	s.TLSPort = 0

	if err := s.Listen(); err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = s.Shutdown() }()
	go func() { _ = s.Serve() }()

	if s.httpsServerL == nil {
		t.Fatal("no TLS listener was created")
	}
	addr := s.httpsServerL.Addr().String()

	// A pin that drops any of these breaks the clients that only offer it, so
	// each one is dialed on its own.
	for _, test := range []struct {
		name   string
		curves []tls.CurveID
		want   tls.CurveID
	}{
		{"X25519 only", []tls.CurveID{tls.X25519}, tls.X25519},
		{"P-256 only", []tls.CurveID{tls.CurveP256}, tls.CurveP256},
		{"X25519MLKEM768 only", []tls.CurveID{tls.X25519MLKEM768}, tls.X25519MLKEM768},
	} {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
			InsecureSkipVerify: true,
			CurvePreferences:   test.curves,
		})
		if err != nil {
			t.Errorf("%s: handshake with %s failed: %v", test.name, addr, err)
			continue
		}
		if got := conn.ConnectionState().CurveID; got != test.want {
			t.Errorf("%s: negotiated curve = %v, want %v", test.name, got, test.want)
		}
		conn.Close()
	}
}
