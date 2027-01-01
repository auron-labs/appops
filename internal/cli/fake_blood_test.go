package cli_test

import (
	"debug/macho"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/auron-labs/appops/internal/run"
)

// blood compiles as Blood 0.0.28 does, in a workspace with the package
// omnom.desktop.
func (w *world) blood(cmd run.Cmd) ([]byte, error) {
	fail := func(message string) ([]byte, error) {
		err := errors.New(message)
		return nil, &run.Error{Name: "blood", Args: cmd.Args, Stderr: err.Error(), Err: err}
	}
	if _, err := os.Stat(filepath.Join(cmd.Dir, "workspace.blood")); err != nil {
		return fail("no package.blood or workspace.blood")
	}
	if slices.Equal(cmd.Args[:2], []string{"pkg", "info"}) {
		if cmd.Args[2] != "omnom.desktop" {
			return fail("exit status 1")
		}
		return []byte(`{"ok":true,"name":"omnom.desktop","version":"1.2.0","entry":"omnom.desktop.main"}`), nil
	}
	w.sawEnvironment(cmd)
	if w.buildBroken {
		return fail("exit status 1")
	}
	if cmd.Args[0] != "build" || cmd.Args[1] != "omnom.desktop.main" {
		return fail("no such program")
	}
	target := argument(cmd.Args, "--target")
	if target == "" {
		target = w.goos
	}
	file := argument(cmd.Args, "-o")
	program := []byte(target)
	if target == "macos-arm64" {
		// A Mach-O header and the load command that says which macOS it needs.
		// Blood ignores a MACOSX_DEPLOYMENT_TARGET below 14.4.
		needs := uint32(15 << 16)
		if w.buildEnv["MACOSX_DEPLOYMENT_TARGET"] == "14.4" {
			needs = 14<<16 | 4<<8
		}
		program, _ = binary.Append(nil, binary.LittleEndian, []uint32{
			macho.Magic64, uint32(macho.CpuArm64), 0, uint32(macho.TypeExec), 1, 24, 0, 0,
			0x32, 24, 1, needs, needs, 0,
		})
	}
	return nil, errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, program, 0o700))
}

// readBundle reads a signed .app, from the Info.plist that macOS would.
func readBundle(app string) (fakeApp, error) {
	contents := filepath.Join(app, "Contents")
	if found, err := readApp(filepath.Join(contents, "Info.plist")); err == nil {
		return found, nil
	}
	info, err := readPlist(filepath.Join(contents, "Info.plist"))
	if err != nil {
		return fakeApp{}, err
	}
	if _, err := os.Stat(filepath.Join(contents, "_CodeSignature")); err != nil {
		return fakeApp{}, errors.New("code object is not signed at all")
	}
	_, err = os.Stat(filepath.Join(contents, "CodeResources"))
	return fakeApp{ID: info["CFBundleIdentifier"], Build: info["CFBundleVersion"], Needs: info["LSMinimumSystemVersion"], Stapled: err == nil}, nil
}

// readPlist reads the strings of a property list.
func readPlist(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var plist struct {
		Keys   []string `xml:"dict>key"`
		Values []string `xml:"dict>string"`
	}
	if err := xml.Unmarshal(data, &plist); err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for i, value := range plist.Values {
		entries[plist.Keys[i]] = value
	}
	return entries, nil
}

// signBundle is codesign signing an .app that is complete.
func (w *world) signBundle(args []string) error {
	app := args[len(args)-1]
	contents := filepath.Join(app, "Contents")
	info, err := readPlist(filepath.Join(contents, "Info.plist"))
	if err != nil {
		return err
	}
	executable, err := macho.Open(filepath.Join(contents, "MacOS", info["CFBundleExecutable"]))
	if err != nil {
		return fmt.Errorf("code object is not for macOS: %w", err)
	}
	_ = executable.Close()
	if argument(args, "--options") != "runtime" || !slices.Contains(args, "--timestamp") {
		w.t.Error("Apple notarizes only an app with the hardened runtime and a secure timestamp")
	}
	var profiles []string
	if profile := filepath.Join(contents, "embedded.provisionprofile"); fileExists(profile) {
		profiles = append(profiles, profile)
	}
	if file := argument(args, "--entitlements"); file != "" && !fileExists(file) {
		return fmt.Errorf("%s: cannot read entitlement data", file)
	}
	if err := w.codesign(&fakeApp{ID: info["CFBundleIdentifier"]}, argument(args, "--sign"), "MAC_APP_DIRECT", profiles); err != nil {
		return err
	}
	return os.Mkdir(filepath.Join(contents, "_CodeSignature"), 0o700)
}

// program runs one of the project's own programs.
func (w *world) program(cmd run.Cmd) error {
	w.sawEnvironment(cmd)
	program, ok := w.programs[filepath.Base(cmd.Name)]
	if !ok {
		return &run.Error{Name: cmd.Name, Err: errors.New("no such file or directory")}
	}
	if err := program(); err != nil {
		return &run.Error{Name: cmd.Name, Err: err}
	}
	return nil
}
