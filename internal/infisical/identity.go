package infisical

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// The environment variables of a machine identity's Universal Auth, under the
// names that Infisical's own tools read.
const (
	ClientIDVariable     = "INFISICAL_UNIVERSAL_AUTH_CLIENT_ID"
	ClientSecretVariable = "INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET" //nolint:gosec // the name of a variable, not a secret
)

// UsesIdentity reports whether the environment names a machine identity, which
// takes the place of the infisical CLI and its login.
func UsesIdentity() bool {
	return os.Getenv(ClientIDVariable) != "" || os.Getenv(ClientSecretVariable) != ""
}

// asIdentity returns the session of the machine identity, logging it in once.
func (c *Client) asIdentity(ctx context.Context) (*Session, error) {
	if c.identity != nil {
		return c.identity, nil
	}
	id, secret := os.Getenv(ClientIDVariable), os.Getenv(ClientSecretVariable)
	if id == "" || secret == "" {
		return nil, fmt.Errorf("set both %s and %s to use an Infisical machine identity, or neither to use the infisical CLI", ClientIDVariable, ClientSecretVariable)
	}
	session := &Session{API: apiRoot(domain()), Identity: true, http: cmp.Or(c.HTTP, http.DefaultClient)}
	var login struct {
		AccessToken string `json:"accessToken"`
	}
	if err := session.call(ctx, http.MethodPost, "/v1/auth/universal-auth/login", map[string]string{"clientId": id, "clientSecret": secret}, &login); err != nil {
		return nil, fmt.Errorf("cannot log the machine identity in: %w. Check %s and %s, and set INFISICAL_DOMAIN for an instance of your own", err, ClientIDVariable, ClientSecretVariable)
	}
	session.token = login.AccessToken
	c.identity = session
	return session, nil
}

// identityProject returns the session of the machine identity and the project
// of a location.
func (c *Client) identityProject(ctx context.Context, loc Location) (*Session, string, error) {
	session, err := c.asIdentity(ctx)
	if err != nil {
		return nil, "", err
	}
	projectID, err := c.ProjectID(loc)
	return session, projectID, err
}

func (c *Client) identitySecrets(ctx context.Context, loc Location) (map[string]string, error) {
	session, projectID, err := c.identityProject(ctx, loc)
	if err != nil {
		return nil, err
	}
	// Expansion would rewrite a value that contains a ${reference}.
	query := url.Values{
		"workspaceId": {projectID}, "environment": {loc.Env}, "secretPath": {loc.Path},
		"expandSecretReferences": {"false"}, "include_imports": {"false"},
	}
	var list struct {
		Secrets []struct {
			Key   string `json:"secretKey"`
			Value string `json:"secretValue"`
		} `json:"secrets"`
	}
	err = session.call(ctx, http.MethodGet, "/v3/secrets/raw?"+query.Encode(), nil, &list)
	if refused, ok := errors.AsType[*refusal](err); ok && refused.status == http.StatusNotFound && loc.Path != "/" {
		// A missing environment gets the same answer as a missing folder, so
		// the root tells them apart.
		root := loc
		root.Path = "/"
		if _, err := c.identitySecrets(ctx, root); err != nil {
			return nil, err
		}
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", loc, err)
	}
	secrets := make(map[string]string, len(list.Secrets))
	for _, secret := range list.Secrets {
		secrets[secret.Key] = secret.Value
	}
	return secrets, nil
}

func (c *Client) createIdentityFolder(ctx context.Context, loc Location, parent, name string) error {
	session, projectID, err := c.identityProject(ctx, loc)
	if err != nil {
		return err
	}
	body := map[string]string{"workspaceId": projectID, "environment": loc.Env, "path": parent, "name": name}
	return session.call(ctx, http.MethodPost, "/v1/folders", body, &struct{}{})
}

// setIdentitySecrets writes the named secrets to a folder that exists, all of
// them or none.
func (c *Client) setIdentitySecrets(ctx context.Context, loc Location, names []string, secrets map[string]string) error {
	session, projectID, err := c.identityProject(ctx, loc)
	if err != nil {
		return err
	}
	list := make([]map[string]string, 0, len(names))
	for _, name := range names {
		list = append(list, map[string]string{"secretKey": name, "secretValue": secrets[name]})
	}
	body := map[string]any{
		"workspaceId": projectID, "environment": loc.Env, "secretPath": loc.Path,
		"mode": "upsert", "secrets": list,
	}
	var written struct {
		Approval json.RawMessage `json:"approval"`
	}
	if err := session.call(ctx, http.MethodPatch, "/v3/secrets/batch/raw", body, &written); err != nil {
		return fmt.Errorf("cannot write %s to %s: %w", strings.Join(names, ", "), loc, err)
	}
	// A folder with an approval policy answers with success and the request for
	// approval, and stores nothing yet.
	if written.Approval != nil {
		return fmt.Errorf("Infisical holds the change to %s at %s until somebody approves it: approve it there, then run again", strings.Join(names, ", "), loc)
	}
	return nil
}
