//go:build acceptance

package tools_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/acctest"
	"github.com/katbyte/pve-mcp/acceptance/layout"
)

// certificateFor is a certificate for a node, signed by itself, written to a file with its key beside it, and the certificate's fingerprint as PVE
// writes one. The key is given to the suite as a secret, which no answer may hold.
func certificateFor(t *testing.T, node string) (cert, key, fingerprint string) {
	t.Helper()

	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	name := node + "." + layout.Domain
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name, node}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	suite.Secret(strings.Split(string(keyPEM), "\n")[1])

	sum := sha256.Sum256(der)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}

	return cert, key, strings.Join(pairs, ":")
}

// pve2 is given a certificate of its own, which it then serves, and goes back to PVE's own once it is removed. It runs once the guests have moved
// between the nodes, as pve2's web server restarts to take each.
//
//nolint:paralleltest // the tests share one PVE
func TestANodeServesACertificateOfItsOwnAndPVEsAgain(t *testing.T) {
	removeLater(t, "node_certificate_remove", map[string]any{"node": layout.Second, "confirm": true}, "has none given it to remove")
	cert, key, fingerprint := certificateFor(t, layout.Second)

	got := suite.Call(t, "node_certificate_upload", map[string]any{"node": layout.Second, "certificate_file": cert, "key_file": key})
	if c := acctest.Object(t, got["certificate"], "certificate"); !strings.EqualFold(acctest.Str(c["fingerprint"]), fingerprint) || !strings.Contains(acctest.Str(c["subject"]), layout.Second+"."+layout.Domain) {
		t.Fatalf("node_certificate_upload = %v, want the fingerprint %s", got, fingerprint)
	}
	listed := acctest.Rows(t, suite.Call(t, "node_certificate_list", map[string]any{"node": layout.Second})["certificates"], "certificates")
	if len(listed) < 3 {
		t.Errorf("pve2's certificates = %v, want the authority's, PVE's own and the one given", listed)
	}
	if again := suite.Call(t, "node_certificate_upload", map[string]any{"node": layout.Second, "certificate_file": cert, "key_file": key}); !strings.Contains(acctest.Str(again["note"]), "serves that certificate already") {
		t.Errorf("giving it again = %v", again)
	}
	other, otherKey, _ := certificateFor(t, layout.Second)
	if msg := suite.CallErr(t, "node_certificate_upload", map[string]any{"node": layout.Second, "certificate_file": other, "key_file": otherKey}); !strings.Contains(msg, "replace puts this one in its place") {
		t.Errorf("giving another without replace = %q", msg)
	}

	gone := suite.Call(t, "node_certificate_remove", map[string]any{"node": layout.Second, "confirm": true})
	if !acctest.BoolOf(gone["removed"]) || !strings.Contains(acctest.Str(gone["note"]), "serves PVE's own again") {
		t.Errorf("node_certificate_remove = %v", gone)
	}
}
