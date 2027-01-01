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

// signedFor returns the bundle IDs that the profile files cover, all of which
// have to be active and of one kind.
func (w *world) signedFor(kind string, files []string) ([]string, error) {
	var bundles []string
	for _, file := range files {
		id, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(w.profiles, func(p *profile) bool { return p.id == string(id) && p.kind == kind && p.state == "ACTIVE" })
		if i < 0 {
			return nil, fmt.Errorf("%s is not a valid %s profile", file, kind)
		}
		for identifier, resource := range w.bundleIDs {
			if resource == w.profiles[i].bundle {
				bundles = append(bundles, identifier)
			}
		}
	}
	slices.Sort(bundles)
	return bundles, nil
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
			ipa, err := readApp(words[2])
			if err != nil {
				return fail("%v", err)
			}
			if _, err := os.ReadFile(w.buildEnv["NSH_APP_STORE_PRIVATE_KEY"]); err != nil || w.buildEnv["NSH_APP_STORE_KEY_ID"] != "KEY123" || w.buildEnv["NSH_APP_STORE_ISSUER_ID"] != "issuer-1" {
				return fail("App Store Connect HTTP 401")
			}
			appID, given := w.buildEnv["NSH_APP_STORE_APP_ID"]
			if !given {
				return fail("set the app's Apple ID in nsh.json `store.ios.appId`, or give --app-id")
			}
			if appID != w.apps[ipa.ID] {
				return fail("the app ID `%s` is not the app's", appID)
			}
			w.uploads = append(w.uploads, "ios "+ipa.Build)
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
		if w.goos != "darwin" || !w.signsWith(flags["sign"]) {
			return fail("codesign failed: %s: no identity found", flags["sign"])
		}
		if app.Bundles, err = w.signedFor("IOS_APP_STORE", profiles); err != nil {
			return fail("%v", err)
		}
		if !slices.Contains(app.Bundles, app.ID) {
			return fail("no profile covers %s", app.ID)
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
		if w.goos != "darwin" || !w.signsWith(flags["sign"]) {
			return fail("codesign failed: %s: no identity found", flags["sign"])
		}
		if len(profiles) > 1 {
			return fail("a macOS package takes one --profile, the app's")
		}
		if app.Bundles, err = w.signedFor("MAC_APP_DIRECT", profiles); err != nil {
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
	app, err := readApp(filepath.Join(args[len(args)-2], "Contents", "Info.plist"))
	if err != nil {
		return err
	}
	return app.write(args[len(args)-1])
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
		key, err := os.ReadFile(flags["key"])
		if err != nil || !strings.Contains(string(key), "PRIVATE KEY") || flags["key-id"] != "KEY123" || flags["issuer"] != "issuer-1" {
			return fail("HTTP status code: 401. Unauthenticated.")
		}
		if words[1] == "log" {
			return []byte(`{"issues": [{"message": "The signature does not include a secure timestamp."}]}`), nil
		}
		app, err := readApp(words[2])
		if err != nil {
			return fail("%v", err)
		}
		if w.notaryRejects {
			return []byte(`{"id": "submission-1", "status": "Invalid", "message": "Processing complete"}`), nil
		}
		w.notarized = append(w.notarized, app.ID+" "+app.Build)
		return []byte(`{"id": "submission-1", "status": "Accepted", "message": "Processing complete"}`), nil
	case "stapler staple":
		path := filepath.Join(words[2], "Contents", "Info.plist")
		app, err := readApp(path)
		if err != nil || !slices.Contains(w.notarized, app.ID+" "+app.Build) {
			return fail("The staple and validate action failed! Error 65.")
		}
		app.Stapled = true
		return nil, app.write(path)
	}
	w.t.Errorf("unexpected xcrun command: %v", cmd.Args)
	return fail("unknown command")
}
