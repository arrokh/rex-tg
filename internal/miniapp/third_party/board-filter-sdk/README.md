# Board status filter SDK asset

The filter uses Zag's framework-free vanilla radio-group state machine. Only `@zag-js/radio-group` and `@zag-js/vanilla` are direct runtime dependencies. The browser receives one minified, same-origin bundle; the Go server serves its gzip form. The bundle is loaded only when the Board tab opens. The Mini App has no runtime Node dependency or CDN request for this SDK.

## Provenance

The package source is the Chakra UI Zag repository (`https://github.com/chakra-ui/zag`), distributed from npm. Both direct packages are pinned to 1.49.0 and MIT licensed:

| Package | Version | npm tarball integrity |
| --- | --- | --- |
| `@zag-js/radio-group` | 1.49.0 | `sha512-elyDEHYeWGNvi2HeFYUA833wJ+ERL1UUkL+mRfxozGpn1xSadxH7Ds7la4e68vinxqiYgSWtd004o2/641iATg==` |
| `@zag-js/vanilla` | 1.49.0 | `sha512-vYPrXI/nwTFw48ZBslF/JraPpD2pMFH8tcxLmTw00/ynVn6UJDTvJYCyfizL/2aFQ/FXTiqq+VBG8GcnpwWOeg==` |

The lockfile pins the full dependency tree and registry integrity values. Its bundled runtime dependencies are Zag `anatomy`, `core`, `dom-query`, `focus-visible`, `store`, `types`, and `utils` at 1.49.0, `proxy-compare` 3.0.1, and `csstype` 3.2.3. Esbuild 0.28.2 is build-only. License texts are kept in `licenses/`.

## Rebuild

Requires Node.js and npm only to reproduce the checked-in asset; these tools are not used by rex-tg at runtime.

```sh
cd internal/miniapp/third_party/board-filter-sdk
npm ci
npm run build
gzip -n -9 -c ../board-filter-1.49.0.js > ../board-filter-1.49.0.js.gz
shasum -a 256 ../board-filter-1.49.0.js ../board-filter-1.49.0.js.gz
```

The checked-in outputs are 40,792 bytes uncompressed and 13,944 bytes gzip. Their SHA-256 values are:

- `board-filter-1.49.0.js`: `6545197a32de8740cebd74a5c61cbf2103d648d1dd01d07c8a031086701a8b9c`
- `board-filter-1.49.0.js.gz`: `ec81a51fa985b9f96fab63f2c608373d6cdd0bc9b472787cb2cc403940f8f03a`
