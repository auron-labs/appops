# Configuration reference

appops reads two TOML files and a few environment variables. Neither file holds
a secret.

| File | Scope | Commit it |
| --- | --- | --- |
| `appops.toml` | One app. Found in the current directory or the nearest parent. | Yes |
| `~/.config/appops/config.toml` | Every app on this machine. `$XDG_CONFIG_HOME/appops/config.toml` when that variable is set; `%AppData%\appops\config.toml` on Windows. | No |

A setting that appops does not know is an error, so a misspelled name is
reported instead of ignored.

## appops.toml

Relative paths start at the directory of `appops.toml`. The `infisical` and
`git` commands run there too.

```toml
[infisical]
path = "/release"
shared = ["APP_ID", "APP_PRIVATE_KEY"]
required = ["SENTRY_DSN"]

[ios]
bundle_id = "com.example.app"
name = "Example"
entitlements = "ios/App.entitlements"
app_groups = ["group.com.example.app"]

[[ios.extension]]
bundle_id = "com.example.app.share"
entitlements = "ios/ShareExtension/ShareExtension.entitlements"

[android]
package = "com.example.app"
```

### `[infisical]`

Where the app's release secrets are stored.

| Setting | Default | |
| --- | --- | --- |
| `profile` | The profile the `infisical` CLI selects for the directory | A login profile, as `infisical profile list` names it |
| `project_id` | `INFISICAL_PROJECT_ID`, then the project `infisical init` linked | The app's Infisical project |
| `env` | `prod` | The environment's slug |
| `path` | `/release` | The folder. Infisical sends everything in it to GitHub, so keep it for release secrets |
| `shared` | none | Names of secrets the workflows need that every project of the team uses, such as a GitHub App's key. Every setup copies them from the team's Infisical project. It asks for one that is missing there and keeps it for the team |
| `required` | none | Names of secrets the workflows need that are this project's own. Every setup asks for the ones the folder lacks. `appops check` reports the ones the folder lacks, and the build commands give them to the build when they read Infisical |

### `[github]`

| Setting | Default | |
| --- | --- | --- |
| `repo` | The `origin` remote | `owner/name` of the repository that receives the secrets |
| `connection_id` | The only GitHub connection that reaches the repository | The Infisical GitHub connection the sync uses. Needed only when several reach it |

### `[build]`

The project that the build commands build. Set one of them at most.

| Setting | Default | |
| --- | --- | --- |
| `nsh` | `.` when `nsh.json` is beside `appops.toml` | The directory of the NSH project, for every platform except tvOS. NSH builds iOS and macOS apps on a Mac, Linux apps on Linux and Windows apps on Windows |
| `nsgo` | `.` when `nsgo.yaml` is beside `appops.toml`, and no `nsh.json` | The directory of the NSGo project, for every platform except tvOS. NSGo builds iOS and macOS apps on a Mac, and the others anywhere |

NSGo makes four extensions for iOS, and finds the profile of each
[`[[ios.extension]]`](#iosextension) by the end of its bundle ID: `.widgets`,
`.share`, `.Clip` or `.keyboard`. An App Clip or a keyboard with an `id` of its
own in `nsgo.yaml` has to keep that ending. NSGo puts no provisioning profile in a
Mac app that people download, so `appops macos build` refuses an NSGo project with
`bundle_id` under [`[macos]`](#macos). That build always makes a `.dmg`: it ignores
`build.skip_installers` and `updates.channel` in `nsgo.yaml`, and the app updates
itself when `updates.key` is set.

`mygo`, `workspace` and `project` under [`[ios]`](#ios) win over `nsh` and `nsgo`
for iOS.

#### `[build.blood]`

A [Blood](../README.md#blood) app, whose `package.blood` or `workspace.blood` is
beside `appops.toml`. Set the ones for the platforms it ships on.

| Setting | Default | |
| --- | --- | --- |
| `desktop` | none | The package whose `entry` is the app for macOS, Linux and Windows. The Mac app gets the `bundle_id`, `name` and `entitlements` under [`[macos]`](#macos), or else the `bundle_id` and `name` under [`[ios]`](#ios) |
| `icon` | none | The `.icns` file of the Mac app. Windows takes the one in `package.blood` |
| `web` | none | The program in the project that builds the website into the directory in `APPOPS_OUTPUT` |
| `ios` | none | The program in the project that runs before Xcode builds the app in `[ios]`, to build the Blood library and generate the Xcode project |

appops runs the two programs themselves, without a shell, so a script has to be
executable.

### `[ios]`

Leave the section out for an app that does not ship on iOS.

| Setting | Default | |
| --- | --- | --- |
| `bundle_id` | required | The app's bundle identifier. It cannot be renamed once an app record takes it |
| `name` | required | The App Store name of the app record. Apple wants it unique across the store. It is also the name of new bundle IDs and App Groups |
| `sku` | `bundle_id` | The SKU of a new app record |
| `entitlements` | none | The app's entitlements plist. appops turns on the capabilities its keys ask for |
| `capabilities` | none | Capability types to turn on, such as `PUSH_NOTIFICATIONS` or `ICLOUD`, for a target with no entitlements file. Use the names `asc bundle-ids capabilities add` takes |
| `app_groups` | none | App Groups shared by the app and every extension. Each is registered, assigned to every target and checked in every profile |
| `testflight_group` | `Internal` | The internal TestFlight group, which gets every build. Its testers are `team.testers` |
| `secret` | `IOS_PROVISIONING_PROFILE_B64` | The name the app's provisioning profile is stored under |
| `mygo` | `.` when `mygo.json` or `mygo.config.ts` is beside `appops.toml`, unless [`[build]`](#build) names a project | The directory of the MyGo project that `appops ios build` builds, on a Mac or [on Linux](../README.md#on-linux) |
| `ldflags` | none | Go linker flags of the MyGo build, which appops passes as `MYGO_LDFLAGS`. A `${NAME}` is filled in from what the build sees, including the `infisical.required` secrets; one that is empty stops the build. Replaces a `MYGO_LDFLAGS` that is already set |
| `workspace`, `project` | none | The Xcode workspace or project that `appops ios build` builds instead. One of the two, with `scheme` |
| `scheme` | none | The Xcode scheme of the app |

A target can use `entitlements`, `capabilities` or both.

### `[[ios.extension]]`

One table for each app extension, such as a share extension or a widget. Each
gets a bundle ID and a provisioning profile of its own.

| Setting | Default | |
| --- | --- | --- |
| `bundle_id` | required | The extension's bundle identifier |
| `entitlements` | none | As for the app |
| `capabilities` | none | As for the app |
| `secret` | `IOS_<NAME>_PROVISIONING_PROFILE_B64` | The name its profile is stored under. `<NAME>` is the last part of the bundle ID in capitals: `IOS_SHARE_PROVISIONING_PROFILE_B64` for `com.example.app.share`. Set it when two extensions would get the same name |

### `[tvos]`

The tvOS build of the app in `[ios]`, which it needs. It shares that app's
bundle ID and app record, so it has no `bundle_id` of its own. Leave the section
out for an app that does not ship on tvOS; a table with no settings is enough to
add it.

```toml
[tvos]
entitlements = "tvos/App.entitlements"

[[tvos.extension]]
bundle_id = "com.example.app.topshelf"
```

`appops ios setup` then also makes a tvOS profile for the app and each tvOS
extension, and adds the tvOS platform to the app record.

| Setting | Default | |
| --- | --- | --- |
| `entitlements` | none | As for the app in `[ios]` |
| `capabilities` | none | As for the app in `[ios]` |
| `secret` | `TVOS_PROVISIONING_PROFILE_B64` | The name the app's tvOS profile is stored under |
| `scheme` | none | The Xcode scheme that `appops ios build` builds, from the workspace or project in `[ios]`. Only Xcode builds the tvOS app |

`[[tvos.extension]]` takes the settings of `[[ios.extension]]`, and its profile
is stored as `TVOS_<NAME>_PROVISIONING_PROFILE_B64`. `app_groups` in `[ios]`
applies to the tvOS targets too.

The app's bundle ID has one set of capabilities for both platforms: it gets what
either asks for. When both entitlements files set the same capability, give it
the same settings, or each run changes them back and forth and remakes the
profiles.

Once a version has been approved on both platforms, Apple does not let you
remove one from the app record.

### `[macos]`

The app as a download for Macs, from outside the Mac App Store: signed with the
team's Developer ID and notarized. Leave the section out for an app that does
not ship on macOS. A table with no settings is enough for most apps:

```toml
[macos]
```

An app that uses a capability such as push notifications or iCloud also needs a
provisioning profile. Set `bundle_id` for it:

```toml
[macos]
bundle_id = "com.example.app"
name = "Example"
entitlements = "macos/App.entitlements"
```

| Setting | Default | |
| --- | --- | --- |
| `bundle_id` | none | The app's bundle identifier. With it, `appops macos setup` registers the identifier, turns on its capabilities and makes a Developer ID provisioning profile. It may be the one in `[ios]` |
| `name` | `name` in `[ios]` | The name of new bundle IDs. Required with `bundle_id` when there is no `[ios]` |
| `entitlements` | none | As for the app in `[ios]` |
| `capabilities` | none | As for the app in `[ios]` |
| `secret` | `MACOS_PROVISIONING_PROFILE_B64` | The name the app's profile is stored under |

`[[macos.extension]]` takes the settings of `[[ios.extension]]`, for each
extension that needs a profile, and its profile is stored as
`MACOS_<NAME>_PROVISIONING_PROFILE_B64`. `app_groups` in `[ios]` does not apply
to macOS. NSH embeds only the app's profile in a Mac app, so an extension's
`.appex` needs its own inside before `appops macos build` runs, as
`Contents/embedded.provisionprofile`.

When `[ios]` has the same `bundle_id`, turning on a capability for one platform
makes the other's profiles invalid. The run says so: run the other platform's
setup after it.

### `[android]`

Leave the section out for an app that does not ship on Android.

| Setting | Default | |
| --- | --- | --- |
| `package` | required | The app's package name in Google Play |
| `listing` | none | The directory with the store listing. `appops check` compares it with Google Play and `appops android listing` publishes it. Without it, appops leaves the listing alone |

#### Store listing

The directory has one directory for each language, named as Google Play names
the language, in the layout of fastlane's Android metadata:

```text
en-US/
  title.txt
  short_description.txt
  full_description.txt
  video.txt
  images/
    icon.png
    featureGraphic.png
    tvBanner.png
    phoneScreenshots/
    sevenInchScreenshots/
    tenInchScreenshots/
    tvScreenshots/
    wearScreenshots/
```

- A language with text needs the title and both descriptions. `video.txt` is a
  YouTube address; without it, the listing has no video.
- Screenshots are published in the order of their file names, and replace the
  ones of that type in Google Play. Renaming files to change only the order is
  not seen as a difference: change an image too, or reorder them in Play Console.
- A language or an image type without files stays as it is in Google Play.
- Other files, such as `changelogs`, are not used.

### `[team]`

The same settings as in the user's file, below. A value here wins over the
user's file, for a project that belongs to another team.

## ~/.config/appops/config.toml

What every app of one Apple team and Play account shares.

```toml
[team]
apple_id = "you@example.com"
testers = ["you@example.com"]

[team.infisical]
project_id = "<the team project's ID>"
```

| Setting | Default | |
| --- | --- | --- |
| `team.apple_id` | none | The Apple Account that signs in when a run creates an app record or assigns an App Group |
| `team.testers` | none | Emails to add to each app's TestFlight group. An internal group takes only App Store Connect users with access to the app |
| `team.infisical.project_id` | required for a platform or `shared` | The Infisical project that holds the team's API key, signing certificates, Play service account and `shared` secrets |
| `team.infisical.env` | `prod` | |
| `team.infisical.path` | `/` | |
| `team.infisical.profile` | The profile the `infisical` CLI selects | For a team project in another organization or instance |

## Environment variables

| Variable | |
| --- | --- |
| `APPLE_ID` | Wins over `team.apple_id` |
| `ASC_KEY_INFISICAL_PROJECT_ID`, `ASC_KEY_INFISICAL_ENV`, `ASC_KEY_INFISICAL_PATH` | The team's Infisical project, when neither file sets it |
| `INFISICAL_PROJECT_ID` | The app's Infisical project, when `appops.toml` does not set it |
| `INFISICAL_PROFILE` | Read by the `infisical` CLI: the login profile, when `appops.toml` does not set one |
| `INFISICAL_UNIVERSAL_AUTH_CLIENT_ID`, `INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET` | A machine identity's credentials. With them appops does not use the `infisical` CLI, and `profile` settings do not apply |
| `INFISICAL_DOMAIN` | The Infisical instance. Needed with a machine identity on an instance of your own, and with an `infisical` CLI too old to have `infisical profile current` |
| `APPOPS_SENTRY_DSN` | Where appops reports its own failures. Unset means nowhere |
