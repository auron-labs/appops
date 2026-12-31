package infisical

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	sdk "github.com/infisical/go-sdk"
	sdkerrors "github.com/infisical/go-sdk/packages/errors"
	"github.com/infisical/go-sdk/packages/models"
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

// asIdentity returns the SDK, logged in as the machine identity.
func (c *Client) asIdentity(ctx context.Context) (sdk.InfisicalClientInterface, error) {
	if c.identity != nil {
		return c.identity, nil
	}
	id, secret := os.Getenv(ClientIDVariable), os.Getenv(ClientSecretVariable)
	if id == "" || secret == "" {
		return nil, fmt.Errorf("set both %s and %s to use an Infisical machine identity, or neither to use the infisical CLI", ClientIDVariable, ClientSecretVariable)
	}
	api := apiRoot(domain())
	client := sdk.NewInfisicalClient(ctx, sdk.Config{SiteUrl: api, SilentMode: true})
	if _, err := within(ctx, func() (sdk.MachineIdentityCredential, error) {
		return client.Auth().UniversalAuthLogin(id, secret)
	}); err != nil {
		return nil, fmt.Errorf("Infisical at %s did not log the machine identity in: %w. Check %s and %s, and set INFISICAL_DOMAIN for an instance of your own", api, explain(err), ClientIDVariable, ClientSecretVariable)
	}
	c.identity = client
	return client, nil
}

func (c *Client) identitySecrets(ctx context.Context, loc Location) (map[string]string, error) {
	client, err := c.asIdentity(ctx)
	if err != nil {
		return nil, err
	}
	projectID, err := c.ProjectID(loc)
	if err != nil {
		return nil, err
	}
	list, err := within(ctx, func() (sdk.ListSecretsResult, error) {
		return client.Secrets().ListSecrets(sdk.ListSecretsOptions{ProjectID: projectID, Environment: loc.Env, SecretPath: loc.Path})
	})
	if failure, ok := errors.AsType[*sdkerrors.APIError](err); ok && failure.StatusCode == http.StatusNotFound && loc.Path != "/" {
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
		return nil, fmt.Errorf("cannot read %s from Infisical: %w", loc, explain(err))
	}
	secrets := make(map[string]string, len(list.Secrets))
	for _, secret := range list.Secrets {
		secrets[secret.SecretKey] = secret.SecretValue
	}
	return secrets, nil
}

func (c *Client) createIdentityFolder(ctx context.Context, loc Location, parent, name string) error {
	client, err := c.asIdentity(ctx)
	if err != nil {
		return err
	}
	projectID, err := c.ProjectID(loc)
	if err != nil {
		return err
	}
	_, err = within(ctx, func() (models.Folder, error) {
		return client.Folders().Create(sdk.CreateFolderOptions{ProjectID: projectID, Environment: loc.Env, Path: parent, Name: name})
	})
	return err
}

// setIdentitySecrets writes the named secrets to a folder that exists.
func (c *Client) setIdentitySecrets(ctx context.Context, loc Location, names []string, secrets map[string]string) error {
	client, err := c.asIdentity(ctx)
	if err != nil {
		return err
	}
	projectID, err := c.ProjectID(loc)
	if err != nil {
		return err
	}
	have, err := c.identitySecrets(ctx, loc)
	if err != nil {
		return err
	}
	for _, name := range names {
		written, err := within(ctx, func() (models.Secret, error) {
			if _, ok := have[name]; ok {
				return client.Secrets().Update(sdk.UpdateSecretOptions{ProjectID: projectID, Environment: loc.Env, SecretPath: loc.Path, SecretKey: name, NewSecretValue: secrets[name]})
			}
			return client.Secrets().Create(sdk.CreateSecretOptions{ProjectID: projectID, Environment: loc.Env, SecretPath: loc.Path, SecretKey: name, SecretValue: secrets[name]})
		})
		if err != nil {
			return fmt.Errorf("cannot write %s to %s in Infisical: %w", name, loc, explain(err))
		}
		// A folder with an approval policy answers with a request for approval
		// and success, which the SDK returns as an empty secret.
		if written.SecretKey == "" {
			return fmt.Errorf("Infisical holds the change to %s at %s until somebody approves it: approve it there, then run again", name, loc)
		}
	}
	return nil
}

// within gives up on a call when ctx ends. The SDK takes no context and has no
// timeout, so an instance that does not answer would leave appops deaf to an
// interrupt.
func within[T any](ctx context.Context, call func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := call()
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		var none T
		return none, fmt.Errorf("waiting for Infisical: %w", ctx.Err())
	}
}

// explain returns what Infisical said, without the SDK's description of the
// request.
func explain(err error) error {
	if failure, ok := errors.AsType[*sdkerrors.APIError](err); ok && failure.ErrorMessage != "" {
		return errors.New(failure.ErrorMessage)
	}
	return err
}
