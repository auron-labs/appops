package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
)

var configTemplate = template.Must(template.New(config.FileName).Funcs(template.FuncMap{
	// A JSON string is also a TOML basic string.
	"quote": func(s string) (string, error) {
		data, err := json.Marshal(s)
		return string(data), err
	},
	"list": func(names []string) string { return `["` + strings.Join(names, `", "`) + `"]` },
}).Parse(`# Release setup for this project, read by appops. No secret belongs in this file.
{{- if .IOS}}
# Delete [ios] or [android] to leave that platform out.
{{- end}}
# https://github.com/auron-labs/appops/blob/main/docs/config.md

[infisical]
env = "prod"
# Infisical sends everything in this folder to GitHub, so keep it for release
# secrets only.
path = "/release"
# Secrets the workflows need that every project of the team uses. They are kept in
# the team's Infisical project.
{{if .Shared}}shared = {{list .Shared}}{{else}}# shared = ["APP_ID", "APP_PRIVATE_KEY"]{{end}}
# Secrets the workflows need that are this project's own.
{{if .Required}}required = {{list .Required}}{{else}}# required = ["SENTRY_DSN"]{{end}}
{{- if .IOS}}

[ios]
bundle_id = {{quote .IOS}}
# The App Store name of the app record. Apple wants it unique across the store.
name = {{quote .Name}}
# A target's capabilities come from its entitlements file, or from a list.
# entitlements = "ios/App.entitlements"
# capabilities = ["PUSH_NOTIFICATIONS"]
# app_groups = [{{quote (print "group." .IOS)}}]

# [[ios.extension]]
# bundle_id = {{quote (print .IOS ".share")}}
# entitlements = "ios/ShareExtension/ShareExtension.entitlements"

# The tvOS build of the same app, under the same bundle ID.
# [tvos]
# entitlements = "tvos/App.entitlements"

# The app as a Mac download, signed with a Developer ID and notarized. It needs a
# bundle_id only for a provisioning profile, to use a capability such as push.
# [macos]
# bundle_id = {{quote .IOS}}
# entitlements = "macos/App.entitlements"

[android]
package = {{quote .Android}}
# The store listing's text and screenshots, for 'appops android listing'.
# listing = "fastlane/metadata/android"
{{- end}}
`))

func newInit(d Deps) *cobra.Command {
	var id, name string
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write appops.toml for the project in this directory",
		Long: `Write appops.toml for the project in this directory.

The app's identifier and name come from mygo.json, nsh.json or nsgo.yaml when the
directory has one, and from --id and --name otherwise. A project that is not an
app needs neither.

The secrets that the workflows in .github/workflows use are listed too. Names
that a reusable workflow gets through 'secrets: inherit' cannot be seen there:
add those yourself.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path := filepath.Join(d.Dir, config.FileName)
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s already exists: pass --force to replace it", path)
			}
			values, err := detect(d.Dir)
			if err != nil {
				return err
			}
			if id != "" {
				values.IOS, values.Android = id, id
			}
			if name != "" {
				values.Name = name
			}
			if values.Shared, values.Required, err = workflowSecrets(d.Dir); err != nil {
				return err
			}
			if (values.IOS == "") != (values.Name == "") {
				return errors.New("an app needs both an identifier and a name: pass --id and --name")
			}
			if values.IOS == "" && len(values.Shared) == 0 && len(values.Required) == 0 {
				return errors.New("found no mygo.json, nsh.json or nsgo.yaml to read an app from and no workflow here that uses secrets: pass --id and --name for an app")
			}
			file, err := os.Create(path)
			if err != nil {
				return fmt.Errorf("writing %s: %w", config.FileName, err)
			}
			err = configTemplate.Execute(file, values)
			if err := errors.Join(err, file.Close()); err != nil {
				return fmt.Errorf("writing %s: %w", config.FileName, err)
			}
			_, _ = fmt.Fprintf(d.Out, "Wrote %s. Review it, then run 'appops doctor' and 'appops check'.\n", path)
			return nil
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "bundle identifier and Android package of the app")
	cmd.Flags().StringVar(&name, "name", "", "App Store name of the app")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing appops.toml")
	return cmd
}

// app is what init knows about the project.
type app struct {
	Name, IOS, Android string
	// Shared and Required are the secrets its workflows use.
	Shared, Required []string
}

var (
	workflowSecret = regexp.MustCompile(`\bsecrets\.([A-Z][A-Z0-9_]*)\b`)
	// signingSecret matches the names that a platform's setup stores.
	signingSecret = regexp.MustCompile(`^(ASC_(KEY_ID|ISSUER_ID|PRIVATE_KEY_B64|APP_ID)|APPLE_TEAM_ID|IOS_BUNDLE_ID|IOS_DISTRIBUTION_P12_(B64|PASSWORD)|MACOS_DEVELOPER_ID_P12_(B64|PASSWORD)|(IOS|TVOS|MACOS)_(\w+_)?PROVISIONING_PROFILE_B64|ANDROID_KEYSTORE_(B64|PASSWORD)|ANDROID_KEY_ALIAS|PLAY_SERVICE_ACCOUNT_B64)$`)
)

// sharedNames are the secrets of auron-labs/release-actions that one GitHub App
// or token provides to every project.
var sharedNames = []string{"APP_ID", "APP_PRIVATE_KEY", "HOMEBREW_TAP_GITHUB_TOKEN", "RELEASE_PLEASE_PAT"}

// workflowSecrets lists the secrets that the project's workflows use and that no
// platform's setup stores.
func workflowSecrets(dir string) (shared, required []string, err error) {
	files, err := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.y*ml"))
	if err != nil {
		return nil, nil, fmt.Errorf("finding the workflows: %w", err)
	}
	seen := map[string]bool{
		"GITHUB_TOKEN": true, // GitHub provides it.
		// They open the folder, so they cannot come from it.
		infisical.ClientIDVariable: true, infisical.ClientSecretVariable: true,
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, nil, fmt.Errorf("reading a workflow: %w", err)
		}
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			for _, match := range workflowSecret.FindAllStringSubmatch(line, -1) {
				name := match[1]
				if seen[name] || signingSecret.MatchString(name) {
					continue
				}
				seen[name] = true
				if slices.Contains(sharedNames, name) {
					shared = append(shared, name)
				} else {
					required = append(required, name)
				}
			}
		}
	}
	slices.Sort(shared)
	slices.Sort(required)
	return shared, required, nil
}

// detect reads the app from the build tool's own configuration.
func detect(dir string) (app, error) {
	data, err := os.ReadFile(filepath.Join(dir, "mygo.json"))
	if errors.Is(err, os.ErrNotExist) {
		return detectProject(dir)
	}
	if err != nil {
		return app{}, fmt.Errorf("reading mygo.json: %w", err)
	}
	var mygo struct {
		Name       string `json:"name"`
		Identifier string `json:"identifier"`
		// Set for an app whose identifier on that platform was settled
		// before it moved to MyGo.
		IOS struct {
			Identifier string `json:"identifier"`
		} `json:"ios"`
		Android struct {
			Identifier string `json:"identifier"`
		} `json:"android"`
	}
	if err := json.Unmarshal(data, &mygo); err != nil {
		return app{}, fmt.Errorf("mygo.json: %w", err)
	}
	found := app{Name: mygo.Name, IOS: mygo.Identifier, Android: mygo.Identifier}
	if mygo.IOS.Identifier != "" {
		found.IOS = mygo.IOS.Identifier
	}
	if mygo.Android.Identifier != "" {
		found.Android = mygo.Android.Identifier
	}
	return found, nil
}

// detectProject reads the app from an nsh.json or an nsgo.yaml.
func detectProject(dir string) (app, error) {
	for _, file := range []struct {
		name   string
		decode func([]byte, any) error
	}{{"nsh.json", json.Unmarshal}, {"nsgo.yaml", yaml.Unmarshal}} {
		data, err := os.ReadFile(filepath.Join(dir, file.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return app{}, fmt.Errorf("reading %s: %w", file.name, err)
		}
		var project struct {
			Name string `json:"name" yaml:"name"`
			ID   string `json:"id" yaml:"id"`
		}
		if err := file.decode(data, &project); err != nil {
			return app{}, fmt.Errorf("%s: %w", file.name, err)
		}
		return app{Name: project.Name, IOS: project.ID, Android: androidID(project.ID)}, nil
	}
	return app{}, nil
}

// androidID is the package name of an app whose bundle ID has a hyphen, or a part
// that starts with a digit: Android allows neither. It is the one NSH derives.
func androidID(id string) string {
	parts := strings.Split(strings.ReplaceAll(id, "-", "_"), ".")
	for i, part := range parts {
		if part != "" && part[0] >= '0' && part[0] <= '9' {
			parts[i] = "a" + part
		}
	}
	return strings.Join(parts, ".")
}
