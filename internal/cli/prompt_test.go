package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSecretTakesALineAPastedKeyOrAFile(t *testing.T) {
	const key = "-----BEGIN PRIVATE KEY-----\nc2VjcmV0\n-----END PRIVATE KEY-----" // betterleaks:allow
	path := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	for typed, want := range map[string]string{
		"token\r": "token",
		"\r":      "",
		strings.ReplaceAll(key, "\n", "\r") + "\r": key,
		"@" + path + "\r":                          key,
	} {
		var shown bytes.Buffer
		got, err := readSecret(struct {
			io.Reader
			io.Writer
		}{strings.NewReader(typed), &shown}, "APP_PRIVATE_KEY")
		if err != nil || got != want {
			t.Errorf("typed %q: got %q, %v", typed, got, err)
		}
		if strings.Contains(shown.String(), "c2VjcmV0") || strings.Contains(shown.String(), "token") {
			t.Errorf("the terminal shows the secret: %q", shown.String())
		}
	}
}
