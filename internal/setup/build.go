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

// signing is what a build signs and uploads with while its run lasts.
type signing struct {
	work     string
	identity string // SHA-1 of the distribution certificate
	keyPath  string
	keyID    string
	issuerID string
	// profiles holds the installed profile of each target, by the name of its
	// secret.
	profiles map[string]string
	// env and unset change the environment of the build tool.
	env, unset []string
}

// Build builds the app for the App Store and uploads it to TestFlight: with
// MyGo, on macOS or Linux, or with Xcode for iOS and tvOS, on macOS. The signing
// files last as long as the run.
func (e *Env) Build(ctx context.Context, buildNumber string) (err error) {
	cfg := e.Config.IOS
	if cfg == nil {
		return fmt.Errorf("%s has no [ios]", config.FileName)
	}
	mygoDir, err := e.mygoDir()
	if err != nil {
		return err
	}
	platforms := []config.Platform{config.PlatformIOS}
	if tv := e.Config.TVOS; tv != nil {
		if mygoDir != "" {
			return fmt.Errorf("MyGo builds no tvOS app: remove [tvos] from %s, or build both with Xcode", config.FileName)
		}
		if tv.Scheme == "" {
			return fmt.Errorf("set scheme under [tvos] in %s to the Xcode scheme of the tvOS app", config.FileName)
		}
		platforms = append(platforms, config.PlatformTVOS)
	}
	if e.OS != "darwin" && (e.OS != "linux" || mygoDir == "") {
		return errors.New("this build needs a Mac with Xcode: only a MyGo project also builds on Linux")
	}
	if buildNumber == "" {
		// Higher than the last one, on any machine.
		buildNumber = strconv.FormatInt(e.Now().Unix()/60, 10)
	}

	s, cleanup, err := e.prepareSigning(ctx, platforms)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	s.env = append(s.env, "APPOPS_BUILD_NUMBER="+buildNumber)

	if mygoDir != "" {
		return e.buildMyGo(ctx, s, mygoDir, buildNumber)
	}
	return e.buildXcode(ctx, s, platforms, buildNumber)
}

// mygoDir is the directory of the MyGo project to build, or "" for an Xcode
// build.
func (e *Env) mygoDir() (string, error) {
	cfg := e.Config.IOS
	switch {
	case cfg.MyGo != "":
		return e.Config.Path(cfg.MyGo), nil
	case cfg.Workspace == "" && cfg.Project == "":
		for _, name := range []string{"mygo.json", "mygo.config.ts"} {
			if _, err := os.Stat(e.Config.Path(name)); err == nil {
				return e.Config.Dir, nil
			}
		}
		return "", fmt.Errorf("say what to build under [ios] in %s: workspace or project with scheme for Xcode, or mygo with the MyGo project's directory", config.FileName)
	case cfg.Scheme == "":
		return "", fmt.Errorf("set scheme under [ios] in %s to the Xcode scheme of the app", config.FileName)
	}
	return "", nil
}

// prepareSigning puts the platforms' certificate, profiles and API key in
// place, from the environment or else from Infisical: in a keychain and where
// Xcode reads them on a Mac, and as files for MyGo on Linux. cleanup removes
// them.
func (e *Env) prepareSigning(ctx context.Context, platforms []config.Platform) (s *signing, cleanup func() error, err error) {
	const prefix = "IOS_DISTRIBUTION"
	cfg := e.Config.IOS
	targets := make([]config.Signed, 0, len(platforms))
	for _, platform := range platforms {
		targets = append(targets, e.Config.Targets(platform)...)
	}
	needed := make([]string, 0, 5+len(targets))
	needed = append(needed, "ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_B64", prefix+"_P12_B64", prefix+"_P12_PASSWORD")
	for _, target := range targets {
		needed = append(needed, target.Secret)
	}

	// The environment of a GitHub Actions job holds them; Infisical does
	// everywhere else.
	secret, fromEnv := os.Getenv, os.Getenv(prefix+"_P12_B64") != ""
	if !fromEnv {
		stored, err := e.appSecrets(ctx)
		if err != nil {
			return nil, nil, err
		}
		secret = func(name string) string { return stored[name] }
	}
	if unset := slices.DeleteFunc(slices.Clone(needed), func(name string) bool { return secret(name) != "" }); len(unset) > 0 {
		if fromEnv {
			return nil, nil, fmt.Errorf("%s not set: pass each to the step under env, as NAME: ${{ secrets.NAME }}", strings.Join(unset, ", "))
		}
		return nil, nil, fmt.Errorf("%s missing at %s in Infisical: run 'appops ios setup'", strings.Join(unset, ", "), e.Config.Infisical.Location())
	}

	work, err := os.MkdirTemp("", "appops-build-")
	if err != nil {
		return nil, nil, fmt.Errorf("making a directory for the signing files: %w", err)
	}
	// The build tool gets the secrets the project says it needs, and none that
	// sign or that open the folder of the ones that do.
	s = &signing{work: work, profiles: map[string]string{}, unset: append(needed, infisical.ClientIDVariable, infisical.ClientSecretVariable)}
	if !fromEnv {
		for _, name := range e.Config.Infisical.Required {
			if value := secret(name); value != "" && os.Getenv(name) == "" {
				s.env = append(s.env, name+"="+value)
			}
		}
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
		if err := writeSecret(profile, cfg.Secret, secret); err != nil {
			return fail(err)
		}
		s.profiles[cfg.Secret] = profile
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
	e.Report.Didf("installed the distribution certificate")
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

func (e *Env) buildXcode(ctx context.Context, s *signing, platforms []config.Platform, buildNumber string) error {
	cfg := e.Config.IOS
	project := &xcode.Project{
		Run: e.Run, Dir: e.Config.Dir, Workspace: cfg.Workspace, Xcodeproj: cfg.Project,
		Env: s.env, Unset: s.unset,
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
