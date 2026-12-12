# UI SDK bundle

The Mini App uses the locally served Web Components from `@ui-sdk/web` and the base layer from `@ui-sdk/core`. The bundle registers Alert Dialog, Button, Collapsible, Command, Dialog, Drawer, Field, Input, Progress, Radio, Resizable, Select, Tabs, Textarea, Timeline, Toggle, Toolbar, and Tree. It also exposes the UI agent factory, the confirmation helper, and keyboard shortcut utilities. It is loaded from the Mini App's own origin; the browser does not fetch UI code from a CDN.

## Provenance

Both packages are pinned to `0.1.0-beta.24`, Apache-2.0 licensed, and distributed from the ui-sdk.dev project.

| Package | Version | npm tarball integrity |
| --- | --- | --- |
| `@ui-sdk/core` | `0.1.0-beta.24` | `sha512-TuWtM1As1YzkciHUqEgdNho7KbhPYa23LDHAHZTc+Yo+epnKhEYP9EHJxHJaBc0DNqzkAueF+cnNnWSebCIKTQ==` |
| `@ui-sdk/web` | `0.1.0-beta.24` | `sha512-xP2LkmX+xFFJ/RutTKvtl5lVGIDo/EVg9Jtt2xpGakeiwk2iGJPwic2YWf8ZpTlSfQnKUvf1jeEs6gRPTuAmAA==` |

The exact dependency tree and tarball integrity values are in `package-lock.json`. Esbuild 0.28.2 is build-only. The included `LICENSE-APACHE-2.0` covers both UI SDK packages.

## Rebuild

Requires Node.js 18 or newer and npm. These tools are not used at runtime.

```sh
cd internal/miniapp/third_party/ui-sdk
npm ci
npm run build
shasum -a 256 ../ui-sdk-0.1.0-beta.24.js ../ui-sdk-0.1.0-beta.24.js.gz ../ui-sdk-0.1.0-beta.24.css
```

The browser caches the script for a week. After rebuilding, set `?v=` in `../../app.html` to the first 24 hex digits of the uncompressed JavaScript SHA-256. Update the sizes and hashes below and the sizes in `../README.md`.

The checked-in outputs are:

- JavaScript: 509,453 bytes; SHA-256 `31cdaaf3e6deef131658040b46ceef6de5a0421eec2c4bc026030e44b5dd9d16`
- Gzip JavaScript: 177,766 bytes; SHA-256 `a100117fc4afd0e680192a3b5d16066137128ff8597dc8008265b38cea88db88`
- CSS: 283 bytes; SHA-256 `07f911e846b73d689e7822f2a7751d4c15403b7471ff0929d6c2bedeb1bdae81`
