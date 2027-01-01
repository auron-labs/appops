// Package config loads a project's appops.toml and the user's own settings.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/auron-labs/appops/internal/infisical"
)

// FileName is the project's configuration file.
const FileName = "appops.toml"

// Project is a project's appops.toml, with the team settings resolved.
type Project struct {
	// Dir is the directory that holds appops.toml. Relative paths in the file
	// start there, and the tools run there.
	Dir string `toml:"-"`

	Team      Team     `toml:"team"`
	Infisical Secrets  `toml:"infisical"`
	GitHub    GitHub   `toml:"github"`
	Build     Build    `toml:"build"`
	IOS       *IOS     `toml:"ios"`
	TVOS      *TVOS    `toml:"tvos"`
	MacOS     *MacOS   `toml:"macos"`
	Android   *Android `toml:"android"`
}

// Team is what every app of one Apple team and Play account shares.
type Team struct {
	// AppleID is the Apple Account that signs in for the steps the API key
	// cannot do.
	AppleID string `toml:"apple_id"`
	// Testers are the people added to every app's TestFlight group.
	Testers []string `toml:"testers"`
	// Infisical is where the team's API key, distribution certificate and
	// Play service account live.
	Infisical infisical.Location `toml:"infisical"`
}

// Secrets is where the app's release secrets live in Infisical.
type Secrets struct {
	Profile   string `toml:"profile"`
	ProjectID string `toml:"project_id"`
	Env       string `toml:"env"`
	Path      string `toml:"path"`
	// Shared names secrets that the release workflow needs and every project of
	// the team uses, such as a GitHub App's key. They live in the team's project.
	Shared []string `toml:"shared"`
	// Required names secrets that the release workflow needs and appops does
	// not write, such as an error-reporting DSN.
	Required []string `toml:"required"`
}

// Location is the folder the secrets are stored in.
func (s Secrets) Location() infisical.Location {
	return infisical.Location{Profile: s.Profile, ProjectID: s.ProjectID, Env: s.Env, Path: s.Path}
}

// GitHub is the repository whose Actions secrets Infisical keeps in sync.
type GitHub struct {
	// Repo is owner/name. Empty means the origin remote.
	Repo string `toml:"repo"`
	// ConnectionID picks the Infisical GitHub connection when there are several.
	ConnectionID string `toml:"connection_id"`
}

// Build names the project that the build commands build for every platform.
type Build struct {
	// NSH or NSGo is the directory of a project of that tool. With neither, it is
	// the one beside appops.toml, if there is an nsh.json or an nsgo.yaml.
	NSH   string `toml:"nsh"`
	NSGo  string `toml:"nsgo"`
	Blood Blood  `toml:"blood"`
}

// Blood is an app in the Blood package or workspace beside appops.toml. Blood
// compiles it, and packages it for no platform.
type Blood struct {
	// Desktop is the package whose entry is the app for macOS, Linux and
	// Windows.
	Desktop string `toml:"desktop"`
	// Icon is the .icns file of the Mac app.
	Icon string `toml:"icon"`
	// Web and IOS are programs of the project. Web builds the website, and IOS
	// whatever the Xcode build of the app in [ios] needs first.
	Web string `toml:"web"`
	IOS string `toml:"ios"`
}

// IOS is an app on App Store Connect and the targets that are signed with it.
type IOS struct {
	Target
	// Name is the App Store name of the app record.
	Name string `toml:"name"`
	// SKU of a new app record. Empty means the bundle ID.
	SKU string `toml:"sku"`
	// AppGroups are shared by the app and every extension.
	AppGroups       []string `toml:"app_groups"`
	TestFlightGroup string   `toml:"testflight_group"`
	Extensions      []Target `toml:"extension"`
	// MyGo is the directory of the MyGo project that 'ios build' builds.
	// Workspace or Project, with Scheme, name an Xcode build instead. They win
	// over [build]. With none of them set, a mygo.json or mygo.config.ts beside
	// appops.toml means MyGo.
	MyGo string `toml:"mygo"`
	// LDFlags are the Go linker flags of a MyGo build. A ${NAME} in them is
	// filled in from the build's environment.
	LDFlags   string `toml:"ldflags"`
	Workspace string `toml:"workspace"`
	Project   string `toml:"project"`
	Scheme    string `toml:"scheme"`
}

// TVOS is the tvOS build of the app in [ios], which shares its bundle ID and
// app record. Its other settings are those of a Target.
type TVOS struct {
	Entitlements string   `toml:"entitlements"`
	Capabilities []string `toml:"capabilities"`
	Secret       string   `toml:"secret"`
	Extensions   []Target `toml:"extension"`
	// Scheme builds the tvOS app, from the workspace or project in [ios].
	Scheme string `toml:"scheme"`
}

// MacOS is an app that Mac users download from outside the Mac App Store,
// signed with a Developer ID and notarized. Its bundle ID is empty for an app
// that needs no provisioning profile.
type MacOS struct {
	Target
	// Name is the name of new bundle IDs. Empty means the one in [ios].
	Name       string   `toml:"name"`
	Extensions []Target `toml:"extension"`
}

// Target is one signed bundle: the app or one of its extensions.
type Target struct {
	BundleID string `toml:"bundle_id"`
	// Entitlements is a plist whose keys decide the bundle ID's capabilities.
	Entitlements string `toml:"entitlements"`
	// Capabilities are App Store Connect capability types to turn on, for a
	// target with no entitlements file.
	Capabilities []string `toml:"capabilities"`
	// Secret is the name the provisioning profile is stored under.
	Secret string `toml:"secret"`
}

// Platform is an Apple platform, by the name of its table in appops.toml.
type Platform string

// The Apple platforms an app can ship on.
const (
	PlatformIOS   Platform = "ios"
	PlatformTVOS  Platform = "tvos"
	PlatformMacOS Platform = "macos"
)

// Signed is a target as one platform signs it, with a profile of its own.
type Signed struct {
	Target
	Platform Platform
}

// Targets lists what needs a provisioning profile on a platform, the app
// first.
func (p *Project) Targets(platform Platform) []Signed {
	var app Target
	var extensions []Target
	switch {
	case platform == PlatformIOS && p.IOS != nil:
		app, extensions = p.IOS.Target, p.IOS.Extensions
	case platform == PlatformTVOS && p.IOS != nil && p.TVOS != nil:
		tv := p.TVOS
		app = Target{BundleID: p.IOS.BundleID, Entitlements: tv.Entitlements, Capabilities: tv.Capabilities, Secret: tv.Secret}
		extensions = tv.Extensions
	case platform == PlatformMacOS && p.MacOS != nil && p.MacOS.BundleID != "":
		app, extensions = p.MacOS.Target, p.MacOS.Extensions
	default:
		return nil
	}
	targets := []Signed{{Target: app, Platform: platform}}
	for _, ext := range extensions {
		targets = append(targets, Signed{Target: ext, Platform: platform})
	}
	return targets
}

// Android is an app on Google Play.
type Android struct {
	Package string `toml:"package"`
	// Listing is a directory with the store listing's text and images, in the
	// layout of fastlane's Android metadata. Empty leaves the listing alone.
	Listing string `toml:"listing"`
}

// user is the file of settings that apply to every project on this machine.
type user struct {
	Team Team `toml:"team"`
}

// Find returns the directory of the nearest appops.toml at or above dir.
func Find(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("finding the project directory: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s here or in a parent directory: run 'appops init'", FileName)
		}
		dir = parent
	}
}

// Load reads the nearest appops.toml at or above dir and fills in the team
// settings and the defaults.
func Load(dir string) (*Project, error) {
	dir, err := Find(dir)
	if err != nil {
		return nil, err
	}
	var p Project
	if err := decode(filepath.Join(dir, FileName), &p); err != nil {
		return nil, err
	}
	p.Dir = dir

	var u user
	if path := UserFile(); path != "" {
		if err := decode(path, &u); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	p.Team = resolveTeam(p.Team, u.Team)

	p.Infisical.Env = orDefault(p.Infisical.Env, "prod")
	p.Infisical.Path = orDefault(p.Infisical.Path, "/release")
	if p.IOS != nil {
		p.IOS.SKU = orDefault(p.IOS.SKU, p.IOS.BundleID)
		p.IOS.TestFlightGroup = orDefault(p.IOS.TestFlightGroup, "Internal")
		p.IOS.Secret = orDefault(p.IOS.Secret, "IOS_PROVISIONING_PROFILE_B64")
		for i := range p.IOS.Extensions {
			ext := &p.IOS.Extensions[i]
			ext.Secret = orDefault(ext.Secret, extensionSecret("IOS", ext.BundleID))
		}
	}
	if p.TVOS != nil {
		p.TVOS.Secret = orDefault(p.TVOS.Secret, "TVOS_PROVISIONING_PROFILE_B64")
		for i := range p.TVOS.Extensions {
			ext := &p.TVOS.Extensions[i]
			ext.Secret = orDefault(ext.Secret, extensionSecret("TVOS", ext.BundleID))
		}
	}
	if p.MacOS != nil {
		if p.IOS != nil {
			p.MacOS.Name = orDefault(p.MacOS.Name, p.IOS.Name)
		}
		p.MacOS.Secret = orDefault(p.MacOS.Secret, "MACOS_PROVISIONING_PROFILE_B64")
		for i := range p.MacOS.Extensions {
			ext := &p.MacOS.Extensions[i]
			ext.Secret = orDefault(ext.Secret, extensionSecret("MACOS", ext.BundleID))
		}
	}
	return &p, p.validate()
}

// UserFile is the path of the user's own settings, or "" when the home
// directory is unknown.
func UserFile() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		if runtime.GOOS == "windows" {
			dir, _ = os.UserConfigDir()
		} else if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".config")
		}
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "appops", "config.toml")
}

func decode(path string, into any) error {
	meta, err := toml.DecodeFile(path, into)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return fmt.Errorf("%s: unknown setting %s", path, unknown[0])
	}
	return nil
}

// resolveTeam takes each setting from the project, then the user's file, then
// the environment.
func resolveTeam(project, user Team) Team {
	t := Team{
		AppleID: firstSet(os.Getenv("APPLE_ID"), project.AppleID, user.AppleID),
		Testers: project.Testers,
		Infisical: infisical.Location{
			Profile:   firstSet(project.Infisical.Profile, user.Infisical.Profile),
			ProjectID: firstSet(project.Infisical.ProjectID, user.Infisical.ProjectID, os.Getenv("ASC_KEY_INFISICAL_PROJECT_ID")),
			Env:       firstSet(project.Infisical.Env, user.Infisical.Env, os.Getenv("ASC_KEY_INFISICAL_ENV"), "prod"),
			Path:      firstSet(project.Infisical.Path, user.Infisical.Path, os.Getenv("ASC_KEY_INFISICAL_PATH"), "/"),
		},
	}
	if len(t.Testers) == 0 {
		t.Testers = user.Testers
	}
	return t
}

var (
	secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	repoName   = regexp.MustCompile(`^[^/\s]+/[^/\s]+$`)
)

func (p *Project) validate() error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%s: %s", filepath.Join(p.Dir, FileName), fmt.Sprintf(format, args...))
	}
	for name, path := range map[string]string{"infisical.path": p.Infisical.Path, "team.infisical.path": p.Team.Infisical.Path} {
		if !strings.HasPrefix(path, "/") {
			return fail("%s must start with /", name)
		}
	}
	if p.GitHub.Repo != "" && !repoName.MatchString(p.GitHub.Repo) {
		return fail("github.repo must be owner/name")
	}
	for _, name := range p.Infisical.Shared {
		if !secretName.MatchString(name) {
			return fail("infisical.shared: %q is not a secret name", name)
		}
	}
	for _, name := range p.Infisical.Required {
		if !secretName.MatchString(name) {
			return fail("infisical.required: %q is not a secret name", name)
		}
		if slices.Contains(p.Infisical.Shared, name) {
			return fail("%s is under both infisical.shared and infisical.required", name)
		}
	}
	blood := p.Build.Blood != (Blood{})
	if p.Build.NSH != "" && p.Build.NSGo != "" || blood && (p.Build.NSH != "" || p.Build.NSGo != "") {
		return fail("[build] takes only one of nsh, nsgo and blood")
	}
	if p.Build.Blood.Desktop != "" && p.MacOS != nil && p.IOS == nil && p.MacOS.BundleID == "" {
		return fail("[macos] needs bundle_id and name for an app that Blood builds")
	}
	if p.TVOS != nil && p.IOS == nil {
		return fail("[tvos] is the tvOS build of the app in [ios]: add [ios]")
	}
	if p.IOS != nil && (p.IOS.BundleID == "" || p.IOS.Name == "") {
		return fail("[ios] needs bundle_id and name")
	}
	if i := p.IOS; i != nil {
		if i.Workspace != "" && i.Project != "" {
			return fail("[ios] takes workspace or project, not both")
		}
		if i.MyGo != "" && (i.Workspace != "" || i.Project != "" || i.Scheme != "") {
			return fail("[ios] takes mygo, or workspace or project with scheme, not both")
		}
		if i.LDFlags != "" && (i.Workspace != "" || i.Project != "") {
			return fail("[ios] ldflags is for a MyGo build, not an Xcode one")
		}
	}
	if m := p.MacOS; m != nil {
		if m.BundleID == "" && (m.Entitlements != "" || len(m.Capabilities) > 0 || len(m.Extensions) > 0) {
			return fail("[macos] needs bundle_id for its entitlements, capabilities or extensions")
		}
		if m.BundleID != "" && m.Name == "" {
			return fail("[macos] needs name with bundle_id")
		}
	}
	// A bundle ID may be signed once on each platform.
	type signing struct {
		bundleID string
		platform Platform
	}
	seenID, seenSecret := map[signing]bool{}, map[string]bool{}
	for _, platform := range []Platform{PlatformIOS, PlatformTVOS, PlatformMacOS} {
		for _, target := range p.Targets(platform) {
			if target.BundleID == "" {
				return fail("every [[%s.extension]] needs bundle_id", platform)
			}
			id := signing{target.BundleID, platform}
			if seenID[id] {
				return fail("bundle ID %s is listed twice", target.BundleID)
			}
			if !secretName.MatchString(target.Secret) {
				return fail("%s: secret %q is not a secret name", target.BundleID, target.Secret)
			}
			if seenSecret[target.Secret] {
				return fail("%s: another target already stores its profile as %s; set secret", target.BundleID, target.Secret)
			}
			seenID[id], seenSecret[target.Secret] = true, true
		}
	}
	if p.Android != nil && p.Android.Package == "" {
		return fail("[android] needs package")
	}
	return nil
}

// Path resolves a path from appops.toml against the file's directory.
func (p *Project) Path(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(p.Dir, path)
}

var notSecretChar = regexp.MustCompile(`[^A-Z0-9]`)

// extensionSecret names an extension's profile after its platform and the last
// part of its bundle ID: IOS_SHARE_PROVISIONING_PROFILE_B64 for
// com.example.app.share on iOS.
func extensionSecret(platform, bundleID string) string {
	last := bundleID[strings.LastIndex(bundleID, ".")+1:]
	return platform + "_" + notSecretChar.ReplaceAllString(strings.ToUpper(last), "_") + "_PROVISIONING_PROFILE_B64"
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
