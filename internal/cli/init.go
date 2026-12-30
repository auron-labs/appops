package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/template"

	"github.com/spf13/cobra"

	"github.com/auron-labs/appops/internal/config"
)

var configTemplate = template.Must(template.New(config.FileName).Funcs(template.FuncMap{
	// A JSON string is also a TOML basic string.
	"quote": func(s string) (string, error) {
		data, err := json.Marshal(s)
		return string(data), err
	},
}).Parse(`# Release setup for this app, read by appops. No secret belongs in this file.
# Delete [ios] or [android] to leave that platform out.
# https://github.com/auron-labs/appops/blob/main/docs/config.md

[infisical]
env = "prod"
# Infisical sends everything in this folder to GitHub, so keep it for release
# secrets only.
path = "/release"
# Secrets the release workflow needs that appops does not write.
# required = ["SENTRY_DSN"]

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
`))

func newInit(d Deps) *cobra.Command {
	var id, name string
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write appops.toml for the project in this directory",
		Long: `Write appops.toml for the project in this directory.

The app's identifier and name come from mygo.json when the directory has one,
and from --id and --name otherwise.`,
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
			if values.IOS == "" || values.Name == "" {
				return errors.New("no mygo.json here to read the app from: pass --id and --name")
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
}

// detect reads the app from the build tool's own configuration.
func detect(dir string) (app, error) {
	data, err := os.ReadFile(filepath.Join(dir, "mygo.json"))
	if errors.Is(err, os.ErrNotExist) {
		return app{}, nil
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
