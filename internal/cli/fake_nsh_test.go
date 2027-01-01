package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pavlo-v-chernykh/keystore-go/v4"

	"github.com/auron-labs/appops/internal/run"
)

// fakeApp is what a build tool writes as an .ipa, .aab or .app, and ditto as a
// .zip.
type fakeApp struct {
	ID      string   `json:"id"`
	Build   string   `json:"build"`
	Bundles []string `json:"bundles,omitempty"` // that a profile covers
	Needs   string   `json:"needs,omitempty"`   // the oldest macOS
	Stapled bool     `json:"stapled,omitempty"`
}

func (a fakeApp) write(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(a)
	return os.WriteFile(path, data, 0o600)
}

func readApp(path string) (app fakeApp, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return app, err
	}
	return app, json.Unmarshal(data, &app)
}

// codesign signs the app, whose extensions are the bundles that the other
// profile files cover. They all have to be active and of one kind.
func (w *world) codesign(app *fakeApp, identity, kind string, files []string) error {
	if w.goos != "darwin" || !w.signsWith(identity) {
		return fmt.Errorf("codesign failed: %s: no identity found", identity)
	}
	for _, file := range files {
		id, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(w.profiles, func(p *profile) bool { return p.id == string(id) && p.kind == kind && p.state == "ACTIVE" })
		if i < 0 {
			return fmt.Errorf("%s is not a valid %s profile", file, kind)
		}
		for identifier, resource := range w.bundleIDs {
			if resource == w.profiles[i].bundle {
				app.Bundles = append(app.Bundles, identifier)
			}
		}
	}
	slices.Sort(app.Bundles)
	if len(files) > 0 && !slices.Contains(app.Bundles, app.ID) {
		return fmt.Errorf("no profile covers %s", app.ID)
	}
	return nil
}

// upload is App Store Connect taking an .ipa.
func (w *world) upload(ipa, keyFile, keyID, issuer string) error {
	key, err := os.ReadFile(keyFile)
	if err != nil || !strings.Contains(string(key), "PRIVATE KEY") || keyID != "KEY123" || issuer != "issuer-1" {
		return errors.New("App Store Connect HTTP 401")
	}
	app, err := readApp(ipa)
	if err != nil {
		return err
	}
	if w.apps[app.ID] == "" {
		return errors.New("no app record for " + app.ID)
	}
	w.uploads = append(w.uploads, "ios "+app.Build)
	return nil
}

// opensKeystore reports whether the password and the alias open the keystore.
func opensKeystore(path, password, alias string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	store := keystore.New()
	if err := store.Load(file, []byte(password)); err != nil {
		return err
	}
	_, err = store.GetPrivateKeyEntry(alias, []byte(password))
	return err
}

// release is Google Play taking an .aab.
func (w *world) release(aab, track, account string) error {
	key, err := os.ReadFile(account)
	if err != nil || !strings.Contains(string(key), "client_email") {
		return errors.New("not a service account's JSON key")
	}
	app, err := readApp(aab)
	if err != nil {
		return err
	}
	if w.playNeedsFirst {
		return errors.New("HTTP 404: Package not found: " + app.ID)
	}
	w.released = append(w.released, strings.Join([]string{track, app.ID, app.Build}, " "))
	return nil
}

// nsh packages and publishes as NSH 0.12 does.
func (w *world) nsh(cmd run.Cmd) error {
	words, flags := parse(cmd.Args)
	fail := func(format string, args ...any) error {
		err := fmt.Errorf(format, args...)
		return &run.Error{Name: "nsh", Args: cmd.Args, Stderr: err.Error(), Err: err}
	}
	w.sawEnvironment(cmd)
	var config struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	}
	data, err := os.ReadFile(filepath.Join(cmd.Dir, "nsh.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		return fail("no nsh.json")
	}

	if words[0] == "publish" {
		switch words[1] {
		case "ios":
			if w.goos != "darwin" {
				return fail("nsh publish ios runs on macOS")
			}
			if flags["no-wait"] == "" {
				w.t.Error("nsh publish ios would go on to edit the App Store version")
			}
			if ipa, err := readApp(words[2]); err != nil || w.buildEnv["NSH_APP_STORE_APP_ID"] != w.apps[ipa.ID] {
				return fail("set the app's Apple ID in nsh.json `store.ios.appId`, or give --app-id")
			}
			if err := w.upload(words[2], w.buildEnv["NSH_APP_STORE_PRIVATE_KEY"], w.buildEnv["NSH_APP_STORE_KEY_ID"], w.buildEnv["NSH_APP_STORE_ISSUER_ID"]); err != nil {
				return fail("%v", err)
			}
			return nil
		case "android":
			if aab, err := readApp(words[2]); err != nil || aab.ID != flags["package"] {
				return fail("the bundle is not %s", flags["package"])
			}
			if err := w.release(words[2], flags["track"], w.buildEnv["NSH_PLAY_CREDENTIALS"]); err != nil {
				return fail("%v", err)
			}
			return nil
		}
		return fail("no such platform: %s", words[1])
	}

	if w.buildBroken {
		return fail("exit status 1")
	}
	app := fakeApp{ID: config.ID, Build: flags["build"]}
	if flags["id"] != "" {
		app.ID = flags["id"]
	}
	profiles := []string{}
	for i, arg := range cmd.Args {
		if arg == "--profile" {
			profiles = append(profiles, cmd.Args[i+1])
		}
	}
	out := filepath.Join(flags["out"], config.Name)
	switch target := flags["target"]; target {
	case "ios":
		if err := w.codesign(&app, flags["sign"], "IOS_APP_STORE", profiles); err != nil {
			return fail("%v", err)
		}
		return app.write(out + ".ipa")
	case "android":
		if flags["format"] != "aab" {
			return app.write(out + ".apk")
		}
		if err := opensKeystore(flags["keystore"], w.buildEnv["NSH_KEYSTORE_PASSWORD"], flags["key-alias"]); err != nil {
			return fail("jarsigner: %v", err)
		}
		return app.write(out + ".aab")
	case "macos":
		if len(profiles) > 1 {
			return fail("a macOS package takes one --profile, the app's")
		}
		if err := w.codesign(&app, flags["sign"], "MAC_APP_DIRECT", profiles); err != nil {
			return fail("%v", err)
		}
		return app.write(filepath.Join(out+".app", "Contents", "Info.plist"))
	case "linux", "windows":
		if w.goos != target {
			return fail("nsh-%s-app for %s not found", target, target)
		}
	}
	return app.write(filepath.Join(out, "app"))
}

// ditto zips an app.
func (w *world) ditto(args []string) error {
	app, err := readBundle(args[len(args)-2])
	if err != nil {
		return err
	}
	return app.write(args[len(args)-1])
}

// notaryLog is Apple's reason for a rejection.
const notaryLog = `{"issues": [{"message": "The signature does not include a secure timestamp."}]}`

// checkNotaryKey is Apple's notary service taking an API key.
func checkNotaryKey(keyFile, keyID, issuer string) error {
	key, err := os.ReadFile(keyFile)
	if err != nil || !strings.Contains(string(key), "PRIVATE KEY") || keyID != "KEY123" || issuer != "issuer-1" {
		return errors.New("HTTP status code: 401")
	}
	return nil
}

// notarize reports whether Apple notarizes the app.
func (w *world) notarize(app fakeApp) bool {
	if w.notaryRejects {
		return false
	}
	w.notarized = append(w.notarized, app.ID+" "+app.Build)
	return true
}

// xcrun runs Apple's notary tools.
func (w *world) xcrun(cmd run.Cmd) ([]byte, error) {
	words, flags := parse(cmd.Args)
	fail := func(format string, args ...any) ([]byte, error) {
		err := fmt.Errorf(format, args...)
		return nil, &run.Error{Name: "xcrun", Args: cmd.Args, Stderr: err.Error(), Err: err}
	}
	switch strings.Join(words[:2], " ") {
	case "notarytool store-credentials":
		return w.storeNotaryKey(strings.Join(words, " "), flags)
	case "notarytool submit", "notarytool log":
		if err := checkNotaryKey(flags["key"], flags["key-id"], flags["issuer"]); err != nil {
			return fail("%v", err)
		}
		if words[1] == "log" {
			return []byte(notaryLog), nil
		}
		app, err := readApp(words[2])
		if err != nil {
			return fail("%v", err)
		}
		if !w.notarize(app) {
			return []byte(`{"id": "submission-1", "status": "Invalid", "message": "Processing complete"}`), nil
		}
		return []byte(`{"id": "submission-1", "status": "Accepted", "message": "Processing complete"}`), nil
	case "stapler staple":
		app, err := readBundle(words[2])
		if err != nil || !slices.Contains(w.notarized, app.ID+" "+app.Build) {
			return fail("The staple and validate action failed! Error 65.")
		}
		info := filepath.Join(words[2], "Contents", "Info.plist")
		if _, err := readApp(info); err != nil {
			return nil, os.WriteFile(filepath.Join(words[2], "Contents", "CodeResources"), nil, 0o600)
		}
		app.Stapled = true
		return nil, app.write(info)
	}
	w.t.Errorf("unexpected xcrun command: %v", cmd.Args)
	return fail("unknown command")
}
