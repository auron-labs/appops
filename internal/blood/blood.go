// Package blood drives the Blood compiler, which makes executables and
// libraries. What is around them is up to the project or, for a Mac app, made
// here.
package blood

import (
	"context"
	"debug/macho"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/auron-labs/appops/internal/notary"
	"github.com/auron-labs/appops/internal/run"
)

// Project is a directory with a package.blood or a workspace.blood.
type Project struct {
	Run run.Runner
	Dir string
	// OS is the system this runs on, as GOOS names it.
	OS string
	// Desktop is the package whose entry is the desktop app.
	Desktop string
	// Web is the path of the program that builds the website.
	Web string
	Mac MacApp
	// Env and Unset change the environment of the compiler and the programs.
	Env, Unset []string
}

// MacApp is what a Mac app has besides its executable.
type MacApp struct {
	Name, BundleID string
	// Entitlements and Icon are paths, or "".
	Entitlements, Icon string
}

// RunProgram runs one of the project's own build programs.
func (p *Project) RunProgram(ctx context.Context, path string, env ...string) error {
	_, err := p.Run.Run(ctx, run.Cmd{Name: path, Dir: p.Dir, Env: append(env, p.Env...), Unset: p.Unset, Interactive: true})
	return err
}

// Package builds the website with the project's program, or the executable for
// linux or windows, into out.
func (p *Project) Package(ctx context.Context, target, buildNumber, out string) (err error) {
	if target != "web" {
		pkg, err := p.desktop(ctx)
		if err != nil {
			return err
		}
		file := filepath.Join(out, pkg.Name)
		if target == "windows" {
			file += ".exe"
		}
		if p.OS == target {
			target = "" // for this computer's own architecture
		} else {
			target += "-x64"
		}
		return p.compile(ctx, pkg.Entry, target, file)
	}

	if p.Web == "" {
		return errors.New("Blood compiles an app to WebAssembly but makes no website around it: set web under [build.blood] to the program that builds yours")
	}
	// Not straight into out, where an earlier build would pass for this one.
	site, err := os.MkdirTemp("", "appops-build-")
	if err != nil {
		return fmt.Errorf("making a directory for the website: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(site)) }()
	if err := p.RunProgram(ctx, p.Web, "APPOPS_OUTPUT="+site, "APPOPS_BUILD_NUMBER="+buildNumber); err != nil {
		return err
	}
	wrote := false
	err = fs.WalkDir(os.DirFS(site), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		wrote = true
		return copyFile(filepath.Join(site, name), filepath.Join(out, name))
	})
	if err != nil {
		return fmt.Errorf("writing the website to %s: %w", out, err)
	}
	if !wrote {
		return fmt.Errorf("%s wrote no website: it has to write it to the directory in APPOPS_OUTPUT", p.Web)
	}
	return nil
}

// bloodPackage is what Blood knows of a package.
type bloodPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Entry   string `json:"entry"`
}

func (p *Project) desktop(ctx context.Context) (*bloodPackage, error) {
	if p.Desktop == "" {
		return nil, errors.New("set desktop under [build.blood] to the package of the desktop app")
	}
	out, err := p.Run.Run(ctx, run.Cmd{Name: "blood", Args: []string{"pkg", "info", p.Desktop, "--json"}, Dir: p.Dir, Unset: p.Unset})
	if err != nil {
		return nil, fmt.Errorf("finding the package %s, which desktop under [build.blood] names: %w", p.Desktop, err)
	}
	var pkg bloodPackage
	if err := json.Unmarshal(out, &pkg); err != nil {
		return nil, fmt.Errorf("reading what blood says of the package %s: %w", p.Desktop, err)
	}
	if pkg.Entry == "" {
		return nil, fmt.Errorf("the package %s has no program to build: set entry in its package.blood", p.Desktop)
	}
	return &pkg, nil
}

func (p *Project) compile(ctx context.Context, entry, target, file string) error {
	args := []string{"build", entry, "--release", "-o", file}
	if target != "" {
		args = append(args, "--target", target)
	}
	_, err := p.Run.Run(ctx, run.Cmd{Name: "blood", Args: args, Dir: p.Dir, Env: p.Env, Unset: p.Unset, Interactive: true})
	return err
}

// PackageMacOS builds the app in the empty directory out, for Apple silicon,
// signed with the keychain's identity and the hardened runtime, has Apple
// notarize it and returns a .zip.
func (p *Project) PackageMacOS(ctx context.Context, _, buildNumber, identity string, profiles map[string]string, key notary.Key, out string) (file string, err error) {
	for target := range profiles {
		if target != p.Mac.BundleID {
			return "", fmt.Errorf("appops builds no extension of a Blood app: remove %s under [macos]", target)
		}
	}
	pkg, err := p.desktop(ctx)
	if err != nil {
		return "", err
	}
	app := filepath.Join(out, p.Mac.Name+".app")
	contents := filepath.Join(app, "Contents")
	if err := os.MkdirAll(filepath.Join(contents, "MacOS"), 0o755); err != nil { //nolint:gosec // an app is for every user of a Mac
		return "", fmt.Errorf("making the app: %w", err)
	}
	program := filepath.Join(contents, "MacOS", pkg.Name)
	if err := p.compile(ctx, pkg.Entry, "macos-arm64", program); err != nil {
		return "", err
	}
	needs, err := minimumMacOS(program)
	if err != nil {
		return "", err
	}

	info := [][2]string{
		{"CFBundleInfoDictionaryVersion", "6.0"},
		{"CFBundlePackageType", "APPL"},
		{"CFBundleName", p.Mac.Name},
		{"CFBundleIdentifier", p.Mac.BundleID},
		{"CFBundleExecutable", pkg.Name},
		{"CFBundleShortVersionString", pkg.Version},
		{"CFBundleVersion", buildNumber},
		{"LSMinimumSystemVersion", needs},
	}
	copies := map[string]string{}
	if p.Mac.Icon != "" {
		info = append(info, [2]string{"CFBundleIconFile", "AppIcon"})
		copies[p.Mac.Icon] = filepath.Join("Resources", "AppIcon.icns")
	}
	if profile := profiles[p.Mac.BundleID]; profile != "" {
		copies[profile] = "embedded.provisionprofile"
	}
	for from, to := range copies {
		if err := copyFile(from, filepath.Join(contents, to)); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), infoPlist(info), 0o644); err != nil { //nolint:gosec // as above
		return "", fmt.Errorf("writing the app's Info.plist: %w", err)
	}

	args := []string{"--force", "--options", "runtime", "--timestamp", "--sign", identity}
	if p.Mac.Entitlements != "" {
		args = append(args, "--entitlements", p.Mac.Entitlements)
	}
	if _, err := p.Run.Run(ctx, run.Cmd{Name: "codesign", Args: append(args, app)}); err != nil {
		return "", err
	}
	zip := strings.TrimSuffix(app, ".app") + ".zip"
	return zip, notary.Archive(ctx, p.Run, key, app, zip)
}

// minimumMacOS is the oldest macOS that a program runs on. The program itself
// says so: Blood ignores some values of MACOSX_DEPLOYMENT_TARGET.
func minimumMacOS(program string) (string, error) {
	file, err := macho.Open(program)
	if err != nil {
		return "", fmt.Errorf("reading the program that Blood built: %w", err)
	}
	defer func() { _ = file.Close() }()
	const buildVersion = 0x32 // LC_BUILD_VERSION: the command, its size, the platform and the version
	for _, load := range file.Loads {
		if raw := load.Raw(); len(raw) >= 16 && file.ByteOrder.Uint32(raw) == buildVersion {
			version := file.ByteOrder.Uint32(raw[12:])
			return fmt.Sprintf("%d.%d.%d", version>>16, version>>8&0xff, version&0xff), nil
		}
	}
	return "", errors.New("the program that Blood built does not say which macOS it needs")
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("reading a file of the app: %w", err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o755), os.WriteFile(to, data, 0o644)); err != nil { //nolint:gosec // as above
		return fmt.Errorf("writing a file of the app: %w", err)
	}
	return nil
}

func infoPlist(entries [][2]string) []byte {
	var b strings.Builder
	b.WriteString(xml.Header + `<plist version="1.0"><dict>`)
	for _, entry := range entries {
		b.WriteString("<key>" + entry[0] + "</key><string>")
		_ = xml.EscapeText(&b, []byte(entry[1])) // a Builder takes every write
		b.WriteString("</string>")
	}
	b.WriteString("<key>NSHighResolutionCapable</key><true/></dict></plist>\n")
	return []byte(b.String())
}
