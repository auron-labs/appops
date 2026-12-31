// Package infisical reads and writes secrets through the infisical CLI, or
// through Infisical's SDK as a machine identity, and manages GitHub secret syncs
// through the API of the same instance.
package infisical

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	sdk "github.com/infisical/go-sdk"

	"github.com/auron-labs/appops/internal/run"
)

// Location is a folder of one environment of an Infisical project.
type Location struct {
	// Profile is the CLI login profile. Empty means the one the CLI selects
	// for the directory. A machine identity has none.
	Profile string `toml:"profile"`
	// ProjectID is empty for the project that the directory is linked to.
	ProjectID string `toml:"project_id"`
	Env       string `toml:"env"`
	Path      string `toml:"path"`
}

func (l Location) String() string { return fmt.Sprintf("%s in %s", l.Path, l.Env) }

// Client reaches Infisical for a project directory: as the machine identity in
// the environment, or else with the infisical CLI.
type Client struct {
	Run  run.Runner
	Dir  string
	HTTP *http.Client

	// identity is the SDK once it has logged in.
	identity sdk.InfisicalClientInterface
}

func (c *Client) cli(ctx context.Context, loc Location, args ...string) ([]byte, error) {
	cmd := run.Cmd{Name: "infisical", Args: args, Dir: c.Dir}
	if loc.Profile != "" {
		cmd.Env = []string{"INFISICAL_PROFILE=" + loc.Profile}
	}
	return c.Run.Run(ctx, cmd)
}

func scope(loc Location) []string {
	args := []string{"--env", loc.Env, "--path", loc.Path}
	if loc.ProjectID != "" {
		args = append(args, "--projectId", loc.ProjectID)
	}
	return args
}

// Secrets returns the secrets of a folder by name. A folder that does not
// exist yet holds none.
func (c *Client) Secrets(ctx context.Context, loc Location) (map[string]string, error) {
	if UsesIdentity() {
		return c.identitySecrets(ctx, loc)
	}
	// Expansion would rewrite a value that contains a ${reference}.
	args := append([]string{"export", "--format", "json", "--expand=false", "--include-imports=false", "--silent"}, scope(loc)...)
	out, err := c.cli(ctx, loc, args...)
	if err != nil {
		if loc.Path == "/" {
			return nil, fmt.Errorf("cannot read %s from Infisical: %w", loc, err)
		}
		// The CLI reports a missing folder and a missing login the same way,
		// so the root tells them apart.
		root := loc
		root.Path = "/"
		if _, rootErr := c.Secrets(ctx, root); rootErr != nil {
			return nil, rootErr
		}
		return map[string]string{}, nil
	}
	var entries []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, fmt.Errorf("infisical export did not print JSON for %s: %w", loc, err)
	}
	secrets := make(map[string]string, len(entries))
	for _, e := range entries {
		secrets[e.Key] = e.Value
	}
	return secrets, nil
}

// envSafe reports whether a value survives a .env line: the CLI trims space and
// a pair of quotes, and Infisical expands a ${reference}.
func envSafe(value string) bool {
	return value != "" && value == strings.TrimSpace(value) &&
		!strings.ContainsAny(value, "\r\n") && !strings.Contains(value, "${") &&
		!strings.HasPrefix(value, `"`) && !strings.HasPrefix(value, "'")
}

func (c *Client) createFolder(ctx context.Context, loc Location, parent, name string) error {
	if UsesIdentity() {
		return c.createIdentityFolder(ctx, loc, parent, name)
	}
	args := []string{"secrets", "folders", "create", "--name", name, "--path", parent, "--env", loc.Env, "--silent"}
	if loc.ProjectID != "" {
		args = append(args, "--projectId", loc.ProjectID)
	}
	_, err := c.cli(ctx, loc, args...)
	return err
}

// Set writes secrets to a folder, creating the folder when needed.
func (c *Client) Set(ctx context.Context, loc Location, secrets map[string]string) error {
	parent := "/"
	for _, folder := range strings.Split(strings.Trim(loc.Path, "/"), "/") {
		if folder == "" {
			continue
		}
		// Creating a folder that exists fails; the write below reports a
		// folder that is really missing.
		_ = c.createFolder(ctx, loc, parent, folder)
		parent = strings.TrimSuffix(parent, "/") + "/" + folder
	}

	names := make([]string, 0, len(secrets))
	for name := range secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	var env bytes.Buffer
	for _, name := range names {
		if !envSafe(secrets[name]) {
			return fmt.Errorf("the value of %s holds a line break, a ${reference} or quotes around it, which cannot be stored: use its base64 form", name)
		}
		fmt.Fprintf(&env, "%s=%s\n", name, secrets[name])
	}

	if UsesIdentity() {
		return c.setIdentitySecrets(ctx, loc, names, secrets)
	}

	// A file keeps the values out of the process list.
	dir, err := os.MkdirTemp("", "appops-")
	if err != nil {
		return fmt.Errorf("making a directory for the secrets file: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(file, env.Bytes(), 0o600); err != nil {
		return fmt.Errorf("writing the secrets file: %w", err)
	}
	args := append([]string{"secrets", "set", "--file", file, "--silent"}, scope(loc)...)
	if _, err := c.cli(ctx, loc, args...); err != nil {
		return fmt.Errorf("cannot write %s to %s in Infisical: %w", strings.Join(names, ", "), loc, err)
	}
	return nil
}

// ProjectID is the Infisical project of a location: the one it names, or the
// one the directory is linked to.
func (c *Client) ProjectID(loc Location) (string, error) {
	if loc.ProjectID != "" {
		return loc.ProjectID, nil
	}
	if id := os.Getenv("INFISICAL_PROJECT_ID"); id != "" {
		return id, nil
	}
	dir, err := filepath.Abs(c.Dir)
	if err != nil {
		return "", fmt.Errorf("finding the project directory: %w", err)
	}
	for {
		if data, err := os.ReadFile(filepath.Join(dir, ".infisical.yaml")); err == nil {
			if m := yamlProjectID.FindSubmatch(data); m != nil {
				return string(m[1]), nil
			}
		}
		if data, err := os.ReadFile(filepath.Join(dir, ".infisical.json")); err == nil {
			var linked struct {
				WorkspaceID string `json:"workspaceId"`
			}
			if json.Unmarshal(data, &linked) == nil && linked.WorkspaceID != "" {
				return linked.WorkspaceID, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("the Infisical project is not known: run 'infisical init' here, or set infisical.project_id in appops.toml")
		}
		dir = parent
	}
}

var yamlProjectID = regexp.MustCompile(`(?m)^\s*project-id:\s*["']?([^"'\s]+)`)

// Session is a login to one Infisical instance.
type Session struct {
	// API is the instance's API root, such as https://app.infisical.com/api.
	API string
	// Identity is set for a machine identity's login, which Infisical refuses
	// on the endpoints of its web interface.
	Identity bool
	token    string
	http     *http.Client
}

var (
	domainLine = regexp.MustCompile(`(?m)^Domain:\s*(\S+)`)
	jwt        = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
)

// domain is the instance that the environment names, if any.
func domain() string {
	return cmp.Or(os.Getenv("INFISICAL_DOMAIN"), os.Getenv("INFISICAL_API_URL"))
}

// apiRoot is the API root of an instance, or of Infisical Cloud without one.
func apiRoot(domain string) string {
	domain = cmp.Or(domain, "https://app.infisical.com")
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(domain, "/"), "/api"), "/") + "/api"
}

// Login returns a session for the machine identity, or else for the instance and
// user of a location's profile.
func (c *Client) Login(ctx context.Context, loc Location) (*Session, error) {
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	if UsesIdentity() {
		identity, err := c.asIdentity(ctx)
		if err != nil {
			return nil, err
		}
		return &Session{API: apiRoot(domain()), Identity: true, token: identity.Auth().GetAccessToken(), http: client}, nil
	}

	// A self-hosted instance is recorded in the login profile, not in the
	// environment. A CLI too old for profiles has only the environment.
	instance := domain()
	if instance == "" {
		if out, err := c.cli(ctx, loc, "profile", "current"); err == nil {
			if m := domainLine.FindSubmatch(out); m != nil {
				instance = string(m[1])
			}
		}
	}
	out, err := c.cli(ctx, loc, "user", "get", "token", "--silent")
	token := jwt.Find(out)
	if err != nil || token == nil {
		return nil, fmt.Errorf("infisical gave no login token: run 'infisical login', or set %s and %s", ClientIDVariable, ClientSecretVariable)
	}
	return &Session{API: apiRoot(instance), token: string(token), http: client}, nil
}

func (s *Session) call(ctx context.Context, method, path string, body, into any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding the request to %s: %w", path, err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.API+path, payload)
	if err != nil {
		return fmt.Errorf("Infisical at %s: %w", s.API, err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("Infisical at %s: %w", s.API, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("Infisical at %s: %w", s.API, err)
	}
	if resp.StatusCode/100 != 2 {
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &failure)
		if failure.Message == "" {
			failure.Message = resp.Status
		}
		return fmt.Errorf("Infisical at %s: %s", s.API, failure.Message)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("Infisical at %s did not answer with JSON: is that your instance?", s.API)
	}
	return nil
}

// Sync is an Infisical secret sync to a repository's GitHub Actions secrets.
type Sync struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"syncStatus"`
	LastMessage string `json:"lastSyncMessage"`
	Environment struct {
		Slug string `json:"slug"`
	} `json:"environment"`
	Folder struct {
		Path string `json:"path"`
	} `json:"folder"`
	Destination struct {
		Scope      string `json:"scope"`
		SecretType string `json:"secretType"`
		Owner      string `json:"owner"`
		Repo       string `json:"repo"`
	} `json:"destinationConfig"`
}

// Failed reports whether the last run of the sync did not reach GitHub.
func (s Sync) Failed() bool { return s.Status == "failed" }

// FindGitHubSync returns the sync that sends a folder to a repository's
// Actions secrets, or nil.
func (s *Session) FindGitHubSync(ctx context.Context, projectID string, loc Location, owner, repo string) (*Sync, error) {
	var list struct {
		Syncs []Sync `json:"secretSyncs"`
	}
	if err := s.call(ctx, http.MethodGet, "/v1/secret-syncs/github?projectId="+url.QueryEscape(projectID), nil, &list); err != nil {
		return nil, err
	}
	for _, sync := range list.Syncs {
		d := sync.Destination
		if d.Scope == "repository" && (d.SecretType == "" || d.SecretType == "actions") &&
			strings.EqualFold(d.Owner, owner) && strings.EqualFold(d.Repo, repo) &&
			sync.Environment.Slug == loc.Env && sync.Folder.Path == loc.Path {
			return &sync, nil
		}
	}
	return nil, nil
}

// Connection is an Infisical app connection to GitHub.
type Connection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GitHubConnections lists the organization's connections to GitHub.
func (s *Session) GitHubConnections(ctx context.Context) ([]Connection, error) {
	var list struct {
		Connections []Connection `json:"appConnections"`
	}
	err := s.call(ctx, http.MethodGet, "/v1/app-connections/github", nil, &list)
	return list.Connections, err
}

// Reaches reports whether a GitHub connection has access to a repository. The
// endpoint serves Infisical's own web interface and is not in its API reference.
func (s *Session) Reaches(ctx context.Context, connectionID, owner, repo string) (bool, error) {
	var list struct {
		Repositories []struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repositories"`
	}
	if err := s.call(ctx, http.MethodGet, "/v1/app-connections/github/"+url.PathEscape(connectionID)+"/repositories", nil, &list); err != nil {
		return false, err
	}
	for _, r := range list.Repositories {
		if strings.EqualFold(r.Owner.Login, owner) && strings.EqualFold(r.Name, repo) {
			return true, nil
		}
	}
	return false, nil
}

// CreateGitHubSync makes Infisical send a folder to a repository's Actions
// secrets now and whenever a secret in it changes.
func (s *Session) CreateGitHubSync(ctx context.Context, name, projectID, connectionID string, loc Location, owner, repo string) error {
	body := map[string]any{
		"name":              name,
		"projectId":         projectID,
		"connectionId":      connectionID,
		"environment":       loc.Env,
		"secretPath":        loc.Path,
		"isAutoSyncEnabled": true,
		// Never deletes: the repository may hold secrets that Infisical does not.
		"syncOptions":       map[string]any{"initialSyncBehavior": "overwrite-destination", "disableSecretDeletion": true},
		"destinationConfig": map[string]any{"scope": "repository", "owner": owner, "repo": repo},
	}
	var created struct {
		Sync Sync `json:"secretSync"`
	}
	return s.call(ctx, http.MethodPost, "/v1/secret-syncs/github", body, &created)
}

// RunSync starts a sync now, after a run of it failed.
func (s *Session) RunSync(ctx context.Context, id string) error {
	var started struct {
		Sync Sync `json:"secretSync"`
	}
	return s.call(ctx, http.MethodPost, "/v1/secret-syncs/github/"+url.PathEscape(id)+"/sync-secrets", nil, &started)
}
