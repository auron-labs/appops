// Package run executes the external tools appops drives.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Cmd is one invocation of an external tool.
type Cmd struct {
	Name string
	Args []string
	Dir  string
	// Env adds KEY=VALUE entries to the inherited environment.
	Env []string
	// Unset removes variables from the inherited environment.
	Unset []string
	// Interactive hands the terminal to the tool, for prompts such as a
	// password or a two-factor code. Its output is not captured.
	Interactive bool
	// Detach starts the tool and leaves it running, for a browser that may
	// stay open longer than appops.
	Detach bool
}

// Runner runs a Cmd and returns what it wrote to stdout.
type Runner interface {
	Run(ctx context.Context, cmd Cmd) ([]byte, error)
}

// Error is a tool that exited with a failure.
type Error struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	command := e.Name
	if len(e.Args) > 0 {
		// The subcommand, without flags or their values.
		words := []string{e.Name}
		for _, arg := range e.Args {
			if strings.HasPrefix(arg, "-") {
				break
			}
			words = append(words, arg)
		}
		command = strings.Join(words, " ")
	}
	if e.Stderr != "" {
		return fmt.Sprintf("%s: %s", command, e.Stderr)
	}
	return fmt.Sprintf("%s: %v", command, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Exec runs tools as child processes.
type Exec struct{}

// Run starts the tool with the arguments as given, without a shell, and returns
// its standard output.
func (Exec) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if c.Detach {
		ctx = context.WithoutCancel(ctx)
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) //nolint:gosec // running the named tool is this package's job; arguments never pass through a shell
	cmd.Dir = c.Dir
	cmd.Env = slices.Concat(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(c.Unset, name)
	}), c.Env)

	if c.Detach {
		if err := cmd.Start(); err != nil {
			return nil, &Error{Name: c.Name, Args: c.Args, Err: err}
		}
		return nil, nil
	}

	var stdout, stderr bytes.Buffer
	if c.Interactive {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	} else {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
	}
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("%s is not installed", c.Name)
		}
		return nil, &Error{Name: c.Name, Args: c.Args, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return stdout.Bytes(), nil
}

// OpenURL opens a page in the user's browser.
func OpenURL(ctx context.Context, r Runner, url string) error {
	cmd := Cmd{Name: "xdg-open", Args: []string{url}, Detach: true}
	switch runtime.GOOS {
	case "darwin":
		cmd.Name = "open"
	case "windows":
		cmd.Name, cmd.Args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	_, err := r.Run(ctx, cmd)
	return err
}

// Built returns the one file that a build tool wrote under a name of its own.
func Built(pattern string) (string, error) {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return "", fmt.Errorf("finding the build: %w", err)
	}
	if len(files) != 1 {
		return "", fmt.Errorf("the build has %d %s files, not one", len(files), filepath.Base(pattern))
	}
	return files[0], nil
}
