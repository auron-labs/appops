package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bloodConfig = `
[build.blood]
desktop = "omnom.desktop"
icon = "Omnom.icns"
web = "web/build.sh"
ios = "ios/build.sh"
`

func TestMacOSBuildMakesAnAppOfABloodProgram(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[macos]\nbundle_id = \"com.auronlabs.omnom.mac\"\nentitlements = \"App.entitlements\"\n"+bloodConfig)
	writeFiles(t, dir, map[string]string{"workspace.blood": "", "Omnom.icns": "icon"})
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}
	left := mac(t, w)

	out, err := appops(w, dir, "macos", "build", "--build-number", "42")
	if err != nil {
		t.Fatalf("macos build: %v\n%s", err, out)
	}
	app, err := readApp(filepath.Join(dir, "dist", "Omnom Recipes.zip"))
	if err != nil || app.ID != "com.auronlabs.omnom.mac" || app.Build != "42" || !app.Stapled {
		t.Errorf("the archive holds %+v, %v", app, err)
	}
	for name := range w.folders["app-project|prod|/testflight"] {
		if w.buildEnv[name] != "" {
			t.Errorf("the compiler saw %s", name)
		}
	}
	left()
}

func TestDesktopBuildsCompileABloodProgram(t *testing.T) {
	w := newWorld(t)
	dir := project(t, bloodConfig)
	writeFiles(t, dir, map[string]string{"workspace.blood": "", "dist/keep": ""})
	w.goos = "linux"
	for target, want := range map[string]struct{ file, target string }{
		"linux":   {"omnom.desktop", "linux"},
		"windows": {"omnom.desktop.exe", "windows-x64"},
	} {
		if out, err := appops(w, dir, target, "build"); err != nil {
			t.Fatalf("%s build: %v\n%s", target, err, out)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "dist", want.file)); err != nil || string(got) != want.target {
			t.Errorf("%s build wrote a program for %q, %v", target, got, err)
		}
	}
}

func TestWebBuildRunsTheProgramOfABloodProject(t *testing.T) {
	w := newWorld(t)
	dir := project(t, bloodConfig)
	site := filepath.Join(dir, "site")
	w.programs = map[string]func() error{"build.sh": func() error { return nil }}
	if _, err := appops(w, dir, "web", "build", "--output", "site"); err == nil || !strings.Contains(err.Error(), "APPOPS_OUTPUT") {
		t.Errorf("want it to say where the website has to go, got %v", err)
	}

	w.programs["build.sh"] = func() error {
		return os.WriteFile(filepath.Join(w.buildEnv["APPOPS_OUTPUT"], "index.html"), []byte(w.buildEnv["APPOPS_BUILD_NUMBER"]), 0o600)
	}
	if out, err := appops(w, dir, "web", "build", "--output", "site", "--build-number", "42"); err != nil {
		t.Fatalf("web build: %v\n%s", err, out)
	}
	if page, err := os.ReadFile(filepath.Join(site, "index.html")); err != nil || string(page) != "42" {
		t.Errorf("the website holds %q, %v", page, err)
	}
}

func TestIOSBuildMakesTheBloodLibraryFirst(t *testing.T) {
	w := newWorld(t)
	dir := project(t, strings.Replace(omnom, "entitlements = \"App.entitlements\"\n", omnomXcode, 1)+bloodConfig)
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	left := mac(t, w)

	// The scheme is in the Xcode project that the program generates.
	w.programs = map[string]func() error{"build.sh": func() error {
		for name := range w.folders["app-project|prod|/testflight"] {
			if w.buildEnv[name] != "" {
				t.Errorf("the program saw %s", name)
			}
		}
		w.schemes = map[string][]string{"Omnom": {"com.auronlabs.omnom", "com.auronlabs.omnom.share"}}
		return nil
	}}
	if out, err := appops(w, dir, "ios", "build", "--build-number", "42"); err != nil {
		t.Fatalf("ios build: %v\n%s", err, out)
	}
	if !slices.Equal(w.uploads, []string{"ios 42"}) {
		t.Errorf("uploads = %v", w.uploads)
	}
	left()

	w.programs["build.sh"] = func() error { return errors.New("exit status 1") }
	if _, err := appops(w, dir, "ios", "build"); err == nil || !strings.Contains(err.Error(), "ios/build.sh") {
		t.Errorf("want it to name the program that failed, got %v", err)
	}
	if len(w.uploads) != 1 {
		t.Errorf("uploads = %v", w.uploads)
	}
	left()
}
