package cli_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pavlo-v-chernykh/keystore-go/v4"

	"github.com/auron-labs/appops/internal/cli"
)

const omnom = `
[team]
apple_id = "dev@example.com"
[team.infisical]
project_id = "team-project"

[infisical]
path = "/testflight"

[ios]
bundle_id = "com.auronlabs.omnom"
name = "Omnom Recipes"
entitlements = "App.entitlements"
app_groups = ["group.com.auronlabs.omnom"]

[[ios.extension]]
bundle_id = "com.auronlabs.omnom.share"
`

// project makes a directory linked to the app's Infisical project, with an
// appops.toml and an entitlements file that asks for iCloud.
func project(t *testing.T, config string) string {
	t.Helper()
	// Nothing from the machine the tests run on.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, name := range []string{"APPLE_ID", "ASC_KEY_INFISICAL_PROJECT_ID", "ASC_KEY_INFISICAL_ENV", "ASC_KEY_INFISICAL_PATH", "INFISICAL_PROJECT_ID", "INFISICAL_DOMAIN", "INFISICAL_API_URL"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"appops.toml":      config,
		".infisical.json":  `{"workspaceId":"app-project"}`,
		"App.entitlements": "ICLOUD\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// userSettings writes the user's own settings file.
func userSettings(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "appops", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// appops runs the command line in dir against the world.
func appops(w *world, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := cli.New(cli.Deps{
		Version:      "test",
		Dir:          dir,
		Out:          &out,
		Run:          w,
		HTTP:         http.DefaultClient,
		Now:          time.Now,
		PollInterval: time.Millisecond,
		PlayURL:      w.play.URL,
	})
	cmd.SetArgs(args)
	cmd.SetErr(&out)
	err := cmd.Execute()
	return out.String(), err
}

func TestIOSSetupCreatesEverythingOnceAndStoresIt(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	userSettings(t, "[team]\ntesters = [\"dev@example.com\"]\n")

	out, err := appops(w, dir, "ios", "setup")
	if err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}

	app, share := w.bundleIDs["com.auronlabs.omnom"], w.bundleIDs["com.auronlabs.omnom.share"]
	if app == "" || share == "" {
		t.Fatalf("bundle IDs not registered: %v", w.bundleIDs)
	}
	if !slices.Contains(w.capabilities[app], "ICLOUD") {
		t.Errorf("the app's entitlements ask for iCloud, but its capabilities are %v", w.capabilities[app])
	}
	for _, bundle := range []string{app, share} {
		if !slices.Contains(w.capabilities[bundle], "APP_GROUPS") || len(w.assigned[bundle]) != 1 {
			t.Errorf("%s has capabilities %v and groups %v", bundle, w.capabilities[bundle], w.assigned[bundle])
		}
	}
	if len(w.certificates) != 1 || len(w.profiles) != 2 {
		t.Fatalf("want 1 certificate and 2 profiles, got %d and %d", len(w.certificates), len(w.profiles))
	}
	if w.webLogins != 1 {
		t.Errorf("signed in to the Apple Account %d times, want once", w.webLogins)
	}
	if !slices.Contains(w.testers["6850000001"], "dev@example.com") {
		t.Errorf("tester not added: %v", w.testers)
	}

	stored := w.folders["app-project|prod|/testflight"]
	for _, name := range []string{
		"ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_B64", "ASC_APP_ID", "APPLE_TEAM_ID", "IOS_BUNDLE_ID",
		"IOS_DISTRIBUTION_P12_B64", "IOS_DISTRIBUTION_P12_PASSWORD", "IOS_PROVISIONING_PROFILE_B64", "IOS_SHARE_PROVISIONING_PROFILE_B64",
	} {
		if stored[name] == "" {
			t.Errorf("%s was not stored", name)
		}
	}
	if stored["ASC_APP_ID"] != "6850000001" || stored["APPLE_TEAM_ID"] != "TEAM123" {
		t.Errorf("stored app %q and team %q", stored["ASC_APP_ID"], stored["APPLE_TEAM_ID"])
	}
	team := w.folders["team-project|prod|/"]
	if team["IOS_DISTRIBUTION_P12_B64"] != stored["IOS_DISTRIBUTION_P12_B64"] || team["IOS_DISTRIBUTION_P12_B64"] == "" {
		t.Error("the team's project does not hold the certificate the app stores")
	}
	if len(w.syncs) != 1 {
		t.Fatalf("want 1 sync, got %d", len(w.syncs))
	}
	destination := w.syncs[0]["destinationConfig"].(map[string]any)
	if destination["owner"] != "auron-labs" || destination["repo"] != "omnom" || w.syncs[0]["secretPath"] != "/testflight" {
		t.Errorf("sync goes to %v from %v", destination, w.syncs[0]["secretPath"])
	}
	for _, secret := range []string{stored["IOS_DISTRIBUTION_P12_PASSWORD"], stored["IOS_DISTRIBUTION_P12_B64"], stored["ASC_PRIVATE_KEY_B64"]} {
		if strings.Contains(out, secret) {
			t.Error("the output holds a secret value")
		}
	}

	// A second run finds every resource.
	changes, writes := len(w.changes), w.writes
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("second ios setup: %v\n%s", err, out)
	}
	if len(w.changes) != changes || w.writes != writes || len(w.syncs) != 1 || w.webLogins != 1 {
		t.Errorf("the second run changed something: %v, %d writes, %d syncs, %d sign-ins",
			w.changes[changes:], w.writes-writes, len(w.syncs), w.webLogins)
	}
	out, err = appops(w, dir, "check")
	if err != nil || !strings.Contains(out, "Everything is in place") {
		t.Errorf("check after setup: %v\n%s", err, out)
	}
}

func TestCheckReportsWhatIsMissingAndChangesNothing(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[android]\npackage = \"com.auronlabs.omnom\"\n")

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) {
		t.Fatalf("check on a new app: %v\n%s", err, out)
	}
	if len(w.changes) != 0 || w.writes != 0 || len(w.syncs) != 0 || w.webLogins != 0 {
		t.Errorf("check changed something: %v, %d writes, %d syncs", w.changes, w.writes, len(w.syncs))
	}
	if _, ok := w.folders["app-project|prod|/testflight"]; ok {
		t.Error("check created the Infisical folder")
	}
	for _, want := range []string{
		"missing com.auronlabs.omnom.share",
		"missing a distribution certificate",
		"missing an app record for com.auronlabs.omnom",
		"missing an upload keystore",
		"missing the team's Play service account",
		"missing a sync of /testflight in prod to auron-labs/omnom",
		"nothing was changed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check does not report %q:\n%s", want, out)
		}
	}
}

func TestIOSSetupReplacesProfilesWhenACapabilityIsAdded(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	before := w.folders["app-project|prod|/testflight"]["IOS_PROVISIONING_PROFILE_B64"]
	shareBefore := w.folders["app-project|prod|/testflight"]["IOS_SHARE_PROVISIONING_PROFILE_B64"]

	if err := os.WriteFile(filepath.Join(dir, "App.entitlements"), []byte("ICLOUD\nPUSH_NOTIFICATIONS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup after the change: %v\n%s", err, out)
	}

	stored := w.folders["app-project|prod|/testflight"]
	if stored["IOS_PROVISIONING_PROFILE_B64"] == before {
		t.Error("the app still stores the profile made before push notifications were turned on")
	}
	if stored["IOS_SHARE_PROVISIONING_PROFILE_B64"] != shareBefore {
		t.Error("the extension's profile was replaced, though nothing about it changed")
	}
	if len(w.profiles) != 2 || len(w.certificates) != 1 {
		t.Errorf("want the stale profile gone and the certificate kept, got %d profiles and %d certificates", len(w.profiles), len(w.certificates))
	}
}

func TestAddingTVOSToAnIOSAppSetsUpBothPlatforms(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	iosBefore := w.folders["app-project|prod|/testflight"]["IOS_PROVISIONING_PROFILE_B64"]

	config := omnom + `
[tvos]
entitlements = "TV.entitlements"

[[tvos.extension]]
bundle_id = "com.auronlabs.omnom.topshelf"
`
	for name, content := range map[string]string{"appops.toml": config, "TV.entitlements": "ICLOUD\nPUSH_NOTIFICATIONS\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	changes := len(w.changes)
	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || len(w.changes) != changes {
		t.Fatalf("check must report tvOS as missing and change nothing: %v, %v\n%s", err, w.changes[changes:], out)
	}
	for _, want := range []string{
		"missing com.auronlabs.omnom.topshelf",
		"missing PUSH_NOTIFICATIONS on com.auronlabs.omnom",
		"missing a tvOS profile for com.auronlabs.omnom",
		"missing the tvOS platform on the app record",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check does not report %q:\n%s", want, out)
		}
	}

	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup with tvOS: %v\n%s", err, out)
	}
	if !w.tvos["6850000001"] {
		t.Error("the app record was not given the tvOS platform")
	}
	app := w.bundleIDs["com.auronlabs.omnom"]
	var kinds []string
	for _, p := range w.profiles {
		if p.state != "ACTIVE" {
			t.Errorf("%s was left %s", p.name, p.state)
		}
		if p.bundle == app {
			kinds = append(kinds, p.kind)
		}
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"IOS_APP_STORE", "TVOS_APP_STORE"}) || len(w.profiles) != 4 {
		t.Errorf("want the app signed for iOS and tvOS among 4 profiles, got %v among %d", kinds, len(w.profiles))
	}
	stored := w.folders["app-project|prod|/testflight"]
	if stored["IOS_PROVISIONING_PROFILE_B64"] == iosBefore {
		t.Error("the iOS app still stores the profile made before tvOS asked for push notifications")
	}
	if stored["TVOS_PROVISIONING_PROFILE_B64"] == "" || stored["TVOS_TOPSHELF_PROVISIONING_PROFILE_B64"] == "" ||
		stored["TVOS_PROVISIONING_PROFILE_B64"] == stored["IOS_PROVISIONING_PROFILE_B64"] {
		t.Error("the tvOS profiles were not stored under their own names")
	}
	topShelf := w.bundleIDs["com.auronlabs.omnom.topshelf"]
	if len(w.assigned[topShelf]) != 1 {
		t.Errorf("the tvOS extension has App Groups %v", w.assigned[topShelf])
	}

	changes, writes := len(w.changes), w.writes
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("second ios setup: %v\n%s", err, out)
	}
	if len(w.changes) != changes || w.writes != writes {
		t.Errorf("the second run changed something: %v, %d writes", w.changes[changes:], w.writes-writes)
	}
}

func TestIOSSetupAdoptsTheCertificateAnAppAlreadyStores(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	// As after a setup by the tool this one replaces: only the app's own
	// project holds the certificate.
	team := w.folders["team-project|prod|/"]
	delete(team, "IOS_DISTRIBUTION_P12_B64")
	delete(team, "IOS_DISTRIBUTION_P12_PASSWORD")

	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	if len(w.certificates) != 1 {
		t.Errorf("a new certificate was created: the account now has %d", len(w.certificates))
	}
	if team["IOS_DISTRIBUTION_P12_B64"] != w.folders["app-project|prod|/testflight"]["IOS_DISTRIBUTION_P12_B64"] {
		t.Error("the team's project was not given the app's certificate")
	}
}

func TestIOSSetupStopsWhenATargetLacksItsAppGroup(t *testing.T) {
	w := newWorld(t)
	w.appGroupsBroken = true
	dir := project(t, omnom)

	out, err := appops(w, dir, "ios", "setup")
	if err == nil || !strings.Contains(err.Error(), "does not have the App Group group.com.auronlabs.omnom") {
		t.Fatalf("want the missing App Group named, got %v\n%s", err, out)
	}
	if len(w.profiles) != 0 {
		t.Errorf("a profile without the App Group was left on the account: %d", len(w.profiles))
	}
	if _, stored := w.folders["app-project|prod|/testflight"]["IOS_PROVISIONING_PROFILE_B64"]; stored {
		t.Error("a profile without the App Group was stored")
	}
}

func TestSetupRestartsAFailedSyncAndNamesMissingWorkflowSecrets(t *testing.T) {
	w := newWorld(t)
	dir := project(t, strings.Replace(omnom, `path = "/testflight"`, "path = \"/testflight\"\nrequired = [\"SENTRY_DSN\"]", 1))
	if out, err := appops(w, dir, "ios", "setup"); !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing SENTRY_DSN") {
		t.Fatalf("want SENTRY_DSN reported missing, got %v\n%s", err, out)
	}
	w.folders["app-project|prod|/testflight"]["SENTRY_DSN"] = "https://key@sentry.example/1"
	w.syncs[0]["syncStatus"] = "failed"
	w.syncs[0]["lastSyncMessage"] = "Resource not accessible by integration"

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "Resource not accessible by integration") {
		t.Errorf("check does not report the failed sync: %v\n%s", err, out)
	}
	if out, err := appops(w, dir, "ios", "setup"); err != nil || w.syncRuns != 1 {
		t.Errorf("setup ran the failed sync %d times, want once: %v\n%s", w.syncRuns, err, out)
	}
}

func TestAndroidSetupStoresAKeystoreAndTheServiceAccount(t *testing.T) {
	w := newWorld(t)
	dir := project(t, "[team.infisical]\nproject_id = \"team-project\"\n\n[android]\npackage = \"com.auronlabs.omnom\"\n")

	out, err := appops(w, dir, "android", "setup", "--service-account", w.serviceAccount(t.TempDir()))
	if err != nil {
		t.Fatalf("android setup: %v\n%s", err, out)
	}
	stored := w.folders["app-project|prod|/release"]
	jks, err := base64.StdEncoding.DecodeString(stored["ANDROID_KEYSTORE_B64"])
	if err != nil || len(jks) == 0 {
		t.Fatalf("no keystore stored: %v", err)
	}
	password := []byte(stored["ANDROID_KEYSTORE_PASSWORD"])
	store := keystore.New()
	if err := store.Load(bytes.NewReader(jks), password); err != nil {
		t.Fatalf("the stored keystore does not open with its stored password: %v", err)
	}
	if _, err := store.GetPrivateKeyEntry(stored["ANDROID_KEY_ALIAS"], password); err != nil {
		t.Errorf("the keystore has no key under the stored alias %q: %v", stored["ANDROID_KEY_ALIAS"], err)
	}
	if stored["PLAY_SERVICE_ACCOUNT_B64"] == "" || stored["PLAY_SERVICE_ACCOUNT_B64"] != w.folders["team-project|prod|/"]["PLAY_SERVICE_ACCOUNT_B64"] {
		t.Error("the service account is not in both the team's project and the app's folder")
	}
	if !strings.Contains(out, "release@example.iam.gserviceaccount.com") || len(w.syncs) != 1 {
		t.Errorf("want the service account named and one sync, got %d syncs:\n%s", len(w.syncs), out)
	}

	// The key Google Play knows must never be replaced.
	if out, err := appops(w, dir, "android", "setup"); err != nil {
		t.Fatalf("second android setup: %v\n%s", err, out)
	}
	if w.folders["app-project|prod|/release"]["ANDROID_KEYSTORE_B64"] != stored["ANDROID_KEYSTORE_B64"] {
		t.Error("the second run replaced the upload keystore")
	}

	w.playStatus = http.StatusNotFound
	out, err = appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "Play Console has no app with this package") {
		t.Errorf("check with no app in Play Console: %v\n%s", err, out)
	}
}

func TestAndroidSetupGuidesThroughANewPlayApp(t *testing.T) {
	w := newWorld(t)
	w.playStatus = http.StatusNotFound
	dir := project(t, omnom+"\n[android]\npackage = \"com.auronlabs.omnom\"\n")

	out, err := appops(w, dir, "android", "setup", "--service-account", w.serviceAccount(t.TempDir()))
	if !errors.Is(err, cli.ErrMissing) {
		t.Fatalf("android setup without an app in Play Console: %v\n%s", err, out)
	}
	for _, want := range []string{`"Omnom Recipes"`, "release@example.iam.gserviceaccount.com", "sign it with the upload keystore at /testflight in prod"} {
		if !strings.Contains(out, want) {
			t.Errorf("the steps do not name %s:\n%s", want, out)
		}
	}
	if len(w.opened) != 1 || !strings.HasPrefix(w.opened[0], "https://play.google.com/console/") {
		t.Errorf("want Play Console opened once, got %v", w.opened)
	}
	// The first bundle is signed with the keystore, so it must be there already.
	if w.folders["app-project|prod|/testflight"]["ANDROID_KEYSTORE_B64"] == "" {
		t.Error("the upload keystore was not stored")
	}

	if _, err := appops(w, dir, "check"); !errors.Is(err, cli.ErrMissing) || len(w.opened) != 1 {
		t.Errorf("check opened the browser: %v, %v", w.opened, err)
	}
	w.playStatus = http.StatusOK
	if out, err := appops(w, dir, "android", "setup"); err != nil || len(w.opened) != 1 {
		t.Errorf("android setup once the app exists: %v, opened %v\n%s", err, w.opened, out)
	}
}

// listingProject is an Android app that is set up and has a store listing.
func listingProject(t *testing.T, w *world) string {
	t.Helper()
	dir := project(t, "[team.infisical]\nproject_id = \"team-project\"\n\n[android]\npackage = \"com.auronlabs.omnom\"\nlisting = \"store\"\n")
	writeFiles(t, filepath.Join(dir, "store"), map[string]string{
		"en-US/title.txt":                       "Omnom\n",
		"en-US/short_description.txt":           "Recipes",
		"en-US/full_description.txt":            "--All your recipes--\r\nin one place\n",
		"en-US/changelogs/default.txt":          "Fixes",
		"en-US/images/icon.png":                 "icon",
		"en-US/images/phoneScreenshots/1.png":   "first",
		"en-US/images/phoneScreenshots/2.png":   "second",
		"en-US/images/phoneScreenshots/.hidden": "",
	})
	if out, err := appops(w, dir, "android", "setup", "--service-account", w.serviceAccount(t.TempDir())); err != nil {
		t.Fatalf("android setup: %v\n%s", err, out)
	}
	return dir
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAndroidListingPublishesWhatDiffers(t *testing.T) {
	w := newWorld(t)
	dir := listingProject(t, w)
	w.listings["en-US"] = &storeListing{
		text:   map[string]string{"title": "Old"},
		images: map[string][]string{"phoneScreenshots": {sha("first"), sha("stale")}, "featureGraphic": {sha("graphic")}},
	}
	w.listings["fr-FR"] = &storeListing{text: map[string]string{"title": "Miam"}}

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing text, icon, phoneScreenshots in en-US") {
		t.Errorf("check does not report the differences: %v\n%s", err, out)
	}
	if w.commits != 0 || w.edit != nil || w.listings["en-US"].text["title"] != "Old" {
		t.Errorf("check changed the listing or left an edit open: %d commits", w.commits)
	}

	if out, err := appops(w, dir, "android", "listing"); err != nil {
		t.Fatalf("android listing: %v\n%s", err, out)
	}
	en := w.listings["en-US"]
	if en.text["title"] != "Omnom" || en.text["fullDescription"] != "--All your recipes--\nin one place" {
		t.Errorf("the store shows %q", en.text)
	}
	if !slices.Equal(en.images["phoneScreenshots"], []string{sha("first"), sha("second")}) || len(en.images["icon"]) != 1 {
		t.Errorf("the stale screenshot was not replaced: %v", en.images)
	}
	if len(en.images["featureGraphic"]) != 1 || w.listings["fr-FR"] == nil {
		t.Error("an image type or a language without files was removed")
	}

	if out, err := appops(w, dir, "android", "listing"); err != nil || w.commits != 1 || w.edit != nil {
		t.Errorf("a second run published again or left an edit open: %d commits, %v\n%s", w.commits, err, out)
	}
	if out, err := appops(w, dir, "check"); err != nil {
		t.Errorf("check after publishing: %v\n%s", err, out)
	}

	// A new language, on an app whose changes the user sends for review.
	w.manualReview = true
	writeFiles(t, filepath.Join(dir, "store", "de-DE"), map[string]string{
		"title.txt": "Omnom", "short_description.txt": "Rezepte", "full_description.txt": "Alle Rezepte", "images/icon.png": "icon",
	})
	out, err = appops(w, dir, "android", "listing")
	if err != nil || !strings.Contains(out, "send them for review") {
		t.Errorf("listing on an app with manual review: %v\n%s", err, out)
	}
	if de := w.listings["de-DE"]; de == nil || len(de.images["icon"]) != 1 {
		t.Errorf("the new language was not published: %v", de)
	}
}

func TestAndroidListingRefusesFilesThatWouldDamageTheListing(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"text that would be emptied": {map[string]string{"de-DE/title.txt": "Omnom"}, "has no short_description.txt or full_description.txt"},
		"misspelled image directory": {map[string]string{"en-US/images/phoneScreenshot/1.png": "x"}, "phoneScreenshot is not an image Google Play takes"},
		"images without a listing":   {map[string]string{"de-DE/images/icon.png": "x"}, "no de-DE listing to add images to"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := listingProject(t, w)
			writeFiles(t, filepath.Join(dir, "store"), tc.files)
			_, err := appops(w, dir, "android", "listing")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
			if w.commits != 0 || w.edit != nil {
				t.Errorf("something was published or an edit left open: %d commits", w.commits)
			}
		})
	}
}

func TestInitReadsTheAppFromMyGo(t *testing.T) {
	w := newWorld(t)
	dir := project(t, "")
	if err := os.Remove(filepath.Join(dir, "appops.toml")); err != nil {
		t.Fatal(err)
	}
	mygo := `{"name": "Omnom", "identifier": "com.auronlabs.omnom", "android": {"identifier": "com.auronlabs.omnom.android"}}`
	if err := os.WriteFile(filepath.Join(dir, "mygo.json"), []byte(mygo), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := appops(w, dir, "init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	// The team's project comes from the user's own settings.
	userSettings(t, "[team.infisical]\nproject_id = \"team-project\"\n")
	written, _ := os.ReadFile(filepath.Join(dir, "appops.toml"))
	for _, want := range []string{`bundle_id = "com.auronlabs.omnom"`, `name = "Omnom"`, `package = "com.auronlabs.omnom.android"`} {
		if !strings.Contains(string(written), want) {
			t.Errorf("appops.toml lacks %s:\n%s", want, written)
		}
	}
	// What init writes is a configuration the other commands accept.
	if _, err := appops(w, dir, "check"); !errors.Is(err, cli.ErrMissing) {
		t.Errorf("check with the written appops.toml: %v", err)
	}
	if _, err := appops(w, dir, "init"); err == nil {
		t.Error("init replaced an existing appops.toml without --force")
	}
}

func TestConfigErrorsNameTheSetting(t *testing.T) {
	w := newWorld(t)
	for name, tc := range map[string]struct{ config, want string }{
		"unknown setting": {"[ios]\nbundle_id = \"a.b\"\nname = \"A\"\nbundel = 1\n", "unknown setting ios.bundel"},
		"no app name":     {"[ios]\nbundle_id = \"a.b\"\n", "[ios] needs bundle_id and name"},
		"profile secrets collide": {
			"[ios]\nbundle_id = \"a.b\"\nname = \"A\"\n[[ios.extension]]\nbundle_id = \"a.b.share\"\n[[ios.extension]]\nbundle_id = \"a.c.share\"\n",
			"already stores its profile as IOS_SHARE_PROVISIONING_PROFILE_B64",
		},
		"tvOS without iOS": {"[tvos]\n", "add [ios]"},
		"no platform":      {"[infisical]\nenv = \"prod\"\n", "no [ios] or [android]"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := appops(w, project(t, tc.config), "check")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
		})
	}
}
