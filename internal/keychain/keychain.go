// Package keychain drives the macOS tools that hold signing certificates and
// notary credentials.
package keychain

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/auron-labs/appops/internal/run"
)

// Keychain is an unlocked keychain that codesign can use without a prompt.
type Keychain struct {
	Path string

	run      run.Runner
	password string
}

// Create makes an empty keychain at path, in place of one that an earlier job
// left there, and keeps it unlocked for six hours, the longest a job of a
// GitHub-hosted runner takes.
func Create(ctx context.Context, r run.Runner, path string) (*Keychain, error) {
	k := &Keychain{Path: path, run: r, password: rand.Text()}
	if _, err := os.Stat(path); err == nil {
		if err := k.security(ctx, "delete-keychain", path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("looking for an earlier keychain: %w", err)
	}
	if err := k.security(ctx, "create-keychain", "-p", k.password, path); err != nil {
		return nil, fmt.Errorf("signing for Apple platforms needs a Mac: %w", err)
	}
	if err := k.security(ctx, "set-keychain-settings", "-lut", "21600", path); err != nil {
		return nil, err
	}
	return k, k.security(ctx, "unlock-keychain", "-p", k.password, path)
}

func (k *Keychain) security(ctx context.Context, args ...string) error {
	_, err := k.run.Run(ctx, run.Cmd{Name: "security", Args: args})
	return err
}

// Delete removes the keychain, which also takes it off the search list.
func (k *Keychain) Delete(ctx context.Context) error {
	return k.security(ctx, "delete-keychain", k.Path)
}

// ImportIdentity adds a PKCS#12 file with a certificate and its private key.
func (k *Keychain) ImportIdentity(ctx context.Context, p12Path, password string) error {
	if err := k.security(ctx, "import", p12Path, "-k", k.Path, "-f", "pkcs12", "-P", password, "-T", "/usr/bin/codesign"); err != nil {
		return err
	}
	// Without this, codesign asks on the screen before it uses the key.
	return k.security(ctx, "set-key-partition-list", "-S", "apple-tool:,apple:", "-s", "-k", k.password, k.Path)
}

// ImportCertificate adds a certificate without a key, such as an issuer. A
// PKCS#12 file can carry its issuer, so the keychain may hold it already.
func (k *Keychain) ImportCertificate(ctx context.Context, path string) error {
	err := k.security(ctx, "import", path, "-k", k.Path)
	var failed *run.Error
	if errors.As(err, &failed) && strings.Contains(failed.Stderr, "already exists in the keychain") {
		return nil
	}
	return err
}

// Search puts the keychain first among the ones that signing tools search.
func (k *Keychain) Search(ctx context.Context) error {
	out, err := k.run.Run(ctx, run.Cmd{Name: "security", Args: []string{"list-keychains", "-d", "user"}})
	if err != nil {
		return err
	}
	args := []string{"list-keychains", "-d", "user", "-s", k.Path}
	for line := range strings.Lines(string(out)) {
		if path := strings.Trim(strings.TrimSpace(line), `"`); path != "" && path != k.Path {
			args = append(args, path)
		}
	}
	return k.security(ctx, args...)
}

// StoreNotaryKey keeps an App Store Connect API key in the keychain as a
// notarytool profile. Apple checks the key first.
func (k *Keychain) StoreNotaryKey(ctx context.Context, profile, keyPath, keyID, issuerID string) error {
	_, err := k.run.Run(ctx, run.Cmd{Name: "xcrun", Args: []string{
		"notarytool", "store-credentials", profile, "--key", keyPath, "--key-id", keyID, "--issuer", issuerID, "--keychain", k.Path,
	}})
	return err
}
