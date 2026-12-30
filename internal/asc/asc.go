// Package asc drives the asc CLI, which talks to App Store Connect and the
// Apple developer portal.
package asc

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/auron-labs/appops/internal/run"
)

// Key is a team App Store Connect API key.
type Key struct {
	ID       string
	IssuerID string
	// P8Base64 is the key's .p8 file, base64.
	P8Base64 string
}

// Client runs asc as one API key, and as one Apple Account for the steps that
// the API cannot do.
type Client struct {
	Run     run.Runner
	Key     Key
	AppleID string
	// Dir is a private directory for asc's own configuration, so that no
	// profile left over from another team is picked up.
	Dir string

	signedIn bool
}

func (c *Client) cmd(args ...string) run.Cmd {
	return run.Cmd{
		Name: "asc",
		Args: args,
		Env: []string{
			"ASC_KEY_ID=" + c.Key.ID,
			"ASC_ISSUER_ID=" + c.Key.IssuerID,
			"ASC_PRIVATE_KEY_B64=" + c.Key.P8Base64,
			"ASC_BYPASS_KEYCHAIN=1",
			"ASC_CONFIG_PATH=" + filepath.Join(c.Dir, "asc-config.json"),
			"ASC_TELEMETRY_DISABLED=1",
		},
		// Only the key above may authenticate.
		Unset: []string{"ASC_PROFILE", "ASC_KEY_TYPE", "ASC_PRIVATE_KEY", "ASC_PRIVATE_KEY_PATH", "ASC_BEARER_TOKEN", "ASC_BEARER_TOKEN_COMMAND", "ASC_APP_ID"},
	}
}

func (c *Client) json(ctx context.Context, into any, args ...string) error {
	out, err := c.Run.Run(ctx, c.cmd(append(args, "--output", "json")...))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("asc %s did not print the JSON expected of it: %w", strings.Join(args[:min(2, len(args))], " "), err)
	}
	return nil
}

// do runs a command whose output nothing reads.
func (c *Client) do(ctx context.Context, args ...string) error {
	_, err := c.Run.Run(ctx, c.cmd(args...))
	return err
}

// apiTime is a date as the API writes it: RFC 3339, with a fallback to the
// day for any other spelling.
type apiTime struct{ time.Time }

func (t *apiTime) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return fmt.Errorf("reading a date: %w", err)
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil && len(text) >= 10 {
		parsed, err = time.Parse(time.DateOnly, text[:10])
	}
	if err != nil {
		return fmt.Errorf("%q is not a date", text)
	}
	t.Time = parsed
	return nil
}

// resource is an App Store Connect API resource.
type resource[A any] struct {
	ID         string `json:"id"`
	Attributes A      `json:"attributes"`
}

type list[A any] struct {
	Data []resource[A] `json:"data"`
}

type one[A any] struct {
	Data resource[A] `json:"data"`
}

// BundleID returns the resource ID of a bundle identifier, or "".
func (c *Client) BundleID(ctx context.Context, identifier string) (string, error) {
	var found list[struct {
		Identifier string `json:"identifier"`
	}]
	if err := c.json(ctx, &found, "bundle-ids", "list", "--identifier", identifier, "--paginate"); err != nil {
		return "", err
	}
	for _, b := range found.Data {
		// The filter matches by prefix.
		if b.Attributes.Identifier == identifier {
			return b.ID, nil
		}
	}
	return "", nil
}

// CreateBundleID registers a bundle identifier and returns its resource ID. The
// platform is IOS, which tvOS shares, or UNIVERSAL.
func (c *Client) CreateBundleID(ctx context.Context, identifier, name, platform string) (string, error) {
	var created one[struct{}]
	err := c.json(ctx, &created, "bundle-ids", "create", "--identifier", identifier, "--name", name, "--platform", platform)
	return created.Data.ID, err
}

// Capabilities lists the capability types a bundle ID has.
func (c *Client) Capabilities(ctx context.Context, bundle string) ([]string, error) {
	var found list[struct {
		Type string `json:"capabilityType"`
	}]
	if err := c.json(ctx, &found, "bundle-ids", "capabilities", "list", "--bundle", bundle, "--paginate"); err != nil {
		return nil, err
	}
	types := make([]string, len(found.Data))
	for i, capability := range found.Data {
		types[i] = capability.Attributes.Type
	}
	return types, nil
}

// AddCapability turns a capability on for a bundle ID.
func (c *Client) AddCapability(ctx context.Context, bundle, capability string) error {
	return c.do(ctx, "bundle-ids", "capabilities", "add", "--bundle", bundle, "--capability", capability)
}

// CapabilityChange is a capability that an entitlements file asks for and the
// bundle ID does not have yet.
type CapabilityChange struct {
	Action     string `json:"action"`
	Capability string `json:"capability"`
	// Command is what turns the capability on when only a signed-in Apple
	// Account can.
	Command string `json:"command"`
}

// PendingCapabilities compares an entitlements file with a bundle ID and
// returns the capabilities still to turn on.
func (c *Client) PendingCapabilities(ctx context.Context, bundle, entitlements string) ([]CapabilityChange, error) {
	var plan struct {
		Actions []CapabilityChange `json:"actions"`
	}
	if err := c.json(ctx, &plan, "bundle-ids", "capabilities", "reconcile", "plan", "--bundle", bundle, "--entitlements", entitlements); err != nil {
		return nil, err
	}
	var pending []CapabilityChange
	for _, action := range plan.Actions {
		switch action.Action {
		case "keep", "ignored", "unmanaged":
		default:
			pending = append(pending, action)
		}
	}
	return pending, nil
}

// ApplyCapabilities turns on the capabilities an entitlements file asks for.
func (c *Client) ApplyCapabilities(ctx context.Context, bundle, entitlements string) error {
	return c.do(ctx, "bundle-ids", "capabilities", "reconcile", "apply", "--bundle", bundle, "--entitlements", entitlements, "--confirm")
}

// WebLogin signs in to the Apple Account once for every step that the API key
// cannot do. It prompts for the password and a two-factor code.
func (c *Client) WebLogin(ctx context.Context, why string) error {
	if c.signedIn {
		return nil
	}
	if c.AppleID == "" {
		return fmt.Errorf("%s, which needs your Apple Account: set APPLE_ID, or apple_id under [team], and run again", why)
	}
	cmd := c.cmd("web", "auth", "login", "--apple-id", c.AppleID)
	cmd.Interactive = true
	if _, err := c.Run.Run(ctx, cmd); err != nil {
		return err
	}
	c.signedIn = true
	return nil
}

// AppGroup returns the developer portal ID of an App Group, or "".
func (c *Client) AppGroup(ctx context.Context, identifier string) (string, error) {
	var found struct {
		Data []struct {
			ID         string `json:"id"`
			Identifier string `json:"identifier"`
		} `json:"data"`
	}
	if err := c.json(ctx, &found, "web", "app-groups", "list", "--apple-id", c.AppleID, "--paginate"); err != nil {
		return "", err
	}
	for _, group := range found.Data {
		if group.Identifier == identifier {
			return group.ID, nil
		}
	}
	return "", nil
}

// CreateAppGroup registers an App Group.
func (c *Client) CreateAppGroup(ctx context.Context, identifier, name string) error {
	return c.do(ctx, "web", "app-groups", "create", "--name", name, "--identifier", identifier, "--confirm", "--apple-id", c.AppleID)
}

// AssignAppGroup gives a bundle ID an App Group and reports whether that
// changed the bundle ID, which invalidates its provisioning profiles.
func (c *Client) AssignAppGroup(ctx context.Context, group, bundle string) (changed bool, err error) {
	var result struct {
		Changed bool `json:"changed"`
	}
	err = c.json(ctx, &result, "web", "app-groups", "assign", "--group", group, "--bundle-id", bundle, "--confirm", "--apple-id", c.AppleID)
	return result.Changed, err
}

// Certificate is a signing certificate on the team's account.
type Certificate struct {
	ID string
	// Content is the certificate, DER in base64.
	Content string
	Expires time.Time
}

type certificateAttributes struct {
	Type    string  `json:"certificateType"`
	Content string  `json:"certificateContent"`
	Expires apiTime `json:"expirationDate"`
}

// DistributionCertificates lists the team's distribution certificates.
func (c *Client) DistributionCertificates(ctx context.Context) ([]Certificate, error) {
	var found list[certificateAttributes]
	if err := c.json(ctx, &found, "certificates", "list", "--certificate-type", "DISTRIBUTION", "--paginate"); err != nil {
		return nil, err
	}
	return certificates(found), nil
}

// DeveloperIDCertificates lists the team's Developer ID Application
// certificates. Only the team's Account Holder can create one, in the
// developer portal: Apple refuses every API key.
func (c *Client) DeveloperIDCertificates(ctx context.Context) ([]Certificate, error) {
	// Filtered here: the API has refused the _G2 type as a filter while it
	// issued certificates of that type.
	var found list[certificateAttributes]
	if err := c.json(ctx, &found, "certificates", "list", "--paginate"); err != nil {
		return nil, err
	}
	found.Data = slices.DeleteFunc(found.Data, func(cert resource[certificateAttributes]) bool {
		return cert.Attributes.Type != "DEVELOPER_ID_APPLICATION" && cert.Attributes.Type != "DEVELOPER_ID_APPLICATION_G2"
	})
	return certificates(found), nil
}

func certificates(found list[certificateAttributes]) []Certificate {
	certificates := make([]Certificate, len(found.Data))
	for i, cert := range found.Data {
		certificates[i] = Certificate{ID: cert.ID, Content: strings.Join(strings.Fields(cert.Attributes.Content), ""), Expires: cert.Attributes.Expires.Time}
	}
	return certificates
}

// CreateDistributionCertificate makes a certificate with a new private key,
// which it writes to keyPath as PEM.
func (c *Client) CreateDistributionCertificate(ctx context.Context, keyPath, csrPath string) (Certificate, error) {
	var created one[certificateAttributes]
	err := c.json(ctx, &created, "certificates", "create", "--certificate-type", "DISTRIBUTION", "--generate-csr", "--force",
		"--key-out", keyPath, "--csr-out", csrPath)
	if err != nil {
		return Certificate{}, fmt.Errorf("%w (Apple allows a team only a few distribution certificates: revoke an unused one)", err)
	}
	a := created.Data.Attributes
	return Certificate{ID: created.Data.ID, Content: strings.Join(strings.Fields(a.Content), ""), Expires: a.Expires.Time}, nil
}

// ExportP12 packs a certificate and its private key as a PKCS#12 file.
func (c *Client) ExportP12(ctx context.Context, certPath, keyPath, passwordPath, p12Path string) error {
	// Legacy encoding: macOS "security import" rejects the modern one.
	return c.do(ctx, "certificates", "export", "--certificate", certPath, "--private-key", keyPath,
		"--password-file", passwordPath, "--p12-out", p12Path, "--p12-encoding", "legacy")
}

// Profile is a provisioning profile on the team's account.
type Profile struct {
	ID      string
	Name    string
	State   string
	Expires time.Time
}

// Usable reports whether a build can still be signed with the profile.
func (p Profile) Usable(now time.Time) bool {
	return p.State == "ACTIVE" && p.Expires.After(now)
}

// The profile types that sign a build for App Store Connect, and for a Mac app
// that is distributed outside the App Store.
const (
	IOSAppStore  = "IOS_APP_STORE"
	TVOSAppStore = "TVOS_APP_STORE"
	MacAppDirect = "MAC_APP_DIRECT"
)

// Profiles lists the profiles of a type with exactly this name, whatever their
// state.
func (c *Client) Profiles(ctx context.Context, profileType, name string) ([]Profile, error) {
	var found list[struct {
		Name    string  `json:"name"`
		State   string  `json:"profileState"`
		Expires apiTime `json:"expirationDate"`
	}]
	if err := c.json(ctx, &found, "profiles", "list", "--name", name, "--profile-type", profileType, "--paginate"); err != nil {
		return nil, err
	}
	var profiles []Profile
	for _, p := range found.Data {
		if p.Attributes.Name == name {
			profiles = append(profiles, Profile{ID: p.ID, Name: p.Attributes.Name, State: p.Attributes.State, Expires: p.Attributes.Expires.Time})
		}
	}
	return profiles, nil
}

// CreateProfile makes a profile for a bundle ID and a certificate and returns
// its ID.
func (c *Client) CreateProfile(ctx context.Context, profileType, name, bundle, certificate string) (string, error) {
	var created one[struct{}]
	err := c.json(ctx, &created, "profiles", "create", "--name", name, "--profile-type", profileType, "--bundle", bundle, "--certificate", certificate)
	return created.Data.ID, err
}

// DownloadProfile writes a profile to path.
func (c *Client) DownloadProfile(ctx context.Context, id, path string) error {
	_, err := c.Run.Run(ctx, c.cmd("profiles", "download", "--id", id, "--output", path, "--overwrite"))
	return err
}

// DeleteProfile removes a profile from the account.
func (c *Client) DeleteProfile(ctx context.Context, id string) error {
	return c.do(ctx, "profiles", "delete", "--id", id, "--confirm")
}

// ProfileInfo is what a provisioning profile file grants.
type ProfileInfo struct {
	TeamID       string         `json:"teamId"`
	Entitlements map[string]any `json:"entitlements"`
}

// AppGroups lists the App Groups the profile grants.
func (p ProfileInfo) AppGroups() []string {
	values, _ := p.Entitlements["com.apple.security.application-groups"].([]any)
	groups := make([]string, 0, len(values))
	for _, v := range values {
		if group, ok := v.(string); ok {
			groups = append(groups, group)
		}
	}
	return groups
}

// InspectProfile reads a provisioning profile file.
func (c *Client) InspectProfile(ctx context.Context, path string) (ProfileInfo, error) {
	var info ProfileInfo
	err := c.json(ctx, &info, "profiles", "inspect", "--path", path)
	return info, err
}

// App returns the ID of the app record of a bundle ID, or "".
func (c *Client) App(ctx context.Context, bundleID string) (string, error) {
	var found list[struct {
		BundleID string `json:"bundleId"`
	}]
	if err := c.json(ctx, &found, "apps", "list", "--bundle-id", bundleID); err != nil {
		return "", err
	}
	for _, app := range found.Data {
		if app.Attributes.BundleID == bundleID {
			return app.ID, nil
		}
	}
	return "", nil
}

// CreateApp makes an app record. Apple's API cannot, so it uses the Apple
// Account. The record takes a moment to show up in the API.
func (c *Client) CreateApp(ctx context.Context, name, bundleID, sku string) error {
	// No automatic rename: a taken name should be chosen again, not suffixed.
	cmd := c.cmd("web", "apps", "create", "--name", name, "--bundle-id", bundleID, "--sku", sku, "--apple-id", c.AppleID, "--auto-rename=false")
	cmd.Interactive = true
	_, err := c.Run.Run(ctx, cmd)
	return err
}

// HasTVOS reports whether the app record has the tvOS platform, which shows as
// a tvOS version.
func (c *Client) HasTVOS(ctx context.Context, app string) (bool, error) {
	var found list[struct{}]
	err := c.json(ctx, &found, "versions", "list", "--app", app, "--platform", "TV_OS")
	return len(found.Data) > 0, err
}

// AddTVOS gives an app record the tvOS platform by making its first tvOS
// version.
func (c *Client) AddTVOS(ctx context.Context, app string) error {
	return c.do(ctx, "versions", "create", "--app", app, "--platform", "TV_OS", "--version", "1.0")
}

// HasInternalGroup reports whether the app has an internal TestFlight group
// with this name.
func (c *Client) HasInternalGroup(ctx context.Context, app, name string) (bool, error) {
	var found list[struct {
		Name string `json:"name"`
	}]
	if err := c.json(ctx, &found, "testflight", "groups", "list", "--app", app, "--internal", "--paginate"); err != nil {
		return false, err
	}
	for _, group := range found.Data {
		if group.Attributes.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// CreateInternalGroup makes an internal TestFlight group that gets every build.
func (c *Client) CreateInternalGroup(ctx context.Context, app, name string) error {
	return c.do(ctx, "testflight", "groups", "create", "--app", app, "--name", name, "--internal", "--access-all-builds")
}

// IsTester reports whether an email is a TestFlight tester of the app.
func (c *Client) IsTester(ctx context.Context, app, email string) (bool, error) {
	var found list[struct{}]
	err := c.json(ctx, &found, "testflight", "testers", "list", "--app", app, "--email", email)
	return len(found.Data) > 0, err
}

// AddTester adds an App Store Connect user to a TestFlight group. Adding one
// who is already in it changes nothing.
func (c *Client) AddTester(ctx context.Context, app, email, group string) error {
	return c.do(ctx, "testflight", "testers", "add", "--app", app, "--email", email, "--group", group)
}
