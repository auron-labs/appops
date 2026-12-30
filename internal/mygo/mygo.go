// Package mygo drives the MyGo CLI that a project's module pins.
package mygo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/auron-labs/appops/internal/run"
)

// Project is a MyGo project.
type Project struct {
	Run run.Runner
	Dir string
	// Env and Unset change the environment of the tool.
	Env, Unset []string
}

func (p *Project) run(ctx context.Context, env []string, args ...string) error {
	_, err := p.Run.Run(ctx, run.Cmd{
		Name: "go", Args: append([]string{"tool", "mygo"}, args...), Dir: p.Dir,
		Env: append(env, p.Env...), Unset: p.Unset, Interactive: true,
	})
	return err
}

// BuildIOS builds the signed .ipa.
func (p *Project) BuildIOS(ctx context.Context) error {
	return p.run(ctx, nil, "build", "-platform", "ios")
}

// PublishIOS uploads the .ipa of the last build to App Store Connect.
func (p *Project) PublishIOS(ctx context.Context, keyPath, keyID, issuerID string) error {
	return p.run(ctx, []string{"MYGO_ASC_KEY=" + keyPath, "MYGO_ASC_KEY_ID=" + keyID, "MYGO_ASC_ISSUER_ID=" + issuerID}, "publish", "-platform", "ios")
}

// ConfigureIOS sets the build number and the app's provisioning profile in
// mygo.json, and returns what puts the file back. MyGo takes neither any other
// way. A project without a mygo.json is left as it is, and restore is nil.
func (p *Project) ConfigureIOS(buildNumber, profile string) (restore func() error, err error) {
	path := filepath.Join(p.Dir, "mygo.json")
	original, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading mygo.json: %w", err)
	}
	var settings map[string]any
	decoder := json.NewDecoder(bytes.NewReader(original))
	decoder.UseNumber()
	if err := decoder.Decode(&settings); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ios, _ := settings["ios"].(map[string]any)
	if ios == nil {
		ios = map[string]any{}
		settings["ios"] = ios
	}
	ios["buildNumber"], ios["provisioningProfile"] = buildNumber, profile
	changed, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil { // keeps the file's mode
		return nil, fmt.Errorf("setting the build number in mygo.json: %w", err)
	}
	return func() error {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			return fmt.Errorf("putting mygo.json back: %w", err)
		}
		return nil
	}, nil
}
