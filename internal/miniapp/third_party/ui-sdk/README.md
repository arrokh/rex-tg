# UI SDK bundle

The Board uses the locally served Web Components from `@ui-sdk/web` and the base layer from `@ui-sdk/core`. The bundle registers Dialog, Field, Radio, and Textarea. It is loaded from the Mini App's own origin; the browser does not fetch UI code from a CDN.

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

The checked-in outputs are:

- JavaScript: 206,322 bytes; SHA-256 `2e83e0a5c4522dadd19b1dc874778d227a6bddd9300473b3cb1ddaabc7a0d910`
- Gzip JavaScript: 72,992 bytes; SHA-256 `82ef0d426418575ba31e22923ee9ea792f862641dcad6a65f813f329d92ddb80`
- CSS: 283 bytes; SHA-256 `07f911e846b73d689e7822f2a7751d4c15403b7471ff0929d6c2bedeb1bdae81`
