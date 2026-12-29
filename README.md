# appops

appops sets up what an app needs before CI can release it, with one command per
platform:

- **iOS and tvOS:** bundle IDs, capabilities, App Groups, the distribution
  certificate, App Store provisioning profiles, the app record and a TestFlight
  group.
- **Android:** an upload keystore, a check that your Play service account can
  release the app, and the store listing's text and images.
- **Both:** the signing secrets stored in [Infisical](https://infisical.com), and
  an Infisical sync that sends them to the repository's GitHub Actions secrets.

Every step looks for its resource before creating it, so running a command again
changes nothing that is already in place. The same command renews a certificate
or profile that has expired.

appops drives other tools: [`asc`](https://github.com/rorkai/App-Store-Connect-CLI)
for Apple, the `infisical` CLI for secrets, and
[`gplay`](https://github.com/tamtom/play-console-cli) for the Google Play store
listing. It runs on macOS, Linux and
Windows. Building and uploading the app stays with your build tool.

## Before you start

You need:

- `asc` and `infisical` installed, and `infisical login` done. A self-hosted
  Infisical instance and several login profiles both work: appops uses the
  instance and profile the `infisical` CLI selects for the project directory.
- `gplay` 1.1.0 or later, only to publish a
  [store listing](#google-play-store-listing).
- A GitHub connection in Infisical, under Organization Settings > App
  Connections, that can reach the app's repository.
- An Infisical project for the team, separate from any app's project. It holds
  what every app shares:

  | Secret | Contents |
  | --- | --- |
  | `ASC_KEY_ID`, `ASC_ISSUER_ID` | A team App Store Connect API key with the Admin role (Users and Access > Integrations) |
  | `ASC_KEY_CONTENTS` | That key's `.p8` file, base64 |

  appops adds the distribution certificate and the Play service account to it.

Tell appops where the team's project is, once per machine, in
`~/.config/appops/config.toml`:

```toml
[team]
apple_id = "you@example.com"
testers = ["you@example.com"]

[team.infisical]
project_id = "<the team project's ID>"
```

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

1. Write the configuration. In a [MyGo](https://github.com/auron-labs/mygo)
   project the identifier and name come from `mygo.json`; anywhere else, pass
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
   appops android setup
   ```

   The first iOS run for an app signs in with your Apple Account and prompts for
   its password and two-factor code, because Apple's API can neither create an
   app record nor assign an App Group.

   The first Android run on a team needs the Play service account's JSON key,
   which appops then keeps in the team's project:

   ```sh
   appops android setup --service-account ~/Downloads/play-release.json
   ```

`appops check` ends with `Everything is in place` and exits 0 when the setup is
complete. It exits 1 while something is missing.

## tvOS

An app that also ships on Apple TV, under the same bundle ID and app record,
needs a `[tvos]` table in `appops.toml`:

```toml
[tvos]
```

`appops ios setup` then adds the tvOS platform to the app record and makes the
tvOS profiles. It does not set up an app that ships on tvOS only. See the
[configuration reference](docs/config.md#tvos).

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
| `APPLE_TEAM_ID` | The team ID in the provisioning profile |
| `IOS_BUNDLE_ID` | The app's bundle identifier |
| `IOS_DISTRIBUTION_P12_B64`, `IOS_DISTRIBUTION_P12_PASSWORD` | The distribution certificate with its private key, base64, and its password |
| `IOS_PROVISIONING_PROFILE_B64` | The app's App Store provisioning profile, base64 |
| `IOS_<NAME>_PROVISIONING_PROFILE_B64` | Each extension's profile. `<NAME>` is the last part of its bundle ID in capitals |
| `TVOS_PROVISIONING_PROFILE_B64` | The app's tvOS App Store provisioning profile, base64 |
| `TVOS_<NAME>_PROVISIONING_PROFILE_B64` | Each tvOS extension's profile |
| `ANDROID_KEYSTORE_B64` | The upload keystore (JKS), base64 |
| `ANDROID_KEYSTORE_PASSWORD` | The password of the keystore and of the key in it |
| `ANDROID_KEY_ALIAS` | The alias of the upload key |
| `PLAY_SERVICE_ACCOUNT_B64` | The Play service account's JSON key, base64 |

Edit secrets in Infisical only. A secret written to GitHub directly is
overwritten by the next sync. When the workflow needs another secret, such as an
error-reporting DSN, add it to the same folder in Infisical and list its name
under `required` in `appops.toml`, so that `appops check` reports it when it is
missing.

## Things to know

- **One certificate for the team.** Every app signs with the same distribution
  certificate. When a run has to create a new one, because the old one expired
  or was revoked, run `appops ios setup` in the team's other apps too: each then
  stores the new certificate with profiles made for it.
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
