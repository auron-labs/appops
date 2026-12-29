package android

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"golang.org/x/oauth2/google"
)

// PlayURL is the root of Google Play's Android Publisher API.
const PlayURL = "https://androidpublisher.googleapis.com"

// ErrNoApp is returned for a package that Google Play does not know, which it
// does not until the app's first bundle is uploaded.
var ErrNoApp = errors.New("Play Console has no app with this package: create it there, then upload its first bundle by hand")

// ServiceAccountEmail validates a service account's JSON key and returns the
// account it belongs to.
func ServiceAccountEmail(key []byte) (string, error) {
	var account struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
	}
	if err := json.Unmarshal(key, &account); err != nil || account.ClientEmail == "" || account.PrivateKey == "" {
		return "", errors.New("not the JSON key of a service account: it has no client_email or private_key")
	}
	return account.ClientEmail, nil
}

// CheckAccess reports whether a service account can release the app with this
// package. It opens an edit, which is how every upload starts, and discards it.
func CheckAccess(ctx context.Context, playURL string, key []byte, pkg string) error {
	email, err := ServiceAccountEmail(key)
	if err != nil {
		return err
	}
	credentials, err := google.JWTConfigFromJSON(key, "https://www.googleapis.com/auth/androidpublisher")
	if err != nil {
		return fmt.Errorf("reading the service account key: %w", err)
	}
	client := credentials.Client(ctx)
	edits := playURL + "/androidpublisher/v3/applications/" + url.PathEscape(pkg) + "/edits"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, edits, nil)
	if err != nil {
		return fmt.Errorf("opening an edit in Google Play: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("opening an edit in Google Play: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNoApp
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%s may not release it: invite that account under Users and permissions in Play Console", email)
	case resp.StatusCode/100 != 2:
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &failure)
		if failure.Error.Message == "" {
			failure.Error.Message = resp.Status
		}
		return errors.New(failure.Error.Message)
	}

	var edit struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &edit) == nil && edit.ID != "" {
		if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, edits+"/"+url.PathEscape(edit.ID), nil); err == nil {
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	return nil
}
