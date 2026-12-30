package setup

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/asc"
	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/run"
)

// developerID starts the names of the secrets that hold the team's Developer
// ID certificate.
const developerID = "MACOS_DEVELOPER_ID"

// developerIDKey is the team's secret with the private key of the Developer ID
// certificate that was requested last.
const developerIDKey = developerID + "_KEY_B64"

// MacOS sets up a Mac app for distribution outside the Mac App Store: the
// team's Developer ID certificate, the API key that notarizes, and for an app
// that needs them, bundle IDs, capabilities and Developer ID profiles.
func (e *Env) MacOS(ctx context.Context) error {
	r := e.Report
	apple, work, cleanup, err := e.appleClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err := e.appSecrets(ctx); err != nil {
		return err
	}

	targets := e.Config.Targets(config.PlatformMacOS)
	bundles := bundlesOf(targets)
	if len(bundles) > 0 {
		r.Section("macOS bundle IDs")
		if err := e.bundleIDs(ctx, apple, bundles, e.Config.MacOS.Name, "UNIVERSAL"); err != nil {
			return err
		}
	}

	r.Section("Developer ID certificate")
	signer, err := e.developerID(ctx, apple)
	if err != nil {
		return err
	}
	want := map[string]string{
		"ASC_KEY_ID":                  apple.Key.ID,
		"ASC_ISSUER_ID":               apple.Key.IssuerID,
		"ASC_PRIVATE_KEY_B64":         apple.Key.P8Base64,
		"APPLE_TEAM_ID":               "",
		developerID + "_P12_B64":      "",
		developerID + "_P12_PASSWORD": "",
	}
	if signer != nil {
		_, certificate, _, err := pkcs12.DecodeChain(signer.p12, signer.password)
		if err != nil {
			return fmt.Errorf("reading the Developer ID certificate: %w", err)
		}
		want["APPLE_TEAM_ID"] = strings.Join(certificate.Subject.OrganizationalUnit, "")
		want[developerID+"_P12_B64"] = base64.StdEncoding.EncodeToString(signer.p12)
		want[developerID+"_P12_PASSWORD"] = signer.password
	}

	if len(targets) > 0 {
		r.Section("Developer ID provisioning profiles")
		profiles, _, err := e.profiles(ctx, apple, work, targets, bundles, signer, nil)
		if err != nil {
			return err
		}
		for i, target := range targets {
			want[target.Secret] = base64.StdEncoding.EncodeToString(profiles[i])
		}
	}
	e.want(want)
	e.noteStaleProfiles(bundles, e.Config.Targets(config.PlatformIOS), "appops ios setup")
	return nil
}

// developerID finds the team's Developer ID certificate, or the one that Apple
// has issued since for the key of an earlier run. Without either, a setup
// prepares the request that the Account Holder has to upload, because no API
// key can create this certificate. It returns nil while there is none.
func (e *Env) developerID(ctx context.Context, apple *asc.Client) (*identity, error) {
	r := e.Report
	onAccount, err := apple.DeveloperIDCertificates(ctx)
	if err != nil {
		return nil, err
	}
	if signer := e.storedIdentity(onAccount, developerID); signer != nil {
		r.Foundf("certificate %s", signer.certificateID)
		return signer, e.shareIdentity(ctx, signer, developerID)
	}

	key, err := e.requestedKey()
	if err != nil {
		return nil, err
	}
	if key != nil {
		for _, listed := range onAccount {
			der, err := base64.StdEncoding.DecodeString(listed.Content)
			if err != nil {
				continue
			}
			certificate, err := x509.ParseCertificate(der)
			if err != nil || !key.PublicKey.Equal(certificate.PublicKey) || !listed.Expires.After(e.Now()) {
				continue
			}
			if e.Check {
				r.Missingf("certificate %s in Infisical: 'appops macos setup' stores it", listed.ID)
				return nil, nil
			}
			password := rand.Text()
			// Legacy encoding: macOS "security import" rejects the modern one.
			p12, err := pkcs12.Legacy.Encode(key, certificate, nil, password)
			if err != nil {
				return nil, fmt.Errorf("packing the Developer ID certificate: %w", err)
			}
			r.Didf("fetched certificate %s", listed.ID)
			signer := &identity{certificateID: listed.ID, p12: p12, password: password}
			return signer, e.shareIdentity(ctx, signer, developerID)
		}
	}

	r.Missingf("a Developer ID certificate whose private key is in Infisical")
	if e.Check {
		return nil, nil
	}
	return nil, e.requestDeveloperID(ctx, key)
}

// requestedKey returns the private key that a Developer ID certificate was
// requested for and has not been issued for yet, or nil.
func (e *Env) requestedKey() (*rsa.PrivateKey, error) {
	encoded := strings.Join(strings.Fields(e.team[developerIDKey]), "")
	if encoded == "" {
		return nil, nil
	}
	unusable := fmt.Errorf("%s at %s of the team's Infisical project is not a key that appops made: delete it there and run again", developerIDKey, e.Config.Team.Infisical)
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, unusable
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, unusable
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, unusable
	}
	// The key of a certificate that has expired or been revoked is spent: the
	// next certificate gets a new one.
	if p12, err := base64.StdEncoding.DecodeString(e.team[developerID+"_P12_B64"]); err == nil {
		if _, certificate, _, err := pkcs12.DecodeChain(p12, e.team[developerID+"_P12_PASSWORD"]); err == nil && key.PublicKey.Equal(certificate.PublicKey) {
			return nil, nil
		}
	}
	return key, nil
}

const newCertificate = "https://developer.apple.com/account/resources/certificates/add"

// requestDeveloperID writes a certificate signing request, opens the page that
// takes it and lists what the Account Holder has to do there. The key is kept
// for the team before the request leaves, so any later run can finish. A nil
// key makes a new one.
func (e *Env) requestDeveloperID(ctx context.Context, key *rsa.PrivateKey) error {
	r := e.Report
	if key == nil {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			return fmt.Errorf("generating the Developer ID key: %w", err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return fmt.Errorf("encoding the Developer ID key: %w", err)
		}
		if err := e.setTeam(ctx, map[string]string{developerIDKey: base64.StdEncoding.EncodeToString(der)}); err != nil {
			return err
		}
		r.Didf("stored a new private key in the team's Infisical project")
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "Developer ID"}}, key)
	if err != nil {
		return fmt.Errorf("making the certificate request: %w", err)
	}
	// Outlives the run for the upload. It holds the public key only.
	file, err := os.CreateTemp("", "developer-id-*.certSigningRequest")
	if err != nil {
		return fmt.Errorf("writing the certificate request: %w", err)
	}
	if err := errors.Join(pem.Encode(file, &pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), file.Close()); err != nil {
		return fmt.Errorf("writing the certificate request: %w", err)
	}
	r.Notef("Apple lets only the team's Account Holder create this certificate, by hand:")
	r.Notef("1. As the Account Holder, open %s", newCertificate)
	r.Notef("2. Choose Developer ID Application, with the G2 Sub-CA")
	r.Notef("3. Upload the request %s", file.Name())
	r.Notef("4. Run 'appops macos setup' again. It fetches the certificate, so you do not have to download it")
	// Without a browser the address above still does.
	_ = run.OpenURL(ctx, e.Run, newCertificate)
	return nil
}
