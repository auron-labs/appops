package cli_test

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pavlo-v-chernykh/keystore-go/v4"
	"software.sslmate.com/src/go-pkcs12"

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
	for _, name := range []string{"APPLE_ID", "ASC_KEY_INFISICAL_PROJECT_ID", "ASC_KEY_INFISICAL_ENV", "ASC_KEY_INFISICAL_PATH", "INFISICAL_PROJECT_ID", "INFISICAL_DOMAIN", "INFISICAL_API_URL", "INFISICAL_UNIVERSAL_AUTH_CLIENT_ID", "INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "IOS_DISTRIBUTION_P12_B64", "MACOS_DEVELOPER_ID_P12_B64", "ANDROID_KEYSTORE_B64"} {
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
	deps := cli.Deps{
		Version:      "test",
		Dir:          dir,
		Out:          &out,
		Run:          w,
		HTTP:         http.DefaultClient,
		Now:          time.Now,
		OS:           w.goos,
		PollInterval: time.Millisecond,
		PlayURL:      w.play.URL,
	}
	if w.answers != nil {
		deps.ReadSecret = func(name string) (string, error) {
			w.asked = append(w.asked, name)
			return w.answers[name], nil
		}
	}
	cmd := cli.New(deps)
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

// macApp is a Mac download that needs no provisioning profile.
const macApp = "[team.infisical]\nproject_id = \"team-project\"\n\n[macos]\n"

var requestPath = regexp.MustCompile(`Upload the request (\S+)`)

// requestDeveloperID runs the setup of a team without a Developer ID and
// returns the certificate request it leaves for the Account Holder.
func requestDeveloperID(t *testing.T, w *world, dir string) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	out, err := appops(w, dir, "macos", "setup")
	found := requestPath.FindStringSubmatch(out)
	if !errors.Is(err, cli.ErrMissing) || found == nil {
		t.Fatalf("want a certificate request to upload, got %v\n%s", err, out)
	}
	if key := w.folders["team-project|prod|/"]["MACOS_DEVELOPER_ID_KEY_B64"]; key == "" || strings.Contains(out, key) {
		t.Fatalf("the private key was not stored, or was printed:\n%s", out)
	}
	return found[1]
}

func TestMacOSSetupFinishesOnceTheAccountHolderHasACertificate(t *testing.T) {
	w := newWorld(t)
	dir := project(t, macApp)
	team := w.folders["team-project|prod|/"]

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing a Developer ID certificate") {
		t.Fatalf("check without a certificate: %v\n%s", err, out)
	}
	if w.writes != 0 || len(w.opened) != 0 {
		t.Errorf("check made %d writes and opened %v", w.writes, w.opened)
	}

	first := requestDeveloperID(t, w, dir)
	key := team["MACOS_DEVELOPER_ID_KEY_B64"]
	if len(w.opened) != 1 || !strings.HasPrefix(w.opened[0], "https://developer.apple.com/") {
		t.Errorf("want the developer portal opened once, got %v", w.opened)
	}
	requestDeveloperID(t, w, dir)
	if team["MACOS_DEVELOPER_ID_KEY_B64"] != key {
		t.Error("a second run replaced the key of a request that may be uploaded already")
	}

	issued := w.issueDeveloperID(first)
	writes := w.writes
	out, err = appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing certificate "+issued.id) || w.writes != writes {
		t.Errorf("check once the certificate is issued: %v, %d writes\n%s", err, w.writes-writes, out)
	}
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup once the certificate is issued: %v\n%s", err, out)
	}

	stored := w.folders["app-project|prod|/release"]
	p12, _ := base64.StdEncoding.DecodeString(stored["MACOS_DEVELOPER_ID_P12_B64"])
	private, certificate, _, err := pkcs12.DecodeChain(p12, stored["MACOS_DEVELOPER_ID_P12_PASSWORD"])
	if err != nil {
		t.Fatalf("the stored certificate does not open with its stored password: %v", err)
	}
	if !bytes.Equal(certificate.Raw, issued.der) || !private.(*rsa.PrivateKey).PublicKey.Equal(certificate.PublicKey) {
		t.Error("the stored certificate is not the issued one with its own key")
	}
	if team["MACOS_DEVELOPER_ID_P12_B64"] != stored["MACOS_DEVELOPER_ID_P12_B64"] {
		t.Error("the team's project does not hold the certificate the app stores")
	}
	if stored["APPLE_TEAM_ID"] != "TEAM123" || stored["ASC_PRIVATE_KEY_B64"] == "" || stored["ASC_KEY_ID"] == "" || stored["ASC_ISSUER_ID"] == "" {
		t.Errorf("the secrets that notarize are not stored: team %q", stored["APPLE_TEAM_ID"])
	}
	if len(w.changes) != 0 {
		t.Errorf("an app without a bundle_id changed something at Apple: %v", w.changes)
	}

	writes = w.writes
	if out, err := appops(w, dir, "macos", "setup"); err != nil || w.writes != writes || len(w.opened) != 2 {
		t.Errorf("the second run changed something: %v, %d writes, opened %v\n%s", err, w.writes-writes, w.opened, out)
	}
	if out, err := appops(w, dir, "check"); err != nil {
		t.Errorf("check after setup: %v\n%s", err, out)
	}

	// The key of a revoked certificate must not end up in the next one.
	w.certificates = nil
	requestDeveloperID(t, w, dir)
	if team["MACOS_DEVELOPER_ID_KEY_B64"] == key {
		t.Error("the key of a revoked certificate was requested again")
	}
}

func TestMacOSProfilesShareABundleIDWithIOS(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+`
[macos]
bundle_id = "com.auronlabs.omnom"
entitlements = "Mac.entitlements"

[[macos.extension]]
bundle_id = "com.auronlabs.omnom.filter"
capabilities = ["NETWORK_EXTENSIONS"]
`)
	writeFiles(t, dir, map[string]string{"Mac.entitlements": "ICLOUD\nPUSH_NOTIFICATIONS\n"})
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	// That run added push notifications, which made the iOS profile invalid.
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}

	kinds := map[string]string{}
	for _, p := range w.profiles {
		if p.state == "ACTIVE" {
			kinds[p.kind] += p.bundle + " "
		}
	}
	app, filter := w.bundleIDs["com.auronlabs.omnom"], w.bundleIDs["com.auronlabs.omnom.filter"]
	if filter == "" || kinds["MAC_APP_DIRECT"] != app+" "+filter+" " {
		t.Errorf("want Developer ID profiles for %s and %s, got %v", app, filter, kinds)
	}
	stored := w.folders["app-project|prod|/testflight"]
	if stored["MACOS_PROVISIONING_PROFILE_B64"] == "" || stored["MACOS_FILTER_PROVISIONING_PROFILE_B64"] == "" {
		t.Error("the macOS profiles were not stored under their own names")
	}

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing a profile for com.auronlabs.omnom and this certificate") {
		t.Errorf("check does not report the iOS profile that macOS made invalid: %v\n%s", err, out)
	}
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup after macos setup: %v\n%s", err, out)
	}
	if out, err := appops(w, dir, "check"); err != nil {
		t.Errorf("check after both: %v\n%s", err, out)
	}
}

// runner makes the environment of a GitHub Actions job whose step is given the
// secrets, and returns its home directory and the file its outputs go to.
func runner(t *testing.T, secrets map[string]string) (home, output string) {
	t.Helper()
	home, output = t.TempDir(), filepath.Join(t.TempDir(), "output")
	t.Setenv("HOME", home)
	t.Setenv("RUNNER_TEMP", t.TempDir())
	t.Setenv("GITHUB_OUTPUT", output)
	for name, value := range secrets {
		t.Setenv(name, value)
	}
	return home, output
}

func TestCIInstallPreparesARunnerFromTheStoredSecrets(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[macos]\n\n[android]\npackage = \"com.auronlabs.omnom\"\n")
	for _, setup := range [][]string{{"ios", "setup"}, {"android", "setup", "--service-account", w.serviceAccount(t.TempDir())}} {
		if out, err := appops(w, dir, setup...); err != nil {
			t.Fatalf("%v: %v\n%s", setup, err, out)
		}
	}
	w.issueDeveloperID(requestDeveloperID(t, w, dir))
	if out, err := appops(w, dir, "macos", "setup"); err != nil {
		t.Fatalf("macos setup: %v\n%s", err, out)
	}
	stored := w.folders["app-project|prod|/testflight"]
	home, outputFile := runner(t, stored)

	out, err := appops(w, dir, "ci", "install", "ios", "macos", "android")
	if err != nil {
		t.Fatalf("ci install: %v\n%s", err, out)
	}
	for name, value := range stored {
		if name != "IOS_BUNDLE_ID" && len(value) > 8 && strings.Contains(out, value) {
			t.Errorf("the output holds the value of %s", name)
		}
	}
	outputs := map[string]string{}
	written, _ := os.ReadFile(outputFile)
	for line := range strings.Lines(string(written)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		outputs[name] = value
	}

	k := w.keychains[outputs["keychain"]]
	if k == nil {
		t.Fatalf("the keychain output names no keychain: %v", outputs)
	}
	if !k.unlocked || !k.silent || !slices.Equal(k.identities, []string{"Apple Distribution", "Developer ID Application: Example (TEAM123)"}) {
		t.Errorf("codesign cannot use both certificates: %+v", k)
	}
	if outputs["developer-id-identity"] != k.identities[1] || outputs["distribution-identity"] != k.identities[0] {
		t.Errorf("the identity outputs do not name the certificates: %v", outputs)
	}
	if !slices.Equal(k.certificates, []string{"Developer ID Certification Authority"}) {
		t.Errorf("want the Developer ID's issuer in the keychain, got %v", k.certificates)
	}
	if k.notary[outputs["notary-profile"]] != "KEY123" {
		t.Errorf("the notary profile %q does not hold the API key: %v", outputs["notary-profile"], k.notary)
	}
	if !slices.Equal(w.searchList, []string{outputs["keychain"], "/Users/runner/Library/Keychains/login.keychain-db"}) {
		t.Errorf("tools search %v", w.searchList)
	}
	for file, secret := range map[string]string{
		outputs["ios-profile"]:          "IOS_PROVISIONING_PROFILE_B64",
		outputs["asc-key"]:              "ASC_PRIVATE_KEY_B64",
		outputs["keystore"]:             "ANDROID_KEYSTORE_B64",
		outputs["play-service-account"]: "PLAY_SERVICE_ACCOUNT_B64",
		filepath.Join(home, "Library/MobileDevice/Provisioning Profiles/com.auronlabs.omnom.share.ios.mobileprovision"): "IOS_SHARE_PROVISIONING_PROFILE_B64",
	} {
		content, err := os.ReadFile(file)
		if err != nil || base64.StdEncoding.EncodeToString(content) != stored[secret] {
			t.Errorf("%s does not hold %s: %v", file, secret, err)
		}
	}

	// A .p12 exported from a Mac can carry the issuer that is imported after it.
	p12, _ := base64.StdEncoding.DecodeString(stored["MACOS_DEVELOPER_ID_P12_B64"])
	password := stored["MACOS_DEVELOPER_ID_P12_PASSWORD"]
	key, certificate, _, err := pkcs12.DecodeChain(p12, password)
	if err != nil {
		t.Fatal(err)
	}
	p12, err = pkcs12.Legacy.Encode(key, certificate, []*x509.Certificate{w.issuerCert}, password)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MACOS_DEVELOPER_ID_P12_B64", base64.StdEncoding.EncodeToString(p12))
	if out, err := appops(w, dir, "ci", "install", "macos"); err != nil {
		t.Fatalf("ci install with the issuer in the .p12: %v\n%s", err, out)
	}

	// A runner that keeps its disk still has the keychain of the last job.
	if out, err := appops(w, dir, "ci", "install", "ios"); err != nil {
		t.Fatalf("ci install on a used runner: %v\n%s", err, out)
	}
	if k := w.keychains[outputs["keychain"]]; len(k.identities) != 1 || len(w.searchList) != 2 {
		t.Errorf("the last job's keychain was not replaced: %+v, search list %v", k, w.searchList)
	}
}

func TestCIInstallRefusesWhatWouldFailLater(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom+"\n[macos]\n")
	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	stored := w.folders["app-project|prod|/testflight"]
	for name, tc := range map[string]struct {
		platform string
		change   map[string]string
		want     string
	}{
		"a secret the repository lacks": {"ios", map[string]string{"IOS_SHARE_PROVISIONING_PROFILE_B64": ""}, "IOS_SHARE_PROVISIONING_PROFILE_B64 not set"},
		"every secret that is missing": {
			"macos",
			map[string]string{"ASC_KEY_ID": "", "ASC_ISSUER_ID": "", "ASC_PRIVATE_KEY_B64": ""},
			"ASC_KEY_ID, ASC_ISSUER_ID, ASC_PRIVATE_KEY_B64, MACOS_DEVELOPER_ID_P12_B64, MACOS_DEVELOPER_ID_P12_PASSWORD not set",
		},
		"the wrong password":            {"ios", map[string]string{"IOS_DISTRIBUTION_P12_PASSWORD": "other"}, "does not open with IOS_DISTRIBUTION_P12_PASSWORD"},
		"a platform that is not set up": {"tvos", nil, "has no [tvos]"},
		"a Mac that is not a runner":    {"ios", map[string]string{"RUNNER_TEMP": ""}, "GitHub Actions runner"},
	} {
		t.Run(name, func(t *testing.T) {
			runner(t, stored)
			for variable, value := range tc.change {
				t.Setenv(variable, value)
			}
			_, err := appops(w, dir, "ci", "install", tc.platform)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
			if len(w.searchList) != 1 {
				t.Errorf("the search list was changed: %v", w.searchList)
			}
		})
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

func TestInitReadsTheAppOfEachTool(t *testing.T) {
	for tool, app := range tools {
		t.Run(tool, func(t *testing.T) {
			dir := project(t, "")
			if err := os.Remove(filepath.Join(dir, "appops.toml")); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, dir, map[string]string{app.marker: strings.Replace(app.config, "com.auronlabs.omnom", "com.auron-labs.2omnom", 1)})
			if out, err := appops(newWorld(t), dir, "init"); err != nil {
				t.Fatalf("init: %v\n%s", err, out)
			}
			written, _ := os.ReadFile(filepath.Join(dir, "appops.toml"))
			for _, want := range []string{`bundle_id = "com.auron-labs.2omnom"`, `name = "Omnom"`, `package = "com.auron_labs.a2omnom"`} {
				if !strings.Contains(string(written), want) {
					t.Errorf("appops.toml lacks %s:\n%s", want, written)
				}
			}
		})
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
		"Mac profile without a bundle ID": {
			"[macos]\ncapabilities = [\"PUSH_NOTIFICATIONS\"]\n", "[macos] needs bundle_id",
		},
		"secret in both lists": {"[infisical]\nshared = [\"APP_ID\"]\nrequired = [\"APP_ID\"]\n", "APP_ID is under both"},
		"nothing to set up":    {"[infisical]\nenv = \"prod\"\n", "nothing to set up"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := appops(w, project(t, tc.config), "check")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v", tc.want, err)
			}
		})
	}
}
