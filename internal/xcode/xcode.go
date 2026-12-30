// Package xcode drives xcodebuild and the macOS tools that read what it signs
// with.
package xcode

import (
	"context"
	"encoding/xml"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/auron-labs/appops/internal/run"
)

// Platform is what Xcode calls a platform it builds for.
type Platform struct {
	Destination string
	SDK         string
}

// The platforms appops builds for.
var (
	IOS  = Platform{Destination: "generic/platform=iOS", SDK: "iphoneos"}
	TVOS = Platform{Destination: "generic/platform=tvOS", SDK: "appletvos"}
)

// Project is what xcodebuild archives.
type Project struct {
	Run run.Runner
	// Dir is where the relative paths start.
	Dir string
	// Workspace or Xcodeproj is set, not both.
	Workspace string
	Xcodeproj string
	// Env and Unset change the environment of the build.
	Env, Unset []string
}

// Signing is how every target of an archive is signed.
type Signing struct {
	// Identity is the SHA-1 of the certificate, which no other one can share.
	Identity string
	Team     string
	// Profiles maps each bundle ID to the name of its provisioning profile.
	Profiles map[string]string
}

var notIdentifier = regexp.MustCompile(`[^A-Za-z0-9]`)

// XCConfig overrides the signing settings of every target. A target picks its
// profile by its own bundle ID, and one without a bundle ID here, such as a
// package's, gets none. A project's settings for one SDK win over plain
// overrides, so each is set for the SDK too.
func (s Signing) XCConfig(platform Platform) []byte {
	var b strings.Builder
	for _, setting := range [][2]string{
		{"CODE_SIGN_STYLE", "Manual"},
		{"CODE_SIGN_IDENTITY", s.Identity},
		{"DEVELOPMENT_TEAM", s.Team},
		{"PROVISIONING_PROFILE_SPECIFIER", "$(APPOPS_PROFILE_$(PRODUCT_BUNDLE_IDENTIFIER:c99extidentifier))"},
	} {
		fmt.Fprintf(&b, "%s = %s\n%s[sdk=%s*] = %s\n", setting[0], setting[1], setting[0], platform.SDK, setting[1])
	}
	for _, bundle := range slices.Sorted(maps.Keys(s.Profiles)) {
		fmt.Fprintf(&b, "APPOPS_PROFILE_%s = %s\n", notIdentifier.ReplaceAllString(bundle, "_"), s.Profiles[bundle])
	}
	return []byte(b.String())
}

// ExportOptions is the property list that exports an archive by uploading it to
// App Store Connect.
func (s Signing) ExportOptions() []byte {
	var b strings.Builder
	text := func(element, value string) {
		b.WriteString("<" + element + ">")
		_ = xml.EscapeText(&b, []byte(value)) // a Builder takes every write
		b.WriteString("</" + element + ">")
	}
	entry := func(key, value string) {
		text("key", key)
		text("string", value)
	}
	b.WriteString(xml.Header + `<plist version="1.0"><dict>`)
	entry("method", "app-store-connect")
	entry("destination", "upload")
	entry("teamID", s.Team)
	entry("signingStyle", "manual")
	entry("signingCertificate", s.Identity)
	text("key", "provisioningProfiles")
	b.WriteString("<dict>")
	for _, bundle := range slices.Sorted(maps.Keys(s.Profiles)) {
		entry(bundle, s.Profiles[bundle])
	}
	b.WriteString("</dict>")
	// Upload the build number that was built.
	text("key", "manageAppVersionAndBuildNumber")
	b.WriteString("<false/>")
	text("key", "uploadSymbols")
	b.WriteString("<true/></dict></plist>\n")
	return []byte(b.String())
}

// run shows xcodebuild's warnings and errors as they come. Its full log prints
// the environment of every script, which may hold secrets.
func (p *Project) run(ctx context.Context, args ...string) error {
	_, err := p.Run.Run(ctx, run.Cmd{Name: "xcodebuild", Args: append(args, "-quiet"), Dir: p.Dir, Env: p.Env, Unset: p.Unset, Interactive: true})
	return err
}

// Archive builds a scheme for release into an archive.
func (p *Project) Archive(ctx context.Context, platform Platform, scheme, xcconfig, buildNumber, archive string) error {
	source := []string{"-workspace", p.Workspace}
	if p.Workspace == "" {
		source = []string{"-project", p.Xcodeproj}
	}
	return p.run(ctx, slices.Concat([]string{"archive"}, source, []string{
		"-scheme", scheme, "-configuration", "Release", "-destination", platform.Destination,
		"-archivePath", archive, "-xcconfig", xcconfig, "CURRENT_PROJECT_VERSION=" + buildNumber,
	})...)
}

// Upload exports an archive to App Store Connect with an API key.
func (p *Project) Upload(ctx context.Context, archive, options, keyPath, keyID, issuerID string) error {
	return p.run(ctx, "-exportArchive", "-archivePath", archive, "-exportOptionsPlist", options,
		"-exportPath", filepath.Join(filepath.Dir(archive), "export"),
		"-authenticationKeyPath", keyPath, "-authenticationKeyID", keyID, "-authenticationKeyIssuerID", issuerID)
}

// Profile is what signing needs to know of a provisioning profile.
type Profile struct {
	Name string
	Team string
}

// ReadProfile reads a provisioning profile, a signed property list, and leaves
// the list in work.
func ReadProfile(ctx context.Context, r run.Runner, path, work string) (Profile, error) {
	plist := filepath.Join(work, "profile.plist")
	if _, err := r.Run(ctx, run.Cmd{Name: "security", Args: []string{"cms", "-D", "-i", path, "-o", plist}}); err != nil {
		return Profile{}, err
	}
	var values [2]string
	for i, key := range []string{"Name", "TeamIdentifier.0"} {
		out, err := r.Run(ctx, run.Cmd{Name: "plutil", Args: []string{"-extract", key, "raw", "-o", "-", plist}})
		if err != nil {
			return Profile{}, err
		}
		values[i] = strings.TrimSpace(string(out))
	}
	return Profile{Name: values[0], Team: values[1]}, nil
}
