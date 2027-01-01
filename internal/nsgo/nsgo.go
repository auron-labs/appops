// Package nsgo drives the NSGo CLI that a project's module pins, which packages
// and publishes an NSGo app.
package nsgo

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/auron-labs/appops/internal/notary"
	"github.com/auron-labs/appops/internal/run"
)

// Project is an NSGo project, with an nsgo.yaml.
type Project struct {
	Run run.Runner
	Dir string
	// Env and Unset change the environment of the tool.
	Env, Unset []string
}

func (p *Project) run(ctx context.Context, env []string, args ...string) error {
	_, err := p.Run.Run(ctx, run.Cmd{
		Name: "go", Args: append([]string{"tool", "nsgo"}, args...), Dir: p.Dir,
		Env: append(env, p.Env...), Unset: p.Unset, Interactive: true,
	})
	return err
}

// build packages the app for a target into out. NSGo gathers what is for other
// people in the directory releases there.
func (p *Project) build(ctx context.Context, env []string, target, buildNumber, out string, args ...string) error {
	return p.run(ctx, env, append([]string{"build", "-target", target, "-build-number", buildNumber, "-output", out, "-open=false"}, args...)...)
}

// Package builds the app for a target that appops does not sign: web, linux or
// windows.
func (p *Project) Package(ctx context.Context, target, buildNumber, out string) error {
	return p.build(ctx, nil, target, buildNumber, out)
}

// profileFlags are the flags for the profiles of the extensions that NSGo makes,
// by the last part of their bundle ID.
var profileFlags = map[string]string{
	"widgets":  "-widgets-profile",
	"share":    "-share-profile",
	"clip":     "-clip-profile",
	"keyboard": "-keyboard-profile",
}

// PackageIOS builds the .ipa in the empty directory out, signed with the
// keychain's identity and the profiles of the app and its extensions.
func (p *Project) PackageIOS(ctx context.Context, bundleID, buildNumber, identity string, profiles map[string]string, out string) (ipa string, err error) {
	args := []string{"-channel", "store", "-id", bundleID, "-sign", identity}
	for target, profile := range profiles {
		flag := "-profile"
		if target != bundleID {
			name := strings.ToLower(target[strings.LastIndex(target, ".")+1:])
			if flag = profileFlags[name]; flag == "" {
				return "", fmt.Errorf("appops cannot tell which of NSGo's extensions %s is: it knows them by the ends of their default bundle IDs, .widgets, .share, .Clip and .keyboard", target)
			}
		}
		args = append(args, flag, profile)
	}
	if err := p.build(ctx, nil, "ios", buildNumber, out, args...); err != nil {
		return "", err
	}
	return built(out, "*.ipa")
}

// PublishIOS uploads an .ipa to App Store Connect and waits until Apple has
// processed it. NSGo finds the app by the bundle ID in the .ipa.
func (p *Project) PublishIOS(ctx context.Context, ipa, _, keyPath, keyID, issuerID string) error {
	env := []string{"NSGO_APP_STORE_KEY=" + keyPath, "NSGO_APP_STORE_KEY_ID=" + keyID, "NSGO_APP_STORE_ISSUER=" + issuerID}
	return p.run(ctx, env, "publish", "ios", ipa)
}

// PackageAndroid builds the .aab in the empty directory out, signed with the
// upload keystore. The app's native debug symbols are beside it, where
// PublishAndroid takes them from.
func (p *Project) PackageAndroid(ctx context.Context, pkg, buildNumber, keystore, alias, password, out string) (aab string, err error) {
	if err := p.build(ctx, []string{"NSGO_KEYSTORE_PASSWORD=" + password}, "android", buildNumber, out,
		"-channel", "store", "-id", pkg, "-keystore", keystore, "-key-alias", alias); err != nil {
		return "", err
	}
	return built(out, "*.aab")
}

// PublishAndroid releases an .aab to a track of Google Play. NSGo takes the
// package name from the .aab.
func (p *Project) PublishAndroid(ctx context.Context, aab, _, track, serviceAccountPath string) error {
	return p.run(ctx, []string{"NSGO_PLAY_SERVICE_ACCOUNT=" + serviceAccountPath},
		"publish", "-target", "android", "-track", track, aab)
}

// PackageMacOS builds the .dmg in the empty directory out, for Apple silicon and
// Intel, signed with the keychain's identity. NSGo has Apple notarize it.
func (p *Project) PackageMacOS(ctx context.Context, _, buildNumber, identity string, profiles map[string]string, key notary.Key, out string) (file string, err error) {
	if len(profiles) > 0 {
		return "", errors.New("NSGo puts a provisioning profile only in Mac App Store builds, so this app cannot use a capability that needs one: remove bundle_id under [macos]")
	}
	env := []string{"NSGO_NOTARY_KEY=" + key.Path, "NSGO_NOTARY_KEY_ID=" + key.ID, "NSGO_NOTARY_ISSUER=" + key.IssuerID}
	// The empty values are for an nsgo.yaml that skips the Mac installer, or whose
	// channel is an app store or Steam: NSGo then writes no .dmg. Without a channel
	// it takes direct for an app with an update key, and none otherwise.
	if err := p.build(ctx, env, "macos_universal", buildNumber, out, "-installers", "-skip-installers=", "-channel=", "-sign", identity); err != nil {
		return "", err
	}
	return built(out, "*.dmg")
}

func built(out, pattern string) (string, error) {
	file, err := run.Built(filepath.Join(out, "releases", pattern))
	if err != nil {
		return "", fmt.Errorf("%w: appops needs NSGo 0.6.0 or later", err)
	}
	return file, nil
}
