// Package cli is the appops command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/auron-labs/appops/internal/android"
	"github.com/auron-labs/appops/internal/config"
	"github.com/auron-labs/appops/internal/infisical"
	"github.com/auron-labs/appops/internal/report"
	"github.com/auron-labs/appops/internal/run"
	"github.com/auron-labs/appops/internal/setup"
)

// ErrMissing is returned when a run ends with resources still missing. The
// report has already named them.
var ErrMissing = errors.New("resources are missing")

// Deps is what the commands reach the outside world through.
type Deps struct {
	Version string
	// Dir is the directory the command runs in.
	Dir  string
	Out  io.Writer
	Run  run.Runner
	HTTP *http.Client
	Now  func() time.Time
	// OS is the system the command runs on, as runtime.GOOS names it.
	OS string
	// PollInterval is the wait between looks for a resource that Apple has
	// created but does not list yet.
	PollInterval time.Duration
	// PlayURL is the root of Google Play's API.
	PlayURL string
	// ReadSecret asks the user for a secret, and is nil without a terminal.
	ReadSecret func(name string) (string, error)
}

// Defaults are the dependencies of the real command.
func Defaults(version, dir string, out io.Writer) Deps {
	return Deps{
		Version:      version,
		Dir:          dir,
		Out:          out,
		Run:          run.Exec{},
		HTTP:         &http.Client{Timeout: time.Minute},
		Now:          time.Now,
		OS:           runtime.GOOS,
		PollInterval: 5 * time.Second,
		PlayURL:      android.PlayURL,
		ReadSecret:   terminalSecrets(),
	}
}

// New builds the command tree.
func New(d Deps) *cobra.Command {
	root := &cobra.Command{
		Use:           "appops",
		Short:         "Set up app releases: signing, store records, secrets and their sync to CI",
		Version:       d.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
	}
	root.SetOut(d.Out)
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w\nRun '%s --help' for usage", err, cmd.CommandPath())
	})

	ios := &cobra.Command{Use: "ios", Short: "App Store Connect and TestFlight", Args: cobra.NoArgs}
	var buildNumber string
	iosBuild := &cobra.Command{
		Use:   "build",
		Short: "Build the app and upload it to TestFlight",
		Long: `Build the app in appops.toml, signed for the App Store, and upload it to
TestFlight.

Builds with MyGo, NSH or NSGo, or with Xcode from the workspace or project and
scheme under [ios], and the tvOS app with the scheme under [tvos]. 'appops ios
setup' has to have run first. For a Blood app, the program that ios names under
[build.blood] runs before Xcode.

The other builds need a Mac. A MyGo project also builds on Linux, with
apple-cross-action's tools on PATH and its environment loaded.

The signing secrets come from the environment under their own names when
IOS_DISTRIBUTION_P12_B64 is set, as in a GitHub Actions job, and from Infisical
otherwise. They go in a temporary directory, and on a Mac a temporary keychain,
which are removed when the run ends.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := config.Load(d.Dir)
			if err != nil {
				return err
			}
			return d.env(project).Build(cmd.Context(), buildNumber)
		},
	}
	iosBuild.Flags().StringVar(&buildNumber, "build-number", "", "CFBundleVersion of the upload, higher than any before it for this version (default: minutes since 1970)")
	ios.AddCommand(iosBuild, &cobra.Command{
		Use:   "setup",
		Short: "Set up TestFlight distribution and store what CI signs and uploads with",
		Long: `Set up TestFlight distribution for the app in appops.toml.

With a [tvos] table, sets up the app's tvOS build as well.

Registers the bundle IDs of the app and its extensions, turns on their
capabilities, assigns the App Groups, finds or creates the team's distribution
certificate, makes App Store provisioning profiles, the app record and the
TestFlight group, stores the signing secrets in Infisical and has Infisical
send them to the repository's GitHub Actions secrets.

Every step looks for its resource first, so running again changes nothing
that is already in place. Creating an app record or assigning an App Group
needs your Apple Account, and prompts for its password and two-factor code.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return d.run(cmd.Context(), false, "", "ios")
		},
	})

	macos := &cobra.Command{Use: "macos", Short: "Developer ID and notarization", Args: cobra.NoArgs}
	macos.AddCommand(d.newBuild("Build the Mac app, signed and notarized, for people to download", `Build the Mac app of the project under [build], for Apple silicon and Intel, or
for Apple silicon alone with Blood, sign it with the team's Developer ID, have
Apple notarize it and write it as a .zip or .dmg file to the output directory.
'appops macos setup' has to have run first. It needs a Mac with Xcode.

The signing secrets come from the environment under their own names when
MACOS_DEVELOPER_ID_P12_B64 is set, as in a GitHub Actions job, and from Infisical
otherwise. They go in a temporary directory and a temporary keychain, which are
removed when the run ends.`, (*setup.Env).BuildMacOS), &cobra.Command{
		Use:   "setup",
		Short: "Set up signing for Mac downloads and store what CI signs and notarizes with",
		Long: `Set up the Mac app in appops.toml for distribution outside the Mac App Store.

Finds the team's Developer ID certificate, stores it with the API key that
notarizes in Infisical and has Infisical send them to the repository's GitHub
Actions secrets. An app with a bundle_id under [macos] also gets its bundle IDs,
capabilities and Developer ID provisioning profiles.

Apple lets only the team's Account Holder create a Developer ID certificate, by
hand. When there is none, this prepares the request, opens the page that takes
it and lists what to do there. Run it again after.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return d.run(cmd.Context(), false, "", "macos")
		},
	})

	ci := &cobra.Command{Use: "ci", Short: "Steps for a GitHub Actions job", Args: cobra.NoArgs}
	ci.AddCommand(&cobra.Command{
		Use:   "install <platform>...",
		Short: "Install what a job signs and uploads with, from the repository's secrets",
		Long: `Install on a GitHub Actions runner what the platforms sign and upload with:
ios, tvos, macos or android. The auron-labs/appops action runs this.

Reads the secrets that appops stored from the environment, under their own
names. For Apple platforms, which need a macOS runner, it puts the certificates
in a new keychain, the provisioning profiles where Xcode looks for them and the
API key in a file, and for macos stores the notary credentials. For android it
writes the upload keystore and the Play service account's key. The paths are
outputs of the step.`,
		ValidArgs: []string{"ios", "tvos", "macos", "android"},
		Args:      cobra.MatchAll(cobra.MinimumNArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, platforms []string) error {
			project, err := config.Load(d.Dir)
			if err != nil {
				return err
			}
			return d.env(project).Install(cmd.Context(), platforms)
		},
	})

	var serviceAccount string
	androidSetup := &cobra.Command{
		Use:   "setup",
		Short: "Set up Google Play releases and store what CI signs and uploads with",
		Long: `Set up Google Play releases for the app in appops.toml.

Generates an upload keystore unless the app already stores one, checks that
the team's Play service account can release the app, stores the secrets in
Infisical and has Infisical send them to the repository's GitHub Actions
secrets.

Google Play has no API that creates an app. When Play Console does not have it
yet, this opens Play Console and lists what to do there. Run it again after.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return d.run(cmd.Context(), false, serviceAccount, "android")
		},
	}
	androidSetup.Flags().StringVar(&serviceAccount, "service-account", "", "JSON key of the team's Play service account, to store for every app")
	androidCmd := &cobra.Command{Use: "android", Short: "Google Play", Args: cobra.NoArgs}
	var track string
	androidBuild := d.newBuild("Build the app and release it to a testing track", `Build the Android app of the project under [build], signed with the upload
keystore, write its bundle to the output directory and release it to a track of
Google Play. 'appops android setup' has to have run first.

Google Play takes an app's first bundle only by hand: upload the one in the output
directory in Play Console.

The signing secrets come from the environment under their own names when
ANDROID_KEYSTORE_B64 is set, as in a GitHub Actions job, and from Infisical
otherwise. They go in a temporary directory, which is removed when the run ends.`,
		func(env *setup.Env, ctx context.Context, buildNumber, output string) error {
			return env.BuildAndroid(ctx, buildNumber, track, output)
		})
	androidBuild.Flags().StringVar(&track, "track", "internal", "track of Google Play to release to")
	androidCmd.AddCommand(androidBuild, androidSetup, &cobra.Command{
		Use:   "listing",
		Short: "Publish the store listing's text and images from the project's files",
		Long: `Publish the app's Google Play store listing from the directory that listing
under [android] in appops.toml names.

Updates the text and the images that differ and sends them to Google Play as
one change, which goes live once Google has reviewed it. 'appops check' reports
the differences first. A language or an image type without files in the
directory stays as it is in Play Console.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return d.listing(cmd.Context()) },
	})

	root.AddCommand(
		newInit(d),
		&cobra.Command{
			Use:   "doctor",
			Short: "Check the tools, logins and settings a setup needs",
			Args:  cobra.NoArgs,
			RunE:  func(cmd *cobra.Command, _ []string) error { return d.doctor(cmd.Context()) },
		},
		&cobra.Command{
			Use:   "check",
			Short: "Report what is in place and what a setup would create, and change nothing",
			Long: `Report what is in place for every platform and secret in appops.toml and what
a setup would create. It changes nothing and prints resource names and IDs, never a
secret value. It exits 1 when something is missing.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return d.run(cmd.Context(), true, "") },
		},
		&cobra.Command{
			Use:   "setup",
			Short: "Store the secrets the workflows need and sync them to GitHub",
			Long: `Set up the secrets in appops.toml that are not for signing, for any project
with a GitHub repository.

Copies the ones under shared from the team's Infisical project to this
project's folder, asks for the ones that are missing, and has Infisical send the
folder to the repository's GitHub Actions secrets. A shared secret is asked for
once and kept for the team. After changing one, run this in each project that
uses it.

'appops ios setup', 'appops macos setup' and 'appops android setup' do this too,
besides setting up their platform.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return d.run(cmd.Context(), false, "") },
		},
		ios,
		macos,
		androidCmd,
		d.newUnsigned("web", "The app as a website", "Build the app as a static website"),
		d.newUnsigned("linux", "The app for Linux", "Build the Linux app"),
		d.newUnsigned("windows", "The app for Windows", "Build the Windows app, unsigned"),
		ci,
	)
	return root
}

// newBuild makes a build command that writes to an output directory.
func (d Deps) newBuild(short, long string, build func(env *setup.Env, ctx context.Context, buildNumber, output string) error) *cobra.Command {
	var buildNumber, output string
	cmd := &cobra.Command{
		Use:   "build",
		Short: short,
		Long:  long,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := config.Load(d.Dir)
			if err != nil {
				return err
			}
			return build(d.env(project), cmd.Context(), buildNumber, output)
		},
	}
	cmd.Flags().StringVar(&buildNumber, "build-number", "", "build number, higher than any before it (default: minutes since 1970)")
	cmd.Flags().StringVar(&output, "output", "dist", "directory to write to, from the one that has appops.toml")
	return cmd
}

// newUnsigned makes the command of a platform that appops only builds for.
func (d Deps) newUnsigned(target, platform, short string) *cobra.Command {
	cmd := &cobra.Command{Use: target, Short: platform, Args: cobra.NoArgs}
	cmd.AddCommand(d.newBuild(short, short+` from the project under [build], into the output
directory. appops signs and uploads nothing.

The build gets the secrets named under required in appops.toml: from the
environment when it has any of them, and from Infisical otherwise.`,
		func(env *setup.Env, ctx context.Context, buildNumber, output string) error {
			return env.BuildUnsigned(ctx, target, buildNumber, output)
		}))
	return cmd
}

// run sets up the named platforms and the workflow's secrets, or checks every
// platform the project has.
func (d Deps) run(ctx context.Context, check bool, serviceAccount string, platforms ...string) error {
	project, err := config.Load(d.Dir)
	if err != nil {
		return err
	}
	if check {
		if project.IOS != nil {
			platforms = append(platforms, "ios")
		}
		if project.MacOS != nil {
			platforms = append(platforms, "macos")
		}
		if project.Android != nil {
			platforms = append(platforms, "android")
		}
	}
	if len(platforms) == 0 && len(project.Infisical.Shared) == 0 && len(project.Infisical.Required) == 0 {
		return fmt.Errorf("%s has nothing to set up: name secrets under shared or required in [infisical], or add [ios], [macos] or [android]", config.FileName)
	}
	env := d.env(project)
	env.Check, env.ServiceAccountFile = check, serviceAccount
	rep := env.Report
	for _, platform := range platforms {
		switch {
		case platform == "ios" && project.IOS == nil, platform == "macos" && project.MacOS == nil, platform == "android" && project.Android == nil:
			return fmt.Errorf("%s has no [%s]", config.FileName, platform)
		case platform == "ios":
			err = env.IOS(ctx)
		case platform == "macos":
			err = env.MacOS(ctx)
		default:
			err = env.Android(ctx)
			if err == nil && check && project.Android.Listing != "" {
				err = env.Listing(ctx)
			}
		}
		if err != nil {
			return err
		}
	}
	if err := env.Secrets(ctx); err != nil {
		return err
	}
	if err := env.Store(ctx); err != nil {
		return err
	}
	if err := env.Sync(ctx); err != nil {
		return err
	}
	if missing := rep.MissingCount(); missing > 0 && check {
		_, _ = fmt.Fprintf(d.Out, "==> %d missing; nothing was changed\n", missing)
		return ErrMissing
	}
	return summary(d.Out, rep)
}

// listing publishes the store listing of the project's Android app.
func (d Deps) listing(ctx context.Context) error {
	project, err := config.Load(d.Dir)
	if err != nil {
		return err
	}
	if project.Android == nil || project.Android.Listing == "" {
		return fmt.Errorf("%s names no store listing: set listing under [android] to the directory that holds it", config.FileName)
	}
	env := d.env(project)
	if err := env.Listing(ctx); err != nil {
		return err
	}
	return summary(d.Out, env.Report)
}

func (d Deps) env(project *config.Project) *setup.Env {
	return &setup.Env{
		Config:       project,
		Run:          d.Run,
		Infisical:    &infisical.Client{Run: d.Run, Dir: project.Dir, HTTP: d.HTTP},
		HTTP:         d.HTTP,
		Report:       report.New(d.Out),
		Now:          d.Now,
		OS:           d.OS,
		PollInterval: d.PollInterval,
		PlayURL:      d.PlayURL,
		ReadSecret:   d.ReadSecret,
	}
}

func summary(out io.Writer, rep *report.Report) error {
	if missing := rep.MissingCount(); missing > 0 {
		_, _ = fmt.Fprintf(out, "==> %d missing\n", missing)
		return ErrMissing
	}
	_, _ = fmt.Fprintln(out, "==> Everything is in place")
	return nil
}
