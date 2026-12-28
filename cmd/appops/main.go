// Command appops sets up app releases: signing, store records, secrets and
// their sync to CI.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/auron-labs/appops/internal/cli"
)

// version is set by the release build.
var version = ""

func main() {
	os.Exit(run())
}

func run() int {
	if version == "" {
		version = "dev"
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
	}

	// Errors are reported only where the environment names a DSN.
	reporting := false
	if dsn := os.Getenv("APPOPS_SENTRY_DSN"); dsn != "" {
		if err := sentry.Init(sentry.ClientOptions{Dsn: dsn, Release: "appops@" + version}); err == nil {
			reporting = true
			defer sentry.Flush(2 * time.Second)
			defer func() {
				if r := recover(); r != nil {
					sentry.CurrentHub().Recover(r)
					sentry.Flush(2 * time.Second)
					panic(r)
				}
			}()
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	err = cli.New(cli.Defaults(version, dir, os.Stdout)).ExecuteContext(ctx)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, cli.ErrMissing):
		// The report has already said what is missing.
		return 1
	case ctx.Err() != nil:
		return 130
	}
	if reporting {
		sentry.CaptureException(err)
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	return 1
}
