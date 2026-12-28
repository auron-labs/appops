package cli

import (
	"context"
	"strings"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
	"github.com/auron-labs/appops/internal/report"
	"github.com/auron-labs/appops/internal/run"
)

// doctor checks what a setup needs before it starts: the tools, the Infisical
// login and the settings. It reads names only and changes nothing.
func (d Deps) doctor(ctx context.Context) error {
	rep := report.New(d.Out)

	rep.Section("Tools")
	for _, tool := range [][2]string{
		{"asc", "https://github.com/rorkai/App-Store-Connect-CLI"},
		{"infisical", "https://infisical.com/docs/cli/overview"},
	} {
		out, err := d.Run.Run(ctx, run.Cmd{Name: tool[0], Args: []string{"--version"}, Dir: d.Dir})
		if err != nil {
			rep.Missing("%s: install it from %s", tool[0], tool[1])
			continue
		}
		version, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		rep.Found("%s", version)
	}

	rep.Section("Project")
	project, err := config.Load(d.Dir)
	if err != nil {
		rep.Missing("%v", err)
		return summary(d.Out, rep)
	}
	rep.Found("%s", config.FileName)
	client := &infisical.Client{Run: d.Run, Dir: project.Dir, HTTP: d.HTTP}
	app := project.Infisical.Location()

	rep.Section("Infisical")
	session, err := client.Login(ctx, app)
	if err != nil {
		rep.Missing("%v", err)
		return summary(d.Out, rep)
	}
	rep.Found("login at %s", session.API)
	if projectID, err := client.ProjectID(app); err != nil {
		rep.Missing("%v", err)
	} else if _, err := client.Secrets(ctx, app); err != nil {
		rep.Missing("%v", err)
	} else {
		rep.Found("project %s", projectID)
	}
	if connections, err := session.GitHubConnections(ctx); err != nil {
		rep.Missing("the GitHub connections: %v", err)
	} else if len(connections) == 0 {
		rep.Missing("a GitHub connection: add one under Organization Settings > App Connections")
	} else if len(connections) > 1 && project.GitHub.ConnectionID == "" {
		rep.Missing("connection_id under [github]: Infisical has %d GitHub connections", len(connections))
	} else {
		rep.Found("GitHub connection")
	}

	rep.Section("Team")
	team := project.Team.Infisical
	if team.ProjectID == "" {
		rep.Missing("the team's Infisical project: set project_id under [team.infisical] in %s", config.UserFile())
		return summary(d.Out, rep)
	}
	secrets, err := client.Secrets(ctx, team)
	if err != nil {
		rep.Missing("%v", err)
		return summary(d.Out, rep)
	}
	need := func(what string, names ...string) {
		for _, name := range names {
			if secrets[name] == "" {
				rep.Missing("%s: %s at %s of the team's Infisical project", what, name, team)
				return
			}
		}
		rep.Found("%s", what)
	}
	if project.IOS != nil {
		need("App Store Connect API key", "ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_KEY_CONTENTS")
		if project.Team.AppleID == "" {
			rep.Note("no Apple Account: set APPLE_ID, or apple_id under [team], before a run that creates an app record or assigns an App Group")
		} else {
			rep.Found("Apple Account %s", project.Team.AppleID)
		}
	}
	if project.Android != nil {
		need("Play service account", "PLAY_SERVICE_ACCOUNT_B64")
	}
	return summary(d.Out, rep)
}
