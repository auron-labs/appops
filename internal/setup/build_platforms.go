package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/auron-labs/appops/internal/blood"
	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
	"github.com/auron-labs/appops/internal/notary"
	"github.com/auron-labs/appops/internal/nsgo"
	"github.com/auron-labs/appops/internal/nsh"
)

// buildTool packages an app for the web and the desktop. Profiles are paths by
// the bundle ID of their target.
type buildTool interface {
	// Package builds the app for a target that appops does not sign: web,
	// linux or windows.
	Package(ctx context.Context, target, buildNumber, out string) error
	// PackageMacOS returns the file for people to download, with the app signed
	// and notarized.
	PackageMacOS(ctx context.Context, bundleID, buildNumber, identity string, profiles map[string]string, key notary.Key, out string) (file string, err error)
}

// mobileTool also packages and publishes it for iOS and Android.
type mobileTool interface {
	buildTool
	PackageIOS(ctx context.Context, bundleID, buildNumber, identity string, profiles map[string]string, out string) (ipa string, err error)
	PublishIOS(ctx context.Context, ipa, appID, keyPath, keyID, issuerID string) error
	PackageAndroid(ctx context.Context, pkg, buildNumber, keystore, alias, password, out string) (aab string, err error)
	PublishAndroid(ctx context.Context, aab, pkg, track, serviceAccountPath string) error
}

// project is an app that a buildTool builds.
type project struct {
	tool string
	dir  string
}

// findProject returns the project under [build], or the one beside appops.toml,
// or nil.
func (e *Env) findProject() *project {
	build := e.Config.Build
	switch {
	case build.NSH != "":
		return &project{"NSH", e.Config.Path(build.NSH)}
	case build.NSGo != "":
		return &project{"NSGo", e.Config.Path(build.NSGo)}
	case build.Blood != (config.Blood{}):
		return &project{"Blood", e.Config.Dir}
	case e.hasFile("nsh.json"):
		return &project{"NSH", e.Config.Dir}
	case e.hasFile("nsgo.yaml"):
		return &project{"NSGo", e.Config.Dir}
	}
	return nil
}

// project is the one that every platform except iOS and tvOS is built from.
func (e *Env) project() (*project, error) {
	if app := e.findProject(); app != nil {
		return app, nil
	}
	if e.isMyGo() {
		return nil, errors.New("appops builds only the iOS app of a MyGo project: use 'go tool mygo build' for the others")
	}
	return nil, fmt.Errorf("say what to build in %s: nsh or nsgo under [build], with that project's directory, or a [build.blood]", config.FileName)
}

// open returns the project's tool, which runs with env and without the secrets
// named in unset, or any that open Infisical.
func (e *Env) open(app *project, env, unset []string) buildTool {
	if app.tool == "Blood" {
		return e.openBlood(env, unset)
	}
	return e.openMobile(app, env, unset)
}

func (e *Env) openBlood(env, unset []string) *blood.Project {
	cfg := e.Config.Build.Blood
	p := &blood.Project{
		Run: e.Run, Dir: e.Config.Dir, OS: e.OS, Desktop: cfg.Desktop,
		Env: env, Unset: append(unset, infisical.ClientIDVariable, infisical.ClientSecretVariable),
	}
	if cfg.Web != "" {
		p.Web = e.Config.Path(cfg.Web)
	}
	if mac := e.Config.MacOS; mac != nil {
		p.Mac = blood.MacApp{Name: mac.Name, BundleID: mac.BundleID}
		if e.Config.IOS != nil {
			p.Mac.BundleID = cmp.Or(mac.BundleID, e.Config.IOS.BundleID)
		}
		if mac.Entitlements != "" {
			p.Mac.Entitlements = e.Config.Path(mac.Entitlements)
		}
		if cfg.Icon != "" {
			p.Mac.Icon = e.Config.Path(cfg.Icon)
		}
	}
	return p
}

// openMobile is open for a project of any tool but Blood.
func (e *Env) openMobile(app *project, env, unset []string) mobileTool {
	unset = append(unset, infisical.ClientIDVariable, infisical.ClientSecretVariable)
	if app.tool == "NSGo" {
		return &nsgo.Project{Run: e.Run, Dir: app.dir, Env: env, Unset: unset}
	}
	return &nsh.Project{Run: e.Run, Dir: app.dir, Env: env, Unset: unset}
}

// BuildAndroid builds the app's bundle, signed with the upload keystore, into
// the output directory and releases it to a track of Google Play. The signing
// files last as long as the run.
func (e *Env) BuildAndroid(ctx context.Context, buildNumber, track, output string) (err error) {
	cfg := e.Config.Android
	if cfg == nil {
		return fmt.Errorf("%s has no [android]", config.FileName)
	}
	app, err := e.project()
	if err != nil {
		return err
	}
	if app.tool == "Blood" {
		return errors.New("Blood makes no Android app, only an executable or a library: build the bundle with Gradle, and sign it with the secrets that 'appops android setup' stored")
	}
	needed := []string{"ANDROID_KEYSTORE_B64", "ANDROID_KEYSTORE_PASSWORD", "ANDROID_KEY_ALIAS", "PLAY_SERVICE_ACCOUNT_B64"}
	secret, required, err := e.signingSecrets(ctx, "android", needed...)
	if err != nil {
		return err
	}
	buildNumber = e.buildNumber(buildNumber)
	tool := e.openMobile(app, required, needed)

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
	aab, err := tool.PackageAndroid(ctx, cfg.Package, buildNumber, keystore, secret("ANDROID_KEY_ALIAS"), secret("ANDROID_KEYSTORE_PASSWORD"), filepath.Join(work, "out"))
	if err != nil {
		return err
	}
	// Kept, because Google Play takes an app's first bundle only by hand.
	kept, err := e.keep(aab, output)
	if err != nil {
		return err
	}
	e.Report.Didf("built %s", kept)
	if err := tool.PublishAndroid(ctx, aab, cfg.Package, track, account); err != nil {
		return fmt.Errorf("%w\nThe signed bundle is at %s. Upload an app's first one by hand, in Play Console", err, kept)
	}
	e.Report.Didf("released the Android build %s to the %s track", buildNumber, track)
	return nil
}

// BuildMacOS builds the app for people to download, signed with the Developer
// ID and notarized, as a .zip or .dmg file in the output directory.
func (e *Env) BuildMacOS(ctx context.Context, buildNumber, output string) (err error) {
	cfg := e.Config.MacOS
	if cfg == nil {
		return fmt.Errorf("%s has no [macos]", config.FileName)
	}
	app, err := e.project()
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

	e.Report.Section("macOS build " + buildNumber)
	key := notary.Key{Path: s.keyPath, ID: s.keyID, IssuerID: s.issuerID}
	file, err := e.open(app, s.env, s.unset).PackageMacOS(ctx, cfg.BundleID, buildNumber, s.identity, e.profilePaths(s, config.PlatformMacOS), key, filepath.Join(s.work, "out"))
	if err != nil {
		return err
	}
	kept, err := e.keep(file, output)
	if err != nil {
		return err
	}
	e.Report.Didf("built and notarized %s", kept)
	return nil
}

// BuildUnsigned builds the app for a platform that appops has nothing to sign
// for, web, linux or windows, into the output directory.
func (e *Env) BuildUnsigned(ctx context.Context, target, buildNumber, output string) error {
	app, err := e.project()
	if err != nil {
		return err
	}
	var env []string
	// As for signing secrets, the environment and Infisical are never mixed.
	if names := e.Config.Infisical.Required; len(names) > 0 && len(missing(names, os.Getenv)) == len(names) {
		stored, err := e.appSecrets(ctx)
		if err != nil {
			return err
		}
		env = e.requiredEnv(func(name string) string { return stored[name] })
	}
	buildNumber, output = e.buildNumber(buildNumber), e.Config.Path(output)
	e.Report.Section(target + " build " + buildNumber)
	if err := e.open(app, env, nil).Package(ctx, target, buildNumber, output); err != nil {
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
