// Package gplay drives the gplay CLI, which talks to Google Play.
package gplay

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/auron-labs/appops/internal/run"
)

// Client runs gplay as one service account, on one app.
type Client struct {
	Run     run.Runner
	Package string
	// KeyFile is the service account's JSON key.
	KeyFile string
	// Dir is a private directory for gplay's own configuration, so that no
	// profile of the user's is picked up.
	Dir string
}

// Text is the text of a store listing in one language.
type Text struct {
	Title            string `json:"title"`
	ShortDescription string `json:"shortDescription"`
	FullDescription  string `json:"fullDescription"`
	Video            string `json:"video"`
}

func (c *Client) cmd(args ...string) run.Cmd {
	return run.Cmd{
		Name: "gplay",
		Args: append(args, "--package", c.Package, "--output", "json"),
		Env: []string{
			// The variable holds a path, whatever its name says.
			"GPLAY_SERVICE_ACCOUNT_JSON=" + c.KeyFile,
			"GPLAY_CONFIG_PATH=" + filepath.Join(c.Dir, "gplay-config.json"),
			// Its audit log would record every command in the home directory.
			"GPLAY_AUDIT=0",
			"GPLAY_NO_UPDATE=1",
			"GPLAY_NO_STAR_PROMPT=1",
		},
		// Only the key above may authenticate.
		Unset: []string{"GPLAY_PROFILE", "GPLAY_OAUTH_TOKEN_PATH", "GPLAY_DEBUG"},
	}
}

func (c *Client) json(ctx context.Context, into any, args ...string) error {
	out, err := c.Run.Run(ctx, c.cmd(args...))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("gplay %s did not print the JSON expected of it: %w", strings.Join(args[:min(2, len(args))], " "), err)
	}
	return nil
}

// do runs a command whose output nothing reads.
func (c *Client) do(ctx context.Context, args ...string) error {
	_, err := c.Run.Run(ctx, c.cmd(args...))
	return err
}

// CreateEdit opens an edit, which holds changes until it is committed, and
// returns its ID.
func (c *Client) CreateEdit(ctx context.Context) (string, error) {
	var edit struct {
		ID string `json:"id"`
	}
	err := c.json(ctx, &edit, "edits", "create")
	return edit.ID, err
}

// DeleteEdit discards an edit.
func (c *Client) DeleteEdit(ctx context.Context, edit string) error {
	return c.do(ctx, "edits", "delete", "--edit", edit, "--confirm")
}

// CommitEdit publishes an edit. Google Play reviews the changes on its own
// for most apps. For the others it refuses the commit unless it is told that
// they wait in Play Console; sent is false when they do.
func (c *Client) CommitEdit(ctx context.Context, edit string) (sent bool, err error) {
	err = c.do(ctx, "edits", "commit", "--edit", edit)
	if err != nil && strings.Contains(err.Error(), "changesNotSentForReview") {
		return false, c.do(ctx, "edits", "commit", "--edit", edit, "--changes-not-sent-for-review")
	}
	return true, err
}

// Listings returns the text of the app's store listings by language.
func (c *Client) Listings(ctx context.Context, edit string) (map[string]Text, error) {
	var found struct {
		Listings []struct {
			Language string `json:"language"`
			Text
		} `json:"listings"`
	}
	if err := c.json(ctx, &found, "listings", "list", "--edit", edit); err != nil {
		return nil, err
	}
	texts := map[string]Text{}
	for _, listing := range found.Listings {
		texts[listing.Language] = listing.Text
	}
	return texts, nil
}

// UpdateListing writes the text of one language, and adds the language when
// the app does not have it.
func (c *Client) UpdateListing(ctx context.Context, edit, locale string, text Text) error {
	return c.do(ctx, "listings", "update", "--edit", edit, "--locale", locale,
		"--title="+text.Title,
		"--short-description="+text.ShortDescription,
		"--full-description="+text.FullDescription,
		"--video="+text.Video)
}

// ImageHashes returns the SHA-256 of each image of a type in one language. The
// app must have a listing in that language.
func (c *Client) ImageHashes(ctx context.Context, edit, locale, kind string) ([]string, error) {
	var found struct {
		Images []struct {
			SHA256 string `json:"sha256"`
		} `json:"images"`
	}
	if err := c.json(ctx, &found, "images", "list", "--edit", edit, "--locale", locale, "--type", kind); err != nil {
		return nil, err
	}
	hashes := make([]string, len(found.Images))
	for i, image := range found.Images {
		hashes[i] = image.SHA256
	}
	return hashes, nil
}

// ReplaceImages makes files the only images of a type in one language, in
// that order.
func (c *Client) ReplaceImages(ctx context.Context, edit, locale, kind string, files []string) error {
	if err := c.do(ctx, "images", "delete-all", "--edit", edit, "--locale", locale, "--type", kind, "--confirm"); err != nil {
		return err
	}
	for _, file := range files {
		if err := c.do(ctx, "images", "upload", "--edit", edit, "--locale", locale, "--type", kind, "--file", file); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	return nil
}
