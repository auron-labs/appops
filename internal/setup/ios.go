package setup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/auron-labs/appops/internal/asc"
	"github.com/auron-labs/appops/internal/config"
)

// IOS sets up TestFlight distribution for the app and its extensions, on iOS
// and on tvOS: bundle IDs, capabilities, App Groups, the team's distribution
// certificate, App Store provisioning profiles, the app record and the
// TestFlight group, then the secrets a workflow signs and uploads with.
func (e *Env) IOS(ctx context.Context) error {
	cfg := e.Config.IOS
	r := e.Report

	apple, work, cleanup, err := e.appleClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	stored, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}

	targets := slices.Concat(e.Config.Targets(config.PlatformIOS), e.Config.Targets(config.PlatformTVOS))
	var shared []string
	if len(cfg.AppGroups) > 0 {
		shared = []string{"APP_GROUPS"}
	}
	bundles := bundlesOf(targets, shared...)
	r.Section("Bundle IDs")
	if err := e.bundleIDs(ctx, apple, bundles, cfg.Name, "IOS"); err != nil {
		return err
	}

	if len(cfg.AppGroups) > 0 {
		r.Section("App Groups")
		groups := strings.Join(cfg.AppGroups, ", ")
		granted := true
		for _, target := range targets {
			info, ok := storedProfile(ctx, apple, work, stored[target.Secret])
			if !ok || len(lacking(cfg.AppGroups, info.AppGroups())) > 0 {
				granted = false
			}
		}
		switch {
		case granted:
			r.Foundf("%s on every target", groups)
		case e.Check:
			r.Missingf("%s on every target, as far as the stored profiles show", groups)
		default:
			if err := e.assignAppGroups(ctx, apple, bundles); err != nil {
				return err
			}
		}
	}

	r.Section("Distribution certificate")
	signer, err := e.certificate(ctx, apple, work)
	if err != nil {
		return err
	}

	r.Section("App Store provisioning profiles")
	profiles, teamID, err := e.profiles(ctx, apple, work, targets, bundles, signer, cfg.AppGroups)
	if err != nil {
		return err
	}

	r.Section("App record")
	appID, err := apple.App(ctx, cfg.BundleID)
	switch {
	case err != nil:
		return err
	case appID != "":
		r.Foundf("app %s", appID)
	case e.Check:
		r.Missingf("an app record for %s", cfg.BundleID)
	default:
		if err := apple.WebLogin(ctx, "there is no app record for "+cfg.BundleID); err != nil {
			return err
		}
		if err := apple.CreateApp(ctx, cfg.Name, cfg.BundleID, cfg.SKU); err != nil {
			return err
		}
		appID, err = e.poll(ctx, func() (string, error) { return apple.App(ctx, cfg.BundleID) })
		if err != nil {
			return err
		}
		if appID == "" {
			return errors.New("the app record is created, but App Store Connect does not list it yet: run again in a few minutes")
		}
		r.Didf("created app %s as %q", appID, cfg.Name)
	}

	if e.Config.TVOS != nil {
		// Only a check gets here without an app record.
		has := false
		if appID != "" {
			if has, err = apple.HasTVOS(ctx, appID); err != nil {
				return err
			}
		}
		switch {
		case has:
			r.Foundf("the tvOS platform")
		case e.Check:
			r.Missingf("the tvOS platform on the app record")
		default:
			if err := apple.AddTVOS(ctx, appID); err != nil {
				return err
			}
			r.Didf("added the tvOS platform")
		}
	}

	r.Section("TestFlight")
	if appID == "" {
		r.Missingf("the %s group", cfg.TestFlightGroup)
	} else if err := e.testFlight(ctx, apple, appID); err != nil {
		return err
	}

	want := map[string]string{
		"ASC_KEY_ID":          apple.Key.ID,
		"ASC_ISSUER_ID":       apple.Key.IssuerID,
		"ASC_PRIVATE_KEY_B64": apple.Key.P8Base64,
		"ASC_APP_ID":          appID,
		"APPLE_TEAM_ID":       teamID,
		"IOS_BUNDLE_ID":       cfg.BundleID,
	}
	if signer != nil {
		want["IOS_DISTRIBUTION_P12_B64"] = base64.StdEncoding.EncodeToString(signer.p12)
		want["IOS_DISTRIBUTION_P12_PASSWORD"] = signer.password
	} else {
		want["IOS_DISTRIBUTION_P12_B64"], want["IOS_DISTRIBUTION_P12_PASSWORD"] = "", ""
	}
	for i, target := range targets {
		want[target.Secret] = ""
		if profiles[i] != nil {
			want[target.Secret] = base64.StdEncoding.EncodeToString(profiles[i])
		}
	}
	e.want(want)
	e.noteStaleProfiles(bundles, e.Config.Targets(config.PlatformMacOS), "appops macos setup")
	return nil
}

// assignAppGroups registers the App Groups and gives them to every bundle ID,
// marking the ones it changed.
func (e *Env) assignAppGroups(ctx context.Context, apple *asc.Client, bundles []*bundle) error {
	cfg := e.Config.IOS
	r := e.Report
	if err := apple.WebLogin(ctx, "the App Groups have to be set up"); err != nil {
		return err
	}
	for _, group := range cfg.AppGroups {
		id, err := apple.AppGroup(ctx, group)
		if err != nil {
			// The portal sometimes refuses the listing. The profiles made
			// next show whether the group is already on the identifiers.
			r.Notef("could not look up %s (%v)", group, err)
			return nil
		}
		if id == "" {
			if err := apple.CreateAppGroup(ctx, group, cfg.Name); err != nil {
				return err
			}
			if id, err = e.poll(ctx, func() (string, error) { return apple.AppGroup(ctx, group) }); err != nil {
				return err
			}
			if id == "" {
				return fmt.Errorf("%s is registered, but the developer portal does not list it yet: run again in a few minutes", group)
			}
			r.Didf("registered %s", group)
		}
		for _, b := range bundles {
			assigned, err := apple.AssignAppGroup(ctx, id, b.resource)
			if err != nil {
				return err
			}
			b.changed = b.changed || assigned
		}
		r.Didf("assigned %s to every target", group)
	}
	return nil
}

// certificate finds the team's distribution certificate: the copy in the
// team's Infisical project, then the one the app already stores. It is reused
// only while the account still lists it and it has not expired. Otherwise a
// run creates one. A check that finds none returns nil.
func (e *Env) certificate(ctx context.Context, apple *asc.Client, work string) (*identity, error) {
	r := e.Report
	onAccount, err := apple.DistributionCertificates(ctx)
	if err != nil {
		return nil, err
	}
	signer := e.storedIdentity(onAccount, "IOS_DISTRIBUTION")
	switch {
	case signer != nil:
		r.Foundf("certificate %s", signer.certificateID)
	case e.Check:
		r.Missingf("a distribution certificate whose private key is in Infisical")
		return nil, nil
	default:
		// Never a certificate that is only on the account: its private key
		// lives where it was created.
		if signer, err = createIdentity(ctx, apple, work); err != nil {
			return nil, err
		}
		r.Didf("created certificate %s", signer.certificateID)
		r.Notef("apps set up with an earlier certificate keep it until 'appops ios setup' runs in each")
	}
	return signer, e.shareIdentity(ctx, signer, "IOS_DISTRIBUTION")
}

func createIdentity(ctx context.Context, apple *asc.Client, work string) (*identity, error) {
	keyPath := filepath.Join(work, "distribution.key")
	certPath := filepath.Join(work, "distribution.cer")
	passwordPath := filepath.Join(work, "distribution.password")
	p12Path := filepath.Join(work, "distribution.p12")

	certificate, err := apple.CreateDistributionCertificate(ctx, keyPath, filepath.Join(work, "distribution.csr"))
	if err != nil {
		return nil, err
	}
	der, err := base64.StdEncoding.DecodeString(certificate.Content)
	if err != nil {
		return nil, fmt.Errorf("the new certificate is not base64: %w", err)
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("generating the certificate password: %w", err)
	}
	password := hex.EncodeToString(random)
	if err := os.WriteFile(certPath, der, 0o600); err != nil {
		return nil, fmt.Errorf("writing the new certificate: %w", err)
	}
	if err := os.WriteFile(passwordPath, []byte(password), 0o600); err != nil {
		return nil, fmt.Errorf("writing the certificate password: %w", err)
	}
	if err := apple.ExportP12(ctx, certPath, keyPath, passwordPath, p12Path); err != nil {
		return nil, err
	}
	p12, err := os.ReadFile(p12Path)
	if err != nil {
		return nil, fmt.Errorf("reading the exported certificate: %w", err)
	}
	return &identity{certificateID: certificate.ID, p12: p12, password: password}, nil
}

func (e *Env) testFlight(ctx context.Context, apple *asc.Client, appID string) error {
	cfg := e.Config.IOS
	r := e.Report
	has, err := apple.HasInternalGroup(ctx, appID, cfg.TestFlightGroup)
	switch {
	case err != nil:
		return err
	case has:
		r.Foundf("the %s group", cfg.TestFlightGroup)
	case e.Check:
		r.Missingf("the %s group", cfg.TestFlightGroup)
	default:
		if err := apple.CreateInternalGroup(ctx, appID, cfg.TestFlightGroup); err != nil {
			return err
		}
		r.Didf("created the %s group", cfg.TestFlightGroup)
	}

	for _, email := range e.Config.Team.Testers {
		if e.Check {
			is, err := apple.IsTester(ctx, appID, email)
			if err != nil {
				return err
			}
			if is {
				r.Foundf("%s as a tester", email)
			} else {
				r.Missingf("%s as a tester", email)
			}
			continue
		}
		// Internal groups take only App Store Connect users with access to
		// the app, so one refused tester should not stop the run.
		if err := apple.AddTester(ctx, appID, email, cfg.TestFlightGroup); err != nil {
			r.Missingf("%s in the %s group: %v", email, cfg.TestFlightGroup, err)
		} else {
			r.Foundf("%s in the %s group", email, cfg.TestFlightGroup)
		}
	}
	return nil
}
