package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

// terminalSecrets returns a reader that asks for secrets on the terminal
// without showing them, or nil when there is no terminal to ask on.
func terminalSecrets() func(name string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return nil
	}
	return func(name string) (value string, err error) {
		// Raw for the whole answer, so that no line of a pasted key is echoed or
		// left for the shell to run.
		state, err := term.MakeRaw(fd)
		if err != nil {
			return "", fmt.Errorf("reading %s from the terminal: %w", name, err)
		}
		defer func() { err = errors.Join(err, term.Restore(fd, state)) }()
		return readSecret(struct {
			io.Reader
			io.Writer
		}{os.Stdin, os.Stderr}, name)
	}
}

// readSecret asks for one secret: a line, a pasted PEM key, or @ and the path of
// a file that holds it. An empty answer skips the secret.
func readSecret(rw io.ReadWriter, name string) (string, error) {
	terminal := term.NewTerminal(rw, "")
	read := func(prompt string) (string, error) {
		line, err := terminal.ReadPassword(prompt)
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("stopped at %s: run the setup again to continue", name)
		}
		if err != nil {
			return "", fmt.Errorf("reading %s from the terminal: %w", name, err)
		}
		return line, nil
	}
	value, err := read(name + " (hidden; @path reads a file, Enter skips): ")
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(value, "-----BEGIN ") {
		for line := value; !strings.HasPrefix(line, "-----END "); {
			if line, err = read(""); err != nil {
				return "", err
			}
			value += "\n" + line
		}
		return value, nil
	}
	path, isFile := strings.CutPrefix(value, "@")
	if !isFile {
		return value, nil
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("finding the home directory: %w", err)
		}
		path = filepath.Join(home, rest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", name, err)
	}
	return string(data), nil
}
