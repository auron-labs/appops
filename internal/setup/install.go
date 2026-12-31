package setup

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/keychain"
)

// notaryProfile is the name notarytool knows the installed API key by.
const notaryProfile = "notary"

// Install puts what the platforms sign and upload with in place on a GitHub
// Actions runner, from the secrets in the environment, and hands their paths to
// the job as outputs of the step. It reaches neither Infisical nor the stores.
func (e *Env) Install(ctx context.Context, platforms []string) error {
	temp, outputFile := os.Getenv("RUNNER_TEMP"), os.Getenv("GITHUB_OUTPUT")
	if temp == "" || outputFile == "" {
		// Elsewhere it would change the keychains of somebody's own Mac.
		return errors.New("RUNNER_TEMP or GITHUB_OUTPUT is not set: this command installs signing files on a GitHub Actions runner")
	}

	var needed, certificates []string
	var targets []config.Signed
	for _, platform := range platforms {
		prefix := "IOS_DISTRIBUTION"
		switch platform {
		case "android":
			if e.Config.Android == nil {
				return fmt.Errorf("%s has no [android]", config.FileName)
			}
			needed = append(needed, "ANDROID_KEYSTORE_B64")
			continue
		case "macos":
			if e.Config.MacOS == nil {
				return fmt.Errorf("%s has no [macos]", config.FileName)
			}
			prefix = developerID
			needed = append(needed, "ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_B64")
		default:
			if len(e.Config.Targets(config.Platform(platform))) == 0 {
				return fmt.Errorf("%s has no [%s]", config.FileName, platform)
			}
		}
		if !slices.Contains(certificates, prefix) {
			certificates = append(certificates, prefix)
			needed = append(needed, prefix+"_P12_B64", prefix+"_P12_PASSWORD")
		}
		for _, target := range e.Config.Targets(config.Platform(platform)) {
			targets = append(targets, target)
			needed = append(needed, target.Secret)
		}
	}
	// Optional, because a job may only build. Its file is named after its ID.
	hasKey := len(certificates) > 0 && os.Getenv("ASC_PRIVATE_KEY_B64") != ""
	if hasKey && !slices.Contains(needed, "ASC_KEY_ID") {
		needed = append(needed, "ASC_KEY_ID")
	}
	// A secret that the repository does not have is empty, not absent.
	if unset := slices.DeleteFunc(needed, func(name string) bool { return os.Getenv(name) != "" }); len(unset) > 0 {
		return fmt.Errorf("%s not set: pass each to this step under env, as NAME: ${{ secrets.NAME }}. 'appops check' shows whether the repository should have them", strings.Join(unset, ", "))
	}

	dir := filepath.Join(temp, "appops-signing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("making a directory for the signing files: %w", err)
	}
	outputs := map[string]string{}

	keyPath := ""
	if hasKey {
		e.Report.Section("App Store Connect API key")
		// altool finds a key by this name.
		keyPath = filepath.Join(dir, "AuthKey_"+os.Getenv("ASC_KEY_ID")+".p8")
		if err := writeSecret(keyPath, "ASC_PRIVATE_KEY_B64", os.Getenv); err != nil {
			return err
		}
		outputs["asc-key"] = keyPath
		e.Report.Didf("installed the API key")
	}
	if len(certificates) > 0 {
		if err := e.installCertificates(ctx, dir, certificates, keyPath, outputs); err != nil {
			return err
		}
	}
	if len(targets) > 0 {
		if err := e.installProfiles(targets, outputs); err != nil {
			return err
		}
	}
	if slices.Contains(platforms, "android") {
		e.Report.Section("Google Play")
		outputs["keystore"] = filepath.Join(dir, "upload.jks")
		if err := writeSecret(outputs["keystore"], "ANDROID_KEYSTORE_B64", os.Getenv); err != nil {
			return err
		}
		e.Report.Didf("installed the upload keystore")
		// A job that only builds has no use for it.
		if os.Getenv("PLAY_SERVICE_ACCOUNT_B64") != "" {
			outputs["play-service-account"] = filepath.Join(dir, "play-service-account.json")
			if err := writeSecret(outputs["play-service-account"], "PLAY_SERVICE_ACCOUNT_B64", os.Getenv); err != nil {
				return err
			}
			e.Report.Didf("installed the service account's key")
		}
	}

	file, err := os.OpenFile(outputFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("writing the outputs of the step: %w", err)
	}
	var lines strings.Builder
	for _, name := range slices.Sorted(maps.Keys(outputs)) {
		fmt.Fprintf(&lines, "%s=%s\n", name, outputs[name])
	}
	_, err = file.WriteString(lines.String())
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("writing the outputs of the step: %w", err)
	}
	return nil
}

// installCertificates puts the certificates whose secrets start with the
// prefixes in a new keychain that signing tools search. The keychain also gets
// the notary credentials when one of them is a Developer ID.
func (e *Env) installCertificates(ctx context.Context, dir string, prefixes []string, keyPath string, outputs map[string]string) error {
	r := e.Report
	r.Section("Keychain")
	chain, err := keychain.Create(ctx, e.Run, filepath.Join(dir, "signing.keychain-db"))
	if err != nil {
		return err
	}
	outputs["keychain"] = chain.Path
	for _, prefix := range prefixes {
		certificate, err := e.installCertificate(ctx, chain, dir, prefix, os.Getenv)
		if err != nil {
			return err
		}
		if prefix != developerID {
			outputs["distribution-identity"] = certificate.Subject.CommonName
			r.Didf("installed the distribution certificate")
			continue
		}
		outputs["developer-id-identity"] = certificate.Subject.CommonName
		r.Didf("installed the Developer ID certificate")
		if err := chain.StoreNotaryKey(ctx, notaryProfile, keyPath, os.Getenv("ASC_KEY_ID"), os.Getenv("ASC_ISSUER_ID")); err != nil {
			return err
		}
		outputs["notary-profile"] = notaryProfile
		r.Didf("stored the notary credentials as %q", notaryProfile)
	}
	return chain.Search(ctx)
}

// installCertificate imports into the keychain the certificate that secret
// returns under the names starting with prefix.
func (e *Env) installCertificate(ctx context.Context, chain *keychain.Keychain, dir, prefix string, secret func(string) string) (*x509.Certificate, error) {
	path := filepath.Join(dir, "certificate.p12")
	defer func() { _ = os.Remove(path) }()
	certificate, err := e.writeCertificate(path, prefix, secret)
	if err != nil {
		return nil, err
	}
	if err := chain.ImportIdentity(ctx, path, secret(prefix+"_P12_PASSWORD")); err != nil {
		return nil, err
	}

	// codesign needs the whole chain, and not every Mac has Apple's newer
	// intermediate certificates.
	if len(certificate.IssuingCertificateURL) > 0 {
		issuer, err := e.fetchIssuer(ctx, certificate)
		if err != nil {
			e.Report.Notef("could not fetch the certificate's issuer, so signing works only if this Mac has it (%v)", err)
			return certificate, nil
		}
		issuerPath := filepath.Join(dir, "issuer.cer")
		if err := os.WriteFile(issuerPath, issuer.Raw, 0o600); err != nil {
			return nil, fmt.Errorf("writing the certificate's issuer: %w", err)
		}
		if err := chain.ImportCertificate(ctx, issuerPath); err != nil {
			return nil, err
		}
	}
	return certificate, nil
}

// writeCertificate writes to path the PKCS#12 file that secret returns under
// the names starting with prefix, and returns its certificate, which has not
// expired.
func (e *Env) writeCertificate(path, prefix string, secret func(string) string) (*x509.Certificate, error) {
	if err := writeSecret(path, prefix+"_P12_B64", secret); err != nil {
		return nil, err
	}
	p12, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s_P12_B64: %w", prefix, err)
	}
	_, certificate, _, err := pkcs12.DecodeChain(p12, secret(prefix+"_P12_PASSWORD"))
	if err != nil {
		return nil, fmt.Errorf("%s_P12_B64 does not open with %s_P12_PASSWORD: %w", prefix, prefix, err)
	}
	if !certificate.NotAfter.After(e.Now()) {
		return nil, fmt.Errorf("the certificate in %s_P12_B64 expired on %s: run 'appops check' to see what to renew", prefix, certificate.NotAfter.Format("2 January 2006"))
	}
	return certificate, nil
}

// fetchIssuer downloads the certificate that signed this one from the address
// it names.
func (e *Env) fetchIssuer(ctx context.Context, certificate *x509.Certificate) (*x509.Certificate, error) {
	address := certificate.IssuingCertificateURL[0]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil) //nolint:gosec // Apple wrote the address into the app's own certificate
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	resp, err := e.HTTP.Do(req) //nolint:gosec // as above
	if err != nil {
		return nil, fmt.Errorf("downloading it: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", address, resp.Status)
	}
	der, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	issuer, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	// The address is plain HTTP.
	if err := certificate.CheckSignatureFrom(issuer); err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	return issuer, nil
}

// installProfiles puts the targets' provisioning profiles where build tools
// look for them.
func (e *Env) installProfiles(targets []config.Signed, outputs map[string]string) error {
	e.Report.Section("Provisioning profiles")
	seen := map[config.Platform]bool{}
	for _, target := range targets {
		paths, err := installProfile(target, "", os.Getenv)
		if err != nil {
			return err
		}
		if !seen[target.Platform] {
			seen[target.Platform] = true
			outputs[string(target.Platform)+"-profile"] = paths[len(paths)-1]
		}
		e.Report.Didf("installed the %s profile of %s", target.Platform, target.BundleID)
	}
	return nil
}

// installProfile writes a target's profile, in a file named after prefix and
// the target, to each directory that a version of Xcode reads, and returns the
// files.
func installProfile(target config.Signed, prefix string, secret func(string) string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("finding the home directory: %w", err)
	}
	name := prefix + target.BundleID + "." + string(target.Platform) + profileKinds[target.Platform].extension
	var paths []string
	// Xcode 16 moved the directory, and older tools read only the first.
	for _, parent := range []string{"MobileDevice", "Developer/Xcode/UserData"} {
		dir := filepath.Join(home, "Library", parent, "Provisioning Profiles")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return paths, fmt.Errorf("making the directory for provisioning profiles: %w", err)
		}
		path := filepath.Join(dir, name)
		if err := writeSecret(path, target.Secret, secret); err != nil {
			return paths, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// writeSecret decodes the base64 secret called name into a file that only the
// user can read.
func writeSecret(path, name string, secret func(string) string) error {
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(secret(name)), ""))
	if err != nil {
		return fmt.Errorf("%s is not base64", name)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("writing the file of %s: %w", name, err)
	}
	return nil
}
