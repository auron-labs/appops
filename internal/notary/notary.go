// Package notary has Apple notarize a Mac app that people download.
package notary

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/auron-labs/appops/internal/run"
)

// Key is the App Store Connect API key that submits the app.
type Key struct {
	Path, ID, IssuerID string
}

func (k Key) args() []string {
	return []string{"--key", k.Path, "--key-id", k.ID, "--issuer", k.IssuerID}
}

// Archive notarizes the app, staples the ticket to it, so that it opens
// offline, and writes it to a .zip file.
func Archive(ctx context.Context, r run.Runner, key Key, app, zip string) error {
	if err := ditto(ctx, r, app, zip); err != nil {
		return err
	}
	if err := submit(ctx, r, key, zip); err != nil {
		return err
	}
	if _, err := r.Run(ctx, run.Cmd{Name: "xcrun", Args: []string{"stapler", "staple", app}}); err != nil {
		return err
	}
	return ditto(ctx, r, app, zip)
}

func ditto(ctx context.Context, r run.Runner, app, zip string) error {
	_, err := r.Run(ctx, run.Cmd{Name: "ditto", Args: []string{"-c", "-k", "--keepParent", app, zip}})
	return err
}

func submit(ctx context.Context, r run.Runner, key Key, file string) error {
	out, err := r.Run(ctx, run.Cmd{Name: "xcrun", Args: append([]string{"notarytool", "submit", file, "--wait", "--output-format", "json"}, key.args()...)})
	if err != nil {
		return err
	}
	var result struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return fmt.Errorf("reading notarytool's answer: %w", err)
	}
	// notarytool exits with 0 for an app that Apple rejects.
	if result.Status == "Accepted" {
		return nil
	}
	log, err := r.Run(ctx, run.Cmd{Name: "xcrun", Args: append([]string{"notarytool", "log", result.ID}, key.args()...)})
	if err != nil {
		return fmt.Errorf("apple did not notarize the app: %s %s", result.Status, result.Message)
	}
	return fmt.Errorf("apple did not notarize the app: %s\n%s", result.Status, strings.TrimSpace(string(log)))
}
