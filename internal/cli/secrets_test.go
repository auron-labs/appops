package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/auron-labs/appops/internal/cli"
)

// tool is a project that is not an app.
const tool = `
[team.infisical]
project_id = "team-project"

[infisical]
shared = ["APP_ID", "APP_PRIVATE_KEY"]
required = ["SENTRY_DSN"]
`

const (
	pemKey     = "-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0\n-----END RSA PRIVATE KEY-----\n" // betterleaks:allow
	escapedKey = `-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0\n-----END RSA PRIVATE KEY-----`   // betterleaks:allow
)

func TestSetupSharesTheTeamsSecretsWithEveryProject(t *testing.T) {
	w := newWorld(t)
	dir := project(t, tool)

	out, err := appops(w, dir, "check")
	if !errors.Is(err, cli.ErrMissing) || !strings.Contains(out, "missing APP_ID") || !strings.Contains(out, "missing SENTRY_DSN") {
		t.Fatalf("check on a new project: %v\n%s", err, out)
	}
	if w.writes != 0 || len(w.syncs) != 0 {
		t.Errorf("check made %d writes and %d syncs", w.writes, len(w.syncs))
	}

	w.answers = map[string]string{"APP_ID": "42", "APP_PRIVATE_KEY": pemKey, "SENTRY_DSN": "https://key@sentry.example/1"}
	out, err = appops(w, dir, "setup")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if strings.Contains(out, "c2VjcmV0") || strings.Contains(out, "key@sentry") {
		t.Errorf("the output holds a secret value:\n%s", out)
	}
	team, app := w.folders["team-project|prod|/"], w.folders["app-project|prod|/release"]
	for _, folder := range []map[string]string{team, app} {
		if folder["APP_ID"] != "42" || folder["APP_PRIVATE_KEY"] != escapedKey {
			t.Errorf("stored APP_ID %q and APP_PRIVATE_KEY %q", folder["APP_ID"], folder["APP_PRIVATE_KEY"])
		}
	}
	if app["SENTRY_DSN"] != "https://key@sentry.example/1" || team["SENTRY_DSN"] != "" {
		t.Error("SENTRY_DSN belongs in the project's folder only")
	}
	if len(w.syncs) != 1 || len(w.changes) != 0 {
		t.Errorf("want 1 sync and nothing at Apple, got %d and %v", len(w.syncs), w.changes)
	}

	// A second run changes nothing and asks for nothing.
	writes, asked := w.writes, len(w.asked)
	if out, err := appops(w, dir, "setup"); err != nil || w.writes != writes || len(w.asked) != asked || len(w.syncs) != 1 {
		t.Errorf("the second run: %v, %d writes, asked for %v\n%s", err, w.writes-writes, w.asked[asked:], out)
	}
	if out, err := appops(w, dir, "check"); err != nil {
		t.Errorf("check after setup: %v\n%s", err, out)
	}

	// Another project of the team needs only its own secret.
	delete(w.folders, "app-project|prod|/release")
	w.asked = nil
	if out, err := appops(w, dir, "setup"); err != nil || !slices.Equal(w.asked, []string{"SENTRY_DSN"}) {
		t.Errorf("the next project was asked for %v: %v\n%s", w.asked, err, out)
	}

	// A key replaced in Infisical's web interface keeps its line breaks there.
	team["APP_PRIVATE_KEY"] = strings.ReplaceAll(pemKey, "c2VjcmV0", "bmV3")
	if out, err := appops(w, dir, "setup"); err != nil {
		t.Fatalf("setup after a new key: %v\n%s", err, out)
	}
	if got := w.folders["app-project|prod|/release"]["APP_PRIVATE_KEY"]; got != strings.ReplaceAll(escapedKey, "c2VjcmV0", "bmV3") {
		t.Errorf("the project still stores %q", got)
	}
}

func TestSetupAdoptsASharedSecretTheProjectAlreadyStores(t *testing.T) {
	w := newWorld(t)
	dir := project(t, tool)
	w.folders["app-project|prod|/release"] = map[string]string{"APP_ID": "42", "APP_PRIVATE_KEY": escapedKey, "SENTRY_DSN": "https://key@sentry.example/1"}
	if out, err := appops(w, dir, "setup"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if team := w.folders["team-project|prod|/"]; team["APP_ID"] != "42" || team["APP_PRIVATE_KEY"] != escapedKey {
		t.Error("the team's project does not hold the secrets the project stored")
	}
}

func TestSetupWithNobodyToAskNamesWhatIsMissing(t *testing.T) {
	w := newWorld(t)
	out, err := appops(w, project(t, tool), "setup")
	if !errors.Is(err, cli.ErrMissing) {
		t.Fatalf("setup without a terminal: %v\n%s", err, out)
	}
	for _, name := range []string{"APP_ID", "APP_PRIVATE_KEY", "SENTRY_DSN", "a sync of /release"} {
		if !strings.Contains(out, "missing "+name) {
			t.Errorf("setup does not report %s:\n%s", name, out)
		}
	}
}

func TestSetupPicksTheConnectionThatReachesTheRepository(t *testing.T) {
	w := newWorld(t)
	dir := project(t, tool)
	w.answers = map[string]string{"APP_ID": "42", "APP_PRIVATE_KEY": pemKey, "SENTRY_DSN": "https://key@sentry.example/1"}
	w.connections = []map[string]string{{"id": "conn-1", "name": "personal"}, {"id": "conn-2", "name": "auron"}, {"id": "conn-3", "name": "revoked"}}

	w.reaches = map[string][]string{"conn-1": {"someone/omnom"}, "conn-2": {"auron-labs/other"}}
	if _, err := appops(w, dir, "setup"); err == nil || !strings.Contains(err.Error(), "reaches auron-labs/omnom") {
		t.Errorf("no connection reaches the repository, got %v", err)
	}
	w.reaches = map[string][]string{"conn-1": {"auron-labs/omnom"}, "conn-2": {"auron-labs/omnom"}}
	if _, err := appops(w, dir, "setup"); err == nil || !strings.Contains(err.Error(), "connection_id") || strings.Contains(err.Error(), "conn-3 (") {
		t.Errorf("want a choice of the two connections that reach the repository, got %v", err)
	}
	w.reaches = map[string][]string{"conn-1": {"someone/omnom"}, "conn-2": {"auron-labs/other", "Auron-Labs/omnom"}}
	if out, err := appops(w, dir, "doctor"); err != nil || strings.Contains(out, "asc") {
		t.Errorf("doctor for a project that is not an app: %v\n%s", err, out)
	}
	if out, err := appops(w, dir, "setup"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if got := w.syncs[0]["connectionId"]; got != "conn-2" {
		t.Errorf("the sync uses %v, want conn-2", got)
	}
}

func TestInitListsTheSecretsOfTheWorkflows(t *testing.T) {
	w := newWorld(t)
	dir := project(t, "")
	if err := os.Remove(filepath.Join(dir, "appops.toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := appops(w, dir, "init"); err == nil {
		t.Error("init wrote a configuration with nothing in it")
	}
	writeFiles(t, dir, map[string]string{
		".github/workflows/release.yaml": `
    secrets:
      APP_ID: ${{ secrets.APP_ID }}
      APP_PRIVATE_KEY: ${{ secrets.APP_PRIVATE_KEY }}
      SENTRY_DSN: ${{ secrets.SENTRY_DSN }}
      # OLD: ${{ secrets.OLD_TOKEN }}
`,
		".github/workflows/ci.yml": `
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          DSN: ${{ secrets.SENTRY_DSN }}
          INFISICAL_UNIVERSAL_AUTH_CLIENT_ID: ${{ secrets.INFISICAL_UNIVERSAL_AUTH_CLIENT_ID }}
          KEY: ${{ secrets.ASC_KEY_ID }}
`,
	})
	if out, err := appops(w, dir, "init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	written, _ := os.ReadFile(filepath.Join(dir, "appops.toml"))
	for _, want := range []string{"\nshared = [\"APP_ID\", \"APP_PRIVATE_KEY\"]\n", "\nrequired = [\"SENTRY_DSN\"]\n"} {
		if !strings.Contains(string(written), want) {
			t.Errorf("appops.toml lacks %q:\n%s", want, written)
		}
	}
	if strings.Contains(string(written), "[ios]") {
		t.Errorf("appops.toml sets up an app:\n%s", written)
	}
	userSettings(t, "[team.infisical]\nproject_id = \"team-project\"\n")
	if out, err := appops(w, dir, "check"); !errors.Is(err, cli.ErrMissing) {
		t.Errorf("check with the written appops.toml: %v\n%s", err, out)
	}
}
