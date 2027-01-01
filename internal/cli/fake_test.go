package cli_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/auron-labs/appops/internal/run"
)

// world stands in for Apple, Infisical, Google Play and git: the asc,
// infisical and git commands act on it, and so do the two HTTP APIs.
type world struct {
	t *testing.T

	// Apple.
	bundleIDs    map[string]string   // identifier -> resource ID
	capabilities map[string][]string // bundle resource ID -> capability types
	appGroups    map[string]string   // group identifier -> portal ID
	assigned     map[string][]string // bundle resource ID -> group identifiers
	certificates []*certificate
	profiles     []*profile
	apps         map[string]string   // bundle identifier -> app ID
	tvos         map[string]bool     // app IDs with the tvOS platform
	appLookups   int                 // lookups left before a new app record is listed
	betaGroups   map[string][]string // app ID -> group names
	testers      map[string][]string // app ID -> emails
	webLogins    int
	// appGroupsBroken makes the portal refuse to list App Groups.
	appGroupsBroken bool
	// changes records every command that changed something at Apple.
	changes []string

	// Infisical.
	folders     map[string]map[string]string // project|env|path -> secrets
	writes      int
	syncs       []map[string]any
	connections []map[string]string
	reaches     map[string][]string // connection ID -> owner/name of its repositories
	answers     map[string]string   // what the user types when asked for a secret
	asked       []string            // the secrets the user was asked for
	syncRuns    int
	// needsApproval holds each write by a machine identity for approval.
	needsApproval bool
	// noInfisicalCLI is a computer without the infisical command.
	noInfisicalCLI bool
	api            *httptest.Server

	// Google Play.
	play       *httptest.Server
	playStatus int
	listings   map[string]*storeListing // language -> what the store shows
	edit       map[string]*storeListing // the open edit, nil without one
	commits    int
	// manualReview makes Play refuse a commit that would send changes for
	// review.
	manualReview bool

	opened []string // pages opened in the browser

	// The Mac that a job runs on.
	keychains  map[string]*fakeKeychain // path -> keychain
	searchList []string
	issuer     *httptest.Server // serves the certificate that issues Developer IDs
	issuerKey  *rsa.PrivateKey
	issuerCert *x509.Certificate

	// Builds.
	schemes map[string][]string // Xcode scheme -> bundle IDs of its targets
	uploads []string            // "<platform> <build number>" of each TestFlight upload
	built   string              // build number of MyGo's last .ipa
	// notarized lists the apps Apple has accepted, as "<bundle ID> <build number>".
	notarized []string
	// notaryRejects makes Apple find something wrong with each app.
	notaryRejects bool
	// released is what Google Play has, as "track package build".
	released []string
	// playNeedsFirst makes Google Play refuse a release, for an app that has had
	// none.
	playNeedsFirst bool
	programs       map[string]func() error // of the project, by file name

	// goos is the system appops runs on.
	goos string
	// signingFiles are the files MyGo was last given to sign with.
	signingFiles []string
	// buildEnv is the environment the last build tool saw.
	buildEnv    map[string]string
	buildBroken bool
}

type fakeKeychain struct {
	password     string
	unlocked     bool
	identities   []string          // common names of certificates with a key
	hashes       []string          // SHA-1s of those certificates
	silent       bool              // codesign may use the keys without a prompt
	certificates []string          // common names of certificates without a key
	notary       map[string]string // profile -> key ID
}

type storeListing struct {
	text   map[string]string
	images map[string][]string // image type -> SHA-256 of each image
}

func cloneListings(from map[string]*storeListing) map[string]*storeListing {
	to := map[string]*storeListing{}
	for locale, l := range from {
		images := map[string][]string{}
		for kind, hashes := range l.images {
			images[kind] = slices.Clone(hashes)
		}
		to[locale] = &storeListing{text: maps.Clone(l.text), images: images}
	}
	return to
}

type certificate struct {
	id      string
	kind    string
	der     []byte
	expires time.Time
}

type profile struct {
	id, kind, name, bundle, state string
	groups                        []string
}

const (
	appProject  = "app-project"
	teamProject = "team-project"
)

func newWorld(t *testing.T) *world {
	w := &world{
		t:            t,
		goos:         "darwin",
		bundleIDs:    map[string]string{},
		capabilities: map[string][]string{},
		appGroups:    map[string]string{},
		assigned:     map[string][]string{},
		apps:         map[string]string{},
		tvos:         map[string]bool{},
		betaGroups:   map[string][]string{},
		testers:      map[string][]string{},
		folders: map[string]map[string]string{
			appProject + "|prod|/": {},
			teamProject + "|prod|/": {
				"ASC_KEY_ID":       "KEY123",
				"ASC_ISSUER_ID":    "issuer-1",
				"ASC_KEY_CONTENTS": base64.StdEncoding.EncodeToString([]byte("-----BEGIN PRIVATE KEY-----")),
			},
		},
		connections: []map[string]string{{"id": "conn-1", "name": "github"}},
		playStatus:  http.StatusOK,
		listings:    map[string]*storeListing{},
		keychains:   map[string]*fakeKeychain{},
		searchList:  []string{"/Users/runner/Library/Keychains/login.keychain-db"},
	}

	api := http.NewServeMux()
	api.HandleFunc("GET /api/v1/secret-syncs/github", func(rw http.ResponseWriter, req *http.Request) {
		var mine []map[string]any
		for _, sync := range w.syncs {
			if sync["projectId"] == req.URL.Query().Get("projectId") {
				mine = append(mine, sync)
			}
		}
		w.reply(rw, map[string]any{"secretSyncs": mine})
	})
	api.HandleFunc("POST /api/v1/secret-syncs/github", func(rw http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			w.t.Errorf("sync request: %v", err)
			return
		}
		if _, ok := w.folders[fmt.Sprintf("%v|%v|%v", body["projectId"], body["environment"], body["secretPath"])]; !ok {
			http.Error(rw, `{"message":"Could not find folder"}`, http.StatusBadRequest)
			return
		}
		body["id"] = fmt.Sprintf("sync-%d", len(w.syncs)+1)
		body["syncStatus"] = "succeeded"
		body["environment"] = map[string]any{"slug": body["environment"]}
		body["folder"] = map[string]any{"path": body["secretPath"]}
		w.syncs = append(w.syncs, body)
		w.reply(rw, map[string]any{"secretSync": body})
	})
	api.HandleFunc("POST /api/v1/secret-syncs/github/{id}/sync-secrets", func(rw http.ResponseWriter, req *http.Request) {
		w.syncRuns++
		w.reply(rw, map[string]any{"secretSync": map[string]any{"id": req.PathValue("id")}})
	})
	api.HandleFunc("GET /api/v1/app-connections/github", func(rw http.ResponseWriter, _ *http.Request) {
		w.reply(rw, map[string]any{"appConnections": w.connections})
	})
	api.HandleFunc("GET /api/v1/app-connections/github/{id}/repositories", func(rw http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer "+identityToken {
			http.Error(rw, `{"message":"You are not allowed to access this resource"}`, http.StatusForbidden)
			return
		}
		repositories, ok := w.reaches[req.PathValue("id")]
		if !ok {
			http.Error(rw, `{"message":"Bad credentials"}`, http.StatusBadRequest)
			return
		}
		list := []object{}
		for _, repository := range repositories {
			owner, name, _ := strings.Cut(repository, "/")
			list = append(list, object{"id": 1, "name": name, "owner": object{"login": owner, "id": 1}})
		}
		w.reply(rw, object{"repositories": list})
	})
	w.secretsAPI(api)
	w.api = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		authorized := []string{"Bearer " + loginToken, "Bearer " + identityToken}
		if !slices.Contains(authorized, req.Header.Get("Authorization")) && !strings.HasSuffix(req.URL.Path, "/universal-auth/login") {
			http.Error(rw, `{"message":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		api.ServeHTTP(rw, req)
	}))
	t.Cleanup(w.api.Close)

	play := http.NewServeMux()
	play.HandleFunc("POST /token", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(rw, `{"access_token":"play-token","token_type":"Bearer","expires_in":3600}`)
	})
	play.HandleFunc("POST /androidpublisher/v3/applications/{pkg}/edits", func(rw http.ResponseWriter, _ *http.Request) {
		if w.playStatus != http.StatusOK {
			http.Error(rw, `{"error":{"message":"refused"}}`, w.playStatus)
			return
		}
		_, _ = fmt.Fprint(rw, `{"id":"edit-1"}`)
	})
	play.HandleFunc("DELETE /androidpublisher/v3/applications/{pkg}/edits/{id}", func(http.ResponseWriter, *http.Request) {})
	w.play = httptest.NewServer(play)
	t.Cleanup(w.play.Close)
	return w
}

// reply writes v as the JSON body of a fake API response.
func (w *world) reply(rw http.ResponseWriter, v any) {
	if err := json.NewEncoder(rw).Encode(v); err != nil {
		w.t.Errorf("encoding a response: %v", err)
	}
}

const loginToken = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.c2lnbmF0dXJl" // betterleaks:allow

// Run is the run.Runner of the commands under test.
func (w *world) Run(_ context.Context, cmd run.Cmd) ([]byte, error) {
	words, flags := parse(cmd.Args)
	command := strings.Join(words, " ")
	var out any
	var err error
	switch cmd.Name {
	case "asc":
		if strings.HasPrefix(command, "web ") && command != "web auth login" && w.webLogins == 0 {
			err = errors.New("no web session")
			break
		}
		out, err = w.asc(command, flags, cmd)
	case "infisical":
		if w.noInfisicalCLI {
			return nil, errors.New("infisical is not installed")
		}
		return w.infisical(command, flags)
	case "gplay":
		out, err = w.gplay(command, flags, cmd)
	case "xdg-open", "open", "rundll32":
		w.opened = append(w.opened, cmd.Args[len(cmd.Args)-1])
		return nil, nil
	case "security":
		if w.goos != "darwin" {
			return nil, errors.New("security is not installed")
		}
		return w.security(cmd.Args)
	case "xcrun":
		return w.xcrun(cmd)
	case "ditto":
		return nil, w.ditto(cmd.Args)
	case "nsh":
		return nil, w.nsh(cmd)
	case "blood":
		return w.blood(cmd)
	case "codesign":
		err = w.signBundle(cmd.Args)
	case "xcodebuild":
		return nil, w.xcodebuild(cmd)
	case "plutil":
		return w.plutil(cmd.Args)
	case "go":
		if len(cmd.Args) > 1 && cmd.Args[1] == "nsgo" {
			return nil, w.nsgo(cmd)
		}
		return nil, w.mygo(cmd)
	case "git":
		return []byte("git@github.com:auron-labs/omnom.git\n"), nil
	default:
		if filepath.IsAbs(cmd.Name) {
			return nil, w.program(cmd)
		}
		err = fmt.Errorf("unexpected tool %s", cmd.Name)
	}
	if err != nil {
		return nil, &run.Error{Name: cmd.Name, Args: cmd.Args, Stderr: err.Error(), Err: err}
	}
	data, _ := json.Marshal(out)
	return data, nil
}

// parse splits arguments into the subcommand words and the flags.
func parse(args []string) (words []string, flags map[string]string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case !strings.HasPrefix(arg, "--"):
			words = append(words, arg)
		case strings.Contains(arg, "="):
			name, value, _ := strings.Cut(arg[2:], "=")
			flags[name] = value
		case i+1 < len(args) && !strings.HasPrefix(args[i+1], "--"):
			flags[arg[2:]] = args[i+1]
			i++
		default:
			flags[arg[2:]] = "true"
		}
	}
	return words, flags
}

type object = map[string]any

func data(items ...object) object { return object{"data": items} }

func resource(id string, attributes object) object {
	return object{"id": id, "attributes": attributes}
}

func (w *world) asc(command string, f map[string]string, cmd run.Cmd) (any, error) {
	change := func(format string, args ...any) { w.changes = append(w.changes, fmt.Sprintf(format, args...)) }
	switch command {
	case "bundle-ids list":
		var found []object
		for identifier, id := range w.bundleIDs {
			if strings.HasPrefix(identifier, f["identifier"]) {
				found = append(found, resource(id, object{"identifier": identifier}))
			}
		}
		return data(found...), nil
	case "bundle-ids create":
		if f["platform"] != "IOS" && f["platform"] != "UNIVERSAL" {
			return nil, errors.New("not a bundle ID platform for this app")
		}
		id := fmt.Sprintf("BUNDLE%d", len(w.bundleIDs)+1)
		w.bundleIDs[f["identifier"]] = id
		change("register %s", f["identifier"])
		return object{"data": resource(id, object{})}, nil
	case "bundle-ids capabilities list":
		var found []object
		for _, capability := range w.capabilities[f["bundle"]] {
			found = append(found, resource(capability, object{"capabilityType": capability}))
		}
		return data(found...), nil
	case "bundle-ids capabilities add":
		w.capabilities[f["bundle"]] = append(w.capabilities[f["bundle"]], f["capability"])
		w.invalidate(f["bundle"])
		change("capability %s on %s", f["capability"], f["bundle"])
		return nil, nil
	case "bundle-ids capabilities reconcile plan", "bundle-ids capabilities reconcile apply":
		// A test's entitlements file lists capability types, one per line.
		wanted, err := os.ReadFile(f["entitlements"])
		if err != nil {
			return nil, err
		}
		var actions []object
		for _, capability := range strings.Fields(string(wanted)) {
			if slices.Contains(w.capabilities[f["bundle"]], capability) {
				actions = append(actions, object{"action": "keep", "capability": capability})
				continue
			}
			actions = append(actions, object{"action": "add", "capability": capability})
			if strings.HasSuffix(command, "apply") {
				w.capabilities[f["bundle"]] = append(w.capabilities[f["bundle"]], capability)
				w.invalidate(f["bundle"])
				change("capability %s on %s", capability, f["bundle"])
			}
		}
		return object{"bundleId": f["bundle"], "actions": actions}, nil

	case "web auth login":
		if !cmd.Interactive {
			w.t.Error("the Apple Account sign-in was not given the terminal")
		}
		w.webLogins++
		return nil, nil
	case "web app-groups list":
		if w.appGroupsBroken {
			return nil, errors.New("developer portal App Groups response has no totalRecords count")
		}
		var found []object
		for identifier, id := range w.appGroups {
			found = append(found, object{"id": id, "identifier": identifier})
		}
		return data(found...), nil
	case "web app-groups create":
		w.appGroups[f["identifier"]] = fmt.Sprintf("GROUP%d", len(w.appGroups)+1)
		change("register %s", f["identifier"])
		return nil, nil
	case "web app-groups assign":
		changed := false
		for identifier, id := range w.appGroups {
			if id == f["group"] && !slices.Contains(w.assigned[f["bundle-id"]], identifier) {
				w.assigned[f["bundle-id"]] = append(w.assigned[f["bundle-id"]], identifier)
				changed = true
			}
		}
		if changed {
			w.invalidate(f["bundle-id"])
			change("assign %s to %s", f["group"], f["bundle-id"])
		}
		return object{"changed": changed}, nil

	case "certificates list":
		var found []object
		for _, c := range w.certificates {
			if kind := f["certificate-type"]; kind != "" && kind != c.kind {
				continue
			}
			found = append(found, resource(c.id, object{
				"certificateType":    c.kind,
				"certificateContent": base64.StdEncoding.EncodeToString(c.der),
				"expirationDate":     c.expires.Format("2006-01-02T15:04:05.000-07:00"),
			}))
		}
		return data(found...), nil
	case "certificates create":
		if f["certificate-type"] != "DISTRIBUTION" {
			return nil, errors.New("this operation can only be performed by the Account Holder")
		}
		key, c := w.newCertificate()
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		if err := os.WriteFile(f["key-out"], keyPEM, 0o600); err != nil {
			return nil, err
		}
		change("certificate %s", c.id)
		return object{"data": resource(c.id, object{
			"certificateContent": base64.StdEncoding.EncodeToString(c.der),
			"expirationDate":     c.expires.Format(time.RFC3339),
		})}, nil
	case "certificates export":
		der, _ := os.ReadFile(f["certificate"])
		keyPEM, _ := os.ReadFile(f["private-key"])
		password, _ := os.ReadFile(f["password-file"])
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		block, _ := pem.Decode(keyPEM)
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		p12, err := pkcs12.Legacy.Encode(key, parsed, nil, string(password))
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(f["p12-out"], p12, 0o600)

	case "profiles list":
		var found []object
		for _, p := range w.profiles {
			if p.kind == f["profile-type"] && strings.HasPrefix(p.name, f["name"]) {
				found = append(found, resource(p.id, object{
					"name": p.name, "profileState": p.state, "expirationDate": "2099-01-01T00:00:00.000+00:00",
				}))
			}
		}
		return data(found...), nil
	case "profiles create":
		if len(f["name"]) > 64 {
			return nil, errors.New("profile names are limited to 64 characters")
		}
		p := &profile{
			id:     fmt.Sprintf("PROFILE%d", len(w.changes)+1),
			kind:   f["profile-type"],
			name:   f["name"],
			bundle: f["bundle"],
			state:  "ACTIVE",
			groups: slices.Clone(w.assigned[f["bundle"]]),
		}
		w.profiles = append(w.profiles, p)
		change("profile %s", p.name)
		return object{"data": resource(p.id, object{})}, nil
	case "profiles download":
		return nil, os.WriteFile(f["output"], []byte(f["id"]), 0o600)
	case "profiles inspect":
		id, err := os.ReadFile(f["path"])
		if err != nil {
			return nil, err
		}
		for _, p := range w.profiles {
			if p.id == string(id) {
				return object{"teamId": "TEAM123", "entitlements": object{"com.apple.security.application-groups": p.groups}}, nil
			}
		}
		return nil, errors.New("not a provisioning profile")
	case "profiles delete":
		w.profiles = slices.DeleteFunc(w.profiles, func(p *profile) bool { return p.id == f["id"] })
		change("delete profile %s", f["id"])
		return nil, nil

	case "apps list":
		if id, ok := w.apps[f["bundle-id"]]; ok {
			if w.appLookups > 0 {
				w.appLookups--
				return data(), nil
			}
			return data(resource(id, object{"bundleId": f["bundle-id"]})), nil
		}
		return data(), nil
	case "web apps create":
		if !cmd.Interactive {
			w.t.Error("creating the app record was not given the terminal")
		}
		w.apps[f["bundle-id"]] = "6850000001"
		w.appLookups = 2
		change("app %s as %s", f["bundle-id"], f["name"])
		return nil, nil

	case "versions list":
		if f["platform"] == "TV_OS" && w.tvos[f["app"]] {
			return data(resource("tv-version", object{"platform": "TV_OS"})), nil
		}
		return data(), nil
	case "versions create":
		if f["platform"] != "TV_OS" || f["version"] == "" || w.tvos[f["app"]] {
			return nil, errors.New("you cannot create a new version of the app in the current state")
		}
		w.tvos[f["app"]] = true
		change("tvOS on %s", f["app"])
		return nil, nil

	case "testflight groups list":
		var found []object
		for _, name := range w.betaGroups[f["app"]] {
			found = append(found, resource(name, object{"name": name}))
		}
		return data(found...), nil
	case "testflight groups create":
		w.betaGroups[f["app"]] = append(w.betaGroups[f["app"]], f["name"])
		change("group %s", f["name"])
		return nil, nil
	case "testflight testers list":
		if slices.Contains(w.testers[f["app"]], f["email"]) {
			return data(resource("tester", object{})), nil
		}
		return data(), nil
	case "testflight testers add":
		if !slices.Contains(w.testers[f["app"]], f["email"]) {
			w.testers[f["app"]] = append(w.testers[f["app"]], f["email"])
			change("tester %s", f["email"])
		}
		return nil, nil
	}
	if command == "" && f["version"] != "" {
		return "asc 7.23.0", nil
	}
	w.t.Errorf("unexpected asc command: %s %v", command, f)
	return nil, errors.New("unknown command")
}

func (w *world) gplay(command string, f map[string]string, cmd run.Cmd) (any, error) {
	if command == "" && f["version"] != "" {
		return "1.1.0", nil
	}
	var key []byte
	for _, entry := range cmd.Env {
		if path, ok := strings.CutPrefix(entry, "GPLAY_SERVICE_ACCOUNT_JSON="); ok {
			key, _ = os.ReadFile(path)
		}
	}
	if !strings.Contains(string(key), "client_email") {
		return nil, errors.New("no credentials found")
	}
	if command == "edits create" {
		w.edit = cloneListings(w.listings)
		return object{"id": "edit-1"}, nil
	}
	if w.edit == nil || f["edit"] != "edit-1" {
		return nil, errors.New("this edit has expired")
	}
	l := w.edit[f["locale"]]
	if strings.HasPrefix(command, "images ") && l == nil {
		return nil, errors.New("no listing in this language")
	}
	switch command {
	case "edits delete":
		w.edit = nil
		return nil, nil
	case "edits commit":
		if w.manualReview && f["changes-not-sent-for-review"] == "" {
			return nil, errors.New("googleapi: Error 400: Changes cannot be sent for review automatically. Please set the query parameter changesNotSentForReview to true")
		}
		w.listings, w.edit = w.edit, nil
		w.commits++
		return object{"id": "edit-1"}, nil
	case "listings list":
		var found []object
		for locale, l := range w.edit {
			entry := object{"language": locale}
			for name, value := range l.text {
				entry[name] = value
			}
			found = append(found, entry)
		}
		return object{"listings": found}, nil
	case "listings update":
		if l == nil {
			l = &storeListing{images: map[string][]string{}}
			w.edit[f["locale"]] = l
		}
		l.text = map[string]string{
			"title": f["title"], "shortDescription": f["short-description"], "fullDescription": f["full-description"], "video": f["video"],
		}
		return nil, nil
	case "images list":
		var found []object
		for _, hash := range l.images[f["type"]] {
			found = append(found, object{"sha256": hash})
		}
		return object{"images": found}, nil
	case "images delete-all":
		delete(l.images, f["type"])
		return nil, nil
	case "images upload":
		content, err := os.ReadFile(f["file"])
		if err != nil {
			return nil, err
		}
		l.images[f["type"]] = append(l.images[f["type"]], sha(string(content)))
		return nil, nil
	}
	w.t.Errorf("unexpected gplay command: %s %v", command, f)
	return nil, errors.New("unknown command")
}

func sha(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }

// invalidate does what Apple does to a bundle ID's profiles when its
// capabilities or App Groups change.
func (w *world) invalidate(bundle string) {
	for _, p := range w.profiles {
		if p.bundle == bundle {
			p.state = "INVALID"
		}
	}
}

func (w *world) newCertificate() (*rsa.PrivateKey, *certificate) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		w.t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(len(w.certificates) + 1)),
		Subject:      pkix.Name{CommonName: "Apple Distribution"},
		NotAfter:     time.Now().AddDate(1, 0, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		w.t.Fatal(err)
	}
	c := &certificate{id: fmt.Sprintf("CERT%d", len(w.certificates)+1), kind: "DISTRIBUTION", der: der, expires: template.NotAfter}
	w.certificates = append(w.certificates, c)
	return key, c
}

// issueDeveloperID is the Account Holder uploading a certificate request in the
// developer portal.
func (w *world) issueDeveloperID(csrPath string) *certificate {
	w.t.Helper()
	content, err := os.ReadFile(csrPath)
	if err != nil {
		w.t.Fatal(err)
	}
	block, _ := pem.Decode(content)
	if block == nil {
		w.t.Fatalf("%s is not PEM", csrPath)
	}
	request, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		w.t.Fatal(err)
	}
	if w.issuer == nil {
		w.issuerKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			w.t.Fatal(err)
		}
		ca := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Developer ID Certification Authority"},
			NotAfter: time.Now().AddDate(5, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		}
		der, err := x509.CreateCertificate(rand.Reader, ca, ca, &w.issuerKey.PublicKey, w.issuerKey)
		if err != nil {
			w.t.Fatal(err)
		}
		w.issuerCert, _ = x509.ParseCertificate(der)
		w.issuer = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write(der) }))
		w.t.Cleanup(w.issuer.Close)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(int64(len(w.certificates) + 100)),
		Subject:               pkix.Name{CommonName: "Developer ID Application: Example (TEAM123)", OrganizationalUnit: []string{"TEAM123"}},
		NotAfter:              time.Now().AddDate(5, 0, 0),
		IssuingCertificateURL: []string{w.issuer.URL},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, w.issuerCert, request.PublicKey, w.issuerKey)
	if err != nil {
		w.t.Fatal(err)
	}
	c := &certificate{id: fmt.Sprintf("DEVID%d", len(w.certificates)+1), kind: "DEVELOPER_ID_APPLICATION_G2", der: der, expires: template.NotAfter}
	w.certificates = append(w.certificates, c)
	return c
}

// security acts on the keychains of the Mac.
func (w *world) security(args []string) ([]byte, error) {
	fail := func(message string) ([]byte, error) {
		return nil, &run.Error{Name: "security", Args: args, Stderr: message, Err: errors.New(message)}
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	path := args[len(args)-1]
	if args[0] == "cms" {
		// A fake profile holds its ID, which is all there is to decode.
		content, err := os.ReadFile(flag("-i"))
		if err != nil {
			return fail(err.Error())
		}
		return nil, os.WriteFile(flag("-o"), content, 0o600)
	}
	if args[0] == "import" {
		path = flag("-k")
	}
	if args[0] == "list-keychains" {
		if i := slices.Index(args, "-s"); i >= 0 {
			w.searchList = slices.Clone(args[i+1:])
			return nil, nil
		}
		var out strings.Builder
		for _, entry := range w.searchList {
			fmt.Fprintf(&out, "    %q\n", entry)
		}
		return []byte(out.String()), nil
	}
	if args[0] == "create-keychain" {
		if w.keychains[path] != nil {
			return fail("A keychain with the same name already exists.")
		}
		w.keychains[path] = &fakeKeychain{password: flag("-p"), notary: map[string]string{}}
		return nil, os.WriteFile(path, nil, 0o600)
	}
	k := w.keychains[path]
	if k == nil {
		return fail("The specified keychain could not be found.")
	}
	switch args[0] {
	case "delete-keychain":
		delete(w.keychains, path)
		w.searchList = slices.DeleteFunc(w.searchList, func(entry string) bool { return entry == path })
		return nil, os.Remove(path)
	case "set-keychain-settings":
		return nil, nil
	case "unlock-keychain":
		k.unlocked = flag("-p") == k.password
	case "set-key-partition-list":
		if flag("-k") != k.password {
			return fail("The user name or passphrase you entered is not correct.")
		}
		k.silent = true
	case "import":
		content, err := os.ReadFile(args[1])
		if err != nil {
			return fail(err.Error())
		}
		if flag("-f") != "pkcs12" {
			parsed, err := x509.ParseCertificate(content)
			if err != nil {
				return fail("Unknown format in import.")
			}
			if slices.Contains(k.certificates, parsed.Subject.CommonName) {
				return fail("security: SecKeychainItemImport: The specified item already exists in the keychain.")
			}
			k.certificates = append(k.certificates, parsed.Subject.CommonName)
			return nil, nil
		}
		_, parsed, chain, err := pkcs12.DecodeChain(content, flag("-P"))
		if err != nil {
			return fail("MAC verification failed during PKCS12 import (wrong password?)")
		}
		k.identities = append(k.identities, parsed.Subject.CommonName)
		k.hashes = append(k.hashes, fmt.Sprintf("%X", sha1.Sum(parsed.Raw)))
		k.silent = false
		for _, issuer := range chain {
			k.certificates = append(k.certificates, issuer.Subject.CommonName)
		}
	default:
		w.t.Errorf("unexpected security command: %v", args)
		return fail("unknown command")
	}
	return nil, nil
}

// storeNotaryKey keeps notary credentials in a keychain.
func (w *world) storeNotaryKey(command string, f map[string]string) ([]byte, error) {
	profile, ok := strings.CutPrefix(command, "notarytool store-credentials ")
	key, err := os.ReadFile(f["key"])
	k := w.keychains[f["keychain"]]
	if !ok || err != nil || k == nil || !strings.Contains(string(key), "PRIVATE KEY") || f["issuer"] == "" {
		w.t.Errorf("unexpected xcrun command: %s %v", command, f)
		return nil, errors.New("invalid credentials")
	}
	k.notary[profile] = f["key-id"]
	return nil, nil
}

func (w *world) infisical(command string, f map[string]string) ([]byte, error) {
	fail := func(message string) ([]byte, error) {
		return nil, &run.Error{Name: "infisical", Stderr: message, Err: errors.New(message)}
	}
	project := f["projectId"]
	if project == "" {
		project = appProject
	}
	folder := project + "|" + f["env"] + "|" + f["path"]
	switch command {
	case "export":
		secrets, ok := w.folders[folder]
		if !ok {
			return fail("folder not found")
		}
		entries := []object{}
		for name, value := range secrets {
			entries = append(entries, object{"key": name, "value": value})
		}
		return json.Marshal(entries)
	case "secrets folders create":
		parent := strings.TrimSuffix(f["path"], "/")
		key := project + "|" + f["env"] + "|" + parent + "/" + f["name"]
		if _, ok := w.folders[key]; ok {
			return fail("folder already exists")
		}
		w.folders[key] = map[string]string{}
		return nil, nil
	case "secrets set":
		secrets, ok := w.folders[folder]
		if !ok {
			return fail("folder not found")
		}
		lines, err := os.ReadFile(f["file"])
		if err != nil {
			return fail(err.Error())
		}
		for line := range strings.Lines(string(lines)) {
			name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				return fail("invalid format, expected key=value")
			}
			secrets[name] = value
		}
		w.writes++
		return nil, nil
	case "profile current":
		return []byte("Profile: work\nDomain: " + w.api.URL + "\n"), nil
	case "user get token":
		return []byte(loginToken + "\n"), nil
	}
	if f["version"] != "" {
		return []byte("infisical version 0.46.4\n"), nil
	}
	w.t.Errorf("unexpected infisical command: %s %v", command, f)
	return fail("unknown command")
}

// serviceAccount writes the JSON key of a Play service account whose tokens
// come from the fake Google.
func (w *world) serviceAccount(dir string) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		w.t.Fatal(err)
	}
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	account, _ := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "release@example.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
		"token_uri":    w.play.URL + "/token",
	})
	path := dir + "/service-account.json"
	if err := os.WriteFile(path, account, 0o600); err != nil {
		w.t.Fatal(err)
	}
	return path
}
