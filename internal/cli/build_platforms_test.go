package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// shipped is an app for every platform, built by the project in app, whose
// secrets are stored.
func shipped(t *testing.T, w *world, build string) (dir string) {
	t.Helper()
	config := strings.Replace(omnom, "[infisical]\n", "[infisical]\nrequired = [\"API_URL\"]\n", 1) + `
[macos]

[android]
package = "com.auronlabs.omnom.android"

[build]
` + build
	dir = project(t, config)
	t.Setenv("API_URL", "")
	w.folders["app-project|prod|/testflight"] = map[string]string{"API_URL": "https://omnom.example/api"}
	for _, setup := range [][]string{{"ios", "setup"}, {"android", "setup", "--service-account", w.serviceAccount(t.TempDir())}} {
		if out, err := appops(w, dir, setup...); err != nil {
			t.Fatalf("%v: %v\n%s", setup, err, out)
		}
	}
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}
	return dir
}

// tools are the build tools for every platform, each with the file that makes a
// directory its project, and the files it writes.
var tools = map[string]struct{ marker, config, aab, mac string }{
	"nsh": {
		marker: "nsh.json", config: `{"name": "Omnom", "id": "com.auronlabs.omnom"}`,
		aab: "Omnom.aab", mac: "Omnom.zip",
	},
	"nsgo": {
		marker: "nsgo.yaml", config: "name: Omnom\nid: com.auronlabs.omnom\n",
		aab: "omnom-1.0.0-android.aab", mac: "omnom-1.0.0-macos-universal.dmg",
	},
}

// eachTool runs a test on a shipped app of each build tool.
func eachTool(t *testing.T, test func(t *testing.T, w *world, dir, tool string)) {
	for tool, project := range tools {
		t.Run(tool, func(t *testing.T) {
			w := newWorld(t)
			dir := shipped(t, w, tool+" = \"app\"\n")
			writeFiles(t, dir, map[string]string{"app/" + project.marker: project.config})
			test(t, w, dir, tool)
		})
	}
}

// keepsSecrets checks that the last build tool got the secrets that the project
// says its build needs, and none that are stored for signing.
func keepsSecrets(t *testing.T, w *world) {
	t.Helper()
	if got := w.buildEnv["API_URL"]; got != "https://omnom.example/api" {
		t.Errorf("the build tool saw API_URL = %q", got)
	}
	for name := range w.folders["app-project|prod|/testflight"] {
		if w.buildEnv[name] != "" && name != "API_URL" {
			t.Errorf("the build tool saw %s", name)
		}
	}
}

// noSigningFiles makes a temporary directory for the run, and returns a check
// that the run left nothing in it.
func noSigningFiles(t *testing.T) (left func()) {
	t.Helper()
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	return func() {
		t.Helper()
		if files, _ := filepath.Glob(filepath.Join(temp, "appops-build-*")); len(files) != 0 {
			t.Errorf("the run left %v", files)
		}
	}
}

func TestIOSBuildUploadsTheAppOfEachTool(t *testing.T) {
	eachTool(t, func(t *testing.T, w *world, dir, tool string) {
		left := mac(t, w)

		out, err := appops(w, dir, "ios", "build", "--build-number", "42")
		if err != nil {
			t.Fatalf("ios build: %v\n%s", err, out)
		}
		if !slices.Equal(w.uploads, []string{"ios 42"}) {
			t.Errorf("uploads = %v", w.uploads)
		}
		keepsSecrets(t, w)
		left()

		// In a job, from the environment alone.
		for name, value := range w.folders["app-project|prod|/testflight"] {
			t.Setenv(name, value)
		}
		w.noInfisicalCLI = true
		if out, err := appops(w, dir, "ios", "build", "--build-number", "43"); err != nil {
			t.Fatalf("ios build in a job: %v\n%s", err, out)
		}
		if !slices.Equal(w.uploads, []string{"ios 42", "ios 43"}) {
			t.Errorf("uploads = %v", w.uploads)
		}
		left()

		if tool == "nsh" {
			// NSH would miss it only once the app is built.
			t.Setenv("ASC_APP_ID", "")
			w.buildEnv = nil
			if _, err := appops(w, dir, "ios", "build"); err == nil || !strings.Contains(err.Error(), "ASC_APP_ID not set") || w.buildEnv != nil {
				t.Errorf("want it to ask for the app ID before it builds, got %v", err)
			}
			left()
		}

		w.goos = "linux"
		if _, err := appops(w, dir, "ios", "build"); err == nil || !strings.Contains(err.Error(), "needs a Mac") {
			t.Errorf("want it to ask for a Mac, got %v", err)
		}
	})
}

func TestAndroidBuildReleasesToATrack(t *testing.T) {
	eachTool(t, func(t *testing.T, w *world, dir, _ string) {
		w.goos = "linux"
		left := noSigningFiles(t)

		out, err := appops(w, dir, "android", "build", "--build-number", "42")
		if err != nil {
			t.Fatalf("android build: %v\n%s", err, out)
		}
		if out, err := appops(w, dir, "android", "build", "--build-number", "43", "--track", "beta"); err != nil {
			t.Fatalf("android build to beta: %v\n%s", err, out)
		}
		if want := []string{"internal com.auronlabs.omnom.android 42", "beta com.auronlabs.omnom.android 43"}; !slices.Equal(w.released, want) {
			t.Errorf("released = %v, want %v", w.released, want)
		}
		keepsSecrets(t, w)
		left()
	})
}

func TestAndroidBuildKeepsABundleThatPlayRefuses(t *testing.T) {
	eachTool(t, func(t *testing.T, w *world, dir, tool string) {
		w.playNeedsFirst = true
		left := noSigningFiles(t)

		_, err := appops(w, dir, "android", "build", "--build-number", "42", "--output", "out")
		bundle := filepath.Join(dir, "out", tools[tool].aab)
		if err == nil || !strings.Contains(err.Error(), bundle) {
			t.Errorf("want the error to say where the bundle is, got %v", err)
		}
		if app, err := readApp(bundle); err != nil || app.Build != "42" {
			t.Errorf("the bundle to upload by hand is %+v, %v", app, err)
		}
		left()
	})
}

func TestMacOSBuildWritesANotarizedArchive(t *testing.T) {
	eachTool(t, func(t *testing.T, w *world, dir, tool string) {
		left := mac(t, w)

		out, err := appops(w, dir, "macos", "build", "--build-number", "42")
		if err != nil {
			t.Fatalf("macos build: %v\n%s", err, out)
		}
		app, err := readApp(filepath.Join(dir, "dist", tools[tool].mac))
		if err != nil || app.Build != "42" || !app.Stapled {
			t.Errorf("the archive holds %+v, %v", app, err)
		}
		keepsSecrets(t, w)
		left()

		w.notaryRejects = true
		_, err = appops(w, dir, "macos", "build", "--build-number", "43")
		if err == nil || !strings.Contains(err.Error(), "secure timestamp") {
			t.Errorf("want Apple's reason, got %v", err)
		}
		if app, _ := readApp(filepath.Join(dir, "dist", tools[tool].mac)); app.Build != "42" {
			t.Errorf("a rejected build replaced the archive: %+v", app)
		}
		left()

		w.goos = "linux"
		if _, err := appops(w, dir, "macos", "build"); err == nil || !strings.Contains(err.Error(), "needs a Mac") {
			t.Errorf("want it to ask for a Mac, got %v", err)
		}
	})
}

func TestNoBuildSeesTheSigningSecretsOfItsJob(t *testing.T) {
	eachTool(t, func(t *testing.T, w *world, dir, _ string) {
		mac(t, w)
		stored := w.folders["app-project|prod|/testflight"]
		for name, value := range stored {
			t.Setenv(name, value)
		}
		w.noInfisicalCLI = true
		for _, platform := range []string{"ios", "android", "macos", "web"} {
			if out, err := appops(w, dir, platform, "build"); err != nil {
				t.Fatalf("%s build: %v\n%s", platform, err, out)
			}
			for name := range stored {
				identifier := name == "ASC_APP_ID" || name == "APPLE_TEAM_ID" || name == "IOS_BUNDLE_ID"
				if w.buildEnv[name] != "" && name != "API_URL" && !identifier {
					t.Errorf("the %s build saw %s", platform, name)
				}
			}
		}
	})
}

func TestMacOSBuildEmbedsTheProfileOfABundleID(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[macos]\nbundle_id = \"com.auronlabs.omnom.mac\"\n\n[[macos.extension]]\nbundle_id = \"com.auronlabs.omnom.mac.share\"\n\n[build]\nnsh = \".\"\n")
	writeFiles(t, dir, map[string]string{"nsh.json": `{"name": "Omnom", "id": "com.auronlabs.omnom"}`})
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}
	left := mac(t, w)
	if out, err := appops(w, dir, "macos", "build"); err != nil {
		t.Fatalf("macos build: %v\n%s", err, out)
	}
	app, err := readApp(filepath.Join(dir, "dist", "Omnom.zip"))
	if err != nil || app.ID != "com.auronlabs.omnom.mac" || !slices.Equal(app.Bundles, []string{"com.auronlabs.omnom.mac"}) {
		t.Errorf("the archive holds %+v, %v", app, err)
	}
	left()
}

func TestMacOSBuildRefusesAProfileThatNSGoCannotEmbed(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[macos]\nbundle_id = \"com.auronlabs.omnom.mac\"\n")
	writeFiles(t, dir, map[string]string{"nsgo.yaml": tools["nsgo"].config})
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}
	left := mac(t, w)
	if _, err := appops(w, dir, "macos", "build"); err == nil || !strings.Contains(err.Error(), "remove bundle_id under [macos]") {
		t.Errorf("want it to say what to change, got %v", err)
	}
	left()
}

func TestMacOSBuildIsADownloadWhateverElseAnNSGoProjectBuilds(t *testing.T) {
	for name, settings := range map[string]string{
		"no Mac installers": "build:\n  skip_installers: [macos]\n",
		"app stores":        "updates:\n  channel: store\n",
		"Steam":             "updates:\n  channel: steam\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := shipped(t, w, "nsgo = \"app\"\n")
			writeFiles(t, dir, map[string]string{"app/nsgo.yaml": tools["nsgo"].config + settings})
			mac(t, w)
			if out, err := appops(w, dir, "macos", "build"); err != nil {
				t.Errorf("macos build: %v\n%s", err, out)
			}
		})
	}
}

func TestIOSBuildGivesEachNSGoExtensionItsProfile(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+` # with .share

[[ios.extension]]
bundle_id = "com.auronlabs.omnom.widgets"

[[ios.extension]]
bundle_id = "com.auronlabs.omnom.Clip"

[[ios.extension]]
bundle_id = "com.auronlabs.omnom.keyboard"
`)
	writeFiles(t, dir, map[string]string{"nsgo.yaml": tools["nsgo"].config})
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	mac(t, w)
	if out, err := appops(w, dir, "ios", "build"); err != nil {
		t.Errorf("ios build: %v\n%s", err, out)
	}
}

func TestIOSBuildRefusesAnExtensionThatNSGoDoesNotMake(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[[ios.extension]]\nbundle_id = \"com.auronlabs.omnom.intents\"\n")
	writeFiles(t, dir, map[string]string{"nsgo.yaml": tools["nsgo"].config})
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	left := mac(t, w)
	if _, err := appops(w, dir, "ios", "build"); err == nil || !strings.Contains(err.Error(), "com.auronlabs.omnom.intents") {
		t.Errorf("want it to name the extension, got %v", err)
	}
	left()
}

func TestWebAndDesktopBuildsNeedNoSigning(t *testing.T) {
	for tool, app := range tools {
		t.Run(tool, func(t *testing.T) {
			w := newWorld(t)
			dir := project(t, "[infisical]\npath = \"/release\"\nrequired = [\"API_URL\"]\n")
			writeFiles(t, dir, map[string]string{app.marker: app.config})
			w.folders["app-project|prod|/release"] = map[string]string{"API_URL": "https://omnom.example/api"}
			t.Setenv("API_URL", "")

			for target, goos := range map[string]string{"web": "linux", "linux": "linux", "windows": "windows"} {
				w.goos = goos
				output := filepath.Join("dist", target)
				if out, err := appops(w, dir, target, "build", "--build-number", "42", "--output", output); err != nil {
					t.Fatalf("%s build: %v\n%s", target, err, out)
				}
				built, err := filepath.Glob(filepath.Join(dir, output, "*", "app"))
				if err != nil || len(built) != 1 {
					t.Fatalf("%s build wrote %v, %v", target, built, err)
				}
				if app, err := readApp(built[0]); err != nil || app.Build != "42" {
					t.Errorf("%s build wrote %+v, %v", target, app, err)
				}
				if got := w.buildEnv["API_URL"]; got != "https://omnom.example/api" {
					t.Errorf("the build tool saw API_URL = %q", got)
				}
			}

			// A job that passes its secrets reaches no Infisical.
			t.Setenv("API_URL", "https://staging.example/api")
			w.noInfisicalCLI = true
			if out, err := appops(w, dir, "web", "build"); err != nil {
				t.Fatalf("web build in a job: %v\n%s", err, out)
			}
			if got := w.buildEnv["API_URL"]; got != "https://staging.example/api" {
				t.Errorf("the build tool saw API_URL = %q", got)
			}
		})
	}
}

func TestBuildsSayWhatTheyNeed(t *testing.T) {
	w := newWorld(t)
	for name, tc := range map[string]struct {
		config, file string
		command      string
		want         string
	}{
		"no project":       {"[android]\npackage = \"a.b\"\n", "", "android", "nsh or nsgo under [build]"},
		"a MyGo project":   {"", "mygo.json", "web", "only the iOS app of a MyGo project"},
		"no Android app":   {"", "nsh.json", "android", "has no [android]"},
		"no Mac app":       {"", "nsh.json", "macos", "has no [macos]"},
		"two projects":     {"[build]\nnsh = \"a\"\nnsgo = \"b\"\n", "", "web", "only one of nsh, nsgo and blood"},
		"two kinds":        {"[build]\nnsh = \"a\"\n[build.blood]\nweb = \"b\"\n", "", "web", "only one of nsh, nsgo and blood"},
		"Android in Blood": {"[android]\npackage = \"a.b\"\n[build.blood]\ndesktop = \"a\"\n", "", "android", "Blood makes no Android app"},
		"no Blood desktop": {"[build.blood]\nweb = \"b\"\n", "", "linux", "set desktop under [build.blood]"},
		"no Blood website": {"[build.blood]\ndesktop = \"b\"\n", "", "web", "set web under [build.blood]"},
		"no Mac bundle ID": {"[macos]\n[build.blood]\ndesktop = \"b\"\n", "", "macos", "[macos] needs bundle_id and name"},
		"no Android setup": {"[android]\npackage = \"a.b\"\n", "nsh.json", "android", "run 'appops android setup'"},
		"no Mac setup":     {"[macos]\n", "nsh.json", "macos", "run 'appops macos setup'"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := project(t, tc.config)
			w.folders["app-project|prod|/release"] = map[string]string{}
			if tc.file != "" {
				writeFiles(t, dir, map[string]string{tc.file: `{"name": "A", "id": "a.b"}`})
			}
			_, err := appops(w, dir, tc.command, "build")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "dist")); err == nil {
				t.Error("it wrote an output directory")
			}
		})
	}
}
