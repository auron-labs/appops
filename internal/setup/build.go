package setup

import (
	"context"
	"crypto/sha1" //nolint:gosec // how macOS names a signing identity
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
	"github.com/auron-labs/appops/internal/keychain"
	"github.com/auron-labs/appops/internal/mygo"
	"github.com/auron-labs/appops/internal/xcode"
)

// distribution starts the names of the secrets that hold the team's distribution
// certificate.
const distribution = "IOS_DISTRIBUTION"

// androidSecrets sign an Android app and release it to Google Play.
var androidSecrets = []string{"ANDROID_KEYSTORE_B64", "ANDROID_KEYSTORE_PASSWORD", "ANDROID_KEY_ALIAS", "PLAY_SERVICE_ACCOUNT_B64"}

// signing is what a build signs and uploads with while its run lasts.
type signing struct {
	work     string
	identity string // SHA-1 of the certificate
	keyPath  string
	keyID    string
	issuerID string
	appID    string // of the App Store Connect record, when the build needs it
	// profiles holds the installed profile of each target, by the name of its
	// secret.
	profiles map[string]string
	// env and unset change the environment of the build tool.
	env, unset []string
}

// Build builds the app for the App Store and uploads it to TestFlight: with
// MyGo, on macOS or Linux, or on macOS with the project under [build], or with
// Xcode for iOS and tvOS.
// The signing files last as long as the run.
func (e *Env) Build(ctx context.Context, buildNumber string) (err error) {
	cfg := e.Config.IOS
	if cfg == nil {
		return fmt.Errorf("%s has no [ios]", config.FileName)
	}
	mygoDir, app, err := e.iosProject()
	if err != nil {
		return err
	}
	platforms := []config.Platform{config.PlatformIOS}
	if tv := e.Config.TVOS; tv != nil {
		if mygoDir != "" {
			return fmt.Errorf("MyGo builds no tvOS app: remove [tvos] from %s, or build both with Xcode", config.FileName)
		}
		if app != nil {
			return fmt.Errorf("appops builds no tvOS app with %s: remove [tvos] from %s, or build both with Xcode", app.tool, config.FileName)
		}
		if tv.Scheme == "" {
			return fmt.Errorf("set scheme under [tvos] in %s to the Xcode scheme of the tvOS app", config.FileName)
		}
		platforms = append(platforms, config.PlatformTVOS)
	}
	if e.OS != "darwin" && (e.OS != "linux" || mygoDir == "") {
		return errors.New("this build needs a Mac with Xcode: only a MyGo project also builds on Linux")
	}
	buildNumber = e.buildNumber(buildNumber)

	var extra []string
	if app != nil && app.tool == "NSH" {
		extra = []string{"ASC_APP_ID"}
	}
	s, cleanup, err := e.prepareSigning(ctx, distribution, platforms, extra...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	s.env = append(s.env, "APPOPS_BUILD_NUMBER="+buildNumber)

	switch {
	case mygoDir != "":
		return e.buildMyGo(ctx, s, mygoDir, buildNumber)
	case app != nil:
		return e.buildIOS(ctx, s, app, buildNumber)
	}
	return e.buildXcode(ctx, s, platforms, buildNumber)
}

// buildNumber is the one the user gave, or else one that is higher than the
// last, on any machine.
func (e *Env) buildNumber(given string) string {
	if given != "" {
		return given
	}
	return strconv.FormatInt(e.Now().Unix()/60, 10)
}

// iosProject is the directory of the MyGo project, or else the project under
// [build], that the iOS app is built from. An Xcode build has neither.
func (e *Env) iosProject() (mygoDir string, app *project, err error) {
	cfg := e.Config.IOS
	switch {
	case cfg.MyGo != "":
		return e.Config.Path(cfg.MyGo), nil, nil
	case cfg.Workspace == "" && cfg.Project == "":
		if e.Config.Build == (config.Build{}) && e.isMyGo() {
			return e.Config.Dir, nil, nil
		}
		if app := e.findProject(); app != nil {
			if app.tool == "Blood" {
				return "", nil, fmt.Errorf("Blood makes a library for iOS, not an app: under [ios] in %s, set project or workspace, and scheme, to the Xcode project that links it", config.FileName)
			}
			return "", app, nil
		}
		return "", nil, fmt.Errorf("say what to build in %s: under [ios], workspace or project with scheme for Xcode, or mygo with the MyGo project's directory; or under [build], nsh or nsgo with that project's directory", config.FileName)
	case cfg.Scheme == "":
		return "", nil, fmt.Errorf("set scheme under [ios] in %s to the Xcode scheme of the app", config.FileName)
	}
	return "", nil, nil
}

// isMyGo reports whether a MyGo project is beside appops.toml.
func (e *Env) isMyGo() bool {
	return e.hasFile("mygo.json") || e.hasFile("mygo.config.ts")
}

func (e *Env) hasFile(name string) bool {
	_, err := os.Stat(e.Config.Path(name))
	return err == nil
}

// signingSecrets returns what looks up the secrets that a platform signs and
// uploads with, all of which are set: in the environment when it has the first
// of them, as in a GitHub Actions job, and in Infisical otherwise. required is
// then the environment that the project says its build needs.
func (e *Env) signingSecrets(ctx context.Context, platform string, needed ...string) (secret func(string) string, required []string, err error) {
	if os.Getenv(needed[0]) != "" {
		if unset := missing(needed, os.Getenv); len(unset) > 0 {
			return nil, nil, fmt.Errorf("%s not set: pass each to the step under env, as NAME: ${{ secrets.NAME }}", strings.Join(unset, ", "))
		}
		return os.Getenv, nil, nil
	}
	stored, err := e.appSecrets(ctx)
	if err != nil {
		return nil, nil, err
	}
	secret = func(name string) string { return stored[name] }
	if unset := missing(needed, secret); len(unset) > 0 {
		return nil, nil, fmt.Errorf("%s missing at %s in Infisical: run 'appops %s setup'", strings.Join(unset, ", "), e.Config.Infisical.Location(), platform)
	}
	return secret, e.requiredEnv(secret), nil
}

// signingNames are the names of every secret that signs or uploads, and of the
// credentials that open the folder they are in. A build tool gets none of them,
// whatever it builds: a job may have them all in its environment.
func (e *Env) signingNames() []string {
	names := []string{
		infisical.ClientIDVariable, infisical.ClientSecretVariable,
		"ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_B64",
		distribution + "_P12_B64", distribution + "_P12_PASSWORD",
		developerID + "_P12_B64", developerID + "_P12_PASSWORD",
	}
	names = append(names, androidSecrets...)
	for _, platform := range []config.Platform{config.PlatformIOS, config.PlatformTVOS, config.PlatformMacOS} {
		for _, target := range e.Config.Targets(platform) {
			names = append(names, target.Secret)
		}
	}
	return names
}

func missing(names []string, secret func(string) string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return secret(name) != "" })
}

// requiredEnv is the environment with the project's required secrets, without
// the ones that are set already.
func (e *Env) requiredEnv(secret func(string) string) []string {
	var env []string
	for _, name := range e.Config.Infisical.Required {
		if value := secret(name); value != "" && os.Getenv(name) == "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// prepareSigning puts the certificate whose secrets start with prefix, the
// platforms' profiles and the API key in place, from the environment or else
// from Infisical: in a keychain and where Xcode reads them on a Mac, and as files
// for MyGo on Linux. cleanup removes them. extra names what else the build needs.
func (e *Env) prepareSigning(ctx context.Context, prefix string, platforms []config.Platform, extra ...string) (s *signing, cleanup func() error, err error) {
	targets := make([]config.Signed, 0, len(platforms))
	for _, platform := range platforms {
		targets = append(targets, e.Config.Targets(platform)...)
	}
	needed := make([]string, 0, 5+len(targets)+len(extra))
	needed = append(needed, prefix+"_P12_B64", prefix+"_P12_PASSWORD", "ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_B64")
	for _, target := range targets {
		needed = append(needed, target.Secret)
	}
	needed = append(needed, extra...)

	secret, required, err := e.signingSecrets(ctx, string(platforms[0]), needed...)
	if err != nil {
		return nil, nil, err
	}

	work, err := os.MkdirTemp("", "appops-build-")
	if err != nil {
		return nil, nil, fmt.Errorf("making a directory for the signing files: %w", err)
	}
	s = &signing{
		work: work, profiles: map[string]string{}, appID: secret("ASC_APP_ID"),
		env: required, unset: e.signingNames(),
	}

	var chain *keychain.Keychain
	var installed []string
	cleanup = func() error {
		var errs []error
		if chain != nil {
			// An interrupted run cleans up too.
			errs = append(errs, chain.Delete(context.WithoutCancel(ctx)))
		}
		for _, path := range installed {
			errs = append(errs, os.Remove(path))
		}
		errs = append(errs, os.RemoveAll(work))
		if err := errors.Join(errs...); err != nil {
			return fmt.Errorf("removing the signing files: %w", err)
		}
		return nil
	}
	fail := func(err error) (*signing, func() error, error) {
		return nil, nil, errors.Join(err, cleanup())
	}

	e.Report.Section("Signing")
	s.keyID, s.issuerID = secret("ASC_KEY_ID"), secret("ASC_ISSUER_ID")
	s.keyPath = filepath.Join(work, "AuthKey_"+s.keyID+".p8")
	if err := writeSecret(s.keyPath, "ASC_PRIVATE_KEY_B64", secret); err != nil {
		return fail(err)
	}
	if e.OS == "linux" {
		// MyGo signs with the files themselves: Linux has no keychain or
		// installed profiles.
		p12 := filepath.Join(work, "certificate.p12")
		if _, err := e.writeCertificate(p12, prefix, secret); err != nil {
			return fail(err)
		}
		s.env = append(s.env, "MYGO_IOS_CERTIFICATE="+p12, "MYGO_IOS_CERTIFICATE_PASSWORD="+secret(prefix+"_P12_PASSWORD"))
		profile := filepath.Join(work, "app.mobileprovision")
		app := targets[0].Secret
		if err := writeSecret(profile, app, secret); err != nil {
			return fail(err)
		}
		s.profiles[app] = profile
		e.Report.Didf("wrote the distribution certificate and the app's profile for MyGo")
		return s, cleanup, nil
	}
	if chain, err = keychain.Create(ctx, e.Run, filepath.Join(work, "signing.keychain-db")); err != nil {
		return fail(err)
	}
	certificate, err := e.installCertificate(ctx, chain, work, prefix, secret)
	if err != nil {
		return fail(err)
	}
	s.identity = fmt.Sprintf("%X", sha1.Sum(certificate.Raw)) //nolint:gosec // as above
	if err := chain.Search(ctx); err != nil {
		return fail(err)
	}
	e.Report.Didf("installed the signing certificate")
	for _, target := range targets {
		// Not the name 'ci install' uses, whose files must outlast this run.
		paths, err := installProfile(target, "appops-build.", secret)
		installed = append(installed, paths...)
		if err != nil {
			return fail(err)
		}
		s.profiles[target.Secret] = paths[len(paths)-1]
		e.Report.Didf("installed the %s profile of %s", target.Platform, target.BundleID)
	}
	return s, cleanup, nil
}

func (e *Env) buildMyGo(ctx context.Context, s *signing, dir, buildNumber string) (err error) {
	project := &mygo.Project{Run: e.Run, Dir: dir, Env: s.env, Unset: s.unset}
	profile := s.profiles[e.Config.IOS.Secret]
	project.Env = append(project.Env, "APPOPS_IOS_PROFILE="+profile)
	if e.Config.IOS.LDFlags != "" {
		flags, err := e.ldflags(s)
		if err != nil {
			return err
		}
		project.Env = append(project.Env, "MYGO_LDFLAGS="+flags)
	}
	restore, err := project.ConfigureIOS(buildNumber, profile)
	if err != nil {
		return err
	}
	what := "iOS build " + buildNumber
	if restore == nil {
		what = "iOS build"
		e.Report.Notef("the build number and provisioning profile are up to mygo.config.ts, which can read them from APPOPS_BUILD_NUMBER and APPOPS_IOS_PROFILE")
	} else {
		defer func() { err = errors.Join(err, restore()) }()
	}

	e.Report.Section(what)
	if err := project.BuildIOS(ctx); err != nil {
		return err
	}
	if err := project.PublishIOS(ctx, s.keyPath, s.keyID, s.issuerID); err != nil {
		return err
	}
	e.Report.Didf("uploaded the %s to TestFlight", what)
	return nil
}

// ldflags fills in ios.ldflags from what the build sees: the environment
// without the signing secrets, and the required secrets. An app built with one
// of them empty would ship broken, so that stops the build.
func (e *Env) ldflags(s *signing) (string, error) {
	var unset []string
	flags := os.Expand(e.Config.IOS.LDFlags, func(name string) string {
		var value string
		if !slices.Contains(s.unset, name) {
			value = os.Getenv(name)
		}
		for _, entry := range s.env {
			if set, ok := strings.CutPrefix(entry, name+"="); ok {
				value = set
			}
		}
		if value == "" {
			unset = append(unset, name)
		}
		return value
	})
	if len(unset) > 0 {
		return "", fmt.Errorf("ios.ldflags in %s uses %s, which the build does not have: list it under infisical.required and run 'appops ios setup', or set it in the environment", config.FileName, strings.Join(unset, ", "))
	}
	return flags, nil
}

// profilePaths is where the profile of each of a platform's targets is, by its
// bundle ID.
func (e *Env) profilePaths(s *signing, platform config.Platform) map[string]string {
	paths := map[string]string{}
	for _, target := range e.Config.Targets(platform) {
		paths[target.BundleID] = s.profiles[target.Secret]
	}
	return paths
}

func (e *Env) buildIOS(ctx context.Context, s *signing, app *project, buildNumber string) error {
	tool := e.openMobile(app, s.env)
	e.Report.Section("iOS build " + buildNumber)
	ipa, err := tool.PackageIOS(ctx, e.Config.IOS.BundleID, buildNumber, s.identity, e.profilePaths(s, config.PlatformIOS), filepath.Join(s.work, "out"))
	if err != nil {
		return err
	}
	if err := tool.PublishIOS(ctx, ipa, s.appID, s.keyPath, s.keyID, s.issuerID); err != nil {
		return err
	}
	e.Report.Didf("uploaded the iOS build %s to TestFlight", buildNumber)
	return nil
}

func (e *Env) buildXcode(ctx context.Context, s *signing, platforms []config.Platform, buildNumber string) error {
	cfg := e.Config.IOS
	project := &xcode.Project{
		Run: e.Run, Dir: e.Config.Dir, Workspace: cfg.Workspace, Xcodeproj: cfg.Project,
		Env: s.env, Unset: s.unset,
	}
	if program := e.Config.Build.Blood.IOS; program != "" {
		e.Report.Section("Blood library")
		if err := e.openBlood(s.env).RunProgram(ctx, e.Config.Path(program)); err != nil {
			return err
		}
	}
	for _, platform := range platforms {
		name, xc, scheme := "iOS", xcode.IOS, cfg.Scheme
		if platform == config.PlatformTVOS {
			name, xc, scheme = "tvOS", xcode.TVOS, e.Config.TVOS.Scheme
		}
		sign := xcode.Signing{Identity: s.identity, Profiles: map[string]string{}}
		for _, target := range e.Config.Targets(platform) {
			profile, err := xcode.ReadProfile(ctx, e.Run, s.profiles[target.Secret], s.work)
			if err != nil {
				return fmt.Errorf("reading the %s profile of %s: %w", platform, target.BundleID, err)
			}
			sign.Profiles[target.BundleID], sign.Team = profile.Name, profile.Team
		}

		dir := filepath.Join(s.work, string(platform))
		xcconfig, options, archive := filepath.Join(dir, "signing.xcconfig"), filepath.Join(dir, "export.plist"), filepath.Join(dir, "app.xcarchive")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("making a directory for the %s build: %w", name, err)
		}
		if err := errors.Join(os.WriteFile(xcconfig, sign.XCConfig(xc), 0o600), os.WriteFile(options, sign.ExportOptions(), 0o600)); err != nil {
			return fmt.Errorf("writing the signing settings of the %s build: %w", name, err)
		}

		e.Report.Section(name + " build " + buildNumber)
		if err := project.Archive(ctx, xc, scheme, xcconfig, buildNumber, archive); err != nil {
			return err
		}
		if err := project.Upload(ctx, archive, options, s.keyPath, s.keyID, s.issuerID); err != nil {
			return err
		}
		e.Report.Didf("uploaded the %s build %s to TestFlight", name, buildNumber)
	}
	return nil
}
