package cli_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const identityToken = "identity-token"

// useIdentity gives the run a machine identity on a computer without the
// infisical CLI.
func useIdentity(t *testing.T, w *world) {
	t.Helper()
	w.noInfisicalCLI = true
	t.Setenv("INFISICAL_DOMAIN", w.api.URL)
	t.Setenv("INFISICAL_UNIVERSAL_AUTH_CLIENT_ID", "client-1")
	t.Setenv("INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "client-secret")
}

// secretsAPI serves the endpoints that take the place of the infisical CLI.
func (w *world) secretsAPI(api *http.ServeMux) {
	refuse := func(rw http.ResponseWriter, status int, message string) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(status)
		w.reply(rw, object{"message": message})
	}
	reply := func(rw http.ResponseWriter, v any) {
		rw.Header().Set("Content-Type", "application/json")
		w.reply(rw, v)
	}
	missing := func(rw http.ResponseWriter, path string) {
		refuse(rw, http.StatusNotFound, fmt.Sprintf("Folder with path '%s' was not found", path))
	}

	api.HandleFunc("POST /api/v1/auth/universal-auth/login", func(rw http.ResponseWriter, req *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body["clientId"] != "client-1" || body["clientSecret"] != "client-secret" {
			refuse(rw, http.StatusUnauthorized, "Invalid credentials")
			return
		}
		reply(rw, object{"accessToken": identityToken, "tokenType": "Bearer", "expiresIn": 7200, "accessTokenMaxTTL": 7200})
	})
	api.HandleFunc("GET /api/v3/secrets/raw", func(rw http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		secrets, ok := w.folders[q.Get("workspaceId")+"|"+q.Get("environment")+"|"+q.Get("secretPath")]
		if !ok {
			missing(rw, q.Get("secretPath"))
			return
		}
		list := []object{}
		for name, value := range secrets {
			list = append(list, object{"secretKey": name, "secretValue": value})
		}
		reply(rw, object{"secrets": list, "imports": []object{}})
	})
	api.HandleFunc("POST /api/v1/folders", func(rw http.ResponseWriter, req *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			w.t.Errorf("folder request: %v", err)
		}
		key := body["workspaceId"] + "|" + body["environment"] + "|" + strings.TrimSuffix(body["path"], "/") + "/" + body["name"]
		if _, ok := w.folders[key]; ok {
			refuse(rw, http.StatusBadRequest, "Folder already exists")
			return
		}
		w.folders[key] = map[string]string{}
		reply(rw, object{"folder": object{"id": key, "name": body["name"]}})
	})
	api.HandleFunc("PATCH /api/v3/secrets/batch/raw", func(rw http.ResponseWriter, req *http.Request) {
		var body struct {
			Project string `json:"workspaceId"`
			Env     string `json:"environment"`
			Path    string `json:"secretPath"`
			Mode    string `json:"mode"`
			Secrets []struct {
				Key   string `json:"secretKey"`
				Value string `json:"secretValue"`
			} `json:"secrets"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			w.t.Errorf("secrets request: %v", err)
		}
		secrets, ok := w.folders[body.Project+"|"+body.Env+"|"+body.Path]
		if !ok {
			missing(rw, body.Path)
			return
		}
		for _, secret := range body.Secrets {
			if _, exists := secrets[secret.Key]; !exists && body.Mode != "upsert" {
				refuse(rw, http.StatusNotFound, "Secret does not exist: "+secret.Key)
				return
			}
		}
		if w.needsApproval {
			reply(rw, object{"approval": object{"id": "approval-1"}})
			return
		}
		for _, secret := range body.Secrets {
			secrets[secret.Key] = secret.Value
		}
		w.writes++
		reply(rw, object{"secrets": body.Secrets})
	})
}

func TestAMachineIdentityReplacesTheInfisicalCLI(t *testing.T) {
	w := newWorld(t)
	dir := project(t, omnom)
	writeFiles(t, dir, map[string]string{"mygo.json": `{"name": "Omnom", "identifier": "com.auronlabs.omnom"}`})
	useIdentity(t, w)

	if out, err := appops(w, dir, "ios", "setup"); err != nil {
		t.Fatalf("ios setup: %v\n%s", err, out)
	}
	stored := w.folders["app-project|prod|/testflight"]
	if stored["IOS_DISTRIBUTION_P12_B64"] == "" || stored["ASC_KEY_ID"] != "KEY123" || len(w.syncs) != 1 {
		t.Fatalf("setup stored %v and made %d syncs", slices.Sorted(maps.Keys(stored)), len(w.syncs))
	}
	if out, err := appops(w, dir, "doctor"); err != nil {
		t.Errorf("doctor: %v\n%s", err, out)
	}

	writes, changes := w.writes, len(w.changes)
	if out, err := appops(w, dir, "ios", "setup"); err != nil || w.writes != writes || len(w.changes) != changes {
		t.Errorf("a second setup wrote %d secrets and made changes %v: %v\n%s", w.writes-writes, w.changes[changes:], err, out)
	}

	stored["ASC_KEY_ID"] = "OLDKEY"
	if out, err := appops(w, dir, "ios", "setup"); err != nil || stored["ASC_KEY_ID"] != "KEY123" || w.writes != writes+1 {
		t.Errorf("setup left ASC_KEY_ID at %s after %d writes: %v\n%s", stored["ASC_KEY_ID"], w.writes-writes, err, out)
	}

	left := mac(t, w)
	if out, err := appops(w, dir, "ios", "build", "--build-number", "42"); err != nil || !slices.Equal(w.uploads, []string{"ios 42"}) {
		t.Fatalf("ios build uploaded %v: %v\n%s", w.uploads, err, out)
	}
	for _, name := range []string{"INFISICAL_UNIVERSAL_AUTH_CLIENT_ID", "INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET"} {
		if _, ok := w.buildEnv[name]; ok {
			t.Errorf("the build tool saw %s", name)
		}
	}
	left()
}

func TestAMachineIdentitySaysWhatIsWrong(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *world)
		want    string
	}{
		"half of the credentials": {
			func(t *testing.T, _ *world) { t.Setenv("INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "") },
			"set both INFISICAL_UNIVERSAL_AUTH_CLIENT_ID and INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET",
		},
		"refused credentials": {
			func(t *testing.T, _ *world) { t.Setenv("INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "wrong") },
			"Invalid credentials",
		},
		"a missing environment": {
			func(_ *testing.T, w *world) { delete(w.folders, "app-project|prod|/") },
			"cannot read / in prod",
		},
		"a write that waits for approval": {
			func(_ *testing.T, w *world) { w.needsApproval = true },
			"until somebody approves it",
		},
		"several GitHub connections": {
			func(_ *testing.T, w *world) {
				w.connections = append(w.connections, map[string]string{"id": "conn-2", "name": "other"})
			},
			"set connection_id under [github] to one of conn-1 (github), conn-2 (other)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := project(t, omnom)
			useIdentity(t, w)
			tc.prepare(t, w)
			out, err := appops(w, dir, "ios", "setup")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error with %q, got %v\n%s", tc.want, err, out)
			}
			if strings.Contains(fmt.Sprint(out, err), "client-secret") {
				t.Error("the output shows the client secret")
			}
		})
	}
}
