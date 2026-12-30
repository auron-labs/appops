package setup

import (
	"context"
	"strings"
)

// Secrets collects what the release workflow needs besides signing: the shared
// secrets, from the team's project, and the required ones that the app's folder
// lacks, from the user. Store then writes them to the app's folder.
func (e *Env) Secrets(ctx context.Context) error {
	if err := e.shared(ctx); err != nil {
		return err
	}
	if e.Check || e.ReadSecret == nil {
		return nil
	}
	have, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}
	for _, name := range e.Config.Infisical.Required {
		if have[name] != "" || e.wanted[name] != "" {
			continue
		}
		value, err := e.ReadSecret(name)
		if err != nil {
			return err
		}
		if value = oneLine(value); value != "" {
			e.want(map[string]string{name: value})
		}
	}
	return nil
}

// shared takes the shared secrets from the team's project. One that the team
// lacks comes from the app's folder, or from the user, and is kept for the team.
func (e *Env) shared(ctx context.Context) error {
	names := e.Config.Infisical.Shared
	if len(names) == 0 {
		return nil
	}
	r := e.Report
	r.Section("Shared secrets")
	team, err := e.teamSecrets(ctx)
	if err != nil {
		return err
	}
	app, err := e.appSecrets(ctx)
	if err != nil {
		return err
	}
	loc := e.Config.Team.Infisical
	for _, name := range names {
		value := oneLine(team[name])
		if value != "" {
			r.Foundf("%s", name)
			e.want(map[string]string{name: value})
			continue
		}
		value = oneLine(app[name])
		if e.Check {
			r.Missingf("%s at %s of the team's Infisical project", name, loc)
			e.want(map[string]string{name: value})
			continue
		}
		if value == "" && e.ReadSecret != nil {
			if value, err = e.ReadSecret(name); err != nil {
				return err
			}
			value = oneLine(value)
		}
		if value == "" {
			r.Missingf("%s: add it at %s of the team's Infisical project", name, loc)
			continue
		}
		if err := e.setTeam(ctx, map[string]string{name: value}); err != nil {
			return err
		}
		r.Didf("stored %s at %s of the team's Infisical project", name, loc)
		e.want(map[string]string{name: value})
	}
	return nil
}

// oneLine writes the line breaks of a PEM key as \n, the form that fits a .env
// line and that actions/create-github-app-token turns back into a key.
func oneLine(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "-----BEGIN ") {
		value = strings.NewReplacer("\r\n", `\n`, "\n", `\n`).Replace(value)
	}
	return value
}
