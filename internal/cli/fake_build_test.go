package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/run"
)

// signsWith reports whether codesign can use the identity without a prompt.
func (w *world) signsWith(hash string) bool {
	return slices.ContainsFunc(w.searchList, func(path string) bool {
		k := w.keychains[path]
		return k != nil && k.unlocked && k.silent && slices.Contains(k.hashes, hash)
	})
}

// installedProfile returns the profile that Xcode finds under a name.
func (w *world) installedProfile(name string) *profile {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), "Library", "MobileDevice", "Provisioning Profiles", "*"))
	for _, file := range files {
		id, _ := os.ReadFile(file)
		for _, p := range w.profiles {
			if p.id == string(id) && p.name == name && p.state == "ACTIVE" {
				return p
			}
		}
	}
	return nil
}

func (w *world) sawEnvironment(cmd run.Cmd) {
	w.buildEnv = map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if !slices.Contains(cmd.Unset, name) {
			w.buildEnv[name] = value
		}
	}
	for _, entry := range cmd.Env {
		name, value, _ := strings.Cut(entry, "=")
		w.buildEnv[name] = value
	}
}

func argument(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

type fakeArchive struct {
	Platform string   `json:"platform"`
	Build    string   `json:"build"`
	Bundles  []string `json:"bundles"`
}

var notC99 = regexp.MustCompile(`[^A-Za-z0-9]`)

// xcodebuild archives and uploads as Xcode does with manual signing.
func (w *world) xcodebuild(cmd run.Cmd) error {
	fail := func(format string, args ...any) error {
		message := fmt.Sprintf(format, args...)
		return &run.Error{Name: "xcodebuild", Args: cmd.Args, Err: errors.New(message), Stderr: message}
	}
	if cmd.Args[0] == "archive" {
		w.sawEnvironment(cmd)
		if w.buildBroken {
			return fail("exit status 65")
		}
		content, err := os.ReadFile(argument(cmd.Args, "-xcconfig"))
		if err != nil {
			return fail("%v", err)
		}
		settings := map[string]string{}
		for line := range strings.Lines(string(content)) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
			settings[name] = value
		}
		if !w.signsWith(settings["CODE_SIGN_IDENTITY"]) || settings["DEVELOPMENT_TEAM"] != "TEAM123" {
			return fail("no signing certificate %q of team %q", settings["CODE_SIGN_IDENTITY"], settings["DEVELOPMENT_TEAM"])
		}
		kind := map[string]string{"generic/platform=iOS": "IOS_APP_STORE", "generic/platform=tvOS": "TVOS_APP_STORE"}[argument(cmd.Args, "-destination")]
		archive := fakeArchive{Platform: kind, Bundles: w.schemes[argument(cmd.Args, "-scheme")]}
		for _, arg := range cmd.Args {
			if number, ok := strings.CutPrefix(arg, "CURRENT_PROJECT_VERSION="); ok {
				archive.Build = number
			}
		}
		if len(archive.Bundles) == 0 {
			return fail("no such scheme")
		}
		for _, bundle := range archive.Bundles {
			name := settings["APPOPS_PROFILE_"+notC99.ReplaceAllString(bundle, "_")]
			if p := w.installedProfile(name); p == nil || p.kind != kind || p.bundle != w.bundleIDs[bundle] {
				return fail("%s requires a provisioning profile, and %q is not one for it", bundle, name)
			}
		}
		data, _ := json.Marshal(archive)
		return os.WriteFile(argument(cmd.Args, "-archivePath"), data, 0o600)
	}

	var archive fakeArchive
	data, err := os.ReadFile(argument(cmd.Args, "-archivePath"))
	if err != nil || json.Unmarshal(data, &archive) != nil {
		return fail("no archive")
	}
	options, _ := os.ReadFile(argument(cmd.Args, "-exportOptionsPlist"))
	if !strings.Contains(string(options), "<string>upload</string>") {
		return fail("the export does not upload")
	}
	for _, bundle := range archive.Bundles {
		if !strings.Contains(string(options), "<key>"+bundle+"</key>") {
			return fail("no provisioning profile named for %s", bundle)
		}
	}
	if _, err := os.ReadFile(argument(cmd.Args, "-authenticationKeyPath")); err != nil || argument(cmd.Args, "-authenticationKeyID") != "KEY123" {
		return fail("authentication failed")
	}
	platform, _, _ := strings.Cut(strings.ToLower(archive.Platform), "_")
	w.uploads = append(w.uploads, platform+" "+archive.Build)
	return nil
}

// plutil reads a value of a decoded profile.
func (w *world) plutil(args []string) ([]byte, error) {
	id, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		return nil, err
	}
	for _, p := range w.profiles {
		if p.id == string(id) {
			return []byte(map[string]string{"Name": p.name, "TeamIdentifier.0": "TEAM123"}[argument(args, "-extract")] + "\n"), nil
		}
	}
	return nil, errors.New("not a property list")
}

// signsFiles signs as MyGo does on Linux: with the .p12 of the environment and
// a .mobileprovision file of the app's App Store profile.
func (w *world) signsFiles(profilePath string) error {
	p12Path := w.buildEnv["MYGO_IOS_CERTIFICATE"]
	p12, err := os.ReadFile(p12Path)
	if err != nil {
		return errors.New("linux signing needs a .p12 in MYGO_IOS_CERTIFICATE")
	}
	if _, _, _, err := pkcs12.DecodeChain(p12, w.buildEnv["MYGO_IOS_CERTIFICATE_PASSWORD"]); err != nil {
		return err
	}
	id, err := os.ReadFile(profilePath)
	if err != nil || filepath.Ext(profilePath) != ".mobileprovision" {
		return errors.New("linux signing needs ios.provisioningProfile set to a .mobileprovision file")
	}
	app := w.bundleIDs["com.auronlabs.omnom"]
	if !slices.ContainsFunc(w.profiles, func(p *profile) bool {
		return p.id == string(id) && p.bundle == app && p.kind == "IOS_APP_STORE" && p.state == "ACTIVE"
	}) {
		return errors.New("the provisioning profile does not cover the app")
	}
	w.signingFiles = []string{p12Path, profilePath}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// mygo builds an .ipa from mygo.json, or from a mygo.config.ts that reads what
// appops puts in the environment, and publishes it. On a Mac it signs from a
// keychain, on Linux with the files it is given.
func (w *world) mygo(cmd run.Cmd) error {
	switch strings.Join(cmd.Args, " ") {
	case "tool mygo build -platform ios":
		w.sawEnvironment(cmd)
		var config struct {
			IOS struct {
				BuildNumber         string `json:"buildNumber"`
				ProvisioningProfile string `json:"provisioningProfile"`
			} `json:"ios"`
		}
		data, err := os.ReadFile(filepath.Join(cmd.Dir, "mygo.json"))
		switch {
		case err == nil:
			if err := json.Unmarshal(data, &config); err != nil {
				return err
			}
		case fileExists(filepath.Join(cmd.Dir, "mygo.config.ts")):
			config.IOS.BuildNumber, config.IOS.ProvisioningProfile = w.buildEnv["APPOPS_BUILD_NUMBER"], w.buildEnv["APPOPS_IOS_PROFILE"]
		default:
			return errors.New("no mygo.json")
		}
		if w.goos == "linux" {
			if err := w.signsFiles(config.IOS.ProvisioningProfile); err != nil {
				return err
			}
		} else {
			signs := slices.ContainsFunc(w.searchList, func(path string) bool { return w.keychains[path] != nil && w.keychains[path].silent })
			if _, err := os.ReadFile(config.IOS.ProvisioningProfile); err != nil || !signs {
				return errors.New("no app-store provisioning profile")
			}
		}
		if w.buildBroken {
			return errors.New("exit status 1")
		}
		w.built = config.IOS.BuildNumber
		return nil
	case "tool mygo publish -platform ios":
		w.sawEnvironment(cmd)
		if _, err := os.ReadFile(w.buildEnv["MYGO_ASC_KEY"]); err != nil || w.built == "" {
			return errors.New("uploading to App Store Connect needs an API key")
		}
		w.uploads = append(w.uploads, "ios "+w.built)
		return nil
	}
	w.t.Errorf("unexpected go command: %v", cmd.Args)
	return errors.New("unknown command")
}
