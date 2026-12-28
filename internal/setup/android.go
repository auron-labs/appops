package setup

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/auron-labs/appops/internal/android"
)

// Android sets up Google Play releases for the app: its upload keystore and
// the team's Play service account, then the secrets a workflow signs and
// uploads with. Google Play has no API that creates an app, so that and the
// first upload stay with the Play Console.
func (e *Env) Android(ctx context.Context) error {
	cfg := e.Config.Android
	r := e.Report

	stored, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}
	team, err := e.teamSecrets(ctx)
	if err != nil {
		return err
	}

	r.Section("Upload keystore")
	want := map[string]string{
		"ANDROID_KEYSTORE_B64":      stored["ANDROID_KEYSTORE_B64"],
		"ANDROID_KEYSTORE_PASSWORD": stored["ANDROID_KEYSTORE_PASSWORD"],
		"ANDROID_KEY_ALIAS":         stored["ANDROID_KEY_ALIAS"],
	}
	switch {
	case want["ANDROID_KEYSTORE_B64"] != "" && want["ANDROID_KEYSTORE_PASSWORD"] != "" && want["ANDROID_KEY_ALIAS"] != "":
		r.Foundf("the upload keystore")
	case e.Check:
		r.Missingf("an upload keystore")
		want["ANDROID_KEYSTORE_B64"], want["ANDROID_KEYSTORE_PASSWORD"], want["ANDROID_KEY_ALIAS"] = "", "", ""
	default:
		// Never beside a keystore that is half there: its key may already be
		// the one Google Play knows.
		if want["ANDROID_KEYSTORE_B64"] != "" {
			return fmt.Errorf("ANDROID_KEYSTORE_B64 is at %s without ANDROID_KEYSTORE_PASSWORD or ANDROID_KEY_ALIAS: add them in Infisical", e.Config.Infisical.Location())
		}
		jks, password, err := android.NewKeystore(cfg.Package, e.Now())
		if err != nil {
			return err
		}
		want["ANDROID_KEYSTORE_B64"] = base64.StdEncoding.EncodeToString(jks)
		want["ANDROID_KEYSTORE_PASSWORD"] = password
		want["ANDROID_KEY_ALIAS"] = android.KeyAlias
		r.Didf("generated an upload keystore")
	}

	r.Section("Google Play")
	account := strings.Join(strings.Fields(team["PLAY_SERVICE_ACCOUNT_B64"]), "")
	if e.ServiceAccountFile != "" && !e.Check {
		key, err := os.ReadFile(e.ServiceAccountFile)
		if err != nil {
			return fmt.Errorf("reading the service account key: %w", err)
		}
		if _, err := android.ServiceAccountEmail(key); err != nil {
			return fmt.Errorf("%s is %w", e.ServiceAccountFile, err)
		}
		if encoded := base64.StdEncoding.EncodeToString(key); encoded != account {
			account = encoded
			if err := e.setTeam(ctx, map[string]string{"PLAY_SERVICE_ACCOUNT_B64": account}); err != nil {
				return err
			}
			r.Didf("stored the service account in the team's Infisical project")
		}
	}
	key, err := base64.StdEncoding.DecodeString(account)
	switch {
	case account == "":
		r.Missingf("the team's Play service account: run 'appops android setup --service-account <its JSON key>' once")
	case err != nil:
		return fmt.Errorf("PLAY_SERVICE_ACCOUNT_B64 at %s of the team's Infisical project is not base64", e.Config.Team.Infisical)
	default:
		email, err := android.ServiceAccountEmail(key)
		if err != nil {
			return fmt.Errorf("PLAY_SERVICE_ACCOUNT_B64 at %s of the team's Infisical project is %w", e.Config.Team.Infisical, err)
		}
		r.Foundf("service account %s", email)
		if err := android.CheckAccess(ctx, e.PlayURL, key, cfg.Package); err != nil {
			r.Missingf("%s in Play Console: %v", cfg.Package, err)
		} else {
			r.Foundf("%s in Play Console", cfg.Package)
		}
		want["PLAY_SERVICE_ACCOUNT_B64"] = account
	}
	e.want(want)
	return nil
}
