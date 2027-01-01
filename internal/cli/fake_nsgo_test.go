package cli_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/auron-labs/appops/internal/run"
)

// nsgo builds and publishes as the NSGo 0.8 that a module pins does.
func (w *world) nsgo(cmd run.Cmd) error {
	fail := func(format string, args ...any) error {
		err := fmt.Errorf(format, args...)
		return &run.Error{Name: "go", Args: cmd.Args, Stderr: err.Error(), Err: err}
	}
	w.sawEnvironment(cmd)
	var words []string
	flags := map[string]string{}
	for args := cmd.Args[2:]; len(args) > 0; args = args[1:] {
		name, value, given := strings.Cut(strings.TrimPrefix(args[0], "-"), "=")
		switch {
		case !strings.HasPrefix(args[0], "-"):
			words = append(words, args[0])
		case given || name == "installers":
			flags[name] = value
		default:
			flags[name] = args[1]
			args = args[1:]
		}
	}
	var config struct {
		Name  string `yaml:"name"`
		ID    string `yaml:"id"`
		Build struct {
			SkipInstallers []string `yaml:"skip_installers"`
		} `yaml:"build"`
		Updates struct {
			Channel string `yaml:"channel"`
		} `yaml:"updates"`
	}
	data, err := os.ReadFile(filepath.Join(cmd.Dir, "nsgo.yaml"))
	if err != nil || yaml.Unmarshal(data, &config) != nil {
		return fail("no nsgo.yaml")
	}

	if words[0] == "publish" {
		switch {
		case flags["target"] == "android":
			if _, err := os.Stat(strings.TrimSuffix(words[1], ".aab") + "-symbols.zip"); err != nil {
				w.t.Error("the release has no native debug symbols")
			}
			err = w.release(words[1], flags["track"], w.buildEnv["NSGO_PLAY_SERVICE_ACCOUNT"])
		case w.goos != "darwin":
			err = errors.New("publish ios runs on macOS with Xcode")
		default:
			err = w.upload(words[2], w.buildEnv["NSGO_APP_STORE_KEY"], w.buildEnv["NSGO_APP_STORE_KEY_ID"], w.buildEnv["NSGO_APP_STORE_ISSUER"])
		}
		if err != nil {
			return fail("%v", err)
		}
		return nil
	}

	if w.buildBroken {
		return fail("exit status 1")
	}
	app := fakeApp{ID: config.ID, Build: flags["build-number"]}
	if flags["id"] != "" {
		app.ID = flags["id"]
	}
	target := flags["target"]
	name := strings.ToLower(config.Name) + "-1.0.0-" + strings.ReplaceAll(target, "_", "-")
	release := filepath.Join(flags["output"], "releases", name)
	switch target {
	case "ios":
		bundles := map[string]string{
			"profile": app.ID, "widgets-profile": app.ID + ".widgets", "share-profile": app.ID + ".share",
			"clip-profile": app.ID + ".Clip", "keyboard-profile": app.ID + ".keyboard",
		}
		for flag, file := range flags {
			if !strings.HasSuffix(flag, "profile") {
				continue
			}
			bundle := fakeApp{ID: bundles[flag]}
			if err := w.codesign(&bundle, flags["sign"], "IOS_APP_STORE", []string{file}); err != nil {
				return fail("-%s: %v", flag, err)
			}
			app.Bundles = append(app.Bundles, bundle.ID)
		}
		if !slices.Contains(app.Bundles, app.ID) {
			return fail("no profile covers %s", app.ID)
		}
		return app.write(release + ".ipa")
	case "android":
		if flags["channel"] != "store" {
			return app.write(release + ".apk")
		}
		if err := opensKeystore(flags["keystore"], w.buildEnv["NSGO_KEYSTORE_PASSWORD"], flags["key-alias"]); err != nil {
			return fail("%v", err)
		}
		return errors.Join(app.write(release+".aab"), app.write(release+"-symbols.zip"))
	case "macos_universal":
		if err := w.codesign(&app, flags["sign"], "MAC_APP_DIRECT", nil); err != nil {
			return fail("%v", err)
		}
		if err := checkNotaryKey(w.buildEnv["NSGO_NOTARY_KEY"], w.buildEnv["NSGO_NOTARY_KEY_ID"], w.buildEnv["NSGO_NOTARY_ISSUER"]); err != nil {
			return fail("notarization of %s.dmg failed: %v", name, err)
		}
		if !w.notarize(app) {
			return fail("notarization of %s.dmg failed: Invalid\n%s", name, notaryLog)
		}
		app.Stapled = true
		channel, given := flags["channel"]
		if !given {
			channel = config.Updates.Channel
		}
		skipped := strings.Join(config.Build.SkipInstallers, ",")
		if systems, given := flags["skip-installers"]; given {
			skipped = systems
		}
		switch {
		case channel == "store":
			return app.write(release + ".pkg")
		case channel == "steam", strings.Contains(skipped, "macos"):
			return nil
		}
		return app.write(release + ".dmg")
	}
	return app.write(filepath.Join(flags["output"], name, "app"))
}
