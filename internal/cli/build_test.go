package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// mac gives the run a home of its own and returns a check that the build left
// no signing files or keychain behind.
func mac(t *testing.T, w *world) (left func()) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return func() {
		t.Helper()
		if len(w.keychains) != 0 || len(w.searchList) != 1 {
			t.Errorf("the run left keychains %v and search list %v", w.keychains, w.searchList)
		}
		if files, _ := filepath.Glob(filepath.Join(home, "Library", "*", "Provisioning Profiles", "*")); len(files) != 0 {
			t.Errorf("the run left profiles: %v", files)
		}
		if files, _ := filepath.Glob(filepath.Join(home, "Library", "Developer", "Xcode", "UserData", "Provisioning Profiles", "*")); len(files) != 0 {
			t.Errorf("the run left profiles: %v", files)
		}
	}
}

const (
	omnomXcode = `entitlements = "App.entitlements"
workspace = "Omnom.xcworkspace"
scheme = "Omnom"
`
	omnomTV = "\n[tvos]\nscheme = \"Omnom TV\"\n"
)

func TestIOSBuildUploadsBothPlatformsWithXcodeFromInfisical(t *testing.T) {
	w := newWorld(t)
	config := strings.Replace(omnom, "entitlements = \"App.entitlements\"\n", omnomXcode, 1) + omnomTV
	config = strings.Replace(config, "[infisical]\n", "[infisical]\nrequired = [\"SENTRY_DSN\"]\n", 1)
	dir := project(t, config)
	w.folders["app-project|prod|/testflight"] = map[string]string{"SENTRY_DSN": "https://key@sentry.example/1"}
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	w.schemes = map[string][]string{
		"Omnom":    {"com.auronlabs.omnom", "com.auronlabs.omnom.share"},
		"Omnom TV": {"com.auronlabs.omnom"},
	}
	changes, writes := len(w.changes), w.writes
	left := mac(t, w)

	out, err := appops(w, dir, "ios", "build", "--build-number", "42")
	if err != nil {
		t.Fatalf("ios build: %v\n%s", err, out)
	}
	if !slices.Equal(w.uploads, []string{"ios 42", "tvos 42"}) {
		t.Errorf("uploads = %v", w.uploads)
	}
	if w.buildEnv["SENTRY_DSN"] == "" {
		t.Error("the build was not given the secret the project requires")
	}
	if len(w.changes) != changes || w.writes != writes {
		t.Errorf("a build changed the setup: %v", w.changes[changes:])
	}
	left()

	w.buildBroken = true
	if out, err := appops(w, dir, "ios", "build"); err == nil {
		t.Fatalf("a failed archive passed:\n%s", out)
	}
	left()
}

func TestIOSBuildRunsMyGoWithTheSecretsOfAJob(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	mygo := `{"name": "Omnom", "identifier": "com.auronlabs.omnom", "ios": {"team": "TEAM123"}}` + "\n"
	writeFiles(t, dir, map[string]string{"mygo.json": mygo})
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	stored := w.folders["app-project|prod|/testflight"]
	for name, value := range stored {
		t.Setenv(name, value)
	}
	// A job reaches no Infisical.
	delete(w.folders, "app-project|prod|/testflight")
	left := mac(t, w)

	out, err := appops(w, dir, "ios", "build")
	if err != nil {
		t.Fatalf("ios build: %v\n%s", err, out)
	}
	if len(w.uploads) != 1 || w.uploads[0] == "ios " {
		t.Errorf("uploads = %v", w.uploads)
	}
	for _, name := range []string{"IOS_DISTRIBUTION_P12_B64", "IOS_DISTRIBUTION_P12_PASSWORD", "ASC_PRIVATE_KEY_B64", "IOS_PROVISIONING_PROFILE_B64"} {
		if _, ok := w.buildEnv[name]; ok {
			t.Errorf("the build tool saw %s", name)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "mygo.json")); string(after) != mygo {
		t.Errorf("mygo.json was left changed:\n%s", after)
	}
	left()

	t.Setenv("IOS_SHARE_PROVISIONING_PROFILE_B64", "")
	_, err = appops(w, dir, "ios", "build")
	if err == nil || !strings.Contains(err.Error(), "IOS_SHARE_PROVISIONING_PROFILE_B64 not set") {
		t.Errorf("want the missing secret named, got %v", err)
	}
	left()
}

func TestIOSBuildLinksTheSecretsIntoMyGo(t *testing.T) {
	w := newWorld(t)
	config := strings.Replace(omnom, "name =", "ldflags = \"-X app/api.BaseURL=${API_URL}\"\nname =", 1)
	config = strings.Replace(config, "[infisical]\n", "[infisical]\nrequired = [\"API_URL\"]\n", 1)
	dir := project(t, config)
	writeFiles(t, dir, map[string]string{"mygo.json": `{"name": "Omnom", "identifier": "com.auronlabs.omnom"}`})
	t.Setenv("API_URL", "")
	w.folders["app-project|prod|/testflight"] = map[string]string{"API_URL": "https://omnom.example/api"}
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	left := mac(t, w)

	if out, err := appops(w, dir, "ios", "build"); err != nil {
		t.Fatalf("ios build: %v\n%s", err, out)
	}
	if got, want := w.buildEnv["MYGO_LDFLAGS"], "-X app/api.BaseURL=https://omnom.example/api"; got != want {
		t.Errorf("MYGO_LDFLAGS = %q, want %q", got, want)
	}
	left()

	delete(w.folders["app-project|prod|/testflight"], "API_URL")
	w.uploads = nil
	_, err := appops(w, dir, "ios", "build")
	if err == nil || !strings.Contains(err.Error(), "uses API_URL") {
		t.Errorf("want the unset secret named, got %v", err)
	}
	if len(w.uploads) != 0 {
		t.Errorf("uploaded a build without its address: %v", w.uploads)
	}
	left()
}

func TestIOSBuildSignsMyGoWithFilesOnLinux(t *testing.T) {
	for name, content := range map[string]string{
		"mygo.json":      `{"name": "Omnom", "identifier": "com.auronlabs.omnom"}`,
		"mygo.config.ts": "export default defineConfig({})\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := project(t, omnom)
			writeFiles(t, dir, map[string]string{name: content})
			if out, err := appops(w, dir, "ios", "setup"); err != nil {
				t.Fatalf("ios setup: %v\n%s", err, out)
			}
			w.goos = "linux"
			left := mac(t, w)
			removed := func() {
				t.Helper()
				for _, path := range w.signingFiles {
					if fileExists(path) {
						t.Errorf("the run left %s", path)
					}
				}
				left()
			}

			if out, err := appops(w, dir, "ios", "build", "--build-number", "42"); err != nil {
				t.Fatalf("ios build: %v\n%s", err, out)
			}
			if !slices.Equal(w.uploads, []string{"ios 42"}) {
				t.Errorf("uploads = %v", w.uploads)
			}
			if _, ok := w.buildEnv["IOS_DISTRIBUTION_P12_B64"]; ok {
				t.Error("the build tool saw the stored certificate")
			}
			removed()

			w.buildBroken = true
			w.signingFiles = nil
			if out, err := appops(w, dir, "ios", "build"); err == nil {
				t.Fatalf("a failed build passed:\n%s", out)
			}
			if w.signingFiles == nil {
				t.Fatal("the failed build never got its signing files")
			}
			removed()
		})
	}
}

func TestIOSBuildNeedsAMacForXcode(t *testing.T) {
	for name, tc := range map[string]struct{ goos, build string }{
		"Xcode on Linux":  {"linux", "project = \"A.xcodeproj\"\nscheme = \"A\"\n"},
		"MyGo on Windows": {"windows", "mygo = \"app\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.goos = tc.goos
			_, err := appops(w, project(t, strings.Replace(omnom, "name =", tc.build+"name =", 1)), "ios", "build")
			if err == nil || !strings.Contains(err.Error(), "needs a Mac") {
				t.Errorf("want it to ask for a Mac, got %v", err)
			}
		})
	}
}

func TestIOSBuildSaysWhatItCannotBuild(t *testing.T) {
	w := newWorld(t)
	for name, tc := range map[string]struct{ config, want string }{
		"nothing to build":     {omnom, "workspace or project with scheme"},
		"no scheme":            {strings.Replace(omnom, "name =", "project = \"App.xcodeproj\"\nname =", 1), "set scheme under [ios]"},
		"tvOS without scheme":  {strings.Replace(omnom, "name =", "project = \"A.xcodeproj\"\nscheme = \"A\"\nname =", 1) + "\n[tvos]\n", "set scheme under [tvos]"},
		"tvOS with MyGo":       {strings.Replace(omnom, "name =", "mygo = \"app\"\nname =", 1) + "\n[tvos]\n", "MyGo builds no tvOS app"},
		"iOS with Blood":       {omnom + "\n[build.blood]\nios = \"ios/build.sh\"\n", "Xcode project that links it"},
		"tvOS with NSH":        {omnom + "\n[tvos]\n\n[build]\nnsh = \"app\"\n", "no tvOS app with NSH"},
		"ldflags with Xcode":   {strings.Replace(omnom, "name =", "project = \"A.xcodeproj\"\nscheme = \"A\"\nldflags = \"-s\"\nname =", 1), "not an Xcode one"},
		"two kinds of project": {strings.Replace(omnom, "name =", "mygo = \"app\"\nscheme = \"A\"\nname =", 1), "not both"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := appops(w, project(t, tc.config), "ios", "build")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
		})
	}
}
