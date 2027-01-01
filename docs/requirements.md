# Requirements

What appops must do, the rules it must keep, and what it leaves out. Written for
whoever changes the code next. User-facing instructions are in the
[README](../README.md) and the [configuration reference](config.md).

## Purpose

One command per platform takes an app from nothing to "CI can sign it and
upload it", and the same command repairs or renews that setup later. It should
ask the user for as little as possible and never leave them guessing what to do
next.

It replaces a per-project shell script that handled iOS only, kept the signing
certificate on one machine, and could not express capabilities, several App
Groups or testers.

## Rules

These hold for every command and every future feature.

1. **Infisical is the only place a secret is edited.** appops writes secrets to
   Infisical and has Infisical sync them to GitHub. It never writes a GitHub
   secret directly: the next sync would overwrite it.
2. **Infisical is whatever the user's CLI is logged in to**, unless the
   environment has a machine identity, which needs no CLI. No assumption of
   Infisical Cloud. The CLI's instance comes from the login profile
   (`infisical profile current`), and the profile is the one the CLI selects for
   the directory unless the configuration names one. A user may have several
   profiles.
3. **Idempotent.** Every step looks for its resource before creating it. A
   second run changes nothing at Apple, Google, Infisical or GitHub.
4. **`check` changes nothing.** It reads and downloads, and never signs in to
   the Apple Account. It reports what exists and what a setup would create, and
   exits 1 when anything is missing.
5. **No secret values in output.** Reports, errors and logs name resources and
   secrets. A user must be able to paste any output into a chat or an issue.
6. **No state on the machine.** What outlives a run is in Infisical. A setup
   started on one machine can be continued or renewed on another.
7. **One distribution certificate and one Developer ID per Apple team.** Apple
   allows a team only a few. The team's Infisical project holds the canonical
   copy; each app's folder gets a copy for its workflow. A certificate that
   exists only on the account is never used, because its private key is not
   available.
8. **Never replace an Android upload keystore that is stored.** Google Play ties
   an app to its upload key.
9. **Multiplatform.** Everything except building, and installing signing
   material, must work on macOS, Linux and Windows. Building for Apple platforms
   needs a Mac, except a MyGo iOS app, which also builds on Linux. The other
   builds run wherever the build tool does. Do not shell
   out to `openssl`, `jq`, `keytool` or `security`, other than `security` on a
   Mac.
10. **Not tied to one build tool.** `appops.toml` is the source of truth. A build
    tool's configuration (MyGo's `mygo.json`, NSH's `nsh.json`, NSGo's
    `nsgo.yaml`) is read only by `init`, to fill that file in. A build passes the identifier and the build
    number to the tool, over the ones in its configuration.
11. **Automatic first, manual only where the platform forces it.** When Apple or
    Google offers no API (creating a Play app, some capabilities), say exactly
    what the user has to do and where, then pick up from there on the next run.

## Scope today

| Command | Does |
| --- | --- |
| `init` | Writes `appops.toml`, from `mygo.json`, `nsh.json`, `nsgo.yaml` or `--id` and `--name`, and from the secrets the workflows name. It does not reach Infisical |
| `doctor` | Checks the tools, the Infisical login and instance, the app's project, the GitHub connection and the team's project |
| `check` | Runs every configured platform's steps without changing anything |
| `setup` | The workflow's shared and required secrets, and the sync, for any project with a GitHub repository |
| `ios setup` | For iOS, and tvOS when configured: bundle IDs, capabilities, App Groups, certificate, profiles, app record, TestFlight group and testers, secrets, sync |
| `macos setup` | Developer ID certificate, notarization key, secrets, sync, and for an app with a `bundle_id`: bundle IDs, capabilities, profiles |
| `android setup` | Upload keystore, service account, Play access check, secrets, sync |
| `ios build` | Builds the iOS app with MyGo, NSH, NSGo or Xcode, and the tvOS app with Xcode, and uploads them to TestFlight. On Linux, the MyGo iOS app only |
| `android build` | Builds the Android app with NSH or NSGo, signed with the upload keystore, and releases it to a track of Google Play |
| `macos build` | Builds the Mac app with NSH, NSGo or Blood, signed with the Developer ID, and has Apple notarize it |
| `web build`, `linux build`, `windows build` | Build the app with NSH, NSGo or Blood. Nothing is signed or uploaded |
| `android listing` | Publishes the Play store listing's text and images from the project's files |
| `ci install` | On a GitHub Actions runner, installs what a job signs and uploads with from the repository's secrets. The action in `action.yml` runs it |

### iOS steps, in order

The order matters: a provisioning profile keeps the capabilities and App Groups
its bundle ID had when the profile was made.

1. **Bundle IDs** for the app and each extension, by identifier.
2. **Capabilities**, from each target's entitlements file
   (`asc bundle-ids capabilities reconcile`) and its `capabilities` list.
   `APP_GROUPS` is implied by `app_groups`.
3. **App Groups**, through the Apple Account web session, since the API cannot
   read or assign them. Skipped when every stored profile already grants them.
   When the portal refuses to list groups, the run continues and step 5 decides.
4. **Distribution certificate**: the team's copy, then the app's own copy,
   accepted only while the account lists it and it has not expired; otherwise a
   new one. The copy in use is written back to the team's project.
5. **App Store profiles**, one per target, named `<bundle ID> <certificate ID>`,
   or `<bundle ID> tvOS <certificate ID>` for tvOS, and cut to Apple's 64
   characters. A profile is replaced when it is expired,
   inactive, or its bundle ID changed in steps 2 or 3. Each is downloaded and
   must grant every configured App Group; one that does not is deleted and the
   run stops with the portal page to fix it on.
6. **App record**, by bundle ID. Created through the web session, then polled
   for, because the API lists a new record late. The App Store name must be
   unique and is never suffixed automatically.
   For tvOS, the record is given that platform by creating its first tvOS
   version, which the API key can do.
7. **TestFlight**: an internal group that gets every build, and its testers.

tvOS is the same app as iOS: `[tvos]` shares the bundle ID and app record of
`[ios]`, the distribution certificate and the steps above. A target is one
bundle on one platform, so the app's bundle ID has two, each with its own
entitlements and profile. The bundle ID gets the capabilities of both, and a
change to it replaces both profiles.

### iOS build

`ios build` changes nothing of the setup: it needs what `ios setup` stored.

- **Secrets** come from the environment, under their stored names, when
  `IOS_DISTRIBUTION_P12_B64` is set, and from the app's Infisical folder
  otherwise. It never mixes the two.
- **Signing files** live for the length of the run: on a Mac, the certificate in
  a new keychain, the profiles where Xcode reads them, under names of their own,
  and the API key in a temporary directory. All are removed afterwards, also when
  the build fails or is interrupted.
- **Linux** has no keychain or installed profiles: the certificate, the app's
  profile and the API key are files in the temporary directory. MyGo signs with
  them through apple-cross-action, which the job installs, not appops.
- **Xcode** gets manual signing from an `-xcconfig` file, in which each target
  picks its profile by its bundle ID, so that nothing in the project has to name
  one. It runs with `-quiet`, because its full log prints the environment of
  every script.
- **MyGo** takes the build number and profile only from its configuration, so
  `mygo.json` is changed while it builds and then put back. A `mygo.config.ts`
  reads them from `APPOPS_BUILD_NUMBER` and `APPOPS_IOS_PROFILE`.
- **Linker flags**: `ios.ldflags` reaches a MyGo build as `MYGO_LDFLAGS`, with
  each `${NAME}` filled in from the build's environment. An empty one stops the
  build before it starts, so that no app ships without a setting.
- **NSH** takes the identity, every profile and the build number as arguments. It
  uploads with `--no-wait`: without it, `nsh publish ios` goes on to edit the App
  Store version and listing. It finds the app by `ASC_APP_ID`, which its build
  therefore needs too.
- **NSGo** takes them as arguments too, with a flag for each of the extensions it
  can make. It runs as the `go tool nsgo` of the project's module, like MyGo.
- The build tool never gets the stored signing secrets in its environment, those
  of other platforms included. The exception is MyGo on Linux, which takes the
  certificate's password only from `MYGO_IOS_CERTIFICATE_PASSWORD`.

### The other builds

They follow the rules of the iOS build for secrets and signing files. What they
build goes to the output directory.

- **Which project**: the one under `[build]`, or the one beside `appops.toml`.
  For iOS, the settings under `[ios]` come first. MyGo builds only iOS here.
- **Which tool**: each is a `buildTool` in `internal/setup`, with a package of its
  own. A step does not depend on which one it has.
- **Android**: the bundle is in the output directory before the release starts,
  because Google Play takes an app's first one only by hand. Uploading needs the
  Play service account; the keystore's password goes to the build tool in a
  variable of its own. NSGo finds the native debug symbols beside the bundle it
  built, so that one is released, not the copy.
- **macOS**: the app is built for both architectures, or for Apple silicon alone
  with Blood, with the hardened runtime.
  appops has an NSH app notarized with the API key, staples the ticket to the app
  and then writes the `.zip`. NSGo does all that itself for its `.dmg`. An app that Apple rejects fails with Apple's log and
  leaves nothing in the output directory.
- **Blood** is a compiler without a packager. appops makes the Mac app itself: the
  executable, an `Info.plist`, the icon and the profile. The website and the
  Xcode project for iOS have hosts that each project writes, so those come from
  the project's own programs, which get no signing secret. An Android app would
  need one of those as well as the signing that NSH and NSGo do, and is refused.
- **Web, Linux and Windows**: appops has nothing to sign them with. They need no
  Infisical unless the project has `required` secrets that the environment lacks.

### macOS steps

For an app that people download, signed with a Developer ID and notarized. Most
need no provisioning profile, so everything about bundle IDs is skipped unless
`bundle_id` is set.

1. **Bundle IDs and capabilities**, as for iOS. App Groups are left out.
2. **Developer ID certificate**: the team's copy, then the app's own copy, by the
   rules for the distribution certificate. No API key can create one, only the
   Account Holder in the developer portal, so a setup that finds none:
   1. makes a private key and stores it in the team's project before anything
      leaves the machine;
   2. writes a certificate signing request to the temporary directory, which
      outlives the run and holds nothing secret, opens the portal and lists the
      steps there;
   3. on a later run, on any machine, recognizes the certificate on the account
      by that key and stores both as a PKCS#12 file.

   The key is kept until a certificate for it is stored, however often the setup
   runs, because the request may be uploaded already. A replacement for a revoked
   or expired certificate gets a new key.
3. **Developer ID profiles**, one per target, by the rules for App Store profiles.

### Android steps

1. **Upload keystore**: kept if the app's folder has one, else a new JKS with an
   RSA key under the alias `upload`.
2. **Service account**: read from the team's project, or stored there from
   `--service-account`.
3. **Play access**: opening and discarding an edit shows whether the service
   account can release the package. When Play has no such app, a setup opens
   Play Console and lists the steps the user has to do there.

### Android store listing

Separate from `android setup`, because it changes what the public sees. `check`
includes it when `listing` is set.

- The project's files are the source of truth for the languages and image types
  they hold. Everything else in Play Console is left alone.
- All changes go into one edit, committed at the end, so that a failure
  publishes nothing. An edit that is not committed is discarded.
- An image type that differs is replaced as a whole. Images are compared by
  SHA-256 and without their order, which Google does not document.
- Play refuses to send some apps' changes for review by itself. The commit is
  then repeated without that, and the user is told to send them.

### Shared

- **Shared secrets**: names under `infisical.shared` are copied from the team's
  project. One that the team lacks comes from the app's folder, or from the user,
  and is stored for the team.
- **Asking**: a setup on a terminal asks for the shared and required secrets it
  cannot find, without showing them. Elsewhere it reports them missing. A check
  never asks.
- **Secrets**: every platform's secrets are written to the app's folder once per
  run, and only the ones that differ.
- **GitHub sync**: one Infisical sync per repository, environment and folder,
  with auto-sync on and deletion off. An existing sync whose last run failed is
  reported by `check` and started again by a setup.
- **GitHub connection**: the configured one, the only one, or the only one that
  reaches the repository.
- **Workflow secrets**: names under `infisical.required` are reported when the
  folder lacks them.

### On a runner

`ci install` takes the secrets from its environment, under the names they are
stored with, and reaches neither Infisical nor the stores. Notarytool checks the
API key with Apple when it stores the credentials.

- It refuses to run outside GitHub Actions, where it would change the keychains
  of somebody's own Mac.
- It names every missing secret at once, before it changes anything.
- Certificates go in a new keychain in the runner's temporary directory, ahead of
  the existing ones in the search list. A keychain that an earlier job left is
  replaced, for runners that keep their disk.
- Files go in the same temporary directory, which the runner empties. Profiles go
  in both directories that versions of Xcode read.
- It hands paths and names to the job as step outputs, never a secret. The
  outputs are not tied to a build tool.
- The action downloads the release named in `.release-please-manifest.json`, so
  that pinning the action pins the tool.

## Contracts

### Stable for users

The commands, their exit codes (0 complete, 1 failed or something missing, 130
interrupted), the settings in `appops.toml`, the names of stored secrets and the
action's inputs and outputs.
Workflows in other repositories read those secret names. The list is in the
README.

### Team project

| Secret | Written by |
| --- | --- |
| `ASC_KEY_ID`, `ASC_ISSUER_ID`, `ASC_KEY_CONTENTS` | The user |
| `IOS_DISTRIBUTION_P12_B64`, `IOS_DISTRIBUTION_P12_PASSWORD` | `ios setup` |
| `MACOS_DEVELOPER_ID_P12_B64`, `MACOS_DEVELOPER_ID_P12_PASSWORD` | `macos setup`, or the user for a certificate the team already has |
| `MACOS_DEVELOPER_ID_KEY_B64` | `macos setup`: the private key of the last certificate request. Apps do not get it |
| `PLAY_SERVICE_ACCOUNT_B64` | `android setup --service-account` |
| The names under `infisical.shared` | Any setup, or the user |

### `asc`

`asc` authenticates from `ASC_KEY_ID`, `ASC_ISSUER_ID` and `ASC_PRIVATE_KEY_B64`
in its environment, with the keychain bypassed and its configuration pointed at
an empty temporary directory, so that no profile from another team is used. The
commands in use are the methods of `internal/asc`. `asc` changes quickly: check
a command's flags and JSON in its source before using a new one.

Only two things need the Apple Account web session (`asc web ...`), which
prompts for a password and a two-factor code: creating an app record and
anything about App Groups. Keep that list short, and sign in at most once per
run.

### `gplay`

Only the store listing uses it; the Play access check calls the API directly.
`gplay` authenticates from the key file that `GPLAY_SERVICE_ACCOUNT_JSON` names,
with its configuration pointed at an empty temporary directory, so that no
profile of the user's is used. `gplay sync` and `gplay images sync` only ever
add images, and `gplay sync import-images` succeeds when an upload fails, so
appops uses the single `edits`, `listings` and `images` commands instead.

Play Console itself is never automated: no private endpoints, stored Google
session or driven browser.

### Infisical

- CLI: `export` to read a folder, `secrets folders create` and
  `secrets set --file` to write, `profile current` for the instance,
  `user get token` for the API token. Values go through a file with mode 0600 in
  a private temporary directory, never through arguments. The `.env` format holds one
  line per value, so a PEM key is stored with its line breaks as `\n`, which
  `actions/create-github-app-token` accepts, and other values of several lines
  are refused.
- Machine identity: the API replaces every use of the CLI when
  `INFISICAL_UNIVERSAL_AUTH_CLIENT_ID` or `INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET`
  is set: `POST /v1/auth/universal-auth/login`, `GET /v3/secrets/raw`,
  `PATCH /v3/secrets/batch/raw` with the mode `upsert`, and `POST /v1/folders`.
  Infisical prefers `/v4/secrets`, which older instances do not have. Its Go SDK
  is not used: it depends on the AWS, Google Cloud and Oracle SDKs and does not
  cover secret syncs. The instance is `INFISICAL_DOMAIN`, or Infisical Cloud. The
  same values are refused as with the CLI, so that what is stored does not depend
  on the login. A write that an approval policy holds back is an error. The build
  tool never gets the credentials, which open the folder of the signing secrets.
- API, with the token of either login:
  `GET` and `POST /v1/secret-syncs/github`,
  `POST /v1/secret-syncs/github/{id}/sync-secrets`,
  `GET /v1/app-connections/github`, and
  `GET /v1/app-connections/github/{id}/repositories`, which is not in
  Infisical's API reference and refuses a machine identity: `connection_id` works
  without it. Creating a GitHub connection has no API;
  the user adds one in the web interface.

## Out of scope for now

Planned, in rough order. Design the current code so these fit, but do not build
ahead of them.

- Android and macOS builds of a MyGo project, or with Gradle and Xcode, and the
  Android app of a Blood project.
- Reporting what happened to an uploaded build (processing, failed, available).
- Renewing every app of the team in one command after a new certificate.
- Reading project settings from other build tools and from Xcode projects.
- Windows signing. Public certificate authorities no longer issue certificates
  with an exportable key, so it needs a signing service such as Azure Artifact
  Signing.
- The Mac App Store, Developer ID Installer certificates for `.pkg` files, and
  App Groups on macOS.
- Apps that ship on tvOS only, and development and ad hoc profiles.
- App Store listing metadata, screenshots and review submission.

Not planned: creating a Play Console app, which Google offers no API for unless
the app is private to an organization.
