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

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/asc"
)

// identity is the team's distribution certificate with its private key.
type identity struct {
	certificateID string
	p12           []byte
	password      string
}

// bundle is one bundle ID, with what the targets signed with it ask of it. An
// app that also ships on tvOS has one bundle ID for two targets.
type bundle struct {
	identifier   string
	capabilities []string
	entitlements []string
	// resource is its ID at Apple, "" when a check found it missing.
	resource string
	// changed is set when the run changed it, which makes its profiles useless:
	// a profile keeps the capabilities its bundle ID had when it was made.
	changed bool
}

// IOS sets up TestFlight distribution for the app and its extensions, on iOS
// and on tvOS: bundle IDs, capabilities, App Groups, the team's distribution
// certificate, App Store provisioning profiles, the app record and the
// TestFlight group, then the secrets a workflow signs and uploads with.
func (e *Env) IOS(ctx context.Context) error {
	cfg := e.Config.IOS
	r := e.Report

	team, err := e.teamSecrets(ctx)
	if err != nil {
		return err
	}
	key := asc.Key{
		ID:       team["ASC_KEY_ID"],
		IssuerID: team["ASC_ISSUER_ID"],
		P8Base64: strings.Join(strings.Fields(team["ASC_KEY_CONTENTS"]), ""),
	}
	if key.ID == "" || key.IssuerID == "" || key.P8Base64 == "" {
		return fmt.Errorf("ASC_KEY_ID, ASC_ISSUER_ID or ASC_KEY_CONTENTS (the .p8 file, base64) is missing at %s of the team's Infisical project", e.Config.Team.Infisical)
	}
	stored, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}

	// Holds the private key and profiles for the length of the run.
	work, err := os.MkdirTemp("", "appops-")
	if err != nil {
		return fmt.Errorf("making a directory for the signing files: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	apple := &asc.Client{Run: e.Run, Key: key, AppleID: e.Config.Team.AppleID, Dir: work}
	targets := e.Config.Targets()
	var bundles []*bundle
	byIdentifier := map[string]*bundle{}
	for _, target := range targets {
		id := byIdentifier[target.BundleID]
		if id == nil {
			id = &bundle{identifier: target.BundleID}
			byIdentifier[target.BundleID] = id
			bundles = append(bundles, id)
		}
		for _, capability := range target.Capabilities {
			if !slices.Contains(id.capabilities, capability) {
				id.capabilities = append(id.capabilities, capability)
			}
		}
		if file := target.Entitlements; file != "" && !slices.Contains(id.entitlements, file) {
			id.entitlements = append(id.entitlements, file)
		}
	}

	r.Section("Bundle IDs")
	for _, id := range bundles {
		id.resource, err = apple.BundleID(ctx, id.identifier)
		switch {
		case err != nil:
			return err
		case id.resource != "":
			r.Foundf("%s", id.identifier)
		case e.Check:
			r.Missingf("%s", id.identifier)
		default:
			name := cfg.Name
			if id.identifier != cfg.BundleID {
				name += " " + id.identifier[strings.LastIndex(id.identifier, ".")+1:]
			}
			if id.resource, err = apple.CreateBundleID(ctx, id.identifier, name); err != nil {
				return err
			}
			r.Didf("registered %s", id.identifier)
		}
	}

	wantsCapabilities := len(cfg.AppGroups) > 0 || slices.ContainsFunc(bundles, func(b *bundle) bool {
		return len(b.entitlements) > 0 || len(b.capabilities) > 0
	})
	if wantsCapabilities && slices.ContainsFunc(bundles, func(b *bundle) bool { return b.resource != "" }) {
		r.Section("Capabilities")
	}
	for _, id := range bundles {
		if id.resource == "" {
			continue
		}
		if err := e.capabilities(ctx, apple, id); err != nil {
			return err
		}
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
	profiles := make([][]byte, len(targets))
	teamID := ""
	for i, target := range targets {
		id := byIdentifier[target.BundleID]
		profileType, what := asc.IOSAppStore, "a profile for "+target.BundleID
		if target.TVOS {
			profileType, what = asc.TVOSAppStore, "a tvOS profile for "+target.BundleID
		}
		if id.resource == "" || signer == nil {
			r.Missingf("%s", what)
			continue
		}
		suffix := signer.certificateID
		if target.TVOS {
			suffix = "tvOS " + suffix
		}
		name := profileName(target.BundleID, suffix)
		existing, err := apple.Profiles(ctx, profileType, name)
		if err != nil {
			return err
		}
		profileID := ""
		for _, profile := range existing {
			if profileID == "" && !id.changed && profile.Usable(e.Now()) {
				profileID = profile.ID
			} else if !e.Check {
				// Expired, invalidated by a capability change, or a duplicate.
				if err := apple.DeleteProfile(ctx, profile.ID); err != nil {
					return err
				}
			}
		}
		created := false
		if profileID == "" {
			if e.Check {
				r.Missingf("%s and this certificate", what)
				continue
			}
			if profileID, err = apple.CreateProfile(ctx, profileType, name, id.resource, signer.certificateID); err != nil {
				return err
			}
			created = true
		}
		path := filepath.Join(work, target.Secret+".mobileprovision")
		if err := apple.DownloadProfile(ctx, profileID, path); err != nil {
			return err
		}
		info, err := apple.InspectProfile(ctx, path)
		if err != nil {
			return err
		}
		if missing := lacking(cfg.AppGroups, info.AppGroups()); len(missing) > 0 {
			if e.Check {
				r.Missingf("%s in the profile of %s", strings.Join(missing, ", "), target.BundleID)
				continue
			}
			// Of no use: the next run makes another.
			if err := apple.DeleteProfile(ctx, profileID); err != nil {
				return err
			}
			return fmt.Errorf("%s does not have the App Group %s: at https://developer.apple.com/account/resources/identifiers/list open that identifier, tick the group under App Groups, then run again",
				target.BundleID, strings.Join(missing, ", "))
		}
		if profiles[i], err = os.ReadFile(path); err != nil {
			return fmt.Errorf("reading the profile of %s: %w", target.BundleID, err)
		}
		if i == 0 {
			teamID = info.TeamID
		}
		if created {
			r.Didf("created %s", name)
		} else {
			r.Foundf("%s", name)
		}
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
		"ASC_KEY_ID":          key.ID,
		"ASC_ISSUER_ID":       key.IssuerID,
		"ASC_PRIVATE_KEY_B64": key.P8Base64,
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
	return nil
}

// capabilities turns on what a bundle ID's entitlements files and capability
// lists ask for.
func (e *Env) capabilities(ctx context.Context, apple *asc.Client, id *bundle) error {
	r := e.Report
	listed := slices.Clone(id.capabilities)
	if len(e.Config.IOS.AppGroups) > 0 && !slices.Contains(listed, "APP_GROUPS") {
		listed = append(listed, "APP_GROUPS")
	}
	if len(listed) > 0 {
		have, err := apple.Capabilities(ctx, id.resource)
		if err != nil {
			return err
		}
		for _, capability := range listed {
			switch {
			case slices.Contains(have, capability):
				r.Foundf("%s on %s", capability, id.identifier)
			case e.Check:
				r.Missingf("%s on %s", capability, id.identifier)
			default:
				if err := apple.AddCapability(ctx, id.resource, capability); err != nil {
					return err
				}
				id.changed = true
				r.Didf("turned on %s for %s", capability, id.identifier)
			}
		}
	}

	// A check names a capability once, though two files may ask for it.
	reported := map[string]bool{}
	for _, file := range id.entitlements {
		path := e.Config.Path(file)
		pending, err := apple.PendingCapabilities(ctx, id.resource, path)
		if err != nil {
			return err
		}
		names := make([]string, len(pending))
		for i, p := range pending {
			names[i] = p.Capability
		}
		switch {
		case len(pending) == 0:
			r.Foundf("what %s asks for on %s", file, id.identifier)
		case e.Check:
			for _, p := range pending {
				if reported[p.Capability] {
					continue
				}
				reported[p.Capability] = true
				if p.Command != "" {
					r.Missingf("%s on %s, which only your Apple Account can turn on: %s", p.Capability, id.identifier, p.Command)
				} else {
					r.Missingf("%s on %s", p.Capability, id.identifier)
				}
			}
		default:
			if err := apple.ApplyCapabilities(ctx, id.resource, path); err != nil {
				return err
			}
			id.changed = true
			r.Didf("turned on %s for %s", strings.Join(names, ", "), id.identifier)
		}
	}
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
	var signer *identity
	for _, held := range []map[string]string{e.team, e.app} {
		p12, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(held["IOS_DISTRIBUTION_P12_B64"]), ""))
		if err != nil || len(p12) == 0 {
			continue
		}
		password := held["IOS_DISTRIBUTION_P12_PASSWORD"]
		_, certificate, _, err := pkcs12.DecodeChain(p12, password)
		if err != nil {
			continue
		}
		content := base64.StdEncoding.EncodeToString(certificate.Raw)
		for _, listed := range onAccount {
			if listed.Content == content && listed.Expires.After(e.Now()) {
				signer = &identity{certificateID: listed.ID, p12: p12, password: password}
			}
		}
		if signer != nil {
			break
		}
	}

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

	encoded := base64.StdEncoding.EncodeToString(signer.p12)
	if e.team["IOS_DISTRIBUTION_P12_B64"] == encoded && e.team["IOS_DISTRIBUTION_P12_PASSWORD"] == signer.password {
		return signer, nil
	}
	if e.Check {
		r.Missingf("the certificate in the team's Infisical project, for the team's other apps")
		return signer, nil
	}
	err = e.setTeam(ctx, map[string]string{"IOS_DISTRIBUTION_P12_B64": encoded, "IOS_DISTRIBUTION_P12_PASSWORD": signer.password})
	if err != nil {
		return nil, err
	}
	r.Didf("stored the certificate in the team's Infisical project")
	return signer, nil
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

// storedProfile inspects a profile as the app's folder holds it.
func storedProfile(ctx context.Context, apple *asc.Client, work, encoded string) (asc.ProfileInfo, bool) {
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(encoded), ""))
	if err != nil || len(data) == 0 {
		return asc.ProfileInfo{}, false
	}
	path := filepath.Join(work, "stored.mobileprovision")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return asc.ProfileInfo{}, false
	}
	info, err := apple.InspectProfile(ctx, path)
	return info, err == nil
}

// profileName names a target's profile after its bundle ID and a suffix that
// holds its certificate, within the 64 characters Apple allows.
func profileName(bundleID, suffix string) string {
	name := bundleID + " " + suffix
	if over := len(name) - 64; over > 0 {
		name = name[over:]
	}
	return name
}

// lacking returns the wanted values that have does not hold.
func lacking(want, have []string) []string {
	var missing []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			missing = append(missing, w)
		}
	}
	return missing
}
