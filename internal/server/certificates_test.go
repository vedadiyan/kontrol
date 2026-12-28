// Copyright (c) 2025 Pouya Vedadiyan. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
)

// authority signs certificates.
type authority struct {
	t           *testing.T
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	dir         string
	serial      int64
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	out := &authority{t: t, dir: t.TempDir(), serial: 1}
	out.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"}, NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	data, err := x509.CreateCertificate(rand.Reader, template, template, &out.key.PublicKey, out.key)
	if err != nil {
		t.Fatal(err)
	}
	out.certificate, _ = x509.ParseCertificate(data)
	out.write("ca.crt", "CERTIFICATE", data)
	return out
}

func (a *authority) path(name string) string {
	return filepath.Join(a.dir, name)
}

func (a *authority) write(name string, kind string, data []byte) {
	a.t.Helper()
	if err := os.WriteFile(a.path(name), pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0o600); err != nil {
		a.t.Fatal(err)
	}
}

// issue writes a certificate and its key, and returns them.
func (a *authority) issue(file string, name string) tls.Certificate {
	a.t.Helper()
	a.serial++
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	identity, _ := url.Parse("spiffe://cluster/" + name)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(a.serial), Subject: pkix.Name{CommonName: name}, NotAfter: time.Now().Add(time.Hour), DNSNames: []string{name}, URIs: []*url.URL{identity},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	data, err := x509.CreateCertificate(rand.Reader, template, a.certificate, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	keyData, _ := x509.MarshalPKCS8PrivateKey(key)
	a.write(file+".crt", "CERTIFICATE", data)
	a.write(file+".key", "PRIVATE KEY", keyData)
	return tls.Certificate{Certificate: [][]byte{data}, PrivateKey: key}
}

// startTLS runs a configuration.
func startTLS(t *testing.T, text string) *Server {
	t.Helper()
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	built, err := cfg.Build(&config.Resources{Cache: cache.NewMemory(1000), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	out := New(WithListen(cfg.Listen), WithLogger(slog.New(slog.DiscardHandler)))
	if err := out.Use(cfg, built); err != nil {
		t.Fatal(err)
	}
	if err := out.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Shutdown() })
	return out
}

func TestMutualTLS(t *testing.T) {
	ca := newAuthority(t)
	ca.issue("inner", "inner")
	ca.issue("outer", "outer")
	client := ca.issue("client", "alice")

	inner := startTLS(t, `
listen: {tls: {cert: `+ca.path("inner.crt")+`, key: `+ca.path("inner.key")+`, clientCa: `+ca.path("ca.crt")+`}}
routes:
  - match: /
    flow:
      - type: inspector
        rule: client.subject == 'outer' and 'spiffe://cluster/outer' in client.names and http.scheme(request) == 'https'
      - {type: inject, body: "from ${client.subject} for ${header('X-Client')}"}
`)
	outer := startTLS(t, `
listen: {tls: {cert: `+ca.path("outer.crt")+`, key: `+ca.path("outer.key")+`, clientCa: `+ca.path("ca.crt")+`}}
routes:
  - match: /
    flow:
      - type: transform
        request: {headers: {set: {X-Client: "${client.subject}"}}}
      - type: proxy
        url: https://`+inner.Addr().String()+`
        tls: {ca: `+ca.path("ca.crt")+`, cert: `+ca.path("outer.crt")+`, key: `+ca.path("outer.key")+`, serverName: inner}
`)

	pool := x509.NewCertPool()
	pool.AddCert(ca.certificate)
	get := func(certificates ...tls.Certificate) (string, error) {
		transport := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: certificates}}
		defer transport.CloseIdleConnections()
		response, err := (&http.Client{Transport: transport}).Get("https://" + outer.Addr().String())
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		return response.Proto + " " + string(data), err
	}
	if got, err := get(client); err != nil || got != "HTTP/2.0 from outer for alice" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := get(); err == nil {
		t.Errorf("without a certificate: got %q", got)
	}
	other := newAuthority(t)
	if got, err := get(other.issue("x", "alice")); err == nil {
		t.Errorf("certificate of another authority: got %q", got)
	}
}

func TestCertificateReload(t *testing.T) {
	ca := newAuthority(t)
	ca.issue("a", "first")
	settings := &config.ServerTLS{Cert: ca.path("a.crt"), Key: ca.path("a.key"), ClientCA: ca.path("ca.crt")}
	store, err := newCertificates(settings, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	name := func() string {
		current, err := store.config(nil)
		if err != nil {
			t.Fatal(err)
		}
		certificate, err := x509.ParseCertificate(current.Certificates[0].Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return certificate.Subject.CommonName
	}
	age := func(offset time.Duration) {
		store.checked = time.Time{}
		for _, path := range []string{settings.Cert, settings.Key} {
			_ = os.Chtimes(path, time.Time{}, time.Now().Add(offset))
		}
	}

	if got := name(); got != "first" {
		t.Fatalf("got %s", got)
	}
	store.checked = time.Time{}
	if got := name(); got != "first" {
		t.Fatalf("without a change: got %s", got)
	}
	ca.issue("a", "second")
	if got := name(); got != "first" {
		t.Fatalf("checked too early: got %s", got)
	}
	age(time.Minute)
	if got := name(); got != "second" {
		t.Fatalf("after a change: got %s", got)
	}
	ca.write("a.crt", "CERTIFICATE", []byte("broken"))
	age(time.Hour)
	if got := name(); got != "second" {
		t.Fatalf("broken file: got %s", got)
	}
	if _, err := newCertificates(settings, slog.Default()); err == nil {
		t.Error("broken file was accepted")
	}
	ca.issue("a", "third")
	settings.ClientCA = ca.path("a.key")
	if _, err := newCertificates(settings, slog.Default()); err == nil {
		t.Error("a key was accepted as an authority")
	}
	settings.ClientCA = ca.path("missing")
	if err := New(WithListen(config.Listen{TLS: settings})).Listen("127.0.0.1:0"); err == nil {
		t.Error("a missing file was accepted")
	}
}
