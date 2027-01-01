package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/notary"
)

// BuildAndroid builds the app's bundle, signed with the upload keystore, into
// the output directory and releases it to a track of Google Play. The signing
// files last as long as the run.
func (e *Env) BuildAndroid(ctx context.Context, buildNumber, track, output string) (err error) {
	cfg := e.Config.Android
	if cfg == nil {
		return fmt.Errorf("%s has no [android]", config.FileName)
	}
	project, err := e.project()
	if err != nil {
		return err
	}
	needed := []string{"ANDROID_KEYSTORE_B64", "ANDROID_KEYSTORE_PASSWORD", "ANDROID_KEY_ALIAS", "PLAY_SERVICE_ACCOUNT_B64"}
	secret, required, err := e.signingSecrets(ctx, "android", needed...)
	if err != nil {
		return err
	}
	buildNumber = e.buildNumber(buildNumber)
	project.Env, project.Unset = required, append(project.Unset, needed...)

	work, err := os.MkdirTemp("", "appops-build-")
	if err != nil {
		return fmt.Errorf("making a directory for the signing files: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	keystore, account := filepath.Join(work, "upload.jks"), filepath.Join(work, "play-service-account.json")
	if err := errors.Join(writeSecret(keystore, "ANDROID_KEYSTORE_B64", secret), writeSecret(account, "PLAY_SERVICE_ACCOUNT_B64", secret)); err != nil {
		return err
	}

	e.Report.Section("Android build " + buildNumber)
	aab, err := project.PackageAndroid(ctx, cfg.Package, buildNumber, keystore, secret("ANDROID_KEY_ALIAS"), secret("ANDROID_KEYSTORE_PASSWORD"), filepath.Join(work, "out"))
	if err != nil {
		return err
	}
	// Kept, because Google Play takes an app's first bundle only by hand.
	kept, err := e.keep(aab, output)
	if err != nil {
		return err
	}
	e.Report.Didf("built %s", kept)
	if err := project.PublishAndroid(ctx, kept, cfg.Package, track, account); err != nil {
		return fmt.Errorf("%w\nThe signed bundle is at %s. Upload an app's first one by hand, in Play Console", err, kept)
	}
	e.Report.Didf("released the Android build %s to the %s track", buildNumber, track)
	return nil
}

// BuildMacOS builds the app for people to download, signed with the Developer
// ID and notarized, as a .zip file in the output directory.
func (e *Env) BuildMacOS(ctx context.Context, buildNumber, output string) (err error) {
	cfg := e.Config.MacOS
	if cfg == nil {
		return fmt.Errorf("%s has no [macos]", config.FileName)
	}
	project, err := e.project()
	if err != nil {
		return err
	}
	if e.OS != "darwin" {
		return errors.New("signing and notarizing a Mac app needs a Mac with Xcode")
	}
	buildNumber = e.buildNumber(buildNumber)
	s, cleanup, err := e.prepareSigning(ctx, developerID, []config.Platform{config.PlatformMacOS})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	project.Env, project.Unset = s.env, s.unset

	e.Report.Section("macOS build " + buildNumber)
	app, err := project.PackageMacOS(ctx, cfg.BundleID, buildNumber, s.identity, e.profilePaths(s, config.PlatformMacOS), filepath.Join(s.work, "out"))
	if err != nil {
		return err
	}
	zip := strings.TrimSuffix(app, ".app") + ".zip"
	if err := notary.Archive(ctx, e.Run, notary.Key{Path: s.keyPath, ID: s.keyID, IssuerID: s.issuerID}, app, zip); err != nil {
		return err
	}
	kept, err := e.keep(zip, output)
	if err != nil {
		return err
	}
	e.Report.Didf("built and notarized %s", kept)
	return nil
}

// BuildUnsigned builds the app for a platform that appops has nothing to sign
// for, web, linux or windows, into the output directory.
func (e *Env) BuildUnsigned(ctx context.Context, target, buildNumber, output string) error {
	project, err := e.project()
	if err != nil {
		return err
	}
	// As for signing secrets, the environment and Infisical are never mixed.
	if names := e.Config.Infisical.Required; len(names) > 0 && len(missing(names, os.Getenv)) == len(names) {
		stored, err := e.appSecrets(ctx)
		if err != nil {
			return err
		}
		project.Env = e.requiredEnv(func(name string) string { return stored[name] })
	}
	buildNumber, output = e.buildNumber(buildNumber), e.Config.Path(output)
	e.Report.Section(target + " build " + buildNumber)
	if err := project.Package(ctx, target, buildNumber, output); err != nil {
		return err
	}
	e.Report.Didf("built the %s app in %s", target, output)
	return nil
}

// keep copies a built file to the output directory and returns its path there.
func (e *Env) keep(file, output string) (string, error) {
	dir := e.Config.Path(output)
	path := filepath.Join(dir, filepath.Base(file))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("making the output directory: %w", err)
	}
	from, err := os.Open(file)
	if err != nil {
		return "", fmt.Errorf("reading the build: %w", err)
	}
	defer func() { _ = from.Close() }()
	to, err := os.Create(path)
	if err != nil {
		return "", fmt.Errorf("writing the build: %w", err)
	}
	_, err = io.Copy(to, from)
	if err := errors.Join(err, to.Close()); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	return path, nil
}
