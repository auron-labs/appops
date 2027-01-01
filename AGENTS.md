# appops

A Go CLI that sets up app releases: Apple signing and store records through the
`asc` CLI, an Android upload keystore, Play access check and store listing, the
secrets in Infisical, and the Infisical sync that sends them to GitHub Actions
secrets. The `build` commands build the app with MyGo, NSH, NSGo, Blood or
Xcode, sign it, and upload it to TestFlight or Google Play. `action.yml` is a
GitHub Action that installs those secrets on a runner.

Read [docs/requirements.md](docs/requirements.md) before changing behaviour: it
holds the product rules, the contracts with `asc` and Infisical, and what is
deliberately out of scope. [docs/config.md](docs/config.md) is the reference for
`appops.toml`; keep it and the README in step with the code.

## Secrets and live services

- Never run `infisical`, `asc` or `gplay`, and never run the built `appops` in a
  way that reaches them (`doctor`, `check`, `setup`, `ios setup`, `macos setup`,
  `android setup`, `android listing`, any platform's `build`). They act on the
  user's real Apple team and Play account, and on Infisical projects that hold
  production secrets. The user runs those. `appops --help`, `--version` and `init` are safe.
- Never ask for a secret value, and never write one to output, an error, a log
  or a test fixture. Output names resources and secrets; it does not show values.
- Verify behaviour with the tests, which use a fake Apple, Infisical and Google
  Play. If something can only be confirmed against the real services, say so and
  hand the user the command.

## Commands

```sh
go build ./...
go test ./...
mise run check      # hk: golangci-lint, gofmt, secret scan, file hygiene
```

Go and the lint tools come from `mise.toml`; `hk.pkl` defines the checks and
the Git hooks (`mise run setup` installs them). Commit messages follow
Conventional Commits: release-please reads them to cut releases.

## Layout

| Path | Holds |
| --- | --- |
| `cmd/appops` | Entrypoint: signals, exit codes, Sentry |
| `internal/cli` | The command tree, `init`, `doctor`, and the tests |
| `internal/config` | `appops.toml`, the user's file, defaults and validation |
| `internal/setup` | The steps: `ios.go`, `macos.go`, `android.go`, `listing.go`, what the Apple platforms share in `apple.go`, `ios build` in `build.go`, the other builds in `build_platforms.go`, the secret storage and GitHub sync in `setup.go`, the workflow's other secrets in `secrets.go`, and `install.go` for a runner |
| `internal/asc` | One typed method per `asc` command used |
| `internal/gplay` | One typed method per `gplay` command used |
| `internal/keychain` | The macOS tools that hold certificates and notary credentials |
| `internal/infisical` | The `infisical` CLI for secrets, or the REST API for a machine identity in `identity.go`, and the REST API for syncs |
| `internal/xcode` | `xcodebuild`, the signing settings it is given, and reading a profile |
| `internal/mygo` | The `mygo` build and publish commands |
| `internal/nsh` | The `nsh` package and publish commands |
| `internal/nsgo` | The `nsgo` build and publish commands |
| `internal/blood` | The `blood` compiler, a project's own build programs, and the Mac app around an executable |
| `internal/notary` | Notarizing and stapling a Mac app |
| `internal/android` | Keystore generation and the Play access check |
| `internal/run` | Running external tools; the seam the tests replace |
| `internal/report` | The `found` / `missing` / `done` lines and the missing count |
| `action.yml` | The GitHub Action: downloads the release it belongs to and runs `appops ci install` |

## How the code is shaped

- **A step checks, then acts.** Each resource is looked up first. Found: report
  it. Missing in a check: `Report.Missingf`. Missing in a setup: create it and
  `Report.Didf`. A step must not change anything when `Env.Check` is set.
- **External tools go through `run.Runner`.** Add an `asc` or `infisical` call as
  a method in `internal/asc` or `internal/infisical`, with explicit arguments and
  no shell. Before relying on a flag or a JSON field, read it in the tool's
  source or documentation; do not guess.
- **`Report.Missingf` decides the exit code.** A run that ends with anything
  missing exits 1. Use `Notef` for information that needs no action.
- **Errors say what to do next**, in the user's terms: the setting to change, the
  command to run, or the page to open.

## Tests

Tests live in `internal/cli` and drive the real command tree through
`cli.New(...).Execute()` against `world` in `fake_test.go`, an in-memory Apple,
Infisical, Play and git. Assert on the state of that world and on the report,
not on which commands were called.

When a change uses a new `asc` or `infisical` command, teach `world` that
command with the behaviour the real tool has, including the side effects that
matter (Apple invalidates a bundle ID's profiles when its capabilities change).
Cover a new step with: it creates what is missing, a second run changes nothing,
and a check changes nothing.

## Conventions

- The names of stored secrets, the settings in `appops.toml`, the commands and
  their exit codes, and the action's inputs and outputs are a public contract:
  workflows and other repositories read them. Renaming one is a breaking change.
- No state on disk. What must outlive a run lives in Infisical; signing files
  exist only in a temporary directory for the length of a run.
- Keep dependencies few. The standard library covers HTTP and crypto here.
