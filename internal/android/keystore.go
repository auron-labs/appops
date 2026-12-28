// Package android makes upload keystores and checks access to Google Play.
package android

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"fmt"
	"math/big"
	"time"

	"github.com/pavlo-v-chernykh/keystore-go/v4"
)

// KeyAlias is the alias of the upload key in a keystore appops makes.
const KeyAlias = "upload"

// NewKeystore makes a JKS keystore that holds a new upload key for an app,
// and the password that protects both the keystore and the key.
func NewKeystore(pkg string, now time.Time) (jks []byte, password string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, "", fmt.Errorf("generating the upload key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, "", fmt.Errorf("generating the certificate serial: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: pkg},
		NotBefore:    now.Add(-time.Hour),
		// Google Play asks for a key that outlives the app.
		NotAfter:           now.AddDate(30, 0, 0),
		SignatureAlgorithm: x509.SHA256WithRSA,
		KeyUsage:           x509.KeyUsageDigitalSignature,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, "", fmt.Errorf("making the upload certificate: %w", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", fmt.Errorf("encoding the upload key: %w", err)
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return nil, "", fmt.Errorf("generating the keystore password: %w", err)
	}
	password = hex.EncodeToString(random)

	store := keystore.New()
	entry := keystore.PrivateKeyEntry{
		CreationTime:     now,
		PrivateKey:       pkcs8,
		CertificateChain: []keystore.Certificate{{Type: "X509", Content: certificate}},
	}
	if err := store.SetPrivateKeyEntry(KeyAlias, entry, []byte(password)); err != nil {
		return nil, "", fmt.Errorf("adding the key to the keystore: %w", err)
	}
	var out bytes.Buffer
	if err := store.Store(&out, []byte(password)); err != nil {
		return nil, "", fmt.Errorf("writing the keystore: %w", err)
	}
	return out.Bytes(), password, nil
}
