// Package nsh drives the NSH CLI, which packages and publishes an NSH app.
package nsh

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/auron-labs/appops/internal/notary"
	"github.com/auron-labs/appops/internal/run"
)

// Project is an NSH project, with an nsh.json.
type Project struct {
	Run run.Runner
	Dir string
	// Env and Unset change the environment of the tool.
	Env, Unset []string
}

func (p *Project) run(ctx context.Context, env []string, args ...string) error {
	_, err := p.Run.Run(ctx, run.Cmd{
		Name: "nsh", Args: args, Dir: p.Dir,
		Env: append(env, p.Env...), Unset: p.Unset, Interactive: true,
	})
	return err
}

// Package builds the app for a target that appops does not sign: web, linux or
// windows.
func (p *Project) Package(ctx context.Context, target, buildNumber, out string) error {
	return p.run(ctx, nil, "package", "--target", target, "--build", buildNumber, "--out", out)
}

// PackageIOS builds the .ipa in the empty directory out, signed with the
// keychain's identity and the profiles of the app and its extensions.
func (p *Project) PackageIOS(ctx context.Context, bundleID, buildNumber, identity string, profiles map[string]string, out string) (ipa string, err error) {
	args := append(profileArgs(profiles), "--target", "ios", "--id", bundleID, "--build", buildNumber, "--sign", identity, "--out", out)
	if err := p.run(ctx, nil, append([]string{"package"}, args...)...); err != nil {
		return "", err
	}
	return built(out, "*.ipa")
}

// PublishIOS uploads an .ipa to App Store Connect. Without an app ID, NSH takes
// the one in nsh.json.
func (p *Project) PublishIOS(ctx context.Context, ipa, appID, keyPath, keyID, issuerID string) error {
	env := []string{"NSH_APP_STORE_PRIVATE_KEY=" + keyPath, "NSH_APP_STORE_KEY_ID=" + keyID, "NSH_APP_STORE_ISSUER_ID=" + issuerID}
	if appID != "" {
		env = append(env, "NSH_APP_STORE_APP_ID="+appID)
	}
	// Without --no-wait, NSH goes on to edit the App Store version and listing.
	return p.run(ctx, env, "publish", "ios", ipa, "--no-wait")
}

// PackageAndroid builds the .aab in the empty directory out, signed with the
// upload keystore.
func (p *Project) PackageAndroid(ctx context.Context, pkg, buildNumber, keystore, alias, password, out string) (aab string, err error) {
	if err := p.run(ctx, []string{"NSH_KEYSTORE_PASSWORD=" + password},
		"package", "--target", "android", "--format", "aab", "--id", pkg, "--build", buildNumber,
		"--keystore", keystore, "--key-alias", alias, "--out", out); err != nil {
		return "", err
	}
	return built(out, "*.aab")
}

// PublishAndroid releases an .aab to a track of Google Play.
func (p *Project) PublishAndroid(ctx context.Context, aab, pkg, track, serviceAccountPath string) error {
	return p.run(ctx, []string{"NSH_PLAY_CREDENTIALS=" + serviceAccountPath},
		"publish", "android", aab, "--package", pkg, "--track", track)
}

// PackageMacOS builds the app in the empty directory out, for Apple silicon and
// Intel, signed with the keychain's identity and the hardened runtime. NSH leaves
// notarizing to others, so this does it and returns a .zip. An app that needs no
// profile has no bundle ID here, and keeps the one in nsh.json.
func (p *Project) PackageMacOS(ctx context.Context, bundleID, buildNumber, identity string, profiles map[string]string, key notary.Key, out string) (file string, err error) {
	args := append(profileArgs(profiles), "--target", "macos", "--arch", "universal", "--build", buildNumber, "--sign", identity, "--out", out)
	if bundleID != "" {
		args = append(args, "--id", bundleID)
	}
	if err := p.run(ctx, nil, append([]string{"package"}, args...)...); err != nil {
		return "", err
	}
	app, err := built(out, "*.app")
	if err != nil {
		return "", err
	}
	zip := strings.TrimSuffix(app, ".app") + ".zip"
	return zip, notary.Archive(ctx, p.Run, key, app, zip)
}

func profileArgs(profiles map[string]string) []string {
	args := make([]string, 0, 2*len(profiles))
	for _, profile := range slices.Sorted(maps.Values(profiles)) {
		args = append(args, "--profile", profile)
	}
	return args
}

func built(dir, pattern string) (string, error) {
	file, err := run.Built(filepath.Join(dir, pattern))
	if err != nil {
		return "", fmt.Errorf("%w: appops needs NSH 0.10.0 or later", err)
	}
	return file, nil
}
