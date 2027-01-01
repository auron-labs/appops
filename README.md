# appops

appops sets up what an app needs before CI can release it, with one command per
platform:

- **iOS and tvOS:** bundle IDs, capabilities, App Groups, the distribution
  certificate, App Store provisioning profiles, the app record and a TestFlight
  group.
- **macOS:** the Developer ID certificate, the API key that notarizes, and
  Developer ID provisioning profiles for the apps that need them.
- **Android:** an upload keystore, a check that your Play service account can
  release the app, and the store listing's text and images.
- **All of them:** the signing secrets stored in
  [Infisical](https://infisical.com), and an Infisical sync that sends them to
  the repository's GitHub Actions secrets.

A project that is not an app can use appops for
[its workflows' secrets](#set-up-any-other-project) alone.

In a workflow, the [appops action](#use-the-secrets-in-a-workflow) installs those
secrets on the runner.

Every step looks for its resource before creating it, so running a command again
changes nothing that is already in place. The same command renews a certificate
or profile that has expired.

appops drives other tools: [`asc`](https://github.com/rorkai/App-Store-Connect-CLI)
for Apple, the `infisical` CLI for secrets unless it has a
[machine identity](#without-the-infisical-cli), and
[`gplay`](https://github.com/tamtom/play-console-cli) for the Google Play store
listing. It runs on macOS, Linux and
Windows.

It also builds and releases the app with the tool the project uses:

| | iOS | tvOS | Android | macOS | Web, Linux and Windows |
| --- | --- | --- | --- | --- | --- |
| Xcode | [yes](#build-and-upload-to-testflight) | [yes](#build-and-upload-to-testflight) | | | |
| [MyGo](https://github.com/auron-labs/mygo) | [yes](#build-and-upload-to-testflight), also [on Linux](#on-linux) | | | | |
| [NSH](https://nsh.dev) | [yes](#build-and-upload-to-testflight) | | [yes](#build-for-the-other-platforms) | [yes](#build-for-the-other-platforms) | [yes](#build-for-the-other-platforms) |
| [NSGo](https://nsgo.dev) | [yes](#build-and-upload-to-testflight) | | [yes](#build-for-the-other-platforms) | [yes](#build-for-the-other-platforms) | [yes](#build-for-the-other-platforms) |
| [Blood](https://blood-lang.org) | [with your Xcode project](#blood) | [with your Xcode project](#blood) | | [yes](#blood) | [yes](#blood), the web with your build program |

Any other build tool can use the same secrets
[in a workflow](#use-the-secrets-in-a-workflow).

## Before you start

You need:

- `infisical` installed, and `infisical login` done. A self-hosted
  Infisical instance and several login profiles both work: appops uses the
  instance and profile the `infisical` CLI selects for the project directory.
  Or [a machine identity](#without-the-infisical-cli), which needs no CLI.
- `asc`, only for iOS, tvOS and macOS apps.
- `gplay` 1.1.0 or later, only to publish a
  [store listing](#google-play-store-listing).
- A GitHub connection in Infisical, under Organization Settings > App
  Connections, that can reach the app's repository. With several, appops uses the
  one that does.
- An Infisical project for the team, separate from any app's project. It holds
  what every app shares:

  | Secret | Contents |
  | --- | --- |
  | `ASC_KEY_ID`, `ASC_ISSUER_ID` | A team App Store Connect API key with the Admin role (Users and Access > Integrations) |
  | `ASC_KEY_CONTENTS` | That key's `.p8` file, base64 |

  appops adds the signing certificates and the Play service account to it.

Tell appops where the team's project is, once per machine, in
`~/.config/appops/config.toml`:

```toml
[team]
apple_id = "you@example.com"
testers = ["you@example.com"]

[team.infisical]
project_id = "<the team project's ID>"
```

### Without the infisical CLI

appops logs in to Infisical as a
[machine identity](https://infisical.com/docs/documentation/platform/identities/universal-auth)
with Universal Auth when the environment has its credentials:

```sh
export INFISICAL_UNIVERSAL_AUTH_CLIENT_ID=...
export INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET=...
export INFISICAL_DOMAIN=https://infisical.example.com # only for your own instance
```

They win over an `infisical login`, and `profile` settings do not apply. The app's
project still comes from `project_id`, `INFISICAL_PROJECT_ID` or the file that
`infisical init` wrote.

Give the identity access to what it has to do:

- The build commands read the app's folder.
- A setup reads and writes the secrets and folders of the app's and the team's
  projects, manages the app project's secret syncs, and uses the organization's
  GitHub connection. With several connections, set
  [`connection_id`](docs/config.md#github): Infisical does not tell an identity
  which repositories each one reaches.

## Install

Install appops with [bin](https://github.com/aaronflorey/bin), which picks the
release binary for your platform and keeps it up to date:

```sh
bin install github.com/auron-labs/appops
```

Update it later with `bin update appops`. Without bin, download the archive for
your platform from the
[releases page](https://github.com/auron-labs/appops/releases/latest) and put
`appops` on your `PATH`.

## Set up an app

Run these in the app's repository, which must be linked to the app's Infisical
project (`infisical init`).

1. Write the configuration. In a [MyGo](https://github.com/auron-labs/mygo),
   [NSH](https://nsh.dev) or [NSGo](https://nsgo.dev) project the identifier and
   name come from `mygo.json`, `nsh.json` or `nsgo.yaml`; anywhere else, pass
   them:

   ```sh
   appops init
   appops init --id com.example.app --name "Example"
   ```

   Then edit `appops.toml`: add the app's extensions, entitlements and App
   Groups, and delete the platform you do not ship. See the
   [configuration reference](docs/config.md).

2. Check the tools, the login and the team's project:

   ```sh
   appops doctor
   ```

3. See what a setup would create. This changes nothing:

   ```sh
   appops check
   ```

   ```text
   ==> Bundle IDs
       missing com.example.app
   ==> Distribution certificate
       found   certificate B7RULF2T26
   ...
   ==> 6 missing; nothing was changed
   ```

4. Set up each platform:

   ```sh
   appops ios setup
   appops macos setup
   appops android setup
   ```

   The first iOS run for an app signs in with your Apple Account and prompts for
   its password and two-factor code, because Apple's API can neither create an
   app record nor assign an App Group.

   The first macOS run on a team needs its Account Holder: see [macOS](#macos).

   The first Android run on a team needs the Play service account's JSON key,
   which appops then keeps in the team's project:

   ```sh
   appops android setup --service-account ~/Downloads/play-release.json
   ```

`appops check` ends with `Everything is in place` and exits 0 when the setup is
complete. It exits 1 while something is missing.

## Set up any other project

A command-line tool or a library has secrets too, such as a Homebrew tap's token
or the key of the GitHub App that runs release-please. In a repository linked to
its own Infisical project:

```sh
infisical init
appops init
appops setup
```

`appops init` lists the secrets that the workflows name:

```toml
[infisical]
# Every project of the team uses these. They are kept in the team's project.
shared = ["APP_ID", "APP_PRIVATE_KEY", "HOMEBREW_TAP_GITHUB_TOKEN"]
# These are this project's own.
required = ["SENTRY_DSN"]
```

It recognizes the shared secrets of
[release-actions](https://github.com/auron-labs/release-actions); move any other
that your projects share from `required` to `shared`. It cannot see the names
behind `secrets: inherit`, so add those yourself.

`appops setup` asks for each secret it cannot find, copies the shared ones from
the team's project and creates the sync to GitHub. A shared secret is asked for
once: the next project gets it without a question. Paste a private key, or type
`@` and the path of its file.

To replace a shared secret, change it in the team's Infisical project and run
`appops setup` in each project that uses it. Every project that lists a shared
secret holds a copy of it, so whoever can change a project's workflows can use
it everywhere the secret works.

The setup of a platform does all this as well, so an app needs no separate
`appops setup`.

## tvOS

An app that also ships on Apple TV, under the same bundle ID and app record,
needs a `[tvos]` table in `appops.toml`:

```toml
[tvos]
```

`appops ios setup` then adds the tvOS platform to the app record and makes the
tvOS profiles. It does not set up an app that ships on tvOS only. See the
[configuration reference](docs/config.md#tvos).

## Build and upload to TestFlight

On a Mac with Xcode, or [on Linux](#on-linux) for a MyGo project, this builds
the app, signs it for the App Store and uploads it to TestFlight:

```sh
appops ios build
```

A [MyGo](https://github.com/auron-labs/mygo) project with `mygo.json` or
`mygo.config.ts` beside `appops.toml` needs nothing more; appops runs the
`go tool mygo` that its `go.mod` pins. Nor does one of these beside it:

- An [NSH](https://nsh.dev) project, with `nsh.json`. appops runs the `nsh` on
  your `PATH`, which has to be 0.10.0 or later.
- An [NSGo](https://nsgo.dev) project, with `nsgo.yaml`. appops runs the
  `go tool nsgo` that its `go.mod` pins, which has to be 0.6.0 or later, and waits
  until Apple has processed the build.

Otherwise, say what to build:

```toml
[ios]
# A MyGo project in another directory:
mygo = "packages/mobile"
# Or an Xcode build:
# workspace = "Example.xcworkspace"  # or project = "Example.xcodeproj"
# scheme = "Example"

# An NSH or NSGo project in another directory:
# [build]
# nsh = "apps/mobile"   # or nsgo = "apps/mobile"

# The tvOS app, from the same workspace or project.
# [tvos]
# scheme = "Example TV"
```

The signing secrets come from Infisical, or from the environment when
`IOS_DISTRIBUTION_P12_B64` is set, as in a workflow:

```yaml
      - uses: auron-labs/appops@<release>
      - run: appops ios build
        env:
          IOS_DISTRIBUTION_P12_B64: ${{ secrets.IOS_DISTRIBUTION_P12_B64 }}
          IOS_DISTRIBUTION_P12_PASSWORD: ${{ secrets.IOS_DISTRIBUTION_P12_PASSWORD }}
          IOS_PROVISIONING_PROFILE_B64: ${{ secrets.IOS_PROVISIONING_PROFILE_B64 }}
          # Each extension's profile, and each TVOS_ profile.
          # For an NSH project:
          # ASC_APP_ID: ${{ secrets.ASC_APP_ID }}
          ASC_KEY_ID: ${{ secrets.ASC_KEY_ID }}
          ASC_ISSUER_ID: ${{ secrets.ASC_ISSUER_ID }}
          ASC_PRIVATE_KEY_B64: ${{ secrets.ASC_PRIVATE_KEY_B64 }}
```

With a [machine identity](#without-the-infisical-cli), a workflow needs only the
identity's credentials, as secrets that you add to GitHub yourself. appops then
reads the signing secrets from Infisical:

```yaml
      - run: appops ios build
        env:
          INFISICAL_UNIVERSAL_AUTH_CLIENT_ID: ${{ secrets.INFISICAL_UNIVERSAL_AUTH_CLIENT_ID }}
          INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET: ${{ secrets.INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET }}
```

On a Mac the certificate goes in a temporary keychain, and it, the profiles and
the API key are removed when the run ends.

The build number is the minutes since 1970, so that each upload has a higher one
than the last; `--build-number` sets another. The version stays the project's.
For MyGo, appops sets the number in `mygo.json` while it builds and puts the
file back. A `mygo.config.ts` has to read it itself, as
`ios: { buildNumber: process.env.APPOPS_BUILD_NUMBER }`. NSH and NSGo take the
number, and the bundle ID in `appops.toml`, over the ones in their own files.

The build sees the environment appops runs in, without the signing secrets. When
appops reads Infisical, it also gets the secrets named under `required`. Files
the build needs from a secret, such as a `GoogleService-Info.plist`, have to be
in place before.

A phone has no environment to read settings from. To compile them into a MyGo
app, list the secrets under `required` and name them in `ldflags`:

```toml
[infisical]
required = ["API_URL"]

[ios]
ldflags = "-X example/api.BaseURL=${API_URL}"
```

### On Linux

A MyGo iOS app also builds on Linux, with
[apple-cross-action](https://github.com/ShintoKosei/apple-cross-action/tree/v2)
v2 and MyGo 0.23.0 or later. Every other project needs a Mac, as tvOS apps do,
and MyGo lists [what else does](https://github.com/auron-labs/mygo/blob/main/docs/mobile/building.md#building-for-ios-on-linux).
`appops ios setup` is the same, and so are the secrets.

The job installs the toolchain and loads its environment before appops runs:

```yaml
    runs-on: ubuntu-24.04
    steps:
      # Check out the project, set up Go, and add appops.
      - uses: auron-labs/appops@<release>
      - run: |
          git clone --depth 1 --branch v2 https://github.com/ShintoKosei/apple-cross-action.git "$RUNNER_TEMP/apple-cross"
          "$RUNNER_TEMP/apple-cross/bin/apple-cross" setup --enable-ios --install-swift --accept-apple-sdk-license
          echo "$RUNNER_TEMP/apple-cross/bin" >>"$GITHUB_PATH"
      - run: |
          eval "$(apple-cross env)"
          appops ios build
        env:
          # The signing secrets, as above.
```

`--accept-apple-sdk-license` accepts Apple's terms, which restrict the SDK to
Apple hardware: pass it only if you may. apple-cross-action signs with your
certificate, so consider pinning it to a commit.

appops hands MyGo the certificate as a file, and its password in
`MYGO_IOS_CERTIFICATE_PASSWORD`. MyGo's `buildCommand` sees that variable too.

A `mygo.config.ts` has to read the profile's path as well as the build number:

```ts
ios: {
  buildNumber: process.env.APPOPS_BUILD_NUMBER,
  provisioningProfile: process.env.APPOPS_IOS_PROFILE,
}
```

## Build for the other platforms

An [NSH](https://nsh.dev) or [NSGo](https://nsgo.dev) project, beside
`appops.toml` or named under [`[build]`](docs/config.md#build), also builds for
the other platforms:

```sh
appops android build
appops macos build
appops web build
```

| Command | Runs on | Does |
| --- | --- | --- |
| `appops android build` | Where the tool builds for Android | Signs the bundle with the upload keystore, writes the `.aab` and releases it to Google Play's `internal` track, or the one `--track` names |
| `appops macos build` | A Mac with Xcode | Builds for Apple silicon and Intel, signs with the Developer ID, has Apple notarize the app and writes it as a `.zip`, or a `.dmg` with NSGo |
| `appops web build` | Anywhere | Writes the website |
| `appops linux build` | Linux, or anywhere with NSGo | Writes the app, unsigned |
| `appops windows build` | Windows, or anywhere with NSGo | Writes the app, and with NSGo its installer, unsigned |

They write to `dist` beside `appops.toml`, or to `--output`. The build number
works as for `appops ios build`.

Google Play takes an app's first bundle only by hand. The first
`appops android build` of an app therefore builds the `.aab` but fails to release
it: upload that file in Play Console and release it there.

`appops android setup` and `appops macos setup` have to have run first. The
signing secrets come from Infisical, or from the environment when the first one
here is set, as in a workflow:

| Command | Secrets |
| --- | --- |
| `appops android build` | `ANDROID_KEYSTORE_B64`, `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`, `PLAY_SERVICE_ACCOUNT_B64` |
| `appops macos build` | `MACOS_DEVELOPER_ID_P12_B64`, `MACOS_DEVELOPER_ID_P12_PASSWORD`, `ASC_KEY_ID`, `ASC_ISSUER_ID`, `ASC_PRIVATE_KEY_B64`, and the `MACOS_` profiles when `[macos]` has a `bundle_id` |

The other builds get the secrets named under `required`: from the environment
when it has any of them, and from Infisical otherwise.

### Blood

[Blood](https://blood-lang.org) compiles an app but packages it for no platform,
so a Blood project tells appops more. `appops.toml` is beside its
`package.blood` or `workspace.blood`:

```toml
[build.blood]
# The package whose entry is the app for macOS, Linux and Windows.
desktop = "example.desktop"
icon = "assets/Example.icns"
# Programs in the project:
web = "web/build.sh"
ios = "ios/build.sh"
```

- **macOS:** `appops macos build` compiles the package for Apple silicon, makes
  an app named after `name` around it, and signs and notarizes that. Its version
  is the package's.
- **Linux and Windows:** the build is the executable alone. An app that uses
  Blood's `ui` on Linux needs wgpu-native where it runs.
- **Web:** `appops web build` runs the program under `web`, which writes the
  website to the directory in `APPOPS_OUTPUT`. In a script that is
  `out="${APPOPS_OUTPUT:-build/web}"`.
- **iOS and tvOS:** `appops ios build` runs the program under `ios`, which builds
  the library and may generate the Xcode project. It then builds the `project` or
  `workspace` and `scheme` under `[ios]` with Xcode, as for any other app.
- **Android:** appops does not build a Blood app for Android.

The programs also get the build number, in `APPOPS_BUILD_NUMBER`.

## macOS

An app that people download, such as from GitHub Releases, needs a `[macos]`
table in `appops.toml`:

```toml
[macos]
```

`appops macos setup` then stores the team's Developer ID certificate and the API
key that notarizes. Apple lets only the team's Account Holder create a Developer
ID certificate, and only by hand, so the first run on a team stops halfway:

1. appops makes a private key, keeps it in the team's Infisical project, and
   prints the path of a certificate request.
2. The Account Holder uploads the request on the page that appops opens.
3. The next `appops macos setup` fetches the certificate and stores it for every
   app of the team.

A team that has a Developer ID certificate already can use it: export it with its
private key as a `.p12` file, and add it to the team's Infisical project as
`MACOS_DEVELOPER_ID_P12_B64` (the file, base64) and
`MACOS_DEVELOPER_ID_P12_PASSWORD` before the first run.

appops does not set up the Mac App Store, or the Developer ID Installer
certificate that signs `.pkg` files. An app that uses a capability such as push
notifications needs more settings: see the
[configuration reference](docs/config.md#macos).

## Google Play store listing

Keep the listing's text and images in the repository, in the layout fastlane
uses, and name the directory in `appops.toml`:

```toml
[android]
package = "com.example.app"
listing = "fastlane/metadata/android"
```

`appops check` then reports what differs from Google Play, and this publishes
it:

```sh
appops android listing
```

The changes go live once Google has reviewed them. The service account needs
permission to manage the app's store presence. See the
[configuration reference](docs/config.md#store-listing) for the files.

## What ends up in GitHub

The secrets are stored in one folder of the app's Infisical project, `/release`
in `prod` unless `appops.toml` says otherwise. Infisical sends everything in
that folder to the repository's GitHub Actions secrets, now and whenever a
secret changes, and never deletes a secret that only GitHub holds.

| Secret | Contents |
| --- | --- |
| `ASC_KEY_ID`, `ASC_ISSUER_ID` | The API key's identifiers |
| `ASC_PRIVATE_KEY_B64` | The API key's `.p8` file, base64 |
| `ASC_APP_ID` | The app record's ID |
| `APPLE_TEAM_ID` | The Apple team's ID |
| `IOS_BUNDLE_ID` | The app's bundle identifier |
| `IOS_DISTRIBUTION_P12_B64`, `IOS_DISTRIBUTION_P12_PASSWORD` | The distribution certificate with its private key, base64, and its password |
| `IOS_PROVISIONING_PROFILE_B64` | The app's App Store provisioning profile, base64 |
| `IOS_<NAME>_PROVISIONING_PROFILE_B64` | Each extension's profile. `<NAME>` is the last part of its bundle ID in capitals |
| `TVOS_PROVISIONING_PROFILE_B64` | The app's tvOS App Store provisioning profile, base64 |
| `TVOS_<NAME>_PROVISIONING_PROFILE_B64` | Each tvOS extension's profile |
| `MACOS_DEVELOPER_ID_P12_B64`, `MACOS_DEVELOPER_ID_P12_PASSWORD` | The Developer ID certificate with its private key, base64, and its password |
| `MACOS_PROVISIONING_PROFILE_B64` | The app's Developer ID provisioning profile, base64, when `[macos]` has a `bundle_id` |
| `MACOS_<NAME>_PROVISIONING_PROFILE_B64` | Each macOS extension's profile |
| `ANDROID_KEYSTORE_B64` | The upload keystore (JKS), base64 |
| `ANDROID_KEYSTORE_PASSWORD` | The password of the keystore and of the key in it |
| `ANDROID_KEY_ALIAS` | The alias of the upload key |
| `PLAY_SERVICE_ACCOUNT_B64` | The Play service account's JSON key, base64 |

Edit secrets in Infisical only. A secret written to GitHub directly is
overwritten by the next sync. When the workflow needs another secret, such as an
error-reporting DSN, list its name under `required` in `appops.toml` and run
`appops setup`, which asks for it. One that all your projects use goes under
[`shared`](#set-up-any-other-project).

## Use the secrets in a workflow

The appops action installs what a job signs and uploads with, from the secrets
above. Pass it the ones its platform needs under `env`, with their own names:

```yaml
jobs:
  macos:
    runs-on: macos-latest
    steps:
      - uses: actions/checkout@v7
      - uses: auron-labs/appops@<release>
        id: signing
        with:
          platform: macos
        env:
          MACOS_DEVELOPER_ID_P12_B64: ${{ secrets.MACOS_DEVELOPER_ID_P12_B64 }}
          MACOS_DEVELOPER_ID_P12_PASSWORD: ${{ secrets.MACOS_DEVELOPER_ID_P12_PASSWORD }}
          ASC_KEY_ID: ${{ secrets.ASC_KEY_ID }}
          ASC_ISSUER_ID: ${{ secrets.ASC_ISSUER_ID }}
          ASC_PRIVATE_KEY_B64: ${{ secrets.ASC_PRIVATE_KEY_B64 }}
      # Build Example.app here.
      - name: Sign and notarize
        env:
          KEYCHAIN: ${{ steps.signing.outputs.keychain }}
          IDENTITY: ${{ steps.signing.outputs.developer-id-identity }}
        run: |
          codesign --force --options runtime --timestamp --sign "$IDENTITY" Example.app
          ditto -c -k --keepParent Example.app Example.zip
          xcrun notarytool submit Example.zip --keychain-profile notary --keychain "$KEYCHAIN" --wait
          xcrun stapler staple Example.app
```

Pin the action to a release's tag or commit: it runs the appops of that release.
It needs `appops.toml` in the checkout, and stops with the names of the secrets
that are not set. It also puts `appops` on the job's `PATH`; without `platform`
it does only that.

| `platform` | Runner | Secrets | Outputs |
| --- | --- | --- | --- |
| `ios` | macOS | `IOS_DISTRIBUTION_P12_B64`, `IOS_DISTRIBUTION_P12_PASSWORD`, the `IOS_` profiles, and to upload `ASC_KEY_ID` and `ASC_PRIVATE_KEY_B64` | `keychain`, `distribution-identity`, `ios-profile`, `asc-key` |
| `tvos` | macOS | As for `ios`, with the `TVOS_` profiles | `keychain`, `distribution-identity`, `tvos-profile`, `asc-key` |
| `macos` | macOS | `MACOS_DEVELOPER_ID_P12_B64`, `MACOS_DEVELOPER_ID_P12_PASSWORD`, `ASC_KEY_ID`, `ASC_ISSUER_ID`, `ASC_PRIVATE_KEY_B64`, and the `MACOS_` profiles when `[macos]` has a `bundle_id` | `keychain`, `developer-id-identity`, `notary-profile`, `macos-profile`, `asc-key` |
| `android` | macOS or Linux | `ANDROID_KEYSTORE_B64`, and to upload `PLAY_SERVICE_ACCOUNT_B64` | `keystore`, `play-service-account` |

- The certificates are in a new keychain that `codesign` and Xcode search, and
  the profiles are where Xcode looks for them. The other outputs are paths of
  files, except the names in the two `identity` outputs and `notary-profile`.
- A job that builds several platforms lists them in one step, as
  `platform: ios tvos`. A second step replaces the keychain of the first.
- When `appops.toml` is not in the root of the repository, set
  `working-directory` to its directory.
- The keystore's password and alias, and `ASC_ISSUER_ID` for an iOS upload, go
  from the secrets straight to the step that uses them.

## Things to know

- **One certificate for the team.** Every iOS and tvOS app signs with the same
  distribution certificate. When a run has to create a new one, because the old
  one expired or was revoked, run `appops ios setup` in the team's other apps
  too: each then stores the new certificate with profiles made for it. The same
  goes for the Developer ID certificate and `appops macos setup`.
- **An app that already has an upload key.** Put its keystore in the app's
  folder in Infisical yourself, as the three `ANDROID_` secrets above. appops
  never replaces a keystore that is stored, because Google Play ties the app to
  its key.
- **A new Play app.** Google Play has no API that creates an app. When Play
  Console does not have it, `appops android setup` opens Play Console and lists
  what to do there. The app stays missing until its first bundle is uploaded.
- **Capabilities that only the Apple Account can turn on.** A few, such as
  WeatherKit, are out of the API's reach. The run stops and prints the `asc`
  command that turns them on.

## Error reporting

appops reports its own failures to Sentry only when `APPOPS_SENTRY_DSN` is set.

## Development

The tools and tasks are defined in `mise.toml`:

```sh
mise run setup   # download modules and install the Git hooks
mise run test
mise run check   # every lint and format check; `mise run fix` applies fixes
mise run build   # builds bin/appops
```

Commits follow [Conventional Commits](https://www.conventionalcommits.org).
release-please keeps a release pull request open on `main`; merging it releases
the next version, and
[release-actions](https://github.com/auron-labs/release-actions) builds the
binaries with GoReleaser and publishes the release.

## License

[MIT](LICENSE)
