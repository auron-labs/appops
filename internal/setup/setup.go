// Package setup brings what a release needs into place at Apple, Google Play,
// Infisical and GitHub. Every step looks for its resource before creating it,
// so a second run changes nothing.
package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
	"github.com/auron-labs/appops/internal/report"
	"github.com/auron-labs/appops/internal/run"
)

// Env is one run over a project.
type Env struct {
	Config    *config.Project
	Run       run.Runner
	Infisical *infisical.Client
	HTTP      *http.Client
	Report    *report.Report
	// Check reports what exists and what a run would create, and changes
	// nothing.
	Check bool
	Now   func() time.Time
	// OS is the system the run is on, as runtime.GOOS names it.
	OS string
	// PollInterval is the wait between looks for a resource that Apple has
	// created but does not list yet.
	PollInterval time.Duration
	// ServiceAccountFile is a Play service account's JSON key to store for
	// the team.
	ServiceAccountFile string
	// PlayURL is the root of Google Play's API.
	PlayURL string
	// ReadSecret asks the user for a secret, and returns "" when they skip it.
	// It is nil when there is nobody to ask.
	ReadSecret func(name string) (string, error)

	app, team map[string]string
	// wanted is what the platforms set up so far need in the app's folder.
	wanted map[string]string
}

const polls = 24

// appSecrets returns the secrets of the app's folder.
func (e *Env) appSecrets(ctx context.Context) (map[string]string, error) {
	if e.app == nil {
		secrets, err := e.Infisical.Secrets(ctx, e.Config.Infisical.Location())
		if err != nil {
			return nil, err
		}
		e.app = secrets
	}
	return e.app, nil
}

// teamSecrets returns what the team's Infisical project holds for every app.
func (e *Env) teamSecrets(ctx context.Context) (map[string]string, error) {
	if e.team == nil {
		loc := e.Config.Team.Infisical
		if loc.ProjectID == "" {
			return nil, fmt.Errorf("the team's Infisical project is not set: add it to %s as\n\n[team.infisical]\nproject_id = \"<the project that holds the team's secrets>\"", config.UserFile())
		}
		secrets, err := e.Infisical.Secrets(ctx, loc)
		if err != nil {
			return nil, fmt.Errorf("the team's Infisical project: %w", err)
		}
		e.team = secrets
	}
	return e.team, nil
}

// setTeam stores secrets for the whole team.
func (e *Env) setTeam(ctx context.Context, secrets map[string]string) error {
	if err := e.Infisical.Set(ctx, e.Config.Team.Infisical, secrets); err != nil {
		return fmt.Errorf("the team's Infisical project: %w", err)
	}
	for name, value := range secrets {
		e.team[name] = value
	}
	return nil
}

// want adds secrets that a platform needs in the app's folder. A value is ""
// when a check could not learn it because its resource is missing.
func (e *Env) want(secrets map[string]string) {
	if e.wanted == nil {
		e.wanted = map[string]string{}
	}
	for name, value := range secrets {
		e.wanted[name] = value
	}
}

// Store brings the app's folder in line with the secrets the platforms need.
func (e *Env) Store(ctx context.Context) error {
	want := e.wanted
	if len(want) == 0 {
		return nil
	}
	have, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}
	loc := e.Config.Infisical.Location()
	changed := map[string]string{}
	var names []string
	for name, value := range want {
		if value == "" && !e.Check {
			continue
		}
		if have[name] == "" || (value != "" && have[name] != value) {
			changed[name] = value
			names = append(names, name)
		}
	}
	sort.Strings(names)
	e.Report.Section("Infisical")
	switch {
	case len(changed) == 0:
		e.Report.Foundf("%d secrets at %s", len(want), loc)
	case e.Check:
		e.Report.Missingf("%s at %s", strings.Join(names, ", "), loc)
	default:
		if err := e.Infisical.Set(ctx, loc, changed); err != nil {
			return err
		}
		for name, value := range changed {
			have[name] = value
		}
		e.Report.Didf("stored %s at %s", strings.Join(names, ", "), loc)
	}
	return nil
}

var githubRemote = regexp.MustCompile(`github\.com[:/]([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

// repository is the GitHub repository that receives the secrets.
func (e *Env) repository(ctx context.Context) (owner, repo string, err error) {
	if name := e.Config.GitHub.Repo; name != "" {
		owner, repo, _ = strings.Cut(name, "/")
		return owner, repo, nil
	}
	out, err := e.Run.Run(ctx, run.Cmd{Name: "git", Args: []string{"remote", "get-url", "origin"}, Dir: e.Config.Dir})
	if m := githubRemote.FindStringSubmatch(strings.TrimSpace(string(out))); err == nil && m != nil {
		return m[1], m[2], nil
	}
	return "", "", errors.New("this project has no GitHub remote named origin: set repo under [github] in appops.toml")
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Sync makes sure Infisical sends the app's folder to the repository's GitHub
// Actions secrets, and that the folder holds what the workflow needs besides.
func (e *Env) Sync(ctx context.Context) error {
	r := e.Report
	loc := e.Config.Infisical.Location()
	r.Section("GitHub sync")
	if err := e.sync(ctx, loc); err != nil {
		if !e.Check {
			return err
		}
		r.Missingf("a sync of %s to GitHub (%v)", loc, err)
	}

	if required := e.Config.Infisical.Required; len(required) > 0 {
		have, err := e.appSecrets(ctx)
		if err != nil {
			return err
		}
		r.Section("Workflow secrets")
		for _, name := range required {
			if have[name] != "" {
				r.Foundf("%s", name)
			} else {
				r.Missingf("%s: add it at %s in Infisical", name, loc)
			}
		}
	}
	return nil
}

func (e *Env) sync(ctx context.Context, loc infisical.Location) error {
	r := e.Report
	owner, repo, err := e.repository(ctx)
	if err != nil {
		return err
	}
	projectID, err := e.Infisical.ProjectID(loc)
	if err != nil {
		return err
	}
	session, err := e.Infisical.Login(ctx, loc)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s to %s/%s", loc, owner, repo)
	existing, err := session.FindGitHubSync(ctx, projectID, loc, owner, repo)
	if err != nil {
		return err
	}
	if existing != nil {
		switch {
		case !existing.Failed():
			r.Foundf("sync of %s", label)
		case e.Check:
			r.Missingf("a working sync of %s: its last run failed with %q", label, existing.LastMessage)
		default:
			if err := session.RunSync(ctx, existing.ID); err != nil {
				return err
			}
			r.Didf("started the sync of %s again: its last run failed with %q", label, existing.LastMessage)
		}
		return nil
	}

	connection, err := e.GitHubConnection(ctx, session)
	if err != nil {
		return err
	}
	if e.Check {
		r.Missingf("a sync of %s", label)
		return nil
	}
	// Infisical refuses a sync of a folder that no secret has created yet.
	if secrets, err := e.appSecrets(ctx); err != nil {
		return err
	} else if len(secrets) == 0 {
		r.Missingf("a sync of %s: add the missing secrets, then run again", label)
		return nil
	}
	name := "release-" + strings.Trim(notSlug.ReplaceAllString(strings.ToLower(repo), "-"), "-")
	if err := session.CreateGitHubSync(ctx, name, projectID, connection, loc, owner, repo); err != nil {
		return fmt.Errorf("Infisical did not create the sync of %s: %w", label, err)
	}
	r.Didf("created the sync of %s", label)
	return nil
}

// GitHubConnection is the Infisical connection that syncs to the repository: the
// configured one, the only one, or the only one that reaches the repository.
func (e *Env) GitHubConnection(ctx context.Context, session *infisical.Session) (string, error) {
	if id := e.Config.GitHub.ConnectionID; id != "" {
		return id, nil
	}
	connections, err := session.GitHubConnections(ctx)
	if err != nil {
		return "", err
	}
	switch len(connections) {
	case 0:
		return "", errors.New("Infisical has no GitHub connection: add one once under Organization Settings > App Connections, then run again")
	case 1:
		return connections[0].ID, nil
	}
	owner, repo, err := e.repository(ctx)
	if err != nil {
		return "", err
	}
	if session.Identity {
		return "", fmt.Errorf("Infisical has several GitHub connections and does not tell a machine identity which reach %s/%s: set connection_id under [github] to one of %s", owner, repo, connectionList(connections))
	}
	var reaching []infisical.Connection
	var failures []error
	for _, c := range connections {
		reaches, err := session.Reaches(ctx, c.ID, owner, repo)
		if err != nil {
			// A connection with a revoked token does not rule out the others.
			failures = append(failures, fmt.Errorf("connection %s: %w", c.Name, err))
		} else if reaches {
			reaching = append(reaching, c)
		}
	}
	if len(reaching) == 1 {
		return reaching[0].ID, nil
	}
	problem := fmt.Sprintf("several of Infisical's GitHub connections reach %s/%s", owner, repo)
	if len(reaching) == 0 {
		reaching = connections
		problem = fmt.Sprintf("found no GitHub connection in Infisical that reaches %s/%s: give one access to it on GitHub", owner, repo)
	}
	return "", errors.Join(append([]error{fmt.Errorf("%s, or set connection_id under [github] to one of %s", problem, connectionList(reaching))}, failures...)...)
}

func connectionList(connections []infisical.Connection) string {
	options := make([]string, len(connections))
	for i, c := range connections {
		options[i] = fmt.Sprintf("%s (%s)", c.ID, c.Name)
	}
	return strings.Join(options, ", ")
}

// poll looks for a resource until it shows up.
func (e *Env) poll(ctx context.Context, find func() (string, error)) (string, error) {
	for range polls {
		id, err := find()
		if err != nil || id != "" {
			return id, err
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for Apple: %w", ctx.Err())
		case <-time.After(e.PollInterval):
		}
	}
	return "", nil
}
