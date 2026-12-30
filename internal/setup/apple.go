package setup

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/asc"
	"github.com/auron-labs/appops/internal/config"
)

// identity is one of the team's signing certificates with its private key.
type identity struct {
	certificateID string
	p12           []byte
	password      string
}

// appleClient returns a client for the team's API key and a private directory
// for the run's signing files, which cleanup removes.
func (e *Env) appleClient(ctx context.Context) (apple *asc.Client, work string, cleanup func(), err error) {
	team, err := e.teamSecrets(ctx)
	if err != nil {
		return nil, "", nil, err
	}
	key := asc.Key{
		ID:       team["ASC_KEY_ID"],
		IssuerID: team["ASC_ISSUER_ID"],
		P8Base64: strings.Join(strings.Fields(team["ASC_KEY_CONTENTS"]), ""),
	}
	if key.ID == "" || key.IssuerID == "" || key.P8Base64 == "" {
		return nil, "", nil, fmt.Errorf("ASC_KEY_ID, ASC_ISSUER_ID or ASC_KEY_CONTENTS (the .p8 file, base64) is missing at %s of the team's Infisical project", e.Config.Team.Infisical)
	}
	work, err = os.MkdirTemp("", "appops-")
	if err != nil {
		return nil, "", nil, fmt.Errorf("making a directory for the signing files: %w", err)
	}
	apple = &asc.Client{Run: e.Run, Key: key, AppleID: e.Config.Team.AppleID, Dir: work}
	return apple, work, func() { _ = os.RemoveAll(work) }, nil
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

// bundlesOf lists the bundle IDs of targets, each once and with what all of its
// targets ask for, and the capabilities that every one of them shares.
func bundlesOf(targets []config.Signed, shared ...string) []*bundle {
	var bundles []*bundle
	for _, target := range targets {
		id := findBundle(bundles, target.BundleID)
		if id == nil {
			id = &bundle{identifier: target.BundleID}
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
	for _, id := range bundles {
		id.capabilities = append(id.capabilities, lacking(shared, id.capabilities)...)
	}
	return bundles
}

func findBundle(bundles []*bundle, identifier string) *bundle {
	for _, id := range bundles {
		if id.identifier == identifier {
			return id
		}
	}
	return nil
}

// bundleIDs registers the bundle IDs, the app's first, under the app's name and
// turns on their capabilities.
func (e *Env) bundleIDs(ctx context.Context, apple *asc.Client, bundles []*bundle, appName, platform string) error {
	r := e.Report
	registered, wantsCapabilities := false, false
	for i, id := range bundles {
		var err error
		id.resource, err = apple.BundleID(ctx, id.identifier)
		switch {
		case err != nil:
			return err
		case id.resource != "":
			r.Foundf("%s", id.identifier)
		case e.Check:
			r.Missingf("%s", id.identifier)
		default:
			name := appName
			if i > 0 {
				name += " " + id.identifier[strings.LastIndex(id.identifier, ".")+1:]
			}
			if id.resource, err = apple.CreateBundleID(ctx, id.identifier, name, platform); err != nil {
				return err
			}
			r.Didf("registered %s", id.identifier)
		}
		registered = registered || id.resource != ""
		wantsCapabilities = wantsCapabilities || len(id.entitlements) > 0 || len(id.capabilities) > 0
	}

	if registered && wantsCapabilities {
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
	return nil
}

// capabilities turns on what a bundle ID's entitlements files and capability
// lists ask for.
func (e *Env) capabilities(ctx context.Context, apple *asc.Client, id *bundle) error {
	r := e.Report
	if len(id.capabilities) > 0 {
		have, err := apple.Capabilities(ctx, id.resource)
		if err != nil {
			return err
		}
		for _, capability := range id.capabilities {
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

// profileKind is how the profiles of one platform are made and named.
type profileKind struct {
	appleType string
	what      string
	suffix    string
	extension string
}

var profileKinds = map[config.Platform]profileKind{
	config.PlatformIOS:   {asc.IOSAppStore, "a profile for ", "", ".mobileprovision"},
	config.PlatformTVOS:  {asc.TVOSAppStore, "a tvOS profile for ", "tvOS ", ".mobileprovision"},
	config.PlatformMacOS: {asc.MacAppDirect, "a macOS profile for ", "macOS ", ".provisionprofile"},
}

// profiles finds or makes the profile of each target for the signer's
// certificate, and checks that it grants the App Groups. It returns them in the
// order of the targets, nil for one that a check found missing, with the team
// ID in the first.
func (e *Env) profiles(ctx context.Context, apple *asc.Client, work string, targets []config.Signed, bundles []*bundle, signer *identity, appGroups []string) (profiles [][]byte, teamID string, err error) {
	r := e.Report
	profiles = make([][]byte, len(targets))
	for i, target := range targets {
		id := findBundle(bundles, target.BundleID)
		kind := profileKinds[target.Platform]
		what := kind.what + target.BundleID
		if id.resource == "" || signer == nil {
			r.Missingf("%s", what)
			continue
		}
		name := profileName(target.BundleID, kind.suffix+signer.certificateID)
		existing, err := apple.Profiles(ctx, kind.appleType, name)
		if err != nil {
			return nil, "", err
		}
		profileID := ""
		for _, profile := range existing {
			if profileID == "" && !id.changed && profile.Usable(e.Now()) {
				profileID = profile.ID
			} else if !e.Check {
				// Expired, invalidated by a capability change, or a duplicate.
				if err := apple.DeleteProfile(ctx, profile.ID); err != nil {
					return nil, "", err
				}
			}
		}
		created := false
		if profileID == "" {
			if e.Check {
				r.Missingf("%s and this certificate", what)
				continue
			}
			if profileID, err = apple.CreateProfile(ctx, kind.appleType, name, id.resource, signer.certificateID); err != nil {
				return nil, "", err
			}
			created = true
		}
		path := filepath.Join(work, target.Secret+kind.extension)
		if err := apple.DownloadProfile(ctx, profileID, path); err != nil {
			return nil, "", err
		}
		info, err := apple.InspectProfile(ctx, path)
		if err != nil {
			return nil, "", err
		}
		if missing := lacking(appGroups, info.AppGroups()); len(missing) > 0 {
			if e.Check {
				r.Missingf("%s in the profile of %s", strings.Join(missing, ", "), target.BundleID)
				continue
			}
			// Of no use: the next run makes another.
			if err := apple.DeleteProfile(ctx, profileID); err != nil {
				return nil, "", err
			}
			return nil, "", fmt.Errorf("%s does not have the App Group %s: at https://developer.apple.com/account/resources/identifiers/list open that identifier, tick the group under App Groups, then run again",
				target.BundleID, strings.Join(missing, ", "))
		}
		if profiles[i], err = os.ReadFile(path); err != nil {
			return nil, "", fmt.Errorf("reading the profile of %s: %w", target.BundleID, err)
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
	return profiles, teamID, nil
}

// noteStaleProfiles says which profiles of another command's platform the run
// made invalid, by changing a bundle ID that both platforms sign with.
func (e *Env) noteStaleProfiles(bundles []*bundle, others []config.Signed, command string) {
	for _, target := range others {
		if id := findBundle(bundles, target.BundleID); id != nil && id.changed {
			e.Report.Notef("%s changed, so run '%s' to remake its profile there", id.identifier, command)
		}
	}
}

// storedIdentity finds a certificate that is stored with its private key: the
// copy in the team's Infisical project, then the one the app already stores.
// It counts only while the account still lists it and it has not expired. The
// secrets' names start with prefix.
func (e *Env) storedIdentity(onAccount []asc.Certificate, prefix string) *identity {
	for _, held := range []map[string]string{e.team, e.app} {
		p12, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(held[prefix+"_P12_B64"]), ""))
		if err != nil || len(p12) == 0 {
			continue
		}
		password := held[prefix+"_P12_PASSWORD"]
		_, certificate, _, err := pkcs12.DecodeChain(p12, password)
		if err != nil {
			continue
		}
		content := base64.StdEncoding.EncodeToString(certificate.Raw)
		for _, listed := range onAccount {
			if listed.Content == content && listed.Expires.After(e.Now()) {
				return &identity{certificateID: listed.ID, p12: p12, password: password}
			}
		}
	}
	return nil
}

// shareIdentity makes sure the team's project holds the certificate in use.
func (e *Env) shareIdentity(ctx context.Context, signer *identity, prefix string) error {
	r := e.Report
	encoded := base64.StdEncoding.EncodeToString(signer.p12)
	if e.team[prefix+"_P12_B64"] == encoded && e.team[prefix+"_P12_PASSWORD"] == signer.password {
		return nil
	}
	if e.Check {
		r.Missingf("the certificate in the team's Infisical project, for the team's other apps")
		return nil
	}
	if err := e.setTeam(ctx, map[string]string{prefix + "_P12_B64": encoded, prefix + "_P12_PASSWORD": signer.password}); err != nil {
		return err
	}
	r.Didf("stored the certificate in the team's Infisical project")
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
